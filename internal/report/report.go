package report

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Entry records the outcome of a single file fetch attempt.
type Entry struct {
	Path   string // relative .git path (e.g. "objects/ab/cdef...")
	Reason string // non-empty on failure (e.g. "HTTP 404", "timeout after 3 attempts")
}

// Report accumulates fetch results during a recon or dump run and
// produces a plain text summary at the end.
// It is safe for concurrent use.
type Report struct {
	mu        sync.Mutex
	target    string
	startedAt time.Time
	successes []Entry
	failures  []Entry
}

// New creates a new Report for the given target URL.
func New(target string) *Report {
	return &Report{
		target:    target,
		startedAt: time.Now(),
	}
}

// AddSuccess records a successfully fetched path.
func (r *Report) AddSuccess(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.successes = append(r.successes, Entry{Path: path})
}

// AddFailure records a failed fetch with its reason.
func (r *Report) AddFailure(path, reason string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.failures = append(r.failures, Entry{Path: path, Reason: reason})
}

// Summary returns a concise plain text summary of the run.
func (r *Report) Summary() string {
	r.mu.Lock()
	defer r.mu.Unlock()

	var b strings.Builder

	b.WriteString("GitSurfer Report\n")
	b.WriteString("================\n")
	fmt.Fprintf(&b, "Target  : %s\n", r.target)
	endedAt := time.Now()
	fmt.Fprintf(&b, "Started : %s\n", r.startedAt.Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "Ended   : %s\n", endedAt.Format("2006-01-02 15:04:05"))
	fmt.Fprintf(&b, "Duration: %s\n", endedAt.Sub(r.startedAt).Round(time.Millisecond))
	b.WriteString("\n")
	fmt.Fprintf(&b, "[SUCCESS] %d file(s) downloaded\n", len(r.successes))
	fmt.Fprintf(&b, "[FAILED]  %d file(s)\n", len(r.failures))

	if len(r.successes) > 0 {
		b.WriteString("\nDownloaded:\n")
		for _, s := range r.successes {
			fmt.Fprintf(&b, "  - %s\n", s.Path)
		}
	}

	if len(r.failures) > 0 {
		b.WriteString("\nFailures:\n")
		for _, f := range r.failures {
			fmt.Fprintf(&b, "  - %-60s -> %s\n", f.Path, f.Reason)
		}
	}

	return b.String()
}

// Write saves the report as GitSurfer-Report.txt inside outputDir.
func (r *Report) Write(outputDir string) error {
	path := filepath.Join(outputDir, "GitSurfer-Report.txt")

	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}

	if err := os.WriteFile(path, []byte(r.Summary()), 0o644); err != nil {
		return fmt.Errorf("write report: %w", err)
	}

	return nil
}

// SuccessCount returns the number of successful fetches.
func (r *Report) SuccessCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.successes)
}

// FailureCount returns the number of failed fetches.
func (r *Report) FailureCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.failures)
}
