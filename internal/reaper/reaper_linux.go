//go:build linux

package reaper

import (
	"os"
	"os/signal"
	"sync"
	"syscall"
)

// reaper reaps zombie children as PID 1 (container init) AND delivers each
// reaped child's wait status to whoever is waiting on that PID. The agent
// runs one os/exec child per scenario and calls cmd.Wait() on it; without
// status delivery the reaper's Wait4(-1) races cmd.Wait() and steals the
// child, so cmd.Wait() fails with ECHILD ("no child processes") and the exec
// is wrongly reported as "could not spawn". With delivery, the exec recovers
// the real status via WaitChild on ECHILD.
type reaper struct {
	mu      sync.Mutex
	pending map[int]syscall.WaitStatus      // reaped before anyone waited
	waiters map[int]chan syscall.WaitStatus // registered waiters by pid
	// keep is set when a status no one waits for yet is kept for WaitChild.
	keep bool
}

var (
	once   sync.Once
	global *reaper
)

// Start begins reaping in a background goroutine, but only when this process
// is PID 1, and keeps the status of each child reaped before anyone waits for
// it, for WaitChild. Safe to call multiple times; Start and StartDiscarding
// share one reaper, and the first call decides whether statuses are kept.
// When not PID 1 the reaper is inert (os/exec.Wait reaps direct children
// itself, with no competitor).
func Start() { start(true) }

// StartDiscarding begins reaping like Start but keeps no status that no one
// waits for, so the reaper's memory does not grow with the processes it
// reaps. It is for a PID 1 that waits for no child of its own; WaitChild then
// reports ok false.
func StartDiscarding() { start(false) }

// newReaper returns a reaper with empty maps.
func newReaper(keep bool) *reaper {
	return &reaper{
		pending: make(map[int]syscall.WaitStatus),
		waiters: make(map[int]chan syscall.WaitStatus),
		keep:    keep,
	}
}

// start holds the body of Start and StartDiscarding.
func start(keep bool) {
	if os.Getpid() != 1 {
		return
	}
	once.Do(func() {
		global = newReaper(keep)
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGCHLD)
		go func() {
			for range ch {
				for {
					var ws syscall.WaitStatus
					wpid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
					if wpid <= 0 || err != nil {
						break
					}
					global.deliver(wpid, ws)
				}
			}
		}()
	})
}

func (r *reaper) deliver(pid int, ws syscall.WaitStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if ch, ok := r.waiters[pid]; ok {
		ch <- ws
		delete(r.waiters, pid)
		return
	}
	// No waiter yet: the child was reaped before WaitChild registered, or it
	// is an orphan no one waits for. With keep the status stays until
	// WaitChild collects it, so an orphan's status stays for the life of the
	// process; without keep it is dropped.
	if r.keep {
		r.pending[pid] = ws
	}
}

// WaitChild blocks until pid has been reaped and returns its wait status.
// ok is false when the reaper is inert (not PID 1), where os/exec.Wait reaps
// the child itself, or keeps no statuses (StartDiscarding), which a process
// that waits for its children must not use.
func WaitChild(pid int) (ws syscall.WaitStatus, ok bool) {
	if global == nil {
		return 0, false
	}
	return global.wait(pid)
}

// wait blocks until pid has been reaped and returns its wait status, or
// returns ok false at once when the reaper keeps no statuses.
func (r *reaper) wait(pid int) (syscall.WaitStatus, bool) {
	if !r.keep {
		return 0, false
	}
	r.mu.Lock()
	if buffered, found := r.pending[pid]; found {
		delete(r.pending, pid)
		r.mu.Unlock()
		return buffered, true
	}
	ch := make(chan syscall.WaitStatus, 1)
	r.waiters[pid] = ch
	r.mu.Unlock()
	return <-ch, true
}
