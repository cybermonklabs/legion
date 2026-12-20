package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

type testerR3UncertainAct struct{ *fake.Runtime }

func (r *testerR3UncertainAct) ReadAct(ctx context.Context, _ string, _ runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	return decide(ctx, runtime.ActUncertain)
}

type testerR3FailedActRead struct{ *fake.Runtime }

func (r *testerR3FailedActRead) ReadAct(context.Context, string, runtime.RecordedAct, func(context.Context, runtime.ActState) error) error {
	return errors.New("tester: the API server refused the read of the act")
}

// The tester's original probe: a launch's uncertain volume-take record, of no round, must not keep
// the issue's round from opening or from being replaced at its bound.
func TestTesterR3AStandingLaunchRecordHoldsNoRound(t *testing.T) {
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	if err := rig.s.recordLaunchTakes(rig.ctx, volumeResetTaken(rig, "launch-reset-1", podUpdatePod)); err != nil {
		t.Fatal(err)
	}
	rig.s.runtime = &testerR3UncertainAct{rig.rt}
	rig.drifts(podUpdateDrift)
	for range 3 {
		rig.tick()
	}
	rig.settleAll()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("after 3 walks the implementer records round %q, want %q", c.UpdateRound, podUpdateRound)
	}
	rig.clock.advance(podUpdateGrace + time.Minute)
	for range 3 {
		rig.tick()
	}
	if len(rig.replacements()) == 0 {
		t.Fatalf("3 walks after the bound made no replacement of the round's pod, with only an uncertain launch record standing: records=%d", rig.replacementRecords())
	}
}

// The open round's own record still holds its round: after its replacement call failed, while each
// read of whether that act was made fails, no walk decides the round again; once a read finds the
// act not made, the round is decided again.
func TestTesterR3AnOpenRoundsOwnStandingRecordHoldsItsRoundWhileItsReadFails(t *testing.T) {
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.rt.FailReplacePod(errors.New("tester: the API server did not answer the replacement call"))
	rig.clock.advance(podUpdateGrace + time.Minute)
	rig.tick()
	first := len(rig.rt.CallsOf("ReplacePod"))
	if first != 1 || rig.replacementRecords() != 1 {
		t.Fatalf("setup: after the bound want one failed replacement call and its record standing, got calls=%d records=%d", first, rig.replacementRecords())
	}
	decisions := func() int {
		return strings.Count(rig.logs.String(), `"msg":"supervise: pod update replacement decided"`)
	}
	decided := decisions()
	rig.s.runtime = &testerR3FailedActRead{rig.rt}
	for range 4 {
		rig.tick()
	}
	if calls, again := len(rig.rt.CallsOf("ReplacePod")), decisions()-decided; calls != first || again != 0 {
		t.Fatalf("while the open round's own record stood and every read of its act failed, the walks decided the round %d more times and called ReplacePod %d more times, want neither", again, calls-first)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != podUpdateRound {
		t.Fatalf("the round ended while its record stood: claim records %q", c.UpdateRound)
	}
	rig.rt.FailReplacePod(nil)
	rig.s.runtime = rig.rt
	for range 3 {
		rig.tick()
	}
	if calls := len(rig.rt.CallsOf("ReplacePod")); calls <= first {
		t.Fatalf("once the act read found the failed call took nothing, no walk decided the round again: calls=%d records=%d", calls, rig.replacementRecords())
	}
}
