package dump

import (
	"fmt"
	"os"
	"sync"
)

// progress manages a live two-line status footer at the bottom of the terminal.
// On non-TTY outputs the footer is suppressed and lines are printed plainly.
// All methods are safe for concurrent use.
type progress struct {
	mu      sync.Mutex
	success int
	failed  int
	queued  int
	phase   string // current phase label
	drawn   bool
	isTTY   bool
}

func newProgress() *progress {
	return &progress{
		isTTY: isTerminal(),
		phase: "Scanning",
	}
}

// isTerminal reports whether os.Stdout is connected to a terminal.
func isTerminal() bool {
	fi, err := os.Stdout.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// setPhase updates the phase label and redraws the footer.
func (p *progress) setPhase(phase string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.phase = phase
	if !p.isTTY {
		return
	}
	p.clearLocked()
	p.drawLocked()
}

// incQueued adds 1 to the total expected file count and redraws.
func (p *progress) incQueued() {
	p.mu.Lock()
	p.queued++
	p.mu.Unlock()
	if p.isTTY {
		p.redraw()
	}
}

// incSuccess increments the downloaded counter and redraws.
func (p *progress) incSuccess() {
	p.mu.Lock()
	p.success++
	p.mu.Unlock()
	if p.isTTY {
		p.redraw()
	}
}

// incFailed increments the failure counter and redraws.
func (p *progress) incFailed() {
	p.mu.Lock()
	p.failed++
	p.mu.Unlock()
	if p.isTTY {
		p.redraw()
	}
}

// print writes a log line. On TTY it manages the footer around the line;
// on non-TTY it writes directly.
func (p *progress) print(line string) {
	if !p.isTTY {
		fmt.Print(line)
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clearLocked()
	fmt.Print(line)
	p.drawLocked()
}

// done freezes the footer in its final state, replacing the phase label with "Done !".
func (p *progress) done() {
	if !p.isTTY {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clearLocked()
	p.phase = "Done"
	p.drawLocked()
}

func (p *progress) redraw() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clearLocked()
	p.drawLocked()
}

func (p *progress) clearLocked() {
	if !p.drawn {
		return
	}
	// Move up 2 lines and clear each.
	fmt.Print("\033[1A\033[2K\r")
	fmt.Print("\033[1A\033[2K\r")
	p.drawn = false
}

func (p *progress) drawLocked() {
	switch p.phase {
	case "Scanning":
		fmt.Printf("  Phase 1/2  : Scanning directories (%d file(s) found so far)\n", p.success)
		fmt.Printf("  Phase 2/2  : Pending...\n")
	case "Done":
		fmt.Printf("  Downloaded : %d  — Done !\n", p.success)
		fmt.Printf("  Failed     : %d\n", p.failed)
	default: // "Downloading"
		fmt.Printf("  Downloading: %d / %d\n", p.success, p.queued)
		fmt.Printf("  Failed     : %d\n", p.failed)
	}
	p.drawn = true
}
