package cmd

import (
	"fmt"

	"gitsurfer/internal/client"
	"gitsurfer/internal/dump"
	"gitsurfer/internal/report"
	"gitsurfer/internal/util"

	"github.com/spf13/cobra"
)

var dumpCmd = &cobra.Command{
	Use:   "dump http(s)://target.example.com/.git/",
	Short: "Dump and reconstruct an exposed .git repository",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		target, err := util.NormalizeGitURL(args[0])
		if err != nil {
			return err
		}

		outputDir := globalOpts.Output
		if outputDir == "" {
			outputDir = util.Hostname(target)
		}

		c, err := client.New(&client.Options{
			Timeout:  globalOpts.Timeout,
			Retries:  globalOpts.Retries,
			Delay:    globalOpts.Delay,
			Jitter:   globalOpts.Jitter,
			Workers:  globalOpts.Workers,
			Proxy:    globalOpts.Proxy,
			Headers:  globalOpts.Headers,
			Cookie:   globalOpts.Cookie,
			Insecure: globalOpts.Insecure,
			Verbose:  globalOpts.Verbose,
		})
		if err != nil {
			return fmt.Errorf("build HTTP client: %w", err)
		}

		rep := report.New(target)

		fmt.Printf("[*] Dumping %s → %s/\n\n", target, outputDir)

		if err := dump.Run(target, outputDir, c, rep, globalOpts.Verbose, globalOpts.Workers); err != nil {
			return fmt.Errorf("dump: %w", err)
		}

		fmt.Printf("\n[+] Done — %d file(s) downloaded, %d failure(s)\n",
			rep.SuccessCount(), rep.FailureCount())

		if err := rep.Write(outputDir); err != nil {
			fmt.Printf("[!] Could not write report: %v\n", err)
		} else {
			fmt.Printf("    Report written to %s/GitSurfer-Report.txt\n", outputDir)
		}

		return nil
	},
}

func init() {
	rootCmd.AddCommand(dumpCmd)
}
