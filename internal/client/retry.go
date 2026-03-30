package client

import (
	"fmt"
	"math/rand/v2"
	"time"

	g "github.com/enetx/g"
)

// FetchResult holds the outcome of a single HTTP fetch attempt.
type FetchResult struct {
	Body       []byte
	StatusCode int
	Err        error
}

// IsSuccess reports whether the fetch completed with a 2xx status and no error.
func (r FetchResult) IsSuccess() bool {
	return r.Err == nil && r.StatusCode >= 200 && r.StatusCode < 300
}

// Fetch performs an HTTP GET request on the given URL.
// It retries on network errors and 5xx / 429 responses using exponential backoff.
// Definitive client errors (403, 404, 401) are returned immediately without retry.
func (c *Client) Fetch(url string) FetchResult {
	var (
		statusCode int
		lastErr    error
	)

	for attempt := range c.opts.Retries + 1 {
		// Exponential backoff between retry attempts (not before the first one), capped at 2s.
		if attempt > 0 {
			backoff := time.Duration(1<<uint(attempt-1)) * 500 * time.Millisecond
			if backoff > 2*time.Second {
				backoff = 2 * time.Second
			}
			time.Sleep(backoff)
		}

		resp := c.surf.Get(g.String(url)).Do()

		if resp.IsErr() {
			lastErr = resp.Err()
			continue // network error — retry
		}

		r := resp.Ok()
		statusCode = int(r.StatusCode)

		// Definitive client errors: no point retrying.
		switch statusCode {
		case 401, 403, 404:
			r.Body.Close()
			return FetchResult{StatusCode: statusCode, Err: fmt.Errorf("HTTP %d", statusCode)}
		}

		// Transient server errors or rate-limiting: retry.
		if statusCode == 429 || statusCode >= 500 {
			r.Body.Close()
			lastErr = fmt.Errorf("HTTP %d", statusCode)
			continue
		}

		// Any other non-2xx.
		if statusCode < 200 || statusCode >= 300 {
			r.Body.Close()
			return FetchResult{StatusCode: statusCode, Err: fmt.Errorf("HTTP %d", statusCode)}
		}

		// Success: read body.
		bodyResult := r.Body.Bytes()
		if bodyResult.IsErr() {
			lastErr = bodyResult.Err()
			continue
		}

		return FetchResult{Body: []byte(bodyResult.Ok()), StatusCode: statusCode}
	}

	return FetchResult{
		StatusCode: statusCode,
		Err:        fmt.Errorf("after %d attempt(s): %w", c.opts.Retries+1, lastErr),
	}
}

// Throttle sleeps for the configured delay plus a random jitter.
// It should be called by the orchestrator between successive Fetch calls
// to pace requests and avoid WAF rate-limiting.
func (c *Client) Throttle() {
	if c.opts.Delay == 0 && c.opts.Jitter == 0 {
		return
	}

	sleep := c.opts.Delay
	if c.opts.Jitter > 0 {
		sleep += time.Duration(rand.Int64N(int64(c.opts.Jitter)))
	}

	time.Sleep(sleep)
}
