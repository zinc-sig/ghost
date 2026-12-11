//go:build linux

package reaper

import (
	"syscall"
	"testing"
	"time"
)

// waitReturns runs r.wait(pid) in a goroutine and returns its result, or
// fails the test when wait has not returned within the deadline.
func waitReturns(t *testing.T, r *reaper, pid int, deadline time.Duration) (syscall.WaitStatus, bool) {
	t.Helper()
	type result struct {
		ws syscall.WaitStatus
		ok bool
	}
	done := make(chan result, 1)
	go func() {
		ws, ok := r.wait(pid)
		done <- result{ws, ok}
	}()
	select {
	case res := <-done:
		return res.ws, res.ok
	case <-time.After(deadline):
		t.Fatalf("wait(%d) did not return within %v", pid, deadline)
		return 0, false
	}
}

// TestDeliverDiscardingKeepsNoStatus asserts that a reaper without keep
// stores no status for a pid no one waits for, so its memory does not grow
// with the orphans a long-lived PID 1 reaps, and that wait reports ok false
// at once instead of blocking for a status that is never kept.
func TestDeliverDiscardingKeepsNoStatus(t *testing.T) {
	r := newReaper(false)
	for pid := 1000; pid < 1100; pid++ {
		r.deliver(pid, syscall.WaitStatus(0))
	}
	if n := len(r.pending); n != 0 {
		t.Fatalf("pending holds %d statuses, want 0", n)
	}
	if _, ok := waitReturns(t, r, 1000, time.Second); ok {
		t.Error("wait reported ok true on a reaper that keeps no status")
	}
}

// TestWaitReturnsDeliveredStatus asserts that a reaper with keep returns a
// child's status to wait both when the child was reaped first and when wait
// registered first, and that a collected status is removed. A lost status
// leaves the agent's wait blocked until the activity times out.
func TestWaitReturnsDeliveredStatus(t *testing.T) {
	const status = syscall.WaitStatus(3 << 8) // exit status 3

	t.Run("reaped before wait", func(t *testing.T) {
		r := newReaper(true)
		r.deliver(42, status)
		ws, ok := waitReturns(t, r, 42, time.Second)
		if !ok || ws != status {
			t.Fatalf("wait = (%v, %v), want (%v, true)", ws, ok, status)
		}
		if _, found := r.pending[42]; found {
			t.Error("the collected status is still pending")
		}
	})

	t.Run("wait registered first", func(t *testing.T) {
		r := newReaper(true)
		type result struct {
			ws syscall.WaitStatus
			ok bool
		}
		done := make(chan result, 1)
		go func() {
			ws, ok := r.wait(43)
			done <- result{ws, ok}
		}()
		deadline := time.Now().Add(time.Second)
		for {
			r.mu.Lock()
			_, registered := r.waiters[43]
			r.mu.Unlock()
			if registered {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("wait did not register a waiter")
			}
			time.Sleep(time.Millisecond)
		}
		r.deliver(43, status)
		select {
		case res := <-done:
			if !res.ok || res.ws != status {
				t.Fatalf("wait = (%v, %v), want (%v, true)", res.ws, res.ok, status)
			}
		case <-time.After(time.Second):
			t.Fatal("wait did not receive the delivered status")
		}
	})
}
