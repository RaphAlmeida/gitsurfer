package recon

import (
	"fmt"
	"strings"

	"gitsurfer/internal/client"
	"gitsurfer/internal/git"
	"gitsurfer/internal/report"
	"gitsurfer/internal/util"
)

// knownPaths is the list of well-known .git paths probed during recon.
// Order is chosen to maximize early information gain.
var knownPaths = []string{
	"HEAD",
	"config",
	"packed-refs",
	"info/refs",
	"objects/info/packs",
	"objects/pack/",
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

// Result holds everything discovered during the recon phase.
type Result struct {
	Target       string
	Accessible   []string        // relative paths that returned HTTP 200
	Inaccessible []string        // relative paths that were blocked or missing
	Refs         []git.Ref       // refs collected from packed-refs and/or info/refs
	IndexEntries []git.IndexEntry // tracked files parsed from the index
	PackFiles    []string        // pack file base names from objects/info/packs
	HeadRef      string          // resolved HEAD ref or SHA1
	HeadDetached bool            // true when HEAD is a bare SHA1
}

// Run probes a .git directory and returns everything it could discover.
// It uses the provided client for HTTP requests and records outcomes in rep.
// If verbose is true, each probe result is printed to stdout immediately.
func Run(target string, c *client.Client, rep *report.Report, verbose bool) (*Result, error) {
	result := &Result{Target: target}

	for _, path := range knownPaths {
		c.Throttle()

		url := util.JoinURL(target, path)
		fr := c.Fetch(url)

		if fr.IsSuccess() {
			result.Accessible = append(result.Accessible, path)
			rep.AddSuccess(path)

			fmt.Printf("  [+] %-40s HTTP %d (%d bytes)\n", path, fr.StatusCode, len(fr.Body))

			// Extract additional intelligence from specific files.
			result.parseFile(path, fr.Body, verbose)
		} else {
			reason := errorReason(fr)
			result.Inaccessible = append(result.Inaccessible, path)
			rep.AddFailure(path, reason)

			fmt.Printf("  [-] %-40s %s\n", path, reason)
		}
	}

	return result, nil
}

// parseFile attempts to extract structured information from a fetched file.
func (r *Result) parseFile(path string, body []byte, verbose bool) {
	switch path {
	case "HEAD":
		ref, detached, err := git.ParseHEAD(body)
		if err == nil {
			r.HeadRef = ref
			r.HeadDetached = detached

			if verbose {
				if detached {
					fmt.Printf("      HEAD (detached): %s\n", ref)
				} else {
					fmt.Printf("      HEAD → %s\n", ref)
				}
			}
		}

	case "packed-refs":
		refs := git.ParsePackedRefs(body)
		r.mergeRefs(refs)

		if verbose && len(refs) > 0 {
			fmt.Printf("      %d ref(s) found in packed-refs\n", len(refs))
		}

	case "info/refs":
		refs := git.ParseInfoRefs(body)
		r.mergeRefs(refs)

		if verbose && len(refs) > 0 {
			fmt.Printf("      %d ref(s) found in info/refs\n", len(refs))
		}

	case "objects/info/packs":
		packs := parseInfoPacks(body)
		r.mergePackFiles(packs)

		if verbose && len(packs) > 0 {
			fmt.Printf("      %d pack file(s) listed\n", len(packs))
			for _, p := range packs {
				fmt.Printf("        • %s\n", p)
			}
		}

	case "objects/pack/":
		packs := parsePackDirListing(body)
		r.mergePackFiles(packs)

		if verbose && len(packs) > 0 {
			fmt.Printf("      %d pack file(s) found via directory listing\n", len(packs))
			for _, p := range packs {
				fmt.Printf("        • %s\n", p)
			}
		}

	case "index":
		entries, err := git.ParseIndex(body)
		if err == nil {
			r.IndexEntries = entries

			if verbose {
				fmt.Printf("      %d file(s) tracked in index\n", len(entries))
			}
		} else if verbose {
			fmt.Printf("      index parse error: %v\n", err)
		}
	}
}

// mergeRefs appends refs that are not already present in result.Refs.
func (r *Result) mergeRefs(incoming []git.Ref) {
	seen := make(map[string]bool, len(r.Refs))
	for _, ref := range r.Refs {
		seen[ref.Name] = true
	}

	for _, ref := range incoming {
		if !seen[ref.Name] {
			r.Refs = append(r.Refs, ref)
			seen[ref.Name] = true
		}
	}
}

// mergePackFiles appends pack file names not already present in result.PackFiles.
func (r *Result) mergePackFiles(incoming []string) {
	seen := make(map[string]bool, len(r.PackFiles))
	for _, p := range r.PackFiles {
		seen[p] = true
	}
	for _, p := range incoming {
		if !seen[p] {
			r.PackFiles = append(r.PackFiles, p)
			seen[p] = true
		}
	}
}

// parseInfoPacks parses the objects/info/packs file.
// Format: one "P pack-<sha1>.pack" entry per line.
func parseInfoPacks(data []byte) []string {
	var packs []string

	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "P ") {
			packs = append(packs, strings.TrimPrefix(line, "P "))
		}
	}

	return packs
}

// parsePackDirListing extracts .pack file names from an HTML directory listing
// (e.g. served by Python http.server or Apache mod_autoindex).
func parsePackDirListing(data []byte) []string {
	var packs []string
	seen := make(map[string]bool)

	body := string(data)
	// Match href values ending in .pack (case-insensitive filenames).
	for _, line := range strings.Split(body, "\n") {
		lower := strings.ToLower(line)
		idx := strings.Index(lower, `href="`)
		if idx == -1 {
			continue
		}
		rest := line[idx+6:]
		end := strings.Index(rest, `"`)
		if end == -1 {
			continue
		}
		href := rest[:end]
		// Strip any path prefix — we only want the filename.
		if slash := strings.LastIndex(href, "/"); slash != -1 {
			href = href[slash+1:]
		}
		if strings.HasSuffix(strings.ToLower(href), ".pack") && !seen[href] {
			packs = append(packs, href)
			seen[href] = true
		}
	}

	return packs
}

// PrintSummary prints a human-readable recon summary to stdout.
// In verbose mode, refs and index entries are listed individually.
func PrintSummary(r *Result, verbose bool) {
	fmt.Println()
	fmt.Println("Recon Summary")
	fmt.Println("=============")
	fmt.Printf("Target : %s\n", r.Target)
	fmt.Println()

	if r.HeadRef != "" {
		if r.HeadDetached {
			fmt.Printf("HEAD   : %s (detached)\n", r.HeadRef)
		} else {
			fmt.Printf("HEAD   : → %s\n", r.HeadRef)
		}
		fmt.Println()
	}

	fmt.Printf("Accessible   : %d file(s)\n", len(r.Accessible))
	fmt.Printf("Inaccessible : %d file(s)\n", len(r.Inaccessible))

	if len(r.Refs) > 0 {
		fmt.Printf("\nRefs         : %d found\n", len(r.Refs))
		if verbose {
			for _, ref := range r.Refs {
				short := ref.SHA1
				if len(short) > 8 {
					short = short[:8]
				}
				fmt.Printf("  %s  %s\n", short, ref.Name)
			}
		}
	}

	if len(r.PackFiles) > 0 {
		fmt.Printf("\nPack files   : %d found\n", len(r.PackFiles))
		if verbose {
			for _, p := range r.PackFiles {
				fmt.Printf("  %s\n", p)
			}
		}
	}

	if len(r.IndexEntries) > 0 {
		fmt.Printf("\nIndex files  : %d tracked\n", len(r.IndexEntries))
		if verbose {
			for _, e := range r.IndexEntries {
				short := e.SHA1
				if len(short) > 8 {
					short = short[:8]
				}
				fmt.Printf("  %s  %s\n", short, e.Path)
			}
		}
	}
}

// errorReason converts a FetchResult into a concise reason string for the report.
func errorReason(fr client.FetchResult) string {
	if fr.Err != nil {
		return fr.Err.Error()
	}

	return fmt.Sprintf("HTTP %d", fr.StatusCode)
}
