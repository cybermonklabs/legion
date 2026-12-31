package daemon

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The tests of this file use only what the base has too.

type j2Shared struct {
	*newsPathRig
	storedMessages
	machine *supervise.Machine
	token   claim.Token
}

func j2NewShared(t *testing.T, byCommand bool) *j2Shared {
	t.Helper()
	r := &j2Shared{newsPathRig: newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing}), token: mustClaimToken(t, pathRoot, claim.RoleArchitect)}
	st := r.sup.deps.Store.(*store.Store)
	r.sup.deps.TaskByCommand = func(c supervise.Claim) bool { return byCommand && supervise.TaskByCommand(c, true, true) }
	r.sup.deps.StopRow, r.sup.deps.LiftStop = outboxStopRow(st), st.LiftClaimStop
	r.runner.reportSender = r.send
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.architectRow(1, "Take the tree up.")
	r.queueArchitectStart(record.SuperviseRequest{Task: "Take the tree up.", Entry: 1})
	r.runs(record.OutboxKindSupervise)
	r.machine, _ = r.connect(pathRoot, claim.RoleArchitect)
	testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
	if !byCommand {
		r.startTurn(r.machine)
		endTurn(r.ctx, t, r.machine, r.token)
	}
	r.runs(record.OutboxKindAgentMessage)
	return r
}

func (r *j2Shared) runs(kinds ...record.OutboxKind) {
	r.t.Helper()
	for _, kind := range kinds {
		r.later(10 * time.Minute)
		r.run(ofKind(kind))
		testwait.Returns(r.t, "the outbox's rows to end", func() {
			if machine, found := r.sup.Machine(r.token); found {
				machine.Wait()
			}
		})
	}
}

func (r *j2Shared) approves(version int) {
	r.dispatchEvent(intake.DispatchArtifactVersion, version)
	r.dispatchEvent(intake.DispatchArtifactApproved, version)
}

func (r *j2Shared) architectTook() int {
	took, _ := r.toldOf(pathRoot, record.AudienceArchitect).Took(record.DesignStepSpec)
	return took
}

func (r *j2Shared) left() (looks, starts, messages int) {
	return len(r.held(ofKind(record.OutboxKindDesignChanges))), len(r.held(startOf(pathRoot, claim.RoleArchitect, true))), len(r.held(ofKind(record.OutboxKindAgentMessage)))
}

// TestJudge2SharedALookBesideAStartThatFindsNothing: the gate is closed when a start of news runs, so the start finds
// nothing owed. Before its end is written, a person approves and the look runs: it sees the start and skips the agent.
func TestJudge2SharedALookBesideAStartThatFindsNothing(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(fmt.Sprintf("by command=%t", byCommand), func(t *testing.T) {
			t.Parallel()
			r := j2NewShared(t, byCommand)
			r.approves(5)
			r.runs(record.OutboxKindDesignChanges)
			if _, starts, _ := r.left(); starts != 1 {
				t.Fatalf("UNKNOWN: %d starts of news are queued, want one", starts)
			}
			r.dispatchEvent(intake.DispatchArtifactVersion, 6)
			start := r.held(startOf(pathRoot, claim.RoleArchitect, true))[0].id
			reached := false
			r.runner.failFinish = func(row record.OutboxRow) error {
				if row.ID != start || reached {
					return nil
				}
				reached = true
				r.dispatchEvent(intake.DispatchArtifactApproved, 6)
				for _, look := range r.held(ofKind(record.OutboxKindDesignChanges)) {
					runLeased(t, r.runner, look.id)
				}
				return nil
			}
			runLeased(t, r.runner, start)
			for range 3 {
				r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			looks, starts, messages := r.left()
			if !reached {
				t.Fatal("UNKNOWN: the start's end was never reached")
			}
			pending := r.machine.Claim().Pending
			t.Logf("OBSERVED: told of version %d, holds %+v; %d looks, %d starts, %d messages wait", r.architectTook(), pending, looks, starts, messages)
			if r.architectTook() != 6 && pending == nil && looks+starts+messages == 0 {
				t.Fatal("version 6 is owed, and no row will look again")
			}
		})
	}
}

// TestJudge2SharedAFailedArchitectAndANewerVersion: news waits, the architect's launches run out, a newer version is
// approved, and a person starts the architect again.
func TestJudge2SharedAFailedArchitectAndANewerVersion(t *testing.T) {
	t.Parallel()
	r := j2NewShared(t, true)
	before := len(r.sent)
	r.approves(5)
	r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
	r.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	_ = r.machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *r.machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
	if state := r.machine.Claim().State; state != supervise.StateFailed {
		t.Fatalf("UNKNOWN: the architect is %s, want failed", state)
	}
	r.approves(6)
	for range 3 {
		r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	}
	r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
	if err := r.machine.Handle(r.ctx, supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator}); err != nil {
		t.Fatal(err)
	}
	r.connect(pathRoot, claim.RoleArchitect)
	applyFact(t, r.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", r.token, r.machine.Claim().Generation),
		intake.ClaimReady{Issue: pathRoot, Role: claim.RoleArchitect, Launch: r.machine.Claim().Generation}, r.engine, r.admission)
	for range 4 {
		r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	}
	looks, starts, messages := r.left()
	for _, sent := range r.sent[before:] {
		t.Logf("OBSERVED: it heard %.300q", sent.Text)
	}
	t.Logf("OBSERVED: told of version %d after %d messages; %d looks, %d starts, %d messages wait", r.architectTook(), len(r.sent)-before, looks, starts, messages)
	if r.architectTook() != 6 {
		t.Fatal("the architect runs again and was never told of version 6")
	}
}
