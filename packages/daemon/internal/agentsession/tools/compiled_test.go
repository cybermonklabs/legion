package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// compiledTool is a compiled-in tool named name whose call does run.
func compiledTool(t *testing.T, name string, deadline time.Duration, run func(context.Context) (event.CallToolResult, error)) *Registry {
	t.Helper()
	reg, err := NewRegistry(Tool{Name: name, Description: "A test tool.", Schema: schema(`{}`), Placement: event.PlacementDriver,
		Deadline: deadline, Run: func(ctx context.Context, _ json.RawMessage) (event.CallToolResult, error) { return run(ctx) }})
	if err != nil {
		t.Fatal(err)
	}
	return reg
}

// runWithin runs the call and fails the test when it has not returned within bound.
func runWithin(t *testing.T, ctx context.Context, reg *Registry, name string, bound time.Duration) (DriverResult, error) {
	t.Helper()
	type outcome struct {
		res DriverResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := reg.RunDriver(ctx, &fakeSession{}, Env{}, allowToolStart, "c1", name, json.RawMessage(`{}`))
		done <- outcome{res, err}
	}()
	select {
	case o := <-done:
		return o.res, o.err
	case <-time.After(bound):
		t.Fatalf("the %s call has not returned after %s", name, bound)
		return DriverResult{}, nil
	}
}

// A compiled-in tool's panic is its call's error result, and the session goes on: the panic reaches
// neither the session's loop nor the process. Control: a RunDriver that calls Run with no recover
// panics on the test's goroutine and ends the test binary.
func TestACompiledInToolsPanicIsItsErrorResult(t *testing.T) {
	t.Parallel()
	reg := compiledTool(t, "explode", time.Minute, func(context.Context) (event.CallToolResult, error) {
		panic("the tool's own bug")
	})
	res, err := runWithin(t, t.Context(), reg, "explode", 10*time.Second)
	if err != nil || !res.IsError || res.Status != "" || res.Refused || len(res.Content) != 1 ||
		!strings.Contains(res.Content[0].Text, "panicked: the tool's own bug") {
		t.Fatalf("RunDriver(explode) = %+v, %v; want an error result that names the panic", res, err)
	}
}

// A compiled-in call that outlives its deadline answers timeout at the deadline, whether its Run
// returns at its cancelled context or ignores it; an error the Run returns once its deadline passed
// is the call's timeout, not the session's failure. Control: a RunDriver that waits for Run with no
// deadline does not return within the bound.
func TestACompiledInCallAnswersTimeoutAtItsDeadline(t *testing.T) {
	t.Parallel()
	const deadline = 50 * time.Millisecond
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	for _, tc := range []struct {
		name string
		run  func(context.Context) (event.CallToolResult, error)
	}{
		{"honours", func(ctx context.Context) (event.CallToolResult, error) {
			<-ctx.Done()
			return event.CallToolResult{}, ctx.Err()
		}},
		{"ignores", func(context.Context) (event.CallToolResult, error) {
			<-release
			return event.TextResult("too late", false), nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reg := compiledTool(t, "slow", deadline, tc.run)
			began := time.Now()
			res, err := runWithin(t, t.Context(), reg, "slow", 10*time.Second)
			if err != nil || res.Status != event.StatusTimeout || !res.IsError || len(res.Content) != 1 ||
				!strings.Contains(res.Content[0].Text, "deadline of 50ms") {
				t.Fatalf("RunDriver(slow) = %+v, %v; want a timeout result that names the deadline", res, err)
			}
			if took := time.Since(began); took < deadline {
				t.Fatalf("the call answered timeout after %s, before its deadline of %s", took, deadline)
			}
		})
	}
}

// The session's own end during a compiled-in call, as a lost lease, is the session's failure and no
// result, even for a Run that ignores its context.
func TestTheSessionsEndStopsACompiledInCallWithNoResult(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	reg := compiledTool(t, "slow", time.Minute, func(context.Context) (event.CallToolResult, error) {
		<-release
		return event.TextResult("too late", false), nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	res, err := runWithin(t, ctx, reg, "slow", 10*time.Second)
	if !errors.Is(err, context.Canceled) || res.Status != "" || len(res.Content) != 0 {
		t.Fatalf("RunDriver(slow) after the session's end = %+v, %v; want context.Canceled and no result", res, err)
	}
}

// A compiled-in tool that sets no deadline gets DefaultCompiledDeadline, which its call's plan
// records; one that sets its own keeps it.
func TestACompiledInToolWithNoDeadlineGetsTheDefault(t *testing.T) {
	t.Parallel()
	none := compiledTool(t, "none", 0, func(context.Context) (event.CallToolResult, error) { return event.CallToolResult{}, nil })
	own := compiledTool(t, "own", 5*time.Second, func(context.Context) (event.CallToolResult, error) { return event.CallToolResult{}, nil })
	for _, tc := range []struct {
		reg  *Registry
		name string
		want time.Duration
	}{{none, "none", DefaultCompiledDeadline}, {own, "own", 5 * time.Second}} {
		p, err := tc.reg.Plan("c1", tc.name, json.RawMessage(`{}`), tc.reg.Allowed(nil))
		if err != nil || p.DeadlineMS != tc.want.Milliseconds() {
			t.Errorf("Plan(%s) = %+v, %v; want a deadline of %d ms", tc.name, p, err, tc.want.Milliseconds())
		}
	}
}
