package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sync"
	"testing"
)

// standIn is the test that Dispatch's test kits ask for. It has the methods that they call: a call of any other ends
// the program.
type standIn struct {
	testing.TB
	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	cleanups []func()
	failures []error
}

func newStandIn() *standIn {
	t := &standIn{}
	t.ctx, t.cancel = context.WithCancel(context.Background())
	return t
}

// run answers each failure that the program has not told of yet, where do fails as a test does.
func (t *standIn) run(do func()) error {
	failed, done := true, make(chan struct{})
	go func() {
		defer close(done)
		do()
		failed = false
	}()
	<-done
	t.mu.Lock()
	defer t.mu.Unlock()
	err := errors.Join(t.failures...)
	t.failures = nil
	if failed && err == nil {
		return errors.New("failed, for a reason that the call beside it tells")
	}
	return err
}

func (t *standIn) end() error {
	t.cancel()
	var failed []error
	for _, clean := range slices.Backward(t.cleanups) {
		failed = append(failed, t.run(clean))
	}
	return errors.Join(failed...)
}

func (t *standIn) Helper()                  {}
func (t *standIn) Name() string             { return "dispatch-loss-test" }
func (t *standIn) Context() context.Context { return t.ctx }

func (t *standIn) Cleanup(clean func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, clean)
}

func (t *standIn) Failed() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.failures) > 0
}

func (t *standIn) Logf(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }

func (t *standIn) Errorf(format string, args ...any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.failures = append(t.failures, fmt.Errorf(format, args...))
}

func (t *standIn) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	runtime.Goexit()
}

func (t *standIn) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }

func (t *standIn) Skipf(format string, args ...any) { t.Fatalf(format, args...) }
