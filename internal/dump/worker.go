package dump

import "sync"

// workQueue manages a deduplicated set of paths to fetch and controls
// the level of parallelism via a semaphore.
//
// Goroutines are spawned immediately upon submission but block on the
// semaphore until a worker slot becomes free. This avoids the deadlock
// that would occur if the caller's goroutine tried to acquire a full
// semaphore while already holding a slot.
type workQueue struct {
	mu      sync.Mutex
	seen    map[string]bool
	wg      sync.WaitGroup
	sem     chan struct{}
}

// newWorkQueue creates a workQueue limited to maxWorkers concurrent goroutines.
// maxWorkers is clamped to a minimum of 1 to prevent a channel deadlock.
func newWorkQueue(maxWorkers int) *workQueue {
	if maxWorkers < 1 {
		maxWorkers = 1
	}
	return &workQueue{
		seen: make(map[string]bool),
		sem:  make(chan struct{}, maxWorkers),
	}
}

// Submit enqueues path for processing by fn if it has not been seen before.
// Returns true if the path was newly accepted, false if it was already queued.
// The call is non-blocking: fn runs in a new goroutine that waits for a
// worker slot on the semaphore before executing.
func (q *workQueue) Submit(path string, fn func(string)) bool {
	q.mu.Lock()
	if q.seen[path] {
		q.mu.Unlock()
		return false
	}
	q.seen[path] = true
	q.mu.Unlock()

	q.wg.Add(1)

	go func() {
		defer q.wg.Done()
		q.sem <- struct{}{} // wait for a free worker slot
		defer func() { <-q.sem }()
		fn(path)
	}()

	return true
}

// Wait blocks until all submitted work items have completed.
func (q *workQueue) Wait() {
	q.wg.Wait()
}
