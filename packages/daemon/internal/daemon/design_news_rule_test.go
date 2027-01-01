package daemon

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// The rule these tests hold: a look at the news is due whenever an agent becomes able to take news, and it is queued
// in the transaction that writes that change. An agent becomes able to take news when its claim leaves a state that
// is gone. A start of news keeps a look from the agent only while it has not begun, since it reads the news when it
// begins; a look beside a start that has begun does not leave the agent to it.

type newsRuleRig struct {
	*newsPathRig
	storedMessages
	machine *supervise.Machine
	token   claim.Token
}

// newNewsRuleRig starts the tree root's architect, typed or by command, and lets it answer and say that it is ready.
// It took version 4, which is approved.
func newNewsRuleRig(t *testing.T, byCommand bool) *newsRuleRig {
	t.Helper()
	r := &newsRuleRig{newsPathRig: newNewsPathRig(t, 4, pathMember{key: pathRoot, at: phase.Implementing}),
		token: mustClaimToken(t, pathRoot, claim.RoleArchitect)}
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
	r.runs(record.OutboxKindAgentMessage, record.OutboxKindDesignChanges)
	return r
}

// runs runs each row of each kind once, in that order, ten minutes after the last.
func (r *newsRuleRig) runs(kinds ...record.OutboxKind) {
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

func (r *newsRuleRig) approves(version int) {
	r.dispatchEvent(intake.DispatchArtifactVersion, version)
	r.dispatchEvent(intake.DispatchArtifactApproved, version)
}

func (r *newsRuleRig) architectTook() int {
	took, _ := r.toldOf(pathRoot, record.AudienceArchitect).Took(record.DesignStepSpec)
	return took
}

func (r *newsRuleRig) left() (looks, starts, messages int) {
	return len(r.held(ofKind(record.OutboxKindDesignChanges))), len(r.held(startOf(pathRoot, claim.RoleArchitect, true))),
		len(r.held(ofKind(record.OutboxKindAgentMessage)))
}

// TestNewsRuleALookBesideAStartThatFindsNothing: the gate is closed when a start of news runs, so the start finds
// nothing owed. Before its end is written, a person approves and the look runs. On main the look skips the agent,
// because the start is queued, and nobody looks again. A start that has begun keeps no look from its agent. By command
// the start reads no news: the message that it queues reads them when it is written, after the start's end, so there
// the case holds on main too.
func TestNewsRuleALookBesideAStartThatFindsNothing(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(fmt.Sprintf("by command=%t", byCommand), func(t *testing.T) {
			t.Parallel()
			r := newNewsRuleRig(t, byCommand)
			r.approves(5)
			r.runs(record.OutboxKindDesignChanges)
			if _, starts, _ := r.left(); starts != 1 {
				t.Fatalf("UNKNOWN: %d starts of news are queued, want one", starts)
			}
			r.inTx(func(tx pgx.Tx) error { return record.QueueDesignNews(r.ctx, r.records, tx, pathRoot, time.Now().UTC()) })
			r.runs(record.OutboxKindDesignChanges)
			if _, starts, _ := r.left(); starts != 1 {
				t.Fatalf("a look beside the start of news that has not begun left %d starts queued, want the one: it leaves the agent to that start", starts)
			}
			r.dispatchEvent(intake.DispatchArtifactVersion, 6)
			start := r.held(startOf(pathRoot, claim.RoleArchitect, true))[0].id
			reached, queued := false, false
			r.runner.failFinish = func(row record.OutboxRow) error {
				if row.ID != start || reached {
					return nil
				}
				reached = true
				r.dispatchEvent(intake.DispatchArtifactApproved, 6)
				for _, look := range r.held(ofKind(record.OutboxKindDesignChanges)) {
					runLeased(t, r.runner, look.id)
				}
				_, starts, _ := r.left()
				queued = starts == 2
				return nil
			}
			runLeased(t, r.runner, start)
			if !reached {
				t.Fatal("UNKNOWN: the end of the start of news was not reached")
			}
			t.Logf("OBSERVED: the look beside the start that has begun queued a start of its own: %t", queued)
			r.takesItsTasks()
			looks, starts, messages := r.left()
			pending := r.machine.Claim().Pending
			t.Logf("OBSERVED: told of version %d, holds %+v; %d looks, %d starts, %d messages wait", r.architectTook(), pending, looks, starts, messages)
			if r.architectTook() != 6 {
				t.Fatalf("version 6 is owed and the architect took version %d; %d looks, %d starts and %d messages wait", r.architectTook(),
					looks, starts, messages)
			}
		})
	}
}

// anErrorThatCannotClearFailsIt ends a turn that ran no prompt of the daemon's with a refusal of the provider that
// cannot clear, which fails the architect. Launch failures fail no architect: it retries them without a bound.
func (r *newsRuleRig) anErrorThatCannotClearFailsIt() {
	r.t.Helper()
	if err := r.machine.Handle(r.ctx, supervise.RequestTurnOutcome{Claim: r.token, Generation: r.machine.Claim().Generation, Sequence: 100,
		Refused: true, Message: refusal400, HTTPStatus: 400, Unprompted: true}); err != nil {
		r.t.Fatal(err)
	}
	testwait.Returns(r.t, "the machine's decisions in flight to end", r.machine.Wait)
	if held := r.machine.Claim(); held.State != supervise.StateFailed {
		r.t.Fatalf("UNKNOWN: the architect is %s (%q), want failed", held.State, held.Failure)
	}
}

// aPersonStartsItAgain starts the failed architect.
func (r *newsRuleRig) aPersonStartsItAgain() {
	r.t.Helper()
	r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
	r.comesBackBy(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
}

// comesBackBy gives the architect's machine the request of a person, lets the session that it starts answer and say that
// it is ready, and lets each typed task it then holds become a turn.
func (r *newsRuleRig) comesBackBy(request supervise.Event) {
	r.t.Helper()
	if err := r.machine.Handle(r.ctx, request); err != nil {
		r.t.Fatal(err)
	}
	r.connect(pathRoot, claim.RoleArchitect)
	applyFact(r.t, r.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", r.token, r.machine.Claim().Generation),
		intake.ClaimReady{Issue: pathRoot, Role: claim.RoleArchitect, Launch: r.machine.Claim().Generation}, r.engine, r.admission)
	r.takesItsTasks()
}

// takesItsTasks lets each typed task that the architect holds become a turn, and runs the rows that wait.
func (r *newsRuleRig) takesItsTasks() {
	r.t.Helper()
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

func (r *newsRuleRig) wantsTold(before, version int) {
	r.t.Helper()
	looks, starts, messages := r.left()
	for _, sent := range r.sent[before:] {
		r.t.Logf("OBSERVED: it heard %.300q", sent.Text)
	}
	r.t.Logf("OBSERVED: told of version %d after %d messages; %d looks, %d starts, %d messages wait", r.architectTook(), len(r.sent)-before,
		looks, starts, messages)
	if r.architectTook() != version {
		r.t.Fatalf("the architect runs again and was told of version %d, never of version %d", r.architectTook(), version)
	}
}

// TestNewsRuleAnApprovalWhileTheArchitectIsFailed: a provider's refusal fails the architect while nothing waits for it,
// a version is approved, the look passes the failed architect by, and a person starts the architect again. Its claim
// leaves failed, and that has to look again.
func TestNewsRuleAnApprovalWhileTheArchitectIsFailed(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(fmt.Sprintf("by command=%t", byCommand), func(t *testing.T) {
			t.Parallel()
			r := newNewsRuleRig(t, byCommand)
			before := len(r.sent)
			if looks, starts, messages := r.left(); looks+starts+messages != 0 || r.machine.Claim().Pending != nil && r.machine.Claim().Pending.ConfirmedAt.IsZero() {
				t.Fatalf("UNKNOWN: %d looks, %d starts, %d messages wait and it holds %+v, want nothing", looks, starts, messages, r.machine.Claim().Pending)
			}
			r.anErrorThatCannotClearFailsIt()
			r.approves(5)
			for range 3 {
				r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			looks, starts, messages := r.left()
			t.Logf("OBSERVED: while it is failed %d looks, %d starts, %d messages wait", looks, starts, messages)
			r.aPersonStartsItAgain()
			r.wantsTold(before, 5)
		})
	}
}

// TestNewsRuleAFailedArchitectAndANewerVersion: news waits, a provider's refusal fails the architect, a newer version is
// approved, and a person starts the architect again.
func TestNewsRuleAFailedArchitectAndANewerVersion(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(fmt.Sprintf("by command=%t", byCommand), func(t *testing.T) {
			t.Parallel()
			r := newNewsRuleRig(t, byCommand)
			before := len(r.sent)
			if !byCommand {
				ownTurn(r.ctx, t, r.machine, r.token)
			}
			r.approves(5)
			r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
			if p := r.machine.Claim().Pending; !byCommand && (p == nil || !p.NewsOnly) {
				t.Fatalf("UNKNOWN: the typed architect holds %+v, want its news behind the turn", p)
			}
			r.anErrorThatCannotClearFailsIt()
			r.approves(6)
			for range 3 {
				r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			r.aPersonStartsItAgain()
			r.wantsTold(before, 6)
		})
	}
}

// TestNewsRuleAPersonsStopAndStart: a version is approved and the look queues the start of news. A person stops the
// architect before that start runs, so the start finishes without acting. Then a person starts the architect again. That
// lifts the stop, and has to look again. By command the dropped start queues its message, which the next session gets,
// so there the case holds on main too.
func TestNewsRuleAPersonsStopAndStart(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		for name, request := range map[string]func(claim.Token) supervise.Event{
			"a retry": func(token claim.Token) supervise.Event {
				return supervise.RequestAskedRetry{Claim: token, By: supervise.AskedByOperator}
			},
			"a fresh session": func(token claim.Token) supervise.Event {
				return supervise.RequestFreshSession{Claim: token, By: supervise.AskedByOperator}
			},
		} {
			t.Run(fmt.Sprintf("%s, by command=%t", name, byCommand), func(t *testing.T) {
				t.Parallel()
				r := newNewsRuleRig(t, byCommand)
				before := len(r.sent)
				r.approves(5)
				r.runs(record.OutboxKindDesignChanges)
				if _, starts, _ := r.left(); starts != 1 {
					t.Fatalf("UNKNOWN: %d starts of news are queued, want one", starts)
				}
				if err := r.machine.Handle(r.ctx, supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
					t.Fatal(err)
				}
				testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
				r.runs(record.OutboxKindSupervise, record.OutboxKindDesignChanges)
				looks, starts, messages := r.left()
				held := r.machine.Claim()
				t.Logf("OBSERVED: under the stop %d looks, %d starts, %d messages wait", looks, starts, messages)
				if !held.StopHolds() || looks+starts != 0 || r.architectTook() != 4 {
					t.Fatalf("UNKNOWN: the stop holds: %t, %d looks and %d starts wait, and it was told of version %d; want the stop to hold, nothing to wait and version 4",
						held.StopHolds(), looks, starts, r.architectTook())
				}
				r.comesBackBy(request(r.token))
				r.wantsTold(before, 5)
			})
		}
	}
}

// TestNewsRuleALookLeavesAStoppedAgentAlone: a person stopped the architect, and a look at the news of its tree comes
// while the stop holds: a version is approved, or another agent of the tree took its task. The start of news that it
// queues is newer than the stop and may not lift it. The architect hears of the version when a person starts it again.
func TestNewsRuleALookLeavesAStoppedAgentAlone(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(fmt.Sprintf("by command=%t", byCommand), func(t *testing.T) {
			t.Parallel()
			r := newNewsRuleRig(t, byCommand)
			before := len(r.sent)
			if err := r.machine.Handle(r.ctx, supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
				t.Fatal(err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
			if held := r.machine.Claim(); held.State != supervise.StateQueued || !held.StopHolds() {
				t.Fatalf("UNKNOWN: the stop left the architect %s, and holds: %t; want it queued under the stop", held.State, held.StopHolds())
			}
			r.approves(5)
			for range 2 {
				r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
			looks, starts, messages := r.left()
			t.Logf("OBSERVED: under the stop %d looks, %d starts, %d messages wait", looks, starts, messages)
			if held := r.machine.Claim(); held.State != supervise.StateQueued || !held.StopHolds() || r.architectTook() != 4 {
				t.Fatalf("after a look at the news the architect that a person stopped is %s, its stop holds: %t, and it was told of version %d; want it queued under its stop, and version 4",
					held.State, held.StopHolds(), r.architectTook())
			}
			r.aPersonStartsItAgain()
			r.wantsTold(before, 5)
		})
	}
}

// TestNewsRuleAnApprovalWhileATypedTaskWaits: a typed agent holds a task that it has not taken, and a version is
// approved. The look leaves the agent to that task. The task was written before the approval, so when the agent has
// taken it, somebody has to look again.
func TestNewsRuleAnApprovalWhileATypedTaskWaits(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		version int
		gives   func(*newsRuleRig)
	}{
		"a task of news": {version: 6, gives: func(r *newsRuleRig) {
			r.approves(5)
			r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise)
		}},
		"a task of its step": {version: 5, gives: func(r *newsRuleRig) {
			r.architectRow(2, "Take the tree up again.")
			r.queueArchitectStart(record.SuperviseRequest{Task: "Take the tree up again.", Entry: 2})
			r.runs(record.OutboxKindSupervise)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newNewsRuleRig(t, false)
			before := len(r.sent)
			c.gives(r)
			testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
			if p := r.machine.Claim().Pending; p == nil || p.DeliveredAt.IsZero() || !p.ConfirmedAt.IsZero() {
				t.Fatalf("UNKNOWN: the architect holds %+v, want a task that was typed and not taken", p)
			}
			r.approves(c.version)
			for range 2 {
				r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			looks, starts, messages := r.left()
			t.Logf("OBSERVED: while the task waits %d looks, %d starts, %d messages wait", looks, starts, messages)
			r.takesItsTasks()
			r.wantsTold(before, c.version)
		})
	}
}

// TestNewsRuleAPersonStopsTheFailedArchitect: the architect is failed and a version is approved. A person stops it, which
// takes its claim out of failed too. The architect stays stopped. It hears of the version when a person starts it.
func TestNewsRuleAPersonStopsTheFailedArchitect(t *testing.T) {
	t.Parallel()
	for _, byCommand := range []bool{false, true} {
		t.Run(fmt.Sprintf("by command=%t", byCommand), func(t *testing.T) {
			t.Parallel()
			r := newNewsRuleRig(t, byCommand)
			before := len(r.sent)
			r.anErrorThatCannotClearFailsIt()
			r.approves(5)
			r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			if err := r.machine.Handle(r.ctx, supervise.RequestStop{Claim: r.token, By: supervise.AskedByOperator, Asked: true}); err != nil {
				t.Fatal(err)
			}
			testwait.Returns(t, "the machine's decisions in flight to end", r.machine.Wait)
			if held := r.machine.Claim(); held.State != supervise.StateQueued || !held.StopHolds() {
				t.Fatalf("UNKNOWN: the stop left the architect %s, and holds: %t; want it queued under the stop", held.State, held.StopHolds())
			}
			for range 2 {
				r.runs(record.OutboxKindDesignChanges, record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			}
			if held := r.machine.Claim(); held.State != supervise.StateQueued || !held.StopHolds() || held.Pending != nil {
				t.Fatalf("after the stop the architect is %s, its stop holds: %t, and it holds %+v; want it to stay stopped with nothing",
					held.State, held.StopHolds(), held.Pending)
			}
			r.comesBackBy(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
			r.wantsTold(before, 5)
		})
	}
}
