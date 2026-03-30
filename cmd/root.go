package cmd

import (
	"fmt"
	"os"
	"time"

	"github.com/spf13/cobra"
)

// GlobalOptions holds all flags shared across subcommands.
type GlobalOptions struct {
	Timeout  time.Duration
	Retries  int
	Delay    time.Duration
	Jitter   time.Duration
	Workers  int
	Proxy    string
	Headers  []string
	Cookie   string
	Insecure bool
	Verbose  bool
	Output   string
}

var globalOpts = &GlobalOptions{}

var rootCmd = &cobra.Command{
	Use:   "gitsurfer",
	Short: "A tool to recon and dump exposed .git directories",
	Long: `GitSurfer is a penetration testing tool that lists and reconstructs
exposed .git directories found on web applications.`,
}

// Execute runs the root command.
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func init() {
	rootCmd.PersistentFlags().DurationVar(&globalOpts.Timeout, "timeout", 0, "HTTP request timeout (0 = no limit; TCP connect and response-header timeouts still apply)")
	rootCmd.PersistentFlags().IntVar(&globalOpts.Retries, "retries", 3, "Max retry attempts per file before skipping")
	rootCmd.PersistentFlags().DurationVar(&globalOpts.Delay, "delay", 0, "Fixed delay between requests (e.g. 500ms, 2s)")
	rootCmd.PersistentFlags().DurationVar(&globalOpts.Jitter, "jitter", 0, "Max random jitter added to delay (e.g. 200ms)")
	rootCmd.PersistentFlags().IntVar(&globalOpts.Workers, "workers", 10, "Number of parallel download workers")
	rootCmd.PersistentFlags().StringVar(&globalOpts.Proxy, "proxy", "", "Proxy URL (http://, https://, socks5://)")
	rootCmd.PersistentFlags().StringArrayVar(&globalOpts.Headers, "header", nil, "Custom HTTP header, repeatable (e.g. --header \"X-Foo: bar\")")
	rootCmd.PersistentFlags().StringVar(&globalOpts.Cookie, "cookie", "", "Cookie string (e.g. \"session=abc123\")")
	rootCmd.PersistentFlags().BoolVarP(&globalOpts.Insecure, "insecure", "k", false, "Ignore TLS errors (expired, self-signed, weak ciphers)")
	rootCmd.PersistentFlags().BoolVarP(&globalOpts.Verbose, "verbose", "v", false, "Verbose output")
	rootCmd.PersistentFlags().StringVarP(&globalOpts.Output, "output", "o", "", "Output directory (default: target hostname)")
}
