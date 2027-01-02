package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"sync"
	"testing"
)

type process struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu       sync.Mutex
	cleanups []func()
	calls    []*standIn
}

func newProcess() *process {
	p := &process{}
	p.ctx, p.cancel = context.WithCancel(context.Background())
	return p
}

func (p *process) run(do func(t *standIn)) error {
	t := &standIn{process: p}
	p.mu.Lock()
	p.calls = append(p.calls, t)
	p.mu.Unlock()
	finish(func() { do(t) })
	return t.told()
}

func (p *process) end() error {
	p.cancel()
	for _, clean := range slices.Backward(p.cleanups) {
		finish(clean)
	}
	var failed []error
	for _, t := range p.calls {
		failed = append(failed, t.told())
	}
	return errors.Join(failed...)
}

func finish(do func()) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		do()
	}()
	<-done
}

type standIn struct {
	testing.TB
	*process

	failing  sync.Mutex
	failures []error
	skipped  string
}

func (t *standIn) told() error {
	t.failing.Lock()
	defer t.failing.Unlock()
	err := errors.Join(t.failures...)
	t.failures = nil
	return err
}

func (t *standIn) Helper()                  {}
func (t *standIn) Name() string             { return "dispatch-loss-test" }
func (t *standIn) Context() context.Context { return t.ctx }
func (t *standIn) Output() io.Writer        { return os.Stderr }

func (t *standIn) Cleanup(clean func()) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.cleanups = append(t.cleanups, clean)
}

func (t *standIn) Failed() bool {
	t.failing.Lock()
	defer t.failing.Unlock()
	return len(t.failures) > 0
}

func (t *standIn) Logf(format string, args ...any) { fmt.Fprintf(os.Stderr, format+"\n", args...) }

func (t *standIn) Errorf(format string, args ...any) {
	t.failing.Lock()
	defer t.failing.Unlock()
	t.failures = append(t.failures, fmt.Errorf(format, args...))
}

func (t *standIn) Fatalf(format string, args ...any) {
	t.Errorf(format, args...)
	runtime.Goexit()
}

func (t *standIn) Fatal(args ...any) { t.Fatalf("%s", fmt.Sprint(args...)) }

func (t *standIn) Skipf(format string, args ...any) {
	t.skipped = fmt.Sprintf(format, args...)
	runtime.Goexit()
}
