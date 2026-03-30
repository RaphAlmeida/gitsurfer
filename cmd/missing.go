package cmd

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gitsurfer/internal/client"
	"gitsurfer/internal/git"
	"gitsurfer/internal/util"

	"github.com/spf13/cobra"
)

var missingCmd = &cobra.Command{
	Use:   "missing <directory>",
	Short: "Identify missing objects and pack files in an existing .git dump",
	Long: `Missing analyses an existing local .git directory and reports everything
that is referenced in the object graph but not yet available locally:

  - Pack files whose .idx was downloaded but .pack is absent
  - Loose objects referenced in the commit graph that are not present locally
    and not covered by any known pack index

This is useful to diagnose an incomplete dump and know exactly what to
re-download, either by re-running the dump or by fetching specific files.

Download is performed in two sequential phases:
  1. Pack files first — a single pack can cover thousands of objects.
  2. Re-analysis — after packs land, only truly missing loose objects remain.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		dir := args[0]

		gitDir := filepath.Join(dir, ".git")
		if _, err := os.Stat(gitDir); os.IsNotExist(err) {
			return fmt.Errorf("%s does not contain a .git directory", dir)
		}

		fmt.Printf("[*] Analysing %s\n\n", gitDir)

		result, err := git.FindMissing(gitDir)
		if err != nil {
			return fmt.Errorf("analysis failed: %w", err)
		}

		// --- Missing pack files ---
		if len(result.MissingPacks) == 0 {
			fmt.Println("[+] Pack files: all present")
		} else {
			fmt.Printf("[!] Missing pack files (%d):\n", len(result.MissingPacks))
			for _, p := range result.MissingPacks {
				fmt.Printf("    %-70s  (%d objects)\n", p.PackPath, p.ObjectCount)
				fmt.Printf("    %-70s  (index present)\n", p.IdxPath)
				fmt.Println()
			}
		}

		// --- Missing objects ---
		var trulyMissing []git.MissingObject
		var inMissingPack []git.MissingObject

		for _, o := range result.MissingObjects {
			if o.InMissing != "" {
				inMissingPack = append(inMissingPack, o)
			} else {
				trulyMissing = append(trulyMissing, o)
			}
		}

		if len(result.MissingObjects) == 0 {
			fmt.Println("[+] Object graph: complete")
		} else {
			if len(inMissingPack) > 0 {
				fmt.Printf("[~] Objects in missing pack files (%d) — will be recovered once pack is downloaded:\n", len(inMissingPack))
				for _, o := range inMissingPack {
					fmt.Printf("    %s  (in %s)\n", o.SHA1, o.InMissing)
				}
				fmt.Println()
			}
			if len(trulyMissing) > 0 {
				fmt.Printf("[!] Truly missing objects (%d) — not in any known pack:\n", len(trulyMissing))
				for _, o := range trulyMissing {
					fmt.Printf("    %s  →  %s\n", o.SHA1, o.LoosePath)
				}
				fmt.Println()
			}
		}

		// --- Parse errors ---
		if len(result.Errors) > 0 {
			fmt.Printf("[!] Errors during analysis (%d):\n", len(result.Errors))
			for _, e := range result.Errors {
				fmt.Printf("    %s\n", e)
			}
			fmt.Println()
		}

		// --- Summary ---
		fmt.Println("Summary")
		fmt.Println("-------")
		fmt.Printf("  Missing pack files : %d\n", len(result.MissingPacks))
		fmt.Printf("  Missing objects    : %d", len(result.MissingObjects))
		if len(result.MissingObjects) > 0 {
			fmt.Printf("  (%d covered by missing packs, %d truly absent)", len(inMissingPack), len(trulyMissing))
		}
		fmt.Println()

		// Nothing to download.
		if len(result.MissingPacks) == 0 && len(trulyMissing) == 0 {
			return nil
		}

		// --- Prompt ---
		fmt.Printf("\nTry to download missing files? [y/N] ")
		scanner := bufio.NewScanner(os.Stdin)
		scanner.Scan()
		if strings.ToLower(strings.TrimSpace(scanner.Text())) != "y" {
			return nil
		}

		// --- Resolve target URL ---
		target := targetFromReport(dir)
		if target == "" {
			fmt.Print("Target URL (e.g. https://example.com/.git/): ")
			scanner.Scan()
			target = strings.TrimSpace(scanner.Text())
		} else {
			fmt.Printf("Target: %s\n", target)
		}

		target, err = util.NormalizeGitURL(target)
		if err != nil {
			return fmt.Errorf("invalid target URL: %w", err)
		}

		// --- Build HTTP client ---
		c, err := client.New(&client.Options{
			Timeout:  globalOpts.Timeout,
			Retries:  globalOpts.Retries,
			Delay:    globalOpts.Delay,
			Jitter:   globalOpts.Jitter,
			Proxy:    globalOpts.Proxy,
			Headers:  globalOpts.Headers,
			Cookie:   globalOpts.Cookie,
			Insecure: globalOpts.Insecure,
		})
		if err != nil {
			return fmt.Errorf("build HTTP client: %w", err)
		}

		// --- Phase A: pack files ---
		// Download missing packs first. A single pack can cover thousands of
		// objects, so we always resolve packs before attempting loose objects.
		if len(result.MissingPacks) > 0 {
			var packItems []missingItem
			for _, p := range result.MissingPacks {
				packItems = append(packItems, missingItem{
					remotePath: p.PackPath,
					localPath:  filepath.Join(gitDir, filepath.FromSlash(p.PackPath)),
				})
			}

			fmt.Printf("\n[Phase A] Downloading %d missing pack file(s)...\n\n", len(packItems))
			s, f := downloadMissingItems(packItems, c, target)
			fmt.Printf("[+] Pack files — %d downloaded, %d failed\n", s, f)

			// --- Re-analysis ---
			// Now that packs have landed, re-evaluate which objects are still missing.
			// Objects that were in the missing packs are no longer absent.
			fmt.Printf("\n[*] Re-analysing after pack downloads...\n\n")
			result2, err := git.FindMissing(gitDir)
			if err != nil {
				return fmt.Errorf("re-analysis failed: %w", err)
			}

			trulyMissing = nil
			for _, o := range result2.MissingObjects {
				if o.InMissing == "" {
					trulyMissing = append(trulyMissing, o)
				}
			}

			if len(trulyMissing) == 0 {
				fmt.Println("[+] All missing objects are now covered by downloaded packs — nothing more to fetch.")
				return nil
			}

			fmt.Printf("[!] %d loose object(s) still missing after pack downloads.\n", len(trulyMissing))
		}

		// --- Phase B: loose objects ---
		var looseItems []missingItem
		for _, o := range trulyMissing {
			looseItems = append(looseItems, missingItem{
				remotePath: o.LoosePath,
				localPath:  filepath.Join(gitDir, filepath.FromSlash(o.LoosePath)),
			})
		}

		fmt.Printf("\n[Phase B] Downloading %d missing loose object(s)...\n\n", len(looseItems))
		s, f := downloadMissingItems(looseItems, c, target)
		fmt.Printf("[+] Loose objects — %d downloaded, %d failed\n", s, f)

		return nil
	},
}

// missingItem is a file to download and where to store it locally.
type missingItem struct {
	remotePath string // relative path under .git/
	localPath  string // absolute local path
}

// downloadMissingItems downloads items in parallel using globalOpts.Workers.
// It prints a [>] line before each fetch so the user can see what is in
// flight, and a [+]/[-] result line when done. Returns (succeeded, failed).
func downloadMissingItems(items []missingItem, c *client.Client, target string) (int, int) {
	total := len(items)
	isTTY := isTerminal()

	var (
		mu        sync.Mutex
		succeeded int
		failed    int
	)

	// drawFooter and clearFooter must always be called while holding mu.
	drawFooter := func() {
		if isTTY {
			fmt.Printf("  Progress : %d / %d\n", succeeded+failed, total)
			fmt.Printf("  Failures : %d / %d\n", failed, total)
		}
	}
	clearFooter := func() {
		if isTTY {
			fmt.Print("\033[1A\033[2K\r")
			fmt.Print("\033[1A\033[2K\r")
		}
	}

	mu.Lock()
	drawFooter()
	mu.Unlock()

	sem := make(chan struct{}, globalOpts.Workers)
	var wg sync.WaitGroup

	for _, item := range items {
		item := item
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			c.Throttle()

			// Signal that the download is starting — important for large files
			// (e.g. pack files) where the fetch can take tens of seconds.
			mu.Lock()
			clearFooter()
			fmt.Printf("  [>] %-60s  fetching...\n", item.remotePath)
			drawFooter()
			mu.Unlock()

			// Perform the actual fetch — mutex NOT held during the download.
			start := time.Now()
			fr := c.Fetch(util.JoinURL(target, item.remotePath))
			elapsed := time.Since(start)

			mu.Lock()
			defer mu.Unlock()
			clearFooter()

			if !fr.IsSuccess() {
				reason := fr.Err.Error()
				if fr.Err == nil {
					reason = fmt.Sprintf("HTTP %d", fr.StatusCode)
				}
				fmt.Printf("  [-] %-60s  %s\n", item.remotePath, reason)
				failed++
			} else if err := util.WriteFile(item.localPath, fr.Body); err != nil {
				fmt.Printf("  [!] %-60s  write error: %v\n", item.remotePath, err)
				failed++
			} else {
				fmt.Printf("  [+] %-60s  %s  @ %s\n", item.remotePath, util.FormatSize(len(fr.Body)), util.FormatSpeed(len(fr.Body), elapsed))
				succeeded++
			}

			drawFooter()
		}()
	}

	wg.Wait()

	mu.Lock()
	clearFooter()
	mu.Unlock()

	return succeeded, failed
}

// isTerminal reports whether os.Stdout is connected to a TTY.
func isTerminal() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// targetFromReport reads the target URL from a GitSurfer-Report.txt file
// in the given dump directory, if one exists.
func targetFromReport(dir string) string {
	data, err := os.ReadFile(filepath.Join(dir, "GitSurfer-Report.txt"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if val, ok := strings.CutPrefix(line, "Target  : "); ok {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

func init() {
	rootCmd.AddCommand(missingCmd)
}
