package util

import (
	"fmt"
	"net/url"
	"strings"
)

// NormalizeGitURL ensures the provided URL points to a .git directory and
// ends with a trailing slash. Returns an error if the URL is invalid or
// does not reference a .git path.
//
// Examples:
//
//	"https://example.com/.git"   → "https://example.com/.git/"
//	"https://example.com/.git/"  → "https://example.com/.git/"
func NormalizeGitURL(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid URL: %w", err)
	}

	if u.Scheme != "http" && u.Scheme != "https" {
		return "", fmt.Errorf("unsupported scheme %q: use http or https", u.Scheme)
	}

	if u.Host == "" {
		return "", fmt.Errorf("missing host in URL: %s", raw)
	}

	if !strings.Contains(u.Path, ".git") {
		return "", fmt.Errorf("URL does not appear to point to a .git directory: %s", raw)
	}

	// Normalize: strip anything after .git and ensure trailing slash.
	idx := strings.Index(u.Path, ".git")
	u.Path = u.Path[:idx+len(".git")] + "/"
	u.RawQuery = ""
	u.Fragment = ""

	return u.String(), nil
}

// JoinURL appends a relative git path to a normalized base .git URL.
//
// Example:
//
//	JoinURL("https://example.com/.git/", "objects/ab/cdef") → "https://example.com/.git/objects/ab/cdef"
func JoinURL(base, path string) string {
	return strings.TrimSuffix(base, "/") + "/" + strings.TrimPrefix(path, "/")
}

// Hostname extracts the hostname (without port) from a raw URL.
// Falls back to the raw string if parsing fails.
func Hostname(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return raw
	}

	host := u.Hostname()

	// Sanitize: replace characters that are invalid in directory names.
	replacer := strings.NewReplacer(":", "_", "/", "_", "\\", "_")

	return replacer.Replace(host)
}
