package actors

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// finishes records each FinishProcessStart call of the stop orders a test's OrderProcessStart gave.
type finishes struct {
	mu     sync.Mutex
	calls  []func(context.Context) error
	revoke func(context.Context) (bool, error)
}

func (f *finishes) order(t *testing.T, revokeFirst bool) runtime.OrderProcessStart {
	return func(ctx context.Context, issue string, revoke func(context.Context) (bool, error)) (runtime.FinishProcessStart, error) {
		if issue != testIssue {
			t.Errorf("the start ordered its process with the stop of issue %q, want %s", issue, testIssue)
		}
		f.mu.Lock()
		f.revoke = revoke
		f.mu.Unlock()
		if revokeFirst {
			if revoked, err := revoke(ctx); err != nil || !revoked {
				t.Errorf("the stop's revoke of a start that had not begun = (%t, %v), want (true, nil)", revoked, err)
			}
		}
		return func(unresolved func(context.Context) error) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.calls = append(f.calls, unresolved)
		}, nil
	}
}

func (f *finishes) all() []func(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]func(context.Context) error(nil), f.calls...)
}

// A start whose issue check refuses sends its role's launcher no start frame, and says no process
// started, as the Agent Sandbox runtime's start does (sandbox relaunch's CheckProcessStart). The
// same start whose check passes starts. The control is an actor relaunch that never calls
// CheckProcessStart: the refused start then sends its frame, and the test fails there.
func TestAStartWhoseIssueCheckRefusesSendsNoStartFrame(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	refused := g.spec(testIssue, claim.RoleArchitect, 1)
	checks := 0
	refused.CheckProcessStart = func(context.Context) error {
		checks++
		return errors.New("the issue was closed")
	}
	_, err := g.r.Spawn(g.ctx, refused)
	if err == nil || !strings.Contains(err.Error(), "check the issue before starting its role") || !strings.Contains(err.Error(), "the issue was closed") {
		t.Fatalf("a start whose issue check refuses = %v, want the check's refusal", err)
	}
	if !errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Errorf("a start whose issue check refuses = %v, want runtime.ErrNoProcessStarted", err)
	}
	if checks != 1 {
		t.Errorf("the issue check ran %d times, want once", checks)
	}
	if _, started := g.launcherStart(refused.Claim, refused.Generation); started {
		t.Error("a start whose issue check refused sent its role's launcher a start frame")
	}

	passed := g.spec(testIssue, claim.RoleArchitect, 2)
	passed.CheckProcessStart = func(context.Context) error { return nil }
	if _, err := g.r.Spawn(g.ctx, passed); err != nil {
		t.Fatalf("a start whose issue check passes = %v, want it started", err)
	}
	testwait.Until(t, "the start frame of the start whose check passed", func() (shimwire.LauncherStart, bool) {
		return g.launcherStart(passed.Claim, passed.Generation)
	})
}

// A start whose issue's stop revoked it before its frame went sends no start frame and is
// runtime.ErrProcessStartStopped, with no process started; its stop order then hears of a known
// outcome, FinishProcessStart(nil). The control is an actor relaunch that never calls
// OrderProcessStart: the revoked start then sends its frame, and the test fails there.
func TestAStartTheIssuesStopRevokedSendsNoStartFrame(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	spec := g.spec(testIssue, claim.RoleArchitect, 1)
	var order finishes
	spec.OrderProcessStart = order.order(t, true)
	_, err := g.r.Spawn(g.ctx, spec)
	if !errors.Is(err, runtime.ErrProcessStartStopped) || !errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("a start its issue's stop revoked = %v, want runtime.ErrProcessStartStopped with no process started", err)
	}
	if _, started := g.launcherStart(spec.Claim, spec.Generation); started {
		t.Error("a start its issue's stop revoked sent its role's launcher a start frame")
	}
	if calls := order.all(); len(calls) != 1 || calls[0] != nil {
		t.Errorf("the stop order heard %d finishes (the first unresolved: %t), want one known outcome", len(calls), len(calls) > 0 && calls[0] != nil)
	}
}

// A start its issue's stop did not revoke takes its order before the frame goes: a revoke after
// it is false, since the process may be made, and a start its launcher answered tells its stop
// order a known outcome. The control is an actor relaunch that never calls OrderProcessStart: the
// order then hears no finish, and the test fails there.
func TestAnOrderedStartTellsItsStopOrderAKnownOutcome(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	spec := g.spec(testIssue, claim.RoleArchitect, 1)
	var order finishes
	spec.OrderProcessStart = order.order(t, false)
	if _, err := g.r.Spawn(g.ctx, spec); err != nil {
		t.Fatalf("an ordered start = %v, want it started", err)
	}
	testwait.Until(t, "the ordered start's frame", func() (shimwire.LauncherStart, bool) {
		return g.launcherStart(spec.Claim, spec.Generation)
	})
	if calls := order.all(); len(calls) != 1 || calls[0] != nil {
		t.Fatalf("the stop order heard %d finishes (the first unresolved: %t), want one known outcome", len(calls), len(calls) > 0 && calls[0] != nil)
	}
	order.mu.Lock()
	revoke := order.revoke
	order.mu.Unlock()
	if revoked, err := revoke(g.ctx); err != nil || revoked {
		t.Errorf("a revoke after the start took its order = (%t, %v), want (false, nil)", revoked, err)
	}
}

// A start whose launcher's answer leaves its outcome unknown, and whose stop after it fails too,
// hands its stop order the stop to send again: that stop goes to the role's launcher with a new
// ID, and the order's stop waits for it. The control is an actor relaunch that tells the order a
// known outcome there: the order then holds no stop, and the test fails there.
func TestAnUnansweredStartHandsItsStopOrderAStopToSendAgain(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	spec := g.spec(testIssue, claim.RoleArchitect, 1)
	stop := g.r.stopFrame(spec.Generation)
	g.mu.Lock()
	g.answer = func(token claim.Token, command shimwire.Frame) ([]shimwire.Frame, bool) {
		if token != spec.Claim {
			return nil, false
		}
		switch command := command.(type) {
		case shimwire.LauncherStart:
			return []shimwire.Frame{shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation + 6}}, true
		case shimwire.LauncherStop:
			if command.ID == stop.ID {
				return []shimwire.Frame{shimwire.LauncherStopResult{ID: command.ID, Error: "the launcher lost its child's process group"}}, true
			}
			return []shimwire.Frame{shimwire.LauncherStopResult{ID: command.ID, OK: true, ScopeEnded: true}}, true
		}
		return nil, false
	}
	g.mu.Unlock()
	var order finishes
	spec.OrderProcessStart = order.order(t, false)
	if _, err := g.r.Spawn(g.ctx, spec); err == nil || errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("a start its launcher answered naming another generation = %v, want a failure that may have started a process", err)
	}
	calls := order.all()
	if len(calls) != 1 || calls[0] == nil {
		t.Fatalf("the stop order heard %d finishes (the first unresolved: %t), want one that hands it a stop", len(calls), len(calls) > 0 && calls[0] != nil)
	}
	if err := calls[0](g.ctx); err != nil {
		t.Fatalf("the stop the order sends again = %v, want the launcher's answer", err)
	}
	var stops []shimwire.LauncherStop
	g.mu.Lock()
	for _, frame := range g.commands[spec.Claim] {
		if frame, ok := frame.(shimwire.LauncherStop); ok {
			stops = append(stops, frame)
		}
	}
	g.mu.Unlock()
	if len(stops) != 2 || stops[0].ID != stop.ID || stops[1].Generation != spec.Generation || !strings.HasPrefix(stops[1].ID, stop.ID+"-") {
		t.Errorf("the role's launcher took the stops %+v, want %s and then a stop of generation %d with a new ID", stops, stop.ID, spec.Generation)
	}
}
