package cmd

import (
	"fmt"

	"gitsurfer/internal/client"
	"gitsurfer/internal/recon"
	"gitsurfer/internal/report"
	"gitsurfer/internal/util"

	"github.com/spf13/cobra"
)

var reconCmd = &cobra.Command{
	Use:   "recon http(s)://target.example.com/.git/",
	Short: "Probe an exposed .git directory and list accessible files",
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

		fmt.Printf("[*] Probing %s\n\n", target)

		result, err := recon.Run(target, c, rep, globalOpts.Verbose)
		if err != nil {
			return fmt.Errorf("recon: %w", err)
		}

		recon.PrintSummary(result, globalOpts.Verbose)

		if err := rep.Write(outputDir); err != nil {
			fmt.Printf("[!] Could not write report: %v\n", err)
		} else {
			fmt.Printf("\nReport written to %s/GitSurfer-Report.txt\n", outputDir)
		}

		return nil
	},
}

func init() {
	rootCmd.AddCommand(reconCmd)
}
