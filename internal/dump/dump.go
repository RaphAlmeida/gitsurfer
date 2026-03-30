package dump

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gitsurfer/internal/client"
	"gitsurfer/internal/git"
	"gitsurfer/internal/report"
	"gitsurfer/internal/util"
)

// looseObjectRe matches relative paths of loose git objects (objects/xx/yyyy...).
var looseObjectRe = regexp.MustCompile(`^objects/[0-9a-f]{2}/[0-9a-f]{38}$`)

// packIndexRe matches relative paths of pack index files.
var packIndexRe = regexp.MustCompile(`^objects/pack/pack-[0-9a-f]+\.idx$`)

// sha1Re matches a 40-character lowercase hex SHA1 hash (e.g. inside reflog lines).
var sha1Re = regexp.MustCompile(`\b[0-9a-f]{40}\b`)

// phase1Paths are directory listings probed first to enumerate files via autoindex.
// Paths ending in "/" are treated as directory listings: parsed for links but never
// written to disk.
var phase1Paths = []string{
	"",
	"objects/",
	"objects/pack/",
	"refs/",
	"refs/heads/",
	"refs/tags/",
	"refs/remotes/",
	"logs/",
	"logs/refs/",
	"info/",
}

// phase2Paths are well-known git metadata files probed after directory listing.
// Parsing them drives git graph traversal to discover loose objects.
var phase2Paths = []string{
	"HEAD",
	"config",
	"packed-refs",
	"info/refs",
	"objects/info/packs",
	"index",
	"description",
	"COMMIT_EDITMSG",
	"FETCH_HEAD",
	"MERGE_HEAD",
	"ORIG_HEAD",
	"logs/HEAD",
	"logs/refs/stash",
	"refs/stash",
	"stash",
}

// optionalPaths are static phase2 paths that are commonly absent in many repositories
// (e.g. transient state files that only exist during an active working session).
// Failures for these paths are silently ignored rather than counted as errors.
var optionalPaths = map[string]bool{
	"COMMIT_EDITMSG":  true,
	"FETCH_HEAD":      true,
	"MERGE_HEAD":      true,
	"ORIG_HEAD":       true,
	"logs/refs/stash": true,
	"refs/stash":      true,
	"stash":           true,
}

// commonBranchPaths are ref and reflog paths for the most frequent branch names.
// Probed when directory listing is unavailable so that history on branches other
// than HEAD is still reachable. The work queue deduplicates, so nothing is fetched
// twice if HEAD already points to one of these branches.
var commonBranchPaths = func() []string {
	branches := []string{"main", "master", "develop", "development", "staging", "production"}
	paths := make([]string, 0, len(branches)*4+4)
	for _, b := range branches {
		paths = append(paths,
			"refs/heads/"+b,
			"logs/refs/heads/"+b,
			"refs/remotes/origin/"+b,
			"logs/refs/remotes/origin/"+b,
		)
	}
	paths = append(paths,
		"refs/remotes/origin/HEAD",
		"logs/refs/remotes/origin/HEAD",
	)
	return paths
}()

// commonBranchSet is the set form of commonBranchPaths for O(1) lookup.
// Used to treat 404/403 failures on these paths as soft (they may not exist).
var commonBranchSet = func() map[string]bool {
	m := make(map[string]bool, len(commonBranchPaths))
	for _, p := range commonBranchPaths {
		m[p] = true
	}
	return m
}()

// Dumper orchestrates the full best-effort dump of an exposed .git directory.
type Dumper struct {
	target       string
	gitDir       string // local path to the reconstructed .git directory
	workDir      string // parent of gitDir (where working tree files are written)
	client       *client.Client
	report       *report.Report
	verbose      bool
	progress     *progress
	packed       map[string]bool // SHA1s known to be in pack files (populated after phase 1)
	phase1Active bool            // true while phase 1 (directory listing) is running
}

// Run performs a complete dump of target into outputDir.
// It discovers objects by parsing fetched git metadata files, walks the full
// object graph (commits → trees → blobs), and finally calls git.Reconstruct
// to rebuild the working tree. All errors are best-effort: failures are
// recorded in rep and execution continues.
func Run(target, outputDir string, c *client.Client, rep *report.Report, verbose bool, workers int) error {
	gitDir := filepath.Join(outputDir, ".git")

	if err := util.EnsureDir(gitDir); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	prog := newProgress()

	d := &Dumper{
		target:       target,
		gitDir:       gitDir,
		workDir:      outputDir,
		client:       c,
		report:       rep,
		verbose:      verbose,
		progress:     prog,
		phase1Active: true,
	}

	q := newWorkQueue(workers)

	// Phase 1: directory listing traversal.
	// Enumerate all files reachable via autoindex before attempting git graph traversal.
	// This ensures pack files are downloaded before phase 2 tries loose object paths.
	// Dir listing paths themselves are not counted in the queued total (they are not saved).
	if verbose {
		fmt.Println()
	}
	for _, p := range phase1Paths {
		path := p // capture for closure
		isDL := path == "" || strings.HasSuffix(path, "/")
		if q.Submit(path, func(p string) { d.process(p, q, true) }) {
			if !isDL {
				prog.incQueued()
			}
		}
	}
	q.Wait()

	// Phase 1 complete: disable the guard so that phase 2 can perform git graph
	// traversal. Note: phase1Active is written here from the main goroutine after
	// q.Wait() ensures all workers have finished — no synchronisation needed.
	d.phase1Active = false

	// Build the packed SHA1 set from any .idx files downloaded in phase 1.
	// Phase 2 will use this to skip loose object requests for packed objects.
	d.packed = loadPackedSHA1s(gitDir)

	// Transition to download phase — update the progress footer label.
	prog.setPhase("Downloading")

	// Kickstart the object graph from files already on disk (downloaded in phase 1).
	// Ref files, reflogs, and metadata files were written to gitDir but their SHA1s
	// were intentionally not queued during phase 1. Scan them now, with the pack set
	// populated, to seed the commit graph before phase 2 adds more static paths.
	d.kickstartObjectGraph(q, prog)

	// Phase 2: git metadata files + git graph traversal.
	// The single queue retains phase 1's seen set, so nothing is downloaded twice.
	for _, p := range phase2Paths {
		path := p // capture for closure
		if q.Submit(path, func(p string) { d.process(p, q, true) }) {
			prog.incQueued()
		}
	}

	// Common branch paths: supplement HEAD-based discovery with hardcoded branch
	// names so that commits on branches other than HEAD are still reachable even
	// when directory listing and packed-refs are both unavailable.
	for _, p := range commonBranchPaths {
		path := p // capture for closure
		if q.Submit(path, func(p string) { d.process(p, q, true) }) {
			prog.incQueued()
		}
	}

	q.Wait()

	// Remove the progress footer before printing reconstruction output.
	prog.done()

	// Reconstruct working tree from downloaded objects.
	if verbose {
		fmt.Println("\n[*] Reconstructing working tree...")
	}

	result, err := git.Reconstruct(gitDir, outputDir, nil)
	if err != nil {
		if verbose {
			fmt.Printf("    reconstruction failed: %v\n", err)
		}
	} else {
		for _, e := range result.Errors {
			rep.AddFailure("reconstruct", e)
		}

		if verbose {
			fmt.Printf("    %d source file(s) written to %s\n", result.FilesWritten, outputDir)
		}
	}

	return nil
}

// process fetches a single .git path, saves it to disk, and submits newly
// discovered paths to the work queue.
// isStatic indicates whether the path comes from the well-known static list;
// static paths are always printed, discovered paths only in verbose mode.
func (d *Dumper) process(path string, q *workQueue, isStatic bool) {
	d.client.Throttle()

	url := util.JoinURL(d.target, path)
	start := time.Now()
	fr := d.client.Fetch(url)
	elapsed := time.Since(start)

	isDirListing := path == "" || strings.HasSuffix(path, "/")

	if !fr.IsSuccess() {
		// Directory listing failures are opportunistic — don't count or print them.
		if !isDirListing {
			reason := fetchReason(fr)

			// Soft failures: optional static paths, common branch paths (may not exist),
			// or any discovered path returning 404.
			isSoft := optionalPaths[path] || commonBranchSet[path] || (!isStatic && fr.StatusCode == 404)

			if !isSoft {
				d.report.AddFailure(path, reason)
				d.progress.incFailed()
				if isStatic || d.verbose {
					d.progress.print(fmt.Sprintf("  [-] %-60s %s\n", path, reason))
				}
			} else if d.verbose {
				d.progress.print(fmt.Sprintf("  [~] %-60s %s\n", path, reason))
			}
		}

		return
	}

	if isDirListing {
		// Directory listings are parsed for links but never saved to disk.
		if d.verbose {
			d.progress.print(fmt.Sprintf("  [d] %-60s HTTP %d  (%d B)\n", path, fr.StatusCode, len(fr.Body)))
		}
	} else {
		localPath := filepath.Join(d.gitDir, filepath.FromSlash(path))
		// Reject paths that escape the output directory (e.g. from malicious listings).
		if rel, err := filepath.Rel(d.gitDir, localPath); err != nil || len(rel) >= 2 && rel[:2] == ".." {
			d.progress.print(fmt.Sprintf("  [!] %-60s rejected (path traversal)\n", path))
			return
		}
		if err := util.WriteFile(localPath, fr.Body); err != nil {
			d.report.AddFailure(path, fmt.Sprintf("write error: %v", err))
			d.progress.incFailed()
			return
		}

		d.report.AddSuccess(path)
		d.progress.incSuccess()

		if isStatic || d.verbose {
			speed := util.FormatSpeed(len(fr.Body), elapsed)
			d.progress.print(fmt.Sprintf("  [+] %-60s HTTP %d  (%s)  @ %s\n", path, fr.StatusCode, util.FormatSize(len(fr.Body)), speed))
		}
	}

	// Discover new paths from the file content.
	for _, newPath := range d.discover(path, fr.Body) {
		p := newPath // capture
		isDL := p == "" || strings.HasSuffix(p, "/")
		if q.Submit(p, func(pp string) { d.process(pp, q, false) }) {
			if !isDL {
				d.progress.incQueued()
			}
		}
	}
}

// discover parses a fetched file and returns any new .git paths to fetch.
// During phase 1 (d.phase1Active == true) only directory listings and pack
// discovery are processed; git graph traversal is deferred until phase 2 so
// that the packed SHA1 set is populated before any loose object is queued.
func (d *Dumper) discover(path string, body []byte) []string {
	// Always process directory listings and objects/info/packs regardless of phase.
	// Pack index (.idx) discovery is deferred to phase 2: .idx files are small and
	// downloaded during phase 1, but their content is scanned by kickstartObjectGraph
	// after loadPackedSHA1s so that .pack downloads only happen in phase 2.
	switch {
	case path == "" || strings.HasSuffix(path, "/"):
		return discoverFromDirListing(path, body)
	case path == "objects/info/packs":
		return discoverFromInfoPacks(body)
	}

	// During phase 1 suppress all git graph traversal.
	// Files are written to disk and will be re-scanned by kickstartObjectGraph.
	if d.phase1Active {
		return nil
	}

	switch {
	case path == "HEAD":
		return d.filterLoose(discoverFromHEAD(body))

	case path == "packed-refs":
		return d.filterLoose(discoverFromRefs(git.ParsePackedRefs(body)))

	case path == "info/refs":
		return d.filterLoose(discoverFromRefs(git.ParseInfoRefs(body)))

	case path == "index":
		return d.filterLoose(discoverFromIndex(body))

	case packIndexRe.MatchString(path):
		return discoverFromPackIndex(path, body)

	case looseObjectRe.MatchString(path):
		return d.filterLoose(discoverFromObject(path, body))

	case strings.HasPrefix(path, "refs/"):
		return d.filterLoose(discoverFromRefFile(body))

	case strings.HasPrefix(path, "logs/"), path == "FETCH_HEAD", path == "ORIG_HEAD", path == "MERGE_HEAD":
		// Reflog lines: "<old-sha1> <new-sha1> <identity> <timestamp>\t<message>"
		// FETCH_HEAD lines: "<sha1>\t[not-for-merge\t]<branch> of <url>"
		// Extract every SHA1 to maximise commit graph coverage.
		return d.filterLoose(discoverFromLogFile(body))
	}

	return nil
}

// discoverFromHEAD queues the loose ref file when HEAD is symbolic.
func discoverFromHEAD(body []byte) []string {
	ref, detached, err := git.ParseHEAD(body)
	if err != nil {
		return nil
	}

	if detached {
		// Bare SHA1 — queue the commit object directly.
		if p, err := git.LooseObjectPath(ref); err == nil {
			return []string{p}
		}
		return nil
	}

	// Symbolic ref: queue the ref file and its log.
	return []string{
		ref,
		"logs/" + ref,
	}
}

// discoverFromRefs queues the object and ref file for every known ref.
func discoverFromRefs(refs []git.Ref) []string {
	var paths []string

	for _, r := range refs {
		// Loose object for the commit SHA1.
		if p, err := git.LooseObjectPath(r.SHA1); err == nil {
			paths = append(paths, p)
		}

		// Loose ref file and its log (may or may not exist).
		paths = append(paths, r.Name, "logs/"+r.Name)
	}

	return paths
}

// discoverFromInfoPacks queues .idx files listed in objects/info/packs.
func discoverFromInfoPacks(body []byte) []string {
	var paths []string

	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "P ") {
			packName := strings.TrimPrefix(line, "P ")
			// Queue the index file; the .pack will be queued by the index handler.
			paths = append(paths, "objects/pack/"+strings.TrimSuffix(packName, ".pack")+".idx")
		}
	}

	return paths
}

// discoverFromDirListing parses an HTML directory listing and queues every
// linked entry as a path relative to the .git root.
// Subdirectories (href ending in "/") are queued for recursive traversal.
// Works with Python http.server, Apache mod_autoindex, and nginx autoindex.
func discoverFromDirListing(dirPath string, body []byte) []string {
	var paths []string

	for _, line := range strings.Split(string(body), "\n") {
		lower := strings.ToLower(line)
		hrefIdx := strings.Index(lower, `href="`)
		if hrefIdx == -1 {
			continue
		}
		rest := line[hrefIdx+6:]
		end := strings.Index(rest, `"`)
		if end == -1 {
			continue
		}
		href := rest[:end]

		// Skip parent links, query strings, and absolute URLs.
		// Also skip any href containing ".." path components (traversal attempts).
		if href == "" || href == "/" || href == "./" ||
			strings.HasPrefix(href, "?") ||
			strings.HasPrefix(href, "http") ||
			strings.HasPrefix(href, "//") ||
			strings.HasPrefix(href, "/") {
			continue
		}
		hasDotDot := false
		for _, part := range strings.Split(href, "/") {
			if part == ".." {
				hasDotDot = true
				break
			}
		}
		if hasDotDot {
			continue
		}

		// Skip .pack files: they are discovered via their .idx counterpart in phase 2,
		// after loadPackedSHA1s has populated d.packed. Downloading them during phase 1
		// would block enumeration with potentially hundreds of megabytes of data.
		if strings.HasSuffix(strings.ToLower(href), ".pack") {
			continue
		}

		paths = append(paths, dirPath+href)
	}

	return paths
}

// discoverFromIndex parses the git index and queues every tracked blob object.
func discoverFromIndex(body []byte) []string {
	entries, err := git.ParseIndex(body)
	if err != nil {
		return nil
	}

	var paths []string
	for _, e := range entries {
		if p, err := git.LooseObjectPath(e.SHA1); err == nil {
			paths = append(paths, p)
		}
	}

	return paths
}

// discoverFromPackIndex queues the .pack file corresponding to a .idx file.
// Objects listed in the index are NOT queued as loose paths: if they are in a
// pack they do not exist as individual files and attempting to fetch them would
// only produce 404s. The .pack file itself contains all the data we need.
func discoverFromPackIndex(idxPath string, body []byte) []string {
	packPath := strings.TrimSuffix(idxPath, ".idx") + ".pack"
	return []string{packPath}
}

// discoverFromObject decompresses a loose object and queues any referenced SHA1s.
func discoverFromObject(path string, body []byte) []string {
	// Reconstruct SHA1 from path: "objects/ab/cdef..." → "abcdef..."
	parts := strings.Split(path, "/")
	if len(parts) != 3 {
		return nil
	}
	sha1 := parts[1] + parts[2]

	raw, err := git.DecompressObject(body)
	if err != nil {
		return nil
	}

	obj, err := git.ParseLooseObject(sha1, raw)
	if err != nil {
		return nil
	}

	switch obj.Type {
	case git.ObjectCommit:
		return discoverFromCommit(obj)
	case git.ObjectTree:
		return discoverFromTree(obj)
	case git.ObjectTag:
		return discoverFromTag(obj)
	}

	return nil
}

// discoverFromCommit queues the tree and all parent commit objects.
func discoverFromCommit(obj *git.Object) []string {
	commit, err := git.ParseCommitObject(obj.SHA1, obj.Content)
	if err != nil {
		return nil
	}

	var paths []string

	if p, err := git.LooseObjectPath(commit.Tree); err == nil {
		paths = append(paths, p)
	}

	for _, parent := range commit.Parents {
		if p, err := git.LooseObjectPath(parent); err == nil {
			paths = append(paths, p)
		}
	}

	return paths
}

// discoverFromTree queues every entry (blob or subtree) in a tree object.
func discoverFromTree(obj *git.Object) []string {
	entries, err := git.ParseTreeObject(obj.Content)
	if err != nil {
		return nil
	}

	var paths []string

	for _, e := range entries {
		if p, err := git.LooseObjectPath(e.SHA1); err == nil {
			paths = append(paths, p)
		}
	}

	return paths
}

// discoverFromTag queues the object a tag points to.
func discoverFromTag(obj *git.Object) []string {
	for _, line := range strings.Split(string(obj.Content), "\n") {
		if strings.HasPrefix(line, "object ") {
			sha1 := strings.TrimPrefix(line, "object ")
			if p, err := git.LooseObjectPath(sha1); err == nil {
				return []string{p}
			}
		}
	}

	return nil
}

// discoverFromRefFile reads a loose ref file (single SHA1 line) and queues
// the corresponding commit object.
func discoverFromRefFile(body []byte) []string {
	sha1 := strings.TrimSpace(string(body))
	if len(sha1) != 40 {
		return nil
	}

	if p, err := git.LooseObjectPath(sha1); err == nil {
		return []string{p}
	}

	return nil
}

// discoverFromLogFile extracts every SHA1 hash found in a git reflog or
// FETCH_HEAD / ORIG_HEAD / MERGE_HEAD file and queues the corresponding
// loose object paths. The all-zeros SHA1 (initial-commit sentinel) is skipped.
func discoverFromLogFile(body []byte) []string {
	var paths []string

	for _, sha1 := range sha1Re.FindAllString(string(body), -1) {
		if sha1 == "0000000000000000000000000000000000000000" {
			continue
		}
		if p, err := git.LooseObjectPath(sha1); err == nil {
			paths = append(paths, p)
		}
	}

	return paths
}

// kickstartObjectGraph scans all git metadata files already on disk (written
// during phase 1) and re-invokes discover() on each one to seed the object
// graph now that d.phase1Active is false and d.packed is populated.
// This bridges the gap between phase 1 (directory enumeration only) and
// phase 2 (git graph traversal): ref files found via directory listing are
// already saved but their SHA1s were intentionally not queued during phase 1.
func (d *Dumper) kickstartObjectGraph(q *workQueue, prog *progress) {
	// Walk the gitDir and collect paths of files that may contain SHA1 refs.
	// We skip object files (loose objects / pack data) — only metadata files.
	filepath.Walk(d.gitDir, func(absPath string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(d.gitDir, absPath)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)

		// Skip loose objects and raw pack data — binary, not useful to scan for refs.
		// .idx files are kept so that kickstart can call discoverFromPackIndex on them
		// and queue the corresponding .pack download in phase 2.
		if looseObjectRe.MatchString(rel) || strings.HasSuffix(rel, ".pack") {
			return nil
		}

		data, err := os.ReadFile(absPath)
		if err != nil {
			return nil
		}

		for _, newPath := range d.discover(rel, data) {
			p := newPath
			isDL := p == "" || strings.HasSuffix(p, "/")
			if q.Submit(p, func(pp string) { d.process(pp, q, false) }) {
				if !isDL {
					prog.incQueued()
				}
			}
		}
		return nil
	})
}

// filterLoose removes loose object paths whose SHA1 is already in a downloaded
// pack file. Called after phase 1 to avoid useless 404 requests in phase 2.
func (d *Dumper) filterLoose(paths []string) []string {
	if len(d.packed) == 0 {
		return paths
	}
	filtered := paths[:0:0]
	for _, p := range paths {
		if looseObjectRe.MatchString(p) {
			// Reconstruct SHA1 from "objects/ab/cdef..." → "abcdef..."
			sha1 := strings.Replace(strings.TrimPrefix(p, "objects/"), "/", "", 1)
			if d.packed[sha1] {
				continue
			}
		}
		filtered = append(filtered, p)
	}
	return filtered
}

// loadPackedSHA1s reads all .idx files in <gitDir>/objects/pack/ and returns
// a set of every SHA1 they reference. Used to skip loose object fetches for
// objects that are already stored in a pack.
func loadPackedSHA1s(gitDir string) map[string]bool {
	packed := make(map[string]bool)
	idxFiles, _ := filepath.Glob(filepath.Join(gitDir, "objects", "pack", "*.idx"))
	for _, idxPath := range idxFiles {
		data, err := os.ReadFile(idxPath)
		if err != nil {
			continue
		}
		sha1s, err := git.ParsePackIndex(data)
		if err != nil {
			continue
		}
		for _, sha1 := range sha1s {
			packed[sha1] = true
		}
	}
	return packed
}

// fetchReason converts a failed FetchResult into a short reason string.
func fetchReason(fr client.FetchResult) string {
	if fr.Err != nil {
		return fr.Err.Error()
	}

	return fmt.Sprintf("HTTP %d", fr.StatusCode)
}
