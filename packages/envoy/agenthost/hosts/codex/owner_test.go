package codex

import (
	"context"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"
)

type threadRuns struct {
	mu      sync.Mutex
	running map[string]int
	started []string
	fail    map[string]int
}

func newThreadRuns() *threadRuns {
	return &threadRuns{running: map[string]int{}, fail: map[string]int{}}
}

func (r *threadRuns) run(ctx context.Context, thread Thread) error {
	r.mu.Lock()
	r.running[thread.ID]++
	r.started = append(r.started, thread.ID)
	failing := r.fail[thread.ID] > 0
	if failing {
		r.fail[thread.ID]--
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.running[thread.ID]--
		r.mu.Unlock()
	}()
	if failing {
		return errors.New("the thread's session failed")
	}
	<-ctx.Done()
	return nil
}

func (r *threadRuns) current() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for id, n := range r.running {
		for range n {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

func (r *threadRuns) starts(thread string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, id := range r.started {
		if id == thread {
			n++
		}
	}
	return n
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("within 5s: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func steady(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		if !ok() {
			t.Fatalf("for 300ms: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func sharedRecord(t *testing.T, base, home, thread string, in Incarnation, persisted bool) {
	t.Helper()
	transcript := filepath.Join(home, "sessions", "missing-"+thread+".jsonl")
	if persisted {
		transcript = rollout(t, home, thread)
	}
	record := fixture(home, thread, transcript, in.Started)
	record.Generation = "gen-" + thread
	writeJSONFile(t, filepath.Join(base, "codex-sessions", strconv.Itoa(in.PID), thread+".json"), record)
}

func startOwner(t *testing.T, config OwnerConfig) (stop func(), done <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	result, finished := make(chan error, 1), make(chan struct{})
	go func() {
		result <- RunOwner(ctx, config)
		close(finished)
	}()
	t.Cleanup(func() {
		cancel()
		<-finished
	})
	return cancel, result
}

func TestOnlyTheOwnerRunsThreadsAndItsSuccessorTakesThemOver(t *testing.T) {
	base, home := t.TempDir(), t.TempDir()
	in := Incarnation{PID: pid, Started: started}
	sharedRecord(t, base, home, threadA, in, true)
	sharedRecord(t, base, home, threadB, in, false)
	first, second := newThreadRuns(), newThreadRuns()
	stopFirst, firstDone := startOwner(t, OwnerConfig{Base: base, Incarnation: in, Poll: 20 * time.Millisecond, Run: first.run})
	eventually(t, "the owner runs the persisted thread", func() bool { return slices.Equal(first.current(), []string{threadA}) })
	startOwner(t, OwnerConfig{Base: base, Incarnation: in, Poll: 20 * time.Millisecond, Run: second.run})
	steady(t, "only the owner runs threads, and the thread with no rollout does not register", func() bool {
		return slices.Equal(first.current(), []string{threadA}) && len(second.current()) == 0
	})
	stopFirst()
	if err := <-firstDone; err != nil {
		t.Fatalf("the stopped owner returned %v", err)
	}
	eventually(t, "the successor runs the persisted thread from its record", func() bool {
		return slices.Equal(second.current(), []string{threadA}) && len(first.current()) == 0
	})
	rollout(t, home, threadB)
	if err := os.Rename(filepath.Join(home, "sessions", "2027", "01", "02", "rollout-2027-01-02T14-00-00-"+threadB+".jsonl"), filepath.Join(home, "sessions", "missing-"+threadB+".jsonl")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "a thread registers once its rollout exists", func() bool {
		return slices.Equal(second.current(), []string{threadA, threadB})
	})
}

func TestAnEndedThreadStopsAndAFailedOneStartsAgain(t *testing.T) {
	base, home := t.TempDir(), t.TempDir()
	in := Incarnation{PID: pid, Started: started}
	sharedRecord(t, base, home, threadA, in, true)
	sharedRecord(t, base, home, threadB, in, true)
	runs := newThreadRuns()
	runs.fail[threadB] = 2
	startOwner(t, OwnerConfig{Base: base, Incarnation: in, Poll: 20 * time.Millisecond, Retry: 30 * time.Millisecond, Run: runs.run})
	eventually(t, "both threads run, the failing one after its retries", func() bool {
		return slices.Equal(runs.current(), []string{threadA, threadB}) && runs.starts(threadB) == 3
	})
	record := filepath.Join(base, "codex-sessions", strconv.Itoa(pid), threadA+".json")
	writeJSONFile(t, record+"."+hex.EncodeToString([]byte("gen-"+threadA))+".ended", "")
	eventually(t, "the ended thread stops", func() bool { return slices.Equal(runs.current(), []string{threadB}) })
	steady(t, "the ended thread does not start again and the live one runs once", func() bool {
		return runs.starts(threadA) == 1 && slices.Equal(runs.current(), []string{threadB})
	})
}

func TestTheOwnerRemovesOnlyTheLocksOfDeadIncarnations(t *testing.T) {
	base := t.TempDir()
	self, err := IncarnationOf(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	dead := mustLock(t, base, Incarnation{PID: os.Getpid(), Started: self.Started + "1"})
	alive := mustLock(t, base, self)
	other := mustLock(t, base, Incarnation{PID: os.Getppid(), Started: mustStart(t, os.Getppid())})
	stranger := filepath.Join(base, "codex-servers", "notes.txt")
	for _, path := range []string{dead, alive, other, stranger} {
		writeJSONFile(t, path, "")
	}
	held, err := Elect(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()
	in := Incarnation{PID: pid, Started: started}
	startOwner(t, OwnerConfig{Base: base, Incarnation: in, Poll: 20 * time.Millisecond, Run: newThreadRuns().run})
	eventually(t, "the lock of the dead incarnation is removed", func() bool {
		_, err := os.Stat(dead)
		return errors.Is(err, os.ErrNotExist)
	})
	for _, path := range []string{alive, other, stranger, mustLock(t, base, in)} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("the owner removed %s: %v", path, err)
		}
	}
}

func mustStart(t *testing.T, pid int) string {
	t.Helper()
	in, err := IncarnationOf(pid)
	if err != nil {
		t.Fatal(err)
	}
	return in.Started
}
