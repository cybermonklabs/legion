package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// slotHoldsOneApp scripts rt's slots to hold the App held names, by the one role-to-App rule
// (appauth.AppRoleFor): SlotHoldsCredential answers nil for a role of that App, and
// runtime.ErrSlotCredentialPending for a role of another, as a slot whose gh files hold one App
// answers.
func slotHoldsOneApp(t *testing.T, r *retroOutboxRig, held *atomic.Value) {
	t.Helper()
	r.rt.ScriptSlotHoldsRole(func(role claim.Role) error {
		app, err := appauth.AppRoleFor(role, nil, appauth.Planned{})
		if err == nil && app == held.Load().(appauth.AppRole) {
			return nil
		}
		return runtime.ErrSlotCredentialPending
	})
}

// published is every topic the rig's publisher was given a publish for, in order.
func (r *retroOutboxRig) published() []string {
	publisher := r.runner.notices.(*outboxPublisher)
	publisher.mu.Lock()
	defer publisher.mu.Unlock()
	var topics []string
	for _, published := range publisher.publish {
		topics = append(topics, published.topic)
	}
	return topics
}

// R7 of dispatch://INFRA-4382 needs P5's slot (rule 17's fourth case): the owner's retro after a
// close of a run whose last step of the type implementation was the owner's, the plan
// `implementer:owner reviewer`, is done as the implement App, the App that opened the pull request,
// as the owner's retro inside the workflow is. The slot reads the steps of the run that owes that
// retro (internal/daemon's ownersRetroSteps): the open retro after the close whose agent is the
// owner's claim, at that run's own generation. The owner's ready on the closed child queues one
// owner-step of the retro (the catch-up's telling, claimReady); while the owner's slot holds the
// review App, its own, that owner-step waits as a notice held for its architect, publishes
// nothing, and has the runtime write the slot and asks whether it holds the implement App; once the
// slot holds the implement App it is published, once. The owner's rated report, built from its
// fields through complete_step, is taken on the done issue, its end queues one slot_credential of
// the owner's claim, and once that row ran the slot is written back and the daemon's ActsAs gives
// the owner no other role: the slot holds the owner's own App again.
//
// The two rows: the child closed at generation 2, the run that owes the retro; and the child
// closed at generation 4, its plan `tester` registered and not started, while generation 3's
// `implementer:owner reviewer` owes the retro. Each row seeds its plan rows, since no plan this
// release takes through register_plan reaches the owner's retro of its own implementer step.
//
// The controls: the slot's lookup that reads the task's steps only while the issue stands in its
// retro, as at ed23d08a (internal/daemon/acts_as.go:66-72), makes the owner act as itself on the
// done issue, so the owner-step waits for ever while the slot acts as the owner's own App (both
// rows); and the lookup and the notice's executor that read the plan of the issue's current
// generation, as taskSteps at ed23d08a, read generation 4's `tester`, whose retro the owner does as
// itself, so the owner-step is published while the slot holds the review App (the second row).
func TestTheOwnersRetroAfterACloseIsToldOnceItsSlotHoldsTheImplementApp(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// closedAt is the generation the child closes at, and run the generation that owes the
		// retro, whose plan is implementer:owner reviewer. A later generation registered tester.
		closedAt, run uint64
	}{
		{name: "implementer:owner reviewer, closed before its retro", closedAt: 2, run: 2},
		{name: "generation 3 ran implementer:owner reviewer, generation 4 registered tester and closed", closedAt: 4, run: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			closed := retroClosedChild()
			closed.Generation = tc.closedAt
			r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
			engine := r.wakeEngine()
			machine, owner := r.claimOfSession(closed, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByDaemon, retroArchitectSession)
			stood := closed
			stood.Generation = tc.run
			r.seedRetroPlan(stood, owner, "implementer:owner reviewer")
			if tc.closedAt != tc.run {
				r.registerPlan(closed, "tester")
			}
			run := r.openRetroAfterClose(stood, owner)
			var held atomic.Value
			held.Store(appauth.Review)
			slotHoldsOneApp(t, r, &held)

			// The start of the retro after the close launches the kept owner with no task, and its
			// ready tells the retro as one owner-step (rule 17's form (A)).
			start := mustOutboxRow(t, closed.Key, record.SuperviseRequest{Op: "start", Tree: closed.Tree, Role: claim.RoleArchitect, Claim: owner,
				Generation: closed.Generation, RetroRun: run}, time.Now())
			start.ID = 81
			if err := r.runner.execute(r.ctx, start); err != nil {
				t.Fatalf("the start of the owner's retro after the close = %v, want the owner resumed", err)
			}
			readyUpAs(r.ctx, t, machine, owner, retroArchitectSession)
			r.ready(engine, closed, machine, owner)
			told := r.ownerStepsOf(closed.Key)
			if len(told) != 1 || told[0].OwnerStep == nil || *told[0].OwnerStep != retroOwnerRetro {
				t.Fatalf("the owner's ready queued the owner-steps %+v, want exactly one of the retro %+v", told, retroOwnerRetro)
			}
			var row record.OutboxRow
			for _, queued := range r.rowsSince(closed.Key, string(record.OutboxKindNotice), 0) {
				if strings.Contains(string(queued.Payload), `"owner-step"`) {
					row = queued
				}
			}
			row.LeaseToken = leaseOutboxRow(t, r.pool, row.ID)

			err := r.runner.execute(r.ctx, row)
			if !errors.Is(err, errNoticeWaits) || !errors.Is(err, runtime.ErrSlotCredentialPending) {
				t.Fatalf("the retro's owner-step while the owner's slot holds the review App = %v, want a notice held for its architect until the slot holds the implement App", err)
			}
			if got := r.published(); len(got) != 0 {
				t.Fatalf("the retro's owner-step published %v while the owner's slot holds the review App, want nothing", got)
			}
			if got := slotCalls(r.rt, owner); strings.Join(got, ",") != "WriteSlotCredential,SlotHoldsCredential implementer" {
				t.Fatalf("the retro's owner-step asked the runtime %q of the owner's slot, want the write and the ask of the implement App", got)
			}

			held.Store(appauth.Implement)
			row.LeaseToken = leaseOutboxRow(t, r.pool, row.ID)
			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatalf("the retro's owner-step once the owner's slot holds the implement App = %v", err)
			}
			if _, err := r.pool.Exec(r.ctx, `delete from outbox where id = $1`, row.ID); err != nil {
				t.Fatal(err)
			}
			if got := r.published(); len(got) != 1 || got[0] != architectTopic(t, closed.Key) {
				t.Fatalf("the retro's owner-step published %v once the owner's slot holds the implement App, want one to the owner's role topic", got)
			}

			mark := r.newestRow()
			r.reportFrom(engine, machine, closed, run, told[0])
			var writeBacks []record.OutboxRow
			for _, queued := range r.rowsSince(closed.Key, string(record.OutboxKindSupervise), mark) {
				var request record.SuperviseRequest
				if err := json.Unmarshal(queued.Payload, &request); err != nil {
					t.Fatal(err)
				}
				if request.Op == "slot_credential" {
					if request.Claim != owner || request.Role != claim.RoleArchitect {
						t.Fatalf("the end of the retro queued the slot_credential %+v, want one of the owner %s", request, owner)
					}
					writeBacks = append(writeBacks, queued)
				}
			}
			if len(writeBacks) != 1 {
				t.Fatalf("the end of the owner's retro after the close queued %d slot_credential rows, want one", len(writeBacks))
			}
			before := len(slotCalls(r.rt, owner))
			if err := r.runner.execute(r.ctx, writeBacks[0]); err != nil {
				t.Fatalf("the write-back of the owner's slot = %v", err)
			}
			if got := slotCalls(r.rt, owner)[before:]; len(got) != 1 || got[0] != "WriteSlotCredential" {
				t.Fatalf("the write-back asked the runtime %q of the owner's slot, want one write", got)
			}
			if role, acts, err := ownerActsAs(r.pool, r.records)(r.ctx, owner); err != nil || acts {
				t.Fatalf("the daemon's ActsAs of the owner once its retro ended = %q, %t, %v; want no other role than its own", role, acts, err)
			}
		})
	}
}

// registerPlan writes words as the plan of issue's run, at the issue's generation, registered and
// not started: its task a waiting, each step's agent named as the daemon names it.
func (r *retroOutboxRig) registerPlan(issue record.Issue, words ...string) {
	r.t.Helper()
	v := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: "plan-artifact-next", Source: record.PlanSourceOwner,
		GivenBy: mustClaimToken(r.t, issue.Key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
	task := record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Test the widget.", State: record.TaskWaiting}
	builtin := planwords.BuiltinRoles()
	steps := make([]record.PlanStep, 0, len(words))
	for i, word := range words {
		steps = append(steps, record.PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: i + 1, Role: word,
			Type: builtin[word].Type})
	}
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		r.t.Fatalf("register the plan %q of %s: %v", words, issue.Key, err)
	}
}
