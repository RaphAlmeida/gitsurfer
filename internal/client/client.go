package client

import (
	"crypto/tls"
	"strings"
	"time"

	g "github.com/enetx/g"
	ehttp "github.com/enetx/http"
	"github.com/enetx/surf"
)

// Options holds the HTTP client configuration derived from CLI flags.
type Options struct {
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
}

// Client wraps a surf HTTP client with retry and throttling capabilities.
type Client struct {
	surf *surf.Client
	opts *Options
}

// New builds and returns a configured Client.
// It impersonates a real browser (random OS + Chrome fingerprint) and applies
// all provided options (proxy, TLS, headers, cookies, timeout).
func New(opts *Options) (*Client, error) {
	b := surf.NewClient().Builder().
		Timeout(opts.Timeout).
		TLSConfig(&tls.Config{InsecureSkipVerify: opts.Insecure}) //nolint:gosec

	if opts.Proxy != "" {
		b = b.Proxy(g.String(opts.Proxy))
	}

	for _, h := range opts.Headers {
		parts := strings.SplitN(h, ":", 2)
		if len(parts) == 2 {
			b = b.AddHeaders(strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]))
		}
	}

	if opts.Cookie != "" {
		b = b.AddCookies(parseCookies(opts.Cookie)...)
	}

	result := b.Impersonate().RandomOS().Chrome().Build()
	if result.IsErr() {
		return nil, result.Err()
	}

	return &Client{
		surf: result.Ok(),
		opts: opts,
	}, nil
}

// parseCookies parses a cookie string (e.g. "session=abc; token=xyz") into
// a slice of http.Cookie pointers suitable for surf.
func parseCookies(cookieStr string) []*ehttp.Cookie {
	var cookies []*ehttp.Cookie

	for _, part := range strings.Split(cookieStr, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}

		kv := strings.SplitN(part, "=", 2)
		if len(kv) != 2 {
			continue
		}

		cookies = append(cookies, &ehttp.Cookie{
			Name:  strings.TrimSpace(kv[0]),
			Value: strings.TrimSpace(kv[1]),
		})
	}

	return cookies
}
