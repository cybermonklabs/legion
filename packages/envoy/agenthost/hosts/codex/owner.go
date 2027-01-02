package codex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// OwnerConfig is what the owner of one Codex incarnation needs. Base is the plugin data directory
// the hooks write their records in. Run runs the Envoy session of one thread until its context
// ends. Poll is how often the owner reads the records; Retry is how long it waits before it starts
// a thread's session again after Run returned on its own.
type OwnerConfig struct {
	Base        string
	Incarnation Incarnation
	Poll        time.Duration
	Retry       time.Duration
	Run         func(ctx context.Context, thread Thread) error
	Warn        func(string)
}

type threadRun struct {
	thread   Thread
	cancel   context.CancelFunc
	done     chan struct{}
	finished time.Time
	stopped  bool
}

// RunOwner waits until this process owns the Codex incarnation, then runs one session for each
// thread that Threads registers, until the thread ends or ctx ends. When the owner dies, the next
// agent-host of the incarnation takes over and starts the sessions again from the records.
func RunOwner(ctx context.Context, c OwnerConfig) error {
	if c.Run == nil {
		return errors.New("the Codex owner has no session runner")
	}
	if c.Poll <= 0 {
		c.Poll = 250 * time.Millisecond
	}
	if c.Retry <= 0 {
		c.Retry = time.Second
	}
	warn := c.Warn
	if warn == nil {
		warn = func(string) {}
	}
	path, err := LockPath(c.Base, c.Incarnation)
	if err != nil {
		return err
	}
	lease, err := &Lease{}, error(nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return err
	}
	defer lease.Release()
	pruneLocks(filepath.Dir(path), warn)

	runs := map[string]*threadRun{}
	var wg sync.WaitGroup
	defer func() {
		for _, run := range runs {
			run.cancel()
		}
		wg.Wait()
	}()
	start := func(thread Thread) {
		runCtx, cancel := context.WithCancel(ctx)
		run := &threadRun{thread: thread, cancel: cancel, done: make(chan struct{})}
		runs[thread.ID] = run
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := c.Run(runCtx, thread)
			if err != nil && runCtx.Err() == nil {
				warn(fmt.Sprintf("the Envoy session of Codex thread %s stopped: %v", thread.ID, err))
			}
			run.finished = time.Now()
			close(run.done)
		}()
	}
	ticker := time.NewTicker(c.Poll)
	defer ticker.Stop()
	for {
		threads, err := Threads(c.Base, c.Incarnation)
		if err != nil {
			warn("read the Codex thread records: " + err.Error())
		} else {
			reconcile(runs, threads, c.Retry, start)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

func reconcile(runs map[string]*threadRun, threads []Thread, retry time.Duration, start func(Thread)) {
	listed := make(map[string]Thread, len(threads))
	for _, thread := range threads {
		listed[thread.ID] = thread
	}
	for id, run := range runs {
		thread, ok := listed[id]
		if !run.stopped && (!ok || thread != run.thread) {
			run.cancel()
			run.stopped = true
		}
		select {
		case <-run.done:
		default:
			continue
		}
		if run.stopped || time.Since(run.finished) >= retry {
			delete(runs, id)
		}
	}
	for _, thread := range threads {
		if _, running := runs[thread.ID]; !running {
			start(thread)
		}
	}
}

func pruneLocks(dir string, warn func(string)) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		warn("read the Codex owner locks: " + err.Error())
		return
	}
	for _, entry := range entries {
		in, ok := lockIncarnation(entry.Name())
		if !ok || incarnationAlive(in) {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			continue
		}
		if flock(file, unix.LOCK_EX|unix.LOCK_NB) == nil {
			if err := os.Remove(path); err != nil {
				warn("remove the owner lock of an ended Codex process: " + err.Error())
			}
		}
		_ = file.Close()
	}
}

func lockIncarnation(name string) (Incarnation, bool) {
	stem, ok := strings.CutSuffix(name, ".lock")
	if !ok {
		return Incarnation{}, false
	}
	pidText, segment, ok := strings.Cut(stem, "-")
	pid, err := strconv.Atoi(pidText)
	if !ok || err != nil || pid <= 0 || segment == "" || strconv.Itoa(pid) != pidText {
		return Incarnation{}, false
	}
	return Incarnation{PID: pid, Started: segment}, true
}

func incarnationAlive(lock Incarnation) bool {
	current, err := IncarnationOf(lock.PID)
	return err == nil && startSegment(current.Started) == lock.Started
}
