package util

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)


// EnsureDir creates a directory and all necessary parents.
// It is a no-op if the directory already exists.
func EnsureDir(path string) error {
	if err := os.MkdirAll(path, 0o755); err != nil {
		return fmt.Errorf("create directory %q: %w", path, err)
	}

	return nil
}

// WriteFile writes data to path, creating all parent directories as needed.
// Existing files are overwritten.
func WriteFile(path string, data []byte) error {
	if err := EnsureDir(filepath.Dir(path)); err != nil {
		return err
	}

	if err := os.WriteFile(path, data, 0o644); err != nil {
		return fmt.Errorf("write file %q: %w", path, err)
	}

	return nil
}

// FormatSize formats a byte count into a human-readable string (B, KB, MB, GB).
func FormatSize(bytes int) string {
	switch {
	case bytes >= 1024*1024*1024:
		return fmt.Sprintf("%.2f GB", float64(bytes)/1024/1024/1024)
	case bytes >= 1024*1024:
		return fmt.Sprintf("%.2f MB", float64(bytes)/1024/1024)
	case bytes >= 1024:
		return fmt.Sprintf("%.1f KB", float64(bytes)/1024)
	default:
		return fmt.Sprintf("%d B", bytes)
	}
}

// FormatSpeed formats a download speed given a byte count and elapsed duration.
// Returns a human-readable string such as "9.4 MB/s" or "512 KB/s".
// Returns an empty string if elapsed is zero (to avoid division by zero).
func FormatSpeed(bytes int, elapsed time.Duration) string {
	if elapsed <= 0 {
		return ""
	}

	bps := float64(bytes) / elapsed.Seconds()

	switch {
	case bps >= 1024*1024:
		return fmt.Sprintf("%.1f MB/s", bps/1024/1024)
	case bps >= 1024:
		return fmt.Sprintf("%.1f KB/s", bps/1024)
	default:
		return fmt.Sprintf("%.0f B/s", bps)
	}
}

