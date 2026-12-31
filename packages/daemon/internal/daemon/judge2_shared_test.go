package daemon

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

func (r *j2Shared) launchesRunOut() {
	r.t.Helper()
	r.rt.ScriptResume(fake.SpawnResult{Err: errors.New("the pod did not start")})
	_ = r.machine.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *r.machine.Claim().Locator, Kind: runtime.Gone, At: time.Now()}})
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
	if state := r.machine.Claim().State; state != supervise.StateFailed {
		r.t.Fatalf("UNKNOWN: the architect is %s, want failed", state)
	}
}

// aPersonStartsItAgain starts the failed architect, lets its session answer and say that it is ready, and lets each
// typed task it then holds become a turn.
func (r *j2Shared) aPersonStartsItAgain() {
	r.t.Helper()
	r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
	if err := r.machine.Handle(r.ctx, supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator}); err != nil {
		r.t.Fatal(err)
	}
	r.connect(pathRoot, claim.RoleArchitect)
	applyFact(r.t, r.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", r.token, r.machine.Claim().Generation),
		intake.ClaimReady{Issue: pathRoot, Role: claim.RoleArchitect, Launch: r.machine.Claim().Generation}, r.engine, r.admission)
	for range 4 {
		testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
		if p := r.machine.Claim().Pending; p != nil && !p.DeliveredAt.IsZero() && p.ConfirmedAt.IsZero() {
			r.t.Logf("OBSERVED: it is typed %.300q", p.Task)
			r.startTurn(r.machine)
			endTurn(r.ctx, r.t, r.machine, r.token)
		}
		r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	}
}

func (r *j2Shared) wantsTold(before, version int) {
	r.t.Helper()
	looks, starts, messages := r.left()
	for _, sent := range r.sent[before:] {
		r.t.Logf("OBSERVED: it heard %.300q", sent.Text)
	}
	r.t.Logf("OBSERVED: told of version %d after %d messages; %d looks, %d starts, %d messages wait", r.architectTook(), len(r.sent)-before, looks, starts, messages)
	if r.architectTook() != version {
		r.t.Fatalf("the architect runs again and was told of version %d, never of version %d", r.architectTook(), version)
	}
}

// TestJudge2SharedAFailedArchitectAndANewerVersion: news waits, the architect's launches run out, a newer version is
// approved, and a person starts the architect again.
func TestJudge2SharedAFailedArchitectAndANewerVersion(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(fmt.Sprintf("by command=%t", byCommand), func(t *testing.T) {
			t.Parallel()
			r := j2NewShared(t, byCommand)
			before := len(r.sent)
			if !byCommand {
				ownTurn(r.ctx, t, r.machine, r.token)
			}
			r.approves(5)
			r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
			if p := r.machine.Claim().Pending; !byCommand && (p == nil || !p.NewsOnly) {
				t.Fatalf("UNKNOWN: the typed architect holds %+v, want its news behind the turn", p)
			}
			r.launchesRunOut()
			r.approves(6)
			for range 3 {
				r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			r.aPersonStartsItAgain()
			r.wantsTold(before, 6)
		})
	}
}

// TestJudge2SharedAnApprovalWhileTheArchitectIsFailed: the architect's launches run out while nothing waits for it, a
// version is approved, the look runs, and a person starts the architect again.
func TestJudge2SharedAnApprovalWhileTheArchitectIsFailed(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(fmt.Sprintf("by command=%t", byCommand), func(t *testing.T) {
			t.Parallel()
			r := j2NewShared(t, byCommand)
			before := len(r.sent)
			if looks, starts, messages := r.left(); looks+starts+messages != 0 || r.machine.Claim().Pending != nil && r.machine.Claim().Pending.ConfirmedAt.IsZero() {
				t.Fatalf("UNKNOWN: %d looks, %d starts, %d messages wait and it holds %+v, want nothing", looks, starts, messages, r.machine.Claim().Pending)
			}
			r.launchesRunOut()
			r.approves(5)
			for range 3 {
				r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			if looks, starts, messages := r.left(); looks+starts+messages != 0 {
				t.Logf("OBSERVED: while it is failed %d looks, %d starts, %d messages wait", looks, starts, messages)
			}
			r.aPersonStartsItAgain()
			r.wantsTold(before, 5)
		})
	}
}

// TestJudge2SharedAStopBetweenTheTwoRunsOfAStart: a start with words of its own runs, the daemon ends before the end is
// written, a person stops the architect, the start runs again, and a person starts the architect again.
func TestJudge2SharedAStopBetweenTheTwoRunsOfAStart(t *testing.T) {
	t.Parallel()
	r := j2NewShared(t, true)
	before := len(r.sent)
	r.architectRow(2, "Go on with step two.")
	r.queueArchitectStart(record.SuperviseRequest{Task: "Go on with step two.", Entry: 2})
	start := r.held(startOf(pathRoot, claim.RoleArchitect, false))[0].id
	r.runner.failFinish = func(row record.OutboxRow) error {
		r.runner.failFinish = nil
		return errors.New("the daemon ended before the end was written")
	}
	r.later(10 * time.Minute)
	runLeased(t, r.runner, start)
	testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
	if err := r.machine.Handle(r.ctx, supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
	for range 3 {
		r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
	}
	r.aPersonStartsItAgain()
	c := r.machine.Claim()
	t.Logf("OBSERVED: the claim counts as given entry %d and heard %d messages", c.GivenEntryOf(claim.RoleArchitect), len(r.sent)-before)
	for _, sent := range r.sent[before:] {
		if strings.Contains(sent.Text, "Go on with step two.") {
			return
		}
	}
	t.Fatal("the architect runs again and never heard the words of its last start")
}

// TestJudge2SharedWordsThatAnOlderDaemonSent: a message without the new field was sent by an older daemon, which ended
// before it recorded that. The next daemon sends it again. Envoy drops the repeat only under the older daemon's key.
func TestJudge2SharedWordsThatAnOlderDaemonSent(t *testing.T) {
	t.Parallel()
	r := j2NewShared(t, true)
	before := len(r.sent)
	r.inTx(func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow(pathRoot, record.AgentMessage{Role: claim.RoleArchitect, Claim: r.token, Start: true, Text: "Go on with step two."}, time.Now().UTC())
		if err != nil {
			return err
		}
		return r.records.Enqueue(r.ctx, tx, row)
	})
	stored := r.held(ofKind(record.OutboxKindAgentMessage))[0].id
	row, _, _ := rowUnder(t, r.pool, stored)
	r.runs(record.OutboxKindAgentMessage)
	if len(r.sent) != before+1 {
		t.Fatalf("UNKNOWN: %d messages went out, want one", len(r.sent)-before)
	}
	if key, older := r.sent[before].IdempotencyKey, record.OutboxPublishKey(row.ID, row.CreatedAt); key != older {
		t.Fatalf("the words go out under the key %s, and the daemon of #17777 sent them under %s: the agent reads them twice", key, older)
	}
}
