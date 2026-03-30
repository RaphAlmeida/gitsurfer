package cmd

import (
	"fmt"
	"os"
	"path/filepath"

	"gitsurfer/internal/git"

	"github.com/spf13/cobra"
)

var rebuildCmd = &cobra.Command{
	Use:   "rebuild <directory>",
	Short: "Reconstruct the working tree from an existing local .git dump",
	Long: `Rebuild scans an existing local .git directory (produced by a previous dump)
and reconstructs all source files from the git objects it contains.

Useful when a dump completed but reconstruction failed, or when you want to
re-run reconstruction after manually adding missing objects.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		dir := args[0]

		gitDir := filepath.Join(dir, ".git")
		if _, err := os.Stat(gitDir); os.IsNotExist(err) {
			return fmt.Errorf("%s does not contain a .git directory", dir)
		}

		fmt.Printf("[*] Reconstructing working tree from %s\n\n", gitDir)

		if globalOpts.Verbose {
			return rebuildVerbose(gitDir, dir)
		}
		return rebuildNormal(gitDir, dir)
	},
}

// rebuildNormal prints a compact summary per commit: total files, success, failures.
func rebuildNormal(gitDir, dir string) error {
	info, err := git.GetHeadInfo(gitDir)
	if err != nil {
		return fmt.Errorf("resolve HEAD: %w", err)
	}

	fmt.Printf("[>] HEAD → %s\n", info.SHA)

	total, err := git.CountReachableBlobs(gitDir)
	if err != nil {
		// Non-fatal: proceed without a total.
		total = -1
	}

	if total >= 0 {
		fmt.Printf("[>] Commit: %s  (%d files to retrieve)\n", info.Message, total)
	} else {
		fmt.Printf("[>] Commit: %s\n", info.Message)
	}

	result, err := git.Reconstruct(gitDir, dir, nil)
	if err != nil {
		return fmt.Errorf("reconstruction failed: %w", err)
	}

	errCount := len(result.Errors)
	if total >= 0 {
		fmt.Printf("      Success  : %d/%d\n", result.FilesWritten, total)
		fmt.Printf("      Failures : %d/%d\n", errCount, total)
	} else {
		fmt.Printf("      Success  : %d\n", result.FilesWritten)
		fmt.Printf("      Failures : %d\n", errCount)
	}

	fmt.Println()
	return nil
}

// rebuildVerbose prints a per-directory breakdown with SHA and ok/failed counts.
func rebuildVerbose(gitDir, dir string) error {
	result, err := git.Reconstruct(gitDir, dir, func(msg string) {
		fmt.Println(msg)
	})
	if err != nil {
		return fmt.Errorf("reconstruction failed: %w", err)
	}

	errCount := len(result.Errors)
	fmt.Printf("\n[+] Done — %d file(s) written", result.FilesWritten)
	if errCount > 0 {
		fmt.Printf(", %d error(s)\n", errCount)
	} else {
		fmt.Println()
	}
	return nil
}

func init() {
	rootCmd.AddCommand(rebuildCmd)
}
