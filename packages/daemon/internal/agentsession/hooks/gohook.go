package hooks

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// GoHook is a hook compiled into the binary. It reads the same input as a command hook and answers
// an Output that Parse reads by the same rules: exit 2 with a reason on Stderr denies a PreToolUse
// call, for one. An error is a failed run. Go hooks run in the driver.
type GoHook interface {
	Run(ctx context.Context, ev Event, input []byte) (Output, error)
}

// GoFunc is a function as a GoHook.
type GoFunc func(ctx context.Context, ev Event, input []byte) (Output, error)

func (f GoFunc) Run(ctx context.Context, ev Event, input []byte) (Output, error) {
	return f(ctx, ev, input)
}

var goHooks = struct {
	sync.RWMutex
	byName map[string]GoHook
}{byName: map[string]GoHook{}}

// RegisterGo makes h the Go hook a configuration names as {"type": "legion", "name": name}. A
// package that provides one calls it from its init function; a second hook of one name panics, as
// two packages claiming one name is a build that cannot run either.
func RegisterGo(name string, h GoHook) {
	goHooks.Lock()
	defer goHooks.Unlock()
	if _, taken := goHooks.byName[name]; taken {
		panic(fmt.Sprintf("hooks: two Go hooks are registered as %q", name))
	}
	goHooks.byName[name] = h
}

func lookupGo(name string) (GoHook, bool) {
	goHooks.RLock()
	defer goHooks.RUnlock()
	h, ok := goHooks.byName[name]
	return h, ok
}

// runGo runs the Go hook s names until ctx ends. A hook that is still running then is left to end
// on its own: its Output is a timeout, as a command hook's would be.
func runGo(ctx context.Context, s Spec, input []byte) Output {
	start := time.Now()
	h, ok := lookupGo(s.GoName)
	if !ok {
		return Output{Exit: -1, StartFailed: true, Stderr: fmt.Appendf(nil, "no in-binary hook is named %q", s.GoName)}
	}
	type result struct {
		out Output
		err error
	}
	done := make(chan result, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- result{err: fmt.Errorf("it panicked: %v", p)}
			}
		}()
		out, err := h.Run(ctx, s.Event, input)
		done <- result{out, err}
	}()
	select {
	case r := <-done:
		out := r.out
		if r.err != nil {
			out = Output{Exit: -1, Stderr: []byte(r.err.Error())}
		}
		var stdout headBuffer
		var stderr tailBuffer
		_, _ = stdout.Write(out.Stdout)
		_, _ = stderr.Write(out.Stderr)
		out.Stdout, out.Stderr, out.StdoutCut = stdout.buf, stderr.bytes(), stdout.cut
		// A result that arrives after the deadline is a timeout too, as a command hook's would be.
		out.TimedOut = out.TimedOut || errors.Is(ctx.Err(), context.DeadlineExceeded)
		out.Duration = time.Since(start)
		return out
	case <-ctx.Done():
		return Output{Exit: -1, TimedOut: errors.Is(ctx.Err(), context.DeadlineExceeded), Duration: time.Since(start)}
	}
}
