package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

const (
	goalRootA = "LEGION-941"
	goalRootB = "LEGION-942"
	goalHour  = time.Hour
)

func TestTheGoalCheckFollowsTheRootsLifecycle(t *testing.T) {
	t.Parallel()
	t.Run("selected plan links by its slug", func(t *testing.T) {
		const artifact = "0c34d00c-61b9-4844-be6c-1ef49e9b2d8f"
		const want = "Run the goal check of LEGION-941 with skill://legion-goal-check: spec dispatch://LEGION-941/spec, plan dispatch://LEGION-941/artifact/corrective-work@v7, goal-check document dispatch://LEGION-941/artifact/goal-check-md."
		r := newGoalTimerRig(t, "", false)
		r.seedStarted(goalRootA)
		r.tx(func(ctx context.Context, tx pgx.Tx) error {
			return r.records.PutPlan(ctx, tx, record.PlanVersion{Issue: goalRootA, Generation: 1,
				Version: 7, ArtifactID: artifact, Source: record.PlanSourceOwner, GivenAt: r.clock.Now()}, nil, nil)
		})
		r.runner.dispatch = goalPlanDispatch{Client: r.runner.dispatch, artifact: artifact}
		r.advance(goalHour)
		r.drain()
		r.wantPublications("the selected version and its slug come from different records", goalRootA, r.clock.Now())
		if got := r.publisher.publications()[0].notice.Reason; got != want {
			t.Fatalf("goal-check reason = %q, want %q", got, want)
		}
	})

	t.Run("a plan Dispatch cannot name is linked by its id", func(t *testing.T) {
		const artifact = "0c34d00c-61b9-4844-be6c-1ef49e9b2d8f"
		const want = "Run the goal check of LEGION-941 with skill://legion-goal-check: spec dispatch://LEGION-941/spec, plan `dispatch doc-read --issue LEGION-941 --artifact " + artifact + " --version 7`, goal-check document dispatch://LEGION-941/artifact/goal-check-md."
		r := newGoalTimerRig(t, "", false)
		r.seedStarted(goalRootA)
		r.tx(func(ctx context.Context, tx pgx.Tx) error {
			return r.records.PutPlan(ctx, tx, record.PlanVersion{Issue: goalRootA, Generation: 1,
				Version: 7, ArtifactID: artifact, Source: record.PlanSourceOwner, GivenAt: r.clock.Now()}, nil, nil)
		})
		r.runner.dispatch = goalPlanDispatch{Client: r.runner.dispatch, artifact: "another-document"}
		r.advance(goalHour)
		r.drain()
		r.wantPublications("a failed read of the plan's slug holds no notice", goalRootA, r.clock.Now())
		if got := r.publisher.publications()[0].notice.Reason; got != want {
			t.Fatalf("goal-check reason = %q, want %q", got, want)
		}
	})

	t.Run("design gate off: a registered spec opens no goal", func(t *testing.T) {
		r := newGoalTimerRigWith(t, "gates:\n  design: off\n", false)
		r.seedAdmitted(goalRootA)
		r.apply(intake.GateRegistered{Issue: goalRootA, Step: record.DesignStepSpec, ArtifactID: specOf(goalRootA), Version: 1, DispatchVersion: 1})
		var row record.DesignGate
		r.tx(func(ctx context.Context, tx pgx.Tx) error {
			gates, err := r.records.GatesOf(ctx, tx, goalRootA)
			row = gates[record.DesignStepSpec]
			return err
		})
		if !row.EverOpened || row.ApprovedVersion == nil {
			t.Fatalf("control: the ungated registration left the spec row %+v; want it opened by the registration", row)
		}
		r.advance(goalHour)
		r.drain()
		r.wantPublications("a full interval after a registration no person approved", goalRootA)
		if g := r.goal(goalRootA); g != nil {
			t.Fatalf("a spec no person approved opened a goal: %+v", g)
		}
	})

	t.Run("negative controls", func(t *testing.T) {
		t.Run("opens at the design opening", func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seedAdmitted(goalRootA)
			r.register(goalRootA)
			r.selectors.assumeOpened = goalRootA
			r.apply(intake.ProjectResumed{})
			r.advance(goalHour)
			r.drain()
			r.rejectPrematureWake(goalRootA)
		})
		t.Run("pending notice is ignored", func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			r.publisher.waiting = true
			r.advance(goalHour)
			r.drain()
			first := r.oneRow(goalRootA, record.OutboxKindNotice)
			r.selectors.ignorePending = true
			r.advance(goalHour)
			r.drainDue()
			if err := r.onePending(goalRootA, first); err == nil || len(r.rows(goalRootA, record.OutboxKindNotice)) != 2 {
				t.Fatalf("the no-deduplication control must leave two waiting notices: %v", err)
			} else {
				t.Log(err)
			}
		})
		t.Run("resume keeps the old opening", func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			r.advance(goalHour)
			r.drainDue()
			r.oneRow(goalRootA, record.OutboxKindNotice)
			r.pauseForTwoIntervals()
			r.resume(true)
			r.drain()
			r.rejectPrematureWake(goalRootA)
		})
		t.Run("the merge resets the cadence", func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			due := r.clock.Now().Add(goalHour)
			r.advance(goalHour / 2)
			r.merge(goalRootA, 42)
			reset := r.clock.Now().Add(goalHour)
			r.tx(func(ctx context.Context, tx pgx.Tx) error {
				_, err := r.records.EndGoalCheck(ctx, tx, goalRootA)
				return err
			})
			r.apply(intake.ProjectResumed{})
			r.advance(goalHour / 2)
			r.drain()
			if err := r.checkPublications(goalRootA, due); err == nil {
				t.Fatal("resetting the cadence was not detected at the original deadline")
			} else {
				t.Log(err)
			}
			r.advance(goalHour / 2)
			r.drain()
			r.wantPublications("the reset made the notice half an interval late", goalRootA, reset)
		})
		t.Run("the project's interval is ignored", func(t *testing.T) {
			r := newGoalTimerRig(t, "30", false)
			r.configure(time.Hour)
			r.seedStarted(goalRootA)
			r.advance(30 * time.Minute)
			r.drain()
			if err := r.checkPublications(goalRootA, r.clock.Now()); err == nil {
				t.Fatal("the cadence check accepted the ignored setting")
			} else {
				t.Log(err)
			}
			r.advance(30 * time.Minute)
			r.drain()
			r.wantPublications("the ignored setting delivers at 60 minutes", goalRootA, r.clock.Now())
		})
	})

	// The sequence runs with the project's interval set to 30 minutes and with no value set, the default
	// 60 minutes: every wake, the pause, the backlog return, verifying and the next change keep the
	// configured interval.
	t.Run("design opening, through verified close", func(t *testing.T) {
		for _, setting := range []struct {
			name, minutes string
			interval      time.Duration
		}{
			{"the project's interval set to 30 minutes", "30", 30 * time.Minute},
			{"no interval set, so 60 minutes", "", time.Hour},
		} {
			t.Run(setting.name, func(t *testing.T) { throughVerifiedClose(t, setting.minutes, setting.interval) })
		}
	})

	t.Run("a person closes the root", func(t *testing.T) {
		r := newGoalTimerRig(t, "", false)
		r.seedAdmitted(goalRootB)
		r.openDesign(goalRootB)
		due := r.clock.Now().Add(goalHour)
		r.mustOpen(goalRootB, due)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("one interval after the design opens", goalRootB, due)
		r.move(goalRootB, "issue.closed", "done")
		if i := r.issue(goalRootB); i.Phase != phase.Done {
			t.Fatalf("a person's close left %s in %s, want done", i.Key, i.Phase)
		}
		r.requireEnded(goalRootB)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("after a person closes the root", goalRootB)
	})

	t.Run("a new parent takes a former root", func(t *testing.T) {
		r := newGoalTimerRig(t, "", false)
		r.seedStarted(goalRootA)
		r.seed(goalRootB, phase.Admitted, "todo")
		r.advance(goalHour)
		r.drainDue()
		r.oneRow(goalRootA, record.OutboxKindNotice)
		r.tx(func(ctx context.Context, tx pgx.Tx) error {
			i, err := r.records.Issue(ctx, tx, goalRootA)
			if err != nil {
				return err
			}
			i.Parent, i.Tree = record.ParentOf(goalRootB), goalRootB
			return r.engine.WriteIssue(ctx, tx, *i)
		})
		r.apply(intake.ProjectResumed{})
		i := r.issue(goalRootA)
		if i.Tree != goalRootB || !record.InWorkflow(i) {
			t.Fatalf("the former root must still be in the workflow as a child: %+v", i)
		}
		r.requireEnded(goalRootA)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("the former root has no goal", goalRootA)
	})

	t.Run("leased notice from the old opening", func(t *testing.T) {
		for _, staleRead := range []bool{true, false} {
			name := "opening fence"
			if staleRead {
				name = "control: delivery reads the old opening"
			}
			t.Run(name, func(t *testing.T) {
				r := newGoalTimerRig(t, "", false)
				r.seedStarted(goalRootA)
				old := r.mustOpen(goalRootA, r.clock.Now().Add(goalHour))
				r.drain()
				r.advance(goalHour)
				r.drainDue()
				r.advance(goalHour)
				notice := claimedRow(t, r.runner, r.oneRow(goalRootA, record.OutboxKindNotice))
				due := claimedRow(t, r.runner, r.oneRow(goalRootA, record.OutboxKindGoalCheckDue))
				r.move(goalRootA, "issue.updated", "backlog")
				for _, row := range []record.OutboxRow{notice, due} {
					if _, exists := outboxRowOf(t, r.pool, row.ID); !exists {
						t.Fatalf("suspension deleted live leased row %d; the opening fence would not be exercised", row.ID)
					}
				}
				r.readmit(goalRootA)
				r.requireStarted(goalRootA)
				want := r.clock.Now().Add(goalHour)
				fresh := r.mustOpen(goalRootA, want)
				if fresh.Opening == old.Opening {
					t.Fatal("re-admission did not mint a new opening")
				}
				r.executeLeased(due)
				if g := r.mustOpen(goalRootA, want); g.Opening != fresh.Opening {
					t.Fatalf("the leased timer changed the opening: %+v", g)
				}
				if staleRead {
					r.selectors.deliverOpening = &old
				}
				r.executeLeased(notice)
				r.selectors.deliverOpening = nil
				err := r.checkPublications(goalRootA)
				if staleRead {
					if err == nil || len(r.publisher.publications()) != 1 {
						t.Fatalf("the stale-opening control must deliver the old notice once: %v", err)
					}
					t.Log(err)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				r.advance(goalHour)
				r.drain()
				r.wantPublications("only the new opening reaches the architect", goalRootA, want)
			})
		}
	})
}

// throughVerifiedClose drives root A from its work start through its verified close, with the project's
// goal_check_interval_minutes set to minutes, or unset when minutes is empty. interval is the cadence the
// setting asks for. The test states it and does not read it from the daemon, so a daemon that ignores
// the setting fails at the first goal it opens.
func throughVerifiedClose(t *testing.T, minutes string, interval time.Duration) {
	r := newGoalTimerRig(t, minutes, false)
	r.interval = interval
	r.seedAdmitted(goalRootA)
	r.register(goalRootA)
	r.advance(interval)
	r.drain()
	r.wantPublications("a full interval with a registered spec and no approval", goalRootA)
	if g := r.goal(goalRootA); g != nil {
		t.Fatalf("a registered spec alone opened a goal: %+v", g)
	}
	r.approve(goalRootA)
	first := r.mustOpen(goalRootA, r.clock.Now().Add(interval))
	r.advance(interval - time.Microsecond)
	r.drain()
	r.wantPublications("one microsecond before the first check", goalRootA)
	r.publisher.waiting = true
	r.advance(time.Microsecond)
	r.drain()
	pending := r.oneRow(goalRootA, record.OutboxKindNotice)
	if state := rowStateOf(t, r.pool, pending); state.attempts != 1 {
		t.Fatalf("the first notice was not retried after the listener refused it: %+v", state)
	}
	r.wantPublications("the first notice waits for its recipient", goalRootA)
	r.advance(interval)
	r.drain()
	if err := r.onePending(goalRootA, pending); err != nil {
		t.Fatal(err)
	}
	r.wantPublications("the second interval while the first notice waits", goalRootA)

	r.move(goalRootA, "issue.updated", "backlog")
	r.requireEnded(goalRootA)
	r.publisher.waiting = false
	r.advance(2 * interval)
	r.drain()
	r.wantPublications("two intervals in backlog", goalRootA)
	r.readmit(goalRootA)
	r.requireStarted(goalRootA)
	resumedDue := r.clock.Now().Add(interval)
	r.advance(interval - time.Microsecond)
	r.drain()
	r.wantPublications("one microsecond before the first check after admission restarts the returned root", goalRootA)
	r.advance(time.Microsecond)
	r.drain()
	r.wantPublications("one interval after admission restarts the approved root's work", goalRootA, resumedDue)
	if g := r.mustOpen(goalRootA, resumedDue.Add(interval)); g.Opening == first.Opening {
		t.Fatal("the restarted work reused the parked opening")
	}

	r.advance(interval)
	r.drainDue()
	r.pauseForTwoIntervals()
	r.resume(false)
	r.drain()
	r.wantPublications("project resume does not release the old notice", goalRootA)
	due := r.clock.Now().Add(interval)
	reopened := r.mustOpen(goalRootA, due)
	if !reopened.OpenedAt.Equal(r.clock.Now()) {
		t.Fatalf("the project resume did not open a new goal: %+v", reopened)
	}

	r.advance(interval / 2)
	r.merge(goalRootA, 42)
	r.apply(intake.ControllerTick{})
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		slots, err := r.records.Slots(ctx, tx)
		if err == nil && len(slots) != 0 {
			return fmt.Errorf("verifying still holds admission slots: %+v", slots)
		}
		return err
	})
	r.advance(interval / 2)
	r.drain()
	r.wantPublications("verifying with no admission slot", goalRootA, due)

	r.advance(interval)
	r.drain()
	r.wantPublications("verification keeps the old cadence", goalRootA, due.Add(interval))
	if g := r.goal(goalRootA); g == nil || g.Opening != reopened.Opening {
		t.Fatalf("the merge rewrote the open goal: %+v, want opening %s", g, reopened.Opening)
	}

	// A next change half an interval after that wake: the architect's corrective task starts its
	// attempt while the root verifies. After the rest of the interval, the next wake comes at its
	// original time, and the goal keeps its opening.
	r.advance(interval / 2)
	startNextChangeWhileVerifying(r, goalRootA)
	r.advance(interval / 2)
	r.drain()
	r.wantPublications("the wake after a next change that started mid-interval", goalRootA, due.Add(2*interval))
	if g := r.mustOpen(goalRootA, due.Add(3*interval)); g.Opening != reopened.Opening {
		t.Fatalf("the next change rewrote the open goal: %+v, want opening %s", g, reopened.Opening)
	}

	r.advance(time.Second)
	r.closeVerified(goalRootA)
	r.requireEnded(goalRootA)
	r.advance(interval)
	r.drain()
	r.wantPublications("after Dispatch verifies the close", goalRootA)
}

// An approved root that waits in todo for its first slot has no goal. Admission's start of its work
// opens the goal, and the first check comes one full interval after that start.
func TestTheGoalOpensWhenAdmissionStartsTheRootsWork(t *testing.T) {
	t.Parallel()
	r := newGoalTimerRig(t, "", false)
	r.cfg.AdmissionCap = 1
	r.configure(0)
	r.seedStarted(goalRootA)
	r.move(goalRootA, "issue.updated", "backlog")
	r.requireEnded(goalRootA)
	r.seed(goalRootB, phase.Implementing, "in_progress") // holds the one slot; no approved spec, so no goal
	r.readmit(goalRootA)
	waiting, aSlotted, bSlotted := r.issue(goalRootA), r.slotted(goalRootA), r.slotted(goalRootB)
	if waiting.Status != "todo" || waiting.StoppedBy != "" || waiting.ResumedGoalSpec != specOf(goalRootA) || aSlotted || !bSlotted {
		t.Fatalf("premise: %s must wait in todo, unstopped, with its approved spec kept, for the slot %s holds; got status %q, stopped by %q, kept spec %q, slot held %t, %s slot held %t",
			goalRootA, goalRootB, waiting.Status, waiting.StoppedBy, waiting.ResumedGoalSpec, aSlotted, goalRootB, bSlotted)
	}
	r.advance(goalHour)
	r.drain()
	r.wantPublications("a full interval while the approved root waits in todo for a slot", goalRootA)
	if g := r.goal(goalRootA); g != nil {
		t.Fatalf("the approved root waiting in todo for a slot opened a goal: %+v", g)
	}

	r.move(goalRootB, "issue.updated", "backlog")
	r.apply(intake.ProjectResumed{})
	r.requireStarted(goalRootA)
	started := r.clock.Now()
	r.mustOpen(goalRootA, started.Add(goalHour))
	r.advance(goalHour - time.Microsecond)
	r.drain()
	r.wantPublications("one microsecond before a full interval after admission started the work", goalRootA)
	r.advance(time.Microsecond)
	r.drain()
	r.wantPublications("a full interval after admission started the work", goalRootA, started.Add(goalHour))
}

// goalBothSteps is a deployment that gates the Verification document beside the spec: the tree's design
// gate stays closed until both are approved, while the goal reads the spec alone.
const goalBothSteps = "gates:\n  design: [spec, criteria]\n"

// A new root whose spec a person approves while it waits in todo for its first slot has no goal: no
// work has started. Admission's first start of its work opens the goal, and the first check comes one
// full interval after that start. The root's Verification document still waits for its approval: a root
// whose tree design gate has opened counts as one that ran, and admission does not queue it for a first
// slot (record.QueuedRoot).
//
// The deployment gates both documents on purpose. With the spec alone, its approval opens the tree's
// design gate, record.ran (record/project.go) counts the root as one that ran, and hasQueuedRootPlace
// never gives it a first slot: that order cannot happen in production, so this test does not build it.
// Registering a spec also needs the root architect's grant (gateRegister in api/architect.go). The
// approval comes before the start only here, while the Verification document waits, or through a
// backlog return (TestTheGoalOpensWhenAdmissionStartsTheRootsWork).
func TestARootApprovedBeforeItsFirstAdmissionGetsItsGoalWhenItsWorkStarts(t *testing.T) {
	t.Parallel()
	r := newGoalTimerRigWith(t, goalBothSteps, false)
	r.cfg.AdmissionCap = 1
	r.configure(0)
	r.seed(goalRootA, phase.Implementing, "in_progress") // holds the one slot; no approved spec, so no goal
	r.seedWaiting(goalRootB)
	r.register(goalRootB)
	r.registerVerification(goalRootB)
	r.approve(goalRootB)
	r.requireVerificationWaits(goalRootB)
	waiting, aSlotted, bSlotted := r.issue(goalRootB), r.slotted(goalRootA), r.slotted(goalRootB)
	if waiting.Status != "todo" || waiting.Phase != phase.Admitted || waiting.Generation != 1 || waiting.ResumedGoalSpec != "" ||
		bSlotted || !aSlotted {
		t.Fatalf("premise: %s must wait in todo at its first phase and generation, with no kept spec, for the slot %s holds; got status %q in %s at generation %d, kept spec %q, slot held %t, %s slot held %t",
			goalRootB, goalRootA, waiting.Status, waiting.Phase, waiting.Generation, waiting.ResumedGoalSpec, bSlotted, goalRootA, aSlotted)
	}
	r.advance(goalHour)
	r.drain()
	r.wantPublications("a full interval after the approval of a root whose work has not started", goalRootB)
	if g := r.goal(goalRootB); g != nil {
		t.Fatalf("the approval of a root waiting in todo for its first slot opened a goal: %+v", g)
	}

	r.move(goalRootA, "issue.updated", "backlog")
	r.apply(intake.ProjectResumed{})
	r.requireStarted(goalRootB)
	r.requireVerificationWaits(goalRootB)
	started := r.clock.Now()
	r.mustOpen(goalRootB, started.Add(goalHour))
	r.advance(goalHour - time.Microsecond)
	r.drain()
	r.wantPublications("one microsecond before a full interval after admission first started the work", goalRootB)
	r.advance(time.Microsecond)
	r.drain()
	r.wantPublications("a full interval after admission first started the work", goalRootB, started.Add(goalHour))
}

// The goal reads the spec alone: a started root whose spec a person approves gets its first check one
// full interval after that approval, while its Verification document still waits and holds the tree's
// design gate closed. A backlog return keeps the approved spec for the goal across the cleared gates.
// TestARootApprovedBeforeItsFirstAdmissionGetsItsGoalWhenItsWorkStarts is the approval before the start.
func TestTheGoalOpensOnTheApprovedSpecWhileTheVerificationWaits(t *testing.T) {
	t.Parallel()
	r := newGoalTimerRigWith(t, goalBothSteps, false)
	r.seedAdmitted(goalRootA)
	r.register(goalRootA)
	r.registerVerification(goalRootA)
	r.advance(goalHour / 2)
	r.approve(goalRootA)
	r.requireVerificationWaits(goalRootA)
	due := r.clock.Now().Add(goalHour)
	r.mustOpen(goalRootA, due)
	r.advance(goalHour - time.Microsecond)
	r.drain()
	r.wantPublications("one microsecond before a full interval after the spec's approval", goalRootA)
	r.advance(time.Microsecond)
	r.drain()
	r.wantPublications("a full interval after the spec's approval, the verification still waiting", goalRootA, due)

	r.move(goalRootA, "issue.updated", "backlog")
	r.requireEnded(goalRootA)
	r.readmit(goalRootA)
	if kept := r.issue(goalRootA).ResumedGoalSpec; kept != specOf(goalRootA) {
		t.Fatalf("the backlog return kept spec %q, want %s's approved spec %q", kept, goalRootA, specOf(goalRootA))
	}
	r.requireStarted(goalRootA)
	restarted := r.clock.Now().Add(goalHour)
	r.mustOpen(goalRootA, restarted)
	r.advance(goalHour - time.Microsecond)
	r.drain()
	r.wantPublications("one microsecond before a full interval after admission restarts the work", goalRootA)
	r.advance(time.Microsecond)
	r.drain()
	r.wantPublications("a full interval after admission restarts the work", goalRootA, restarted)
}

// A person may move an approved root that waits in todo for its first slot to in_progress. The status
// write grants no slot and starts no work, so it opens no goal: a goal opened there would send its
// checks to an architect admission has not started, for as long as the root waits.
func TestAPersonsActiveWriteOpensNoGoalBeforeAdmissionStartsTheWork(t *testing.T) {
	t.Parallel()
	r := newGoalTimerRig(t, "", false)
	r.cfg.AdmissionCap = 1
	r.configure(0)
	r.seedStarted(goalRootA)
	r.move(goalRootA, "issue.updated", "backlog")
	r.requireEnded(goalRootA)
	r.seed(goalRootB, phase.Implementing, "in_progress") // holds the one slot; no approved spec, so no goal
	r.readmit(goalRootA)
	r.move(goalRootA, "issue.updated", "in_progress")
	r.drain()
	moved := r.issue(goalRootA)
	if moved.Status != "in_progress" || moved.Phase != phase.Admitted || r.slotted(goalRootA) || moved.ResumedGoalSpec != specOf(goalRootA) {
		t.Fatalf("premise: %s must show the person's in_progress at its first phase with no slot and its approved spec kept; got status %q in %s, slot held %t, kept spec %q",
			goalRootA, moved.Status, moved.Phase, r.slotted(goalRootA), moved.ResumedGoalSpec)
	}
	if g := r.goal(goalRootA); g != nil {
		t.Fatalf("a person's in_progress on a root admission has not started opened a goal: %+v", g)
	}
	r.advance(2 * goalHour)
	r.drain()
	r.wantPublications("two intervals after a person's in_progress on a root admission has not started", goalRootA)
}

// TestTheGoalCheckReopensForAChildsWork is the lifecycle's reopen of a root for its child's work
// (INFRA-3570 R41). The step is BLOCKED, so the check reports it as a skip and runs the rest.
func TestTheGoalCheckReopensForAChildsWork(t *testing.T) {
	t.Skip("BLOCKED on INFRA-3570 R41: the daemon does not recognise Dispatch's own authorized ancestor reopen. " +
		"Dispatch's R41 write is in_progress with a system actor, while decodeTaskIssueLifecycle in " +
		"packages/daemon/internal/intake/task_issue.go sets Resumed only for a person or controller actor and todo, " +
		"and Reopened only for such a resume with a closed_at change, so it fails both conjuncts. Changing that " +
		"predicate alone is not enough: the branch of Admission.applyObservation in packages/daemon/internal/admit/admit.go " +
		"that reopens a root (NeedsTaskRootReopen) also requires todo, and taskIssueQueue.reconcileSnapshot in " +
		"packages/daemon/internal/daemon/task_reconcile.go takes the missed-reopen branch (recoverTaskRootReopen) only for todo. " +
		"The repair is a distinct authorized ancestor reopen that leaves general resume permission unchanged, and it " +
		"is a separate change.")
}

// TestNativeCorrectionKeepsTheGoalCadence replays a next change on main's engine: two snapshots a
// scratch Dispatch gave of one root, before and after the architect's corrective task x started its
// attempt while the root verified (revision 9). The daemon applies the corrective start half an
// interval after a goal-check wake, and the next wake keeps its original time and opening.
func TestNativeCorrectionKeepsTheGoalCadence(t *testing.T) {
	read := func(name string) dispatch.WorkflowSnapshot {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		var snapshot dispatch.WorkflowSnapshot
		if err := json.Unmarshal(raw, &snapshot); err != nil {
			t.Fatal(err)
		}
		if !snapshot.Open || !snapshot.Labeled || snapshot.Status != "in_progress" || snapshot.Parent != nil ||
			snapshot.Issue == "" || snapshot.Project == "" || snapshot.Plan == nil {
			t.Fatalf("%s is not an open managed root with a selected plan: %+v", name, snapshot)
		}
		return snapshot
	}
	before, after := read("goal-check-native-correction-before.json"), read("goal-check-native-correction-after.json")
	if before.Issue != after.Issue || before.Project != after.Project || after.Revision <= before.Revision {
		t.Fatalf("native correction needs two ordered snapshots of the same root: %s/%s:%d, %s/%s:%d",
			before.Project, before.Issue, before.Revision, after.Project, after.Issue, after.Revision)
	}
	correction := typedPlanSlot(t, after, "x")
	if correction.Attempt == "" || correction.Cancelled {
		t.Fatalf("the corrective task has no current attempt: %+v", correction)
	}
	var launch dispatch.WorkflowLaunch
	for _, attempt := range after.Attempts {
		if attempt.ID == correction.Attempt && attempt.TaskKey == correction.Key && attempt.Current &&
			len(attempt.Launches) == 1 {
			launch = attempt.Launches[0]
		}
	}
	if launch.Number != 1 || launch.Session == "" || launch.EndedAt != nil || launch.Retired {
		t.Fatalf("the corrective task has no confirmed live launch while the root verifies: %+v", launch)
	}
	for _, slot := range before.Tasks {
		if slot.Key == correction.Key && slot.Attempt != "" {
			t.Fatalf("the open root had already started its correction in the before snapshot: %+v", slot)
		}
	}
	var merge dispatch.WorkflowPull
	for _, pull := range before.PullRequests {
		if pull.State == "merged" && pull.Protected && pull.Merge != "" {
			merge = pull
			break
		}
	}
	if merge.Merge == "" {
		t.Fatal("the before snapshot had no protected merge to verify")
	}

	r := newGoalTimerRig(t, "", false)
	if p := before.Project; p != r.cfg.Project {
		r.cfg.Projects[p] = r.cfg.Projects[r.cfg.Project]
		r.cfg.Project = p
		r.configure(0)
	}
	key := before.Issue
	r.seedStarted(key)
	// The daemon stood at the captured before snapshot, so its catch-up walk covers the one
	// Dispatch revision that records the corrective launch, as production's would.
	if _, err := r.pool.Exec(r.ctx, `update issues set last_dispatch_seq = $1 where key = $2`, before.Revision, key); err != nil {
		t.Fatalf("stand %s at the captured revision %d: %v", key, before.Revision, err)
	}
	mergingPhase(t, r.pool, key)
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		corrected, err := r.records.CorrectIssueRepository(ctx, tx, key, merge.Repository, merge.Base, merge.Repository, r.clock.Now())
		if err != nil {
			return err
		}
		if !corrected {
			return fmt.Errorf("could not set %s's captured merge repository to %s", key, merge.Repository)
		}
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: key, Repo: merge.Repository, Number: merge.Number, Base: merge.Base,
			Branch: claim.IssueBranch(key), HeadSHA: merge.Head, State: record.PullRequestOpen,
		})
	})
	takeObservedMerge(t, r.pool, r.records, r.engine, key, merge.Repository, merge.Number, merge.Merge, r.clock.Now())
	r.apply(intake.ControllerTick{})
	if stored := r.issue(key); stored.Phase != phase.Verifying || stored.ClosedOnChecksAt != nil {
		t.Fatalf("the corrective work must start during the open verification: %+v", stored)
	}
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		slots, err := r.records.Slots(ctx, tx)
		if err == nil && len(slots) != 0 {
			return fmt.Errorf("the verifying root still holds admission slots: %+v", slots)
		}
		return err
	})
	first := r.clock.Now().Add(goalHour)
	original := r.mustOpen(key, first)
	r.advance(goalHour)
	r.drain()
	r.wantProjectPublications(before.Project, "first deadline while verifying without a slot", key, first)
	r.advance(goalHour / 2)

	client := oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &after}}
	history := &correctionHistory{events: []json.RawMessage{json.RawMessage(fmt.Sprintf(
		`{"id":%d,"issue_key":%q,"seq":%d,"type":"plan.recorded","actor":{"kind":"session","id":%q},"notify":false,"payload":{"key":%q}}`,
		after.Revision, key, after.Revision, launch.Session, key))}}
	w := &workflowRuntime{pool: r.pool, bootStore: openOutboxStore(t, r.pool), records: r.records,
		engine: r.engine, outbox: r.runner, dispatch: history, dispatchProject: after.Project,
		log: quietLogger(), now: r.clock.Now, issueReconcileWake: make(chan struct{}, 1)}
	applied := false
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		if snapshot.Revision != after.Revision || typedPlanSlot(t, snapshot, "x").Attempt != correction.Attempt {
			return fmt.Errorf("the daemon reconciled a snapshot other than the observed corrective launch")
		}
		if err := w.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
			return err
		}
		applied = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.reconcile(r.ctx, intake.IssueHint{Issue: key, Kind: "plan.recorded", Revision: after.Revision}); err != nil {
		t.Fatalf("reconcile the correction's started attempt %s on %s: %v", correction.Attempt, key, err)
	}
	if !applied {
		t.Fatal("the daemon did not apply the started corrective attempt at the mid-interval tick")
	}
	t.Logf("applied real Dispatch revision %d, corrective attempt %s, launch %d at the mid-interval tick", after.Revision, correction.Attempt, launch.Number)
	r.apply(intake.ControllerTick{})
	due := first.Add(goalHour)
	if goal := r.goal(key); goal == nil {
		t.Logf("after the corrective start %s holds no goal check; the original deadline is %s", key, due)
	} else {
		t.Logf("after the corrective start %s's goal check is opening %s due %s; the original deadline is %s (%s off)",
			key, goal.Opening, goal.DueAt, due, goal.DueAt.Sub(due))
	}

	r.advance(goalHour / 2)
	r.drain()
	r.wantProjectPublications(before.Project, "original deadline after the observed native corrective start", key, due)
	if goal := r.mustOpen(key, due.Add(goalHour)); goal.Opening != original.Opening {
		t.Fatalf("the corrective start replaced the original timer opening: %+v before, %+v after", original, goal)
	}
}

// correctionHistory answers the issue worker's catch-up reads with the Dispatch revision between
// the two captured snapshots. Every other board call is eventLogDispatch's.
type correctionHistory struct {
	eventLogDispatch
	events []json.RawMessage
}

func (h *correctionHistory) EventsPage(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
	return storedEventsPage(issue, after, h.events)
}

// startNextChangeWhileVerifying is a next change of key while it verifies: Dispatch records that the
// architect's corrective task x started its attempt with a live launch, and the daemon takes it on
// the production path. The issue queue reconciles the plan.recorded hint and applies the snapshot
// with applyTaskSnapshot, and the next controller pass runs. The snapshot is the one
// TestNativeCorrectionKeepsTheGoalCadence replays, captured from a scratch Dispatch. It is re-keyed
// to key's project, repository and merge, and to the Dispatch revision after key's cursor. Its
// status write keeps the captured place, one revision before the corrective start.
func startNextChangeWhileVerifying(r *goalTimerRig, key string) {
	t := r.t
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "goal-check-native-correction-after.json"))
	if err != nil {
		t.Fatal(err)
	}
	var captured dispatch.WorkflowSnapshot
	if err := json.Unmarshal(raw, &captured); err != nil {
		t.Fatal(err)
	}
	var pull dispatch.WorkflowPull
	for _, p := range captured.PullRequests {
		if p.State == "merged" && p.Protected && p.Merge != "" {
			pull = p
			break
		}
	}
	root := r.issue(key)
	if captured.Repository == nil || pull.Merge == "" || root.Phase != phase.Verifying || !root.Merge.Complete() {
		t.Fatalf("a next change needs the captured protected merge and %s verifying its own: captured %+v, %s in %s at merge %+v",
			key, pull, key, root.Phase, root.Merge)
	}
	// The text re-key names strings alone, each quoted as JSON writes it, so the file's layout does
	// not matter. A pull request number is no quoted string, so it is set on the decoded snapshot
	// below instead, where the file's spacing cannot hide it from the re-key.
	rekeyed := strings.NewReplacer(
		strconv.Quote(captured.Issue), strconv.Quote(key),
		strconv.Quote(captured.Project), strconv.Quote(r.cfg.Project),
		strconv.Quote(*captured.Repository), strconv.Quote(root.Merge.Repo),
		strconv.Quote(pull.Head), strconv.Quote(root.Merge.Head),
		strconv.Quote(pull.Merge), strconv.Quote(root.Merge.SHA),
	).Replace(string(raw))
	for _, old := range []string{captured.Issue, strconv.Quote(captured.Project), strconv.Quote(*captured.Repository), pull.Head, pull.Merge} {
		if strings.Contains(rekeyed, old) {
			t.Fatalf("the snapshot re-keyed to %s still names the captured %s", key, old)
		}
	}
	var snapshot dispatch.WorkflowSnapshot
	if err := json.Unmarshal([]byte(rekeyed), &snapshot); err != nil {
		t.Fatal(err)
	}
	renumbered := 0
	for i := range snapshot.PullRequests {
		if p := &snapshot.PullRequests[i]; p.Repository == root.Merge.Repo && p.Number == pull.Number {
			p.Number = root.Merge.Number
			renumbered++
		}
	}
	for i := range snapshot.Attempts {
		if report := snapshot.Attempts[i].Report; report != nil && report.PullRequest != nil &&
			report.PullRequest.Repository == root.Merge.Repo && report.PullRequest.Number == pull.Number {
			report.PullRequest.Number = root.Merge.Number
			renumbered++
		}
	}
	if renumbered == 0 {
		t.Fatalf("the snapshot re-keyed to %s names the captured pull request #%d nowhere", key, pull.Number)
	}
	if snapshot.People == nil || snapshot.People.Status.Changed == nil {
		t.Fatalf("the captured snapshot names no status write: %+v", snapshot.People)
	}
	shift := root.LastDispatchSeq + 1 - captured.Revision
	snapshot.Revision += shift
	snapshot.People.Status.IssueRevision += shift
	snapshot.People.Status.Changed.Sequence += shift
	if !slices.ContainsFunc(snapshot.PullRequests, func(p dispatch.WorkflowPull) bool {
		return p.State == "merged" && p.Repository == root.Merge.Repo && p.Number == root.Merge.Number &&
			p.Head == root.Merge.Head && p.Merge == root.Merge.SHA && p.Base == root.Merge.Base
	}) {
		t.Fatalf("the re-keyed snapshot shows pulls %+v, want %s's merge %+v", snapshot.PullRequests, key, root.Merge)
	}
	correction := typedPlanSlot(t, snapshot, "x")
	var launch dispatch.WorkflowLaunch
	for _, attempt := range snapshot.Attempts {
		if attempt.ID == correction.Attempt && attempt.TaskKey == correction.Key && attempt.Current && len(attempt.Launches) == 1 {
			launch = attempt.Launches[0]
		}
	}
	if correction.Attempt == "" || correction.Cancelled || launch.Number != 1 || launch.Session == "" || launch.EndedAt != nil || launch.Retired {
		t.Fatalf("the corrective task of %s has no current attempt with a live launch: %+v, launch %+v", key, correction, launch)
	}

	client := oneIssueSnapshots{nativeRecoverySnapshots{snapshot: &snapshot}}
	history := &correctionHistory{events: []json.RawMessage{json.RawMessage(fmt.Sprintf(
		`{"id":%d,"issue_key":%q,"seq":%d,"type":"plan.recorded","actor":{"kind":"session","id":%q},"notify":false,"payload":{"key":%q}}`,
		snapshot.Revision, key, snapshot.Revision, launch.Session, key))}}
	w := &workflowRuntime{pool: r.pool, bootStore: openOutboxStore(t, r.pool), records: r.records,
		engine: r.engine, outbox: r.runner, dispatch: history, dispatchProject: snapshot.Project,
		log: quietLogger(), now: r.clock.Now, issueReconcileWake: make(chan struct{}, 1)}
	applied := false
	queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, read dispatch.WorkflowSnapshot) error {
		if read.Revision != snapshot.Revision || typedPlanSlot(t, read, "x").Attempt != correction.Attempt {
			return fmt.Errorf("the daemon reconciled a snapshot of %s other than the corrective start", key)
		}
		if err := w.applyTaskSnapshot(ctx, read, client, nil); err != nil {
			return err
		}
		applied = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := queue.reconcile(r.ctx, intake.IssueHint{Issue: key, Kind: "plan.recorded", Revision: snapshot.Revision}); err != nil {
		t.Fatalf("reconcile the corrective attempt %s of %s: %v", correction.Attempt, key, err)
	}
	if !applied {
		t.Fatalf("the daemon did not apply the corrective attempt %s of %s", correction.Attempt, key)
	}
	r.apply(intake.ControllerTick{})
	if i := r.issue(key); i.Phase != phase.Verifying {
		t.Fatalf("the corrective start must come while %s verifies, it is in %s", key, i.Phase)
	}
	t.Logf("applied Dispatch revision %d of %s, corrective attempt %s, launch %d", snapshot.Revision, key, correction.Attempt, launch.Number)
}

// wantProjectPublications repeats checkPublications' comparison for a rig configured with a
// captured Dispatch project. The shared architectTopic helper pins the rig's default project,
// so only the expected claim token differs; every other clause is the shared one.
func (r *goalTimerRig) wantProjectPublications(project, when, key string, want ...time.Time) {
	r.t.Helper()
	owner, err := claim.ProjectToken(project)
	if err != nil {
		r.t.Fatalf("%s: the project token of %s: %v", when, project, err)
	}
	token, err := claim.NewToken(owner, key, claim.RoleArchitect)
	if err != nil {
		r.t.Fatalf("%s: the architect claim of %s in project %s: %v", when, key, project, err)
	}
	topic := notify.RoleTopicPrefix + string(token)
	all := r.publisher.publications()
	got := all[r.seen:]
	r.seen = len(all)
	if len(got) != len(want) {
		r.t.Fatalf("%s: %s got %d goal-check publishes (%+v), want %d at %v", when, key, len(got), got, len(want), want)
	}
	for n, sent := range got {
		if sent.topic != topic || !sent.at.Equal(want[n]) || sent.notice.Role != claim.RoleArchitect ||
			sent.notice.GoalCheck == nil || sent.notice.GoalCheck.Opening == "" ||
			!strings.Contains(sent.notice.Reason, "Run the goal check of "+key+" with skill://legion-goal-check: spec dispatch://"+key+"/spec") ||
			!strings.HasSuffix(sent.notice.Reason, "goal-check document dispatch://"+key+"/artifact/goal-check-md.") {
			r.t.Fatalf("%s: goal-check publish %d: %+v, want topic %s at %s with %s's opening and links",
				when, n+1, sent, topic, want[n], key)
		}
	}
}

type goalPlanDispatch struct {
	dispatch.Client
	artifact string
}

func (d goalPlanDispatch) Approval(_ context.Context, id string) (dispatch.Approval, error) {
	if id != d.artifact {
		return dispatch.Approval{}, fmt.Errorf("unexpected goal plan artifact %q", id)
	}
	return dispatch.Approval{IssueKey: goalRootA, Slug: "corrective-work", LatestVersion: 8}, nil
}

func TestADaemonDownForThreeIntervalsSendsOneGoalCheck(t *testing.T) {
	t.Parallel()
	r := newGoalTimerRig(t, "", false)
	r.seedStarted(goalRootA)
	first := r.mustOpen(goalRootA, r.clock.Now().Add(goalHour))
	r.advance(3 * goalHour)
	bootAt := r.clock.Now()
	r.configure(0)
	next := bootAt.Add(goalHour)
	beforeDue := next.Add(-time.Microsecond)
	rearming, release := make(chan struct{}), make(chan struct{})
	r.selectors.beforeGoalTimerArm = func(ctx context.Context, at, now time.Time) {
		if !at.Equal(next) || !now.Equal(beforeDue) {
			return
		}
		close(rearming)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	stop := r.runOutbox()
	r.awaitPublications(1)
	testwait.Eventually(t, "the catch-up notice row to clear", func() bool {
		return len(r.rows(goalRootA, record.OutboxKindNotice)) == 0
	})
	testwait.Eventually(t, "the restarted documents lane to wait for the next goal check", func() bool {
		return r.waitingOnDocumentsTimer(goalRootA, next)
	})
	if g := r.mustOpen(goalRootA, next); g.Opening != first.Opening {
		t.Fatalf("restart replaced the opening: %+v", g)
	}
	r.wantPublications("restart catches up once", goalRootA, bootAt)
	sweepAt := bootAt.Add(r.runner.sweepInterval())
	testwait.Eventually(t, "the restarted outbox to arm its periodic sweep", func() bool {
		return r.timerArmed(sweepAt)
	})
	r.advance(goalHour - time.Microsecond)
	testwait.Receive(t, "the sweep to read the next goal check before it is due", rearming)
	r.wantPublications("no intervening catch-up", goalRootA)
	r.advance(time.Microsecond)
	close(release)
	shifted := false
	testwait.Eventually(t, "the second goal check at the promised deadline", func() bool {
		r.advance(0)
		shifted = r.timerArmed(next.Add(time.Microsecond))
		return shifted || len(r.publisher.publications()) >= 2
	})
	if shifted {
		t.Fatal("the sweep moved the goal check past its promised deadline")
	}
	stop()
	r.wantPublications("the next interval after restart", goalRootA, next)
}

func TestAGoalCheckFiresOnTheDaemonsOwnClock(t *testing.T) {
	// Not parallel: the 15-second wall-clock bound measures the daemon's actual three-second timer.
	r := newGoalTimerRig(t, "0.05", true)
	r.seedStarted(goalRootA)
	g := r.goal(goalRootA)
	if g == nil || g.DueAt.Sub(g.OpenedAt) != 3*time.Second {
		t.Fatalf("the three-second configuration armed %+v", g)
	}
	stop := r.runOutbox()
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the daemon's actual timer to publish the goal check", func() bool {
		return len(r.publisher.publications()) > 0
	})
	stop()
	got := r.publisher.publications()
	if len(got) != 1 || got[0].at.Before(g.DueAt) || got[0].at.Sub(g.OpenedAt) > 15*time.Second {
		t.Fatalf("opened at %s, due at %s, published %+v; want one notice at or after due, within 15s of opening", g.OpenedAt, g.DueAt, got)
	}
	r.wantPublications("real clock across PostgreSQL timestamp precision", goalRootA, got[0].at)
}

func TestASuspensionDropsAGoalCheckRowWhoseLeaseLapsed(t *testing.T) {
	t.Parallel()
	for _, live := range []bool{true, false} {
		name := "expired lease"
		if live {
			name = "control: the same token still has a live lease"
		}
		t.Run(name, func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			r.advance(goalHour)
			r.drainDue()
			notice := r.oneRow(goalRootA, record.OutboxKindNotice)
			r.advance(goalHour)
			due := claimedRow(t, r.runner, r.oneRow(goalRootA, record.OutboxKindGoalCheckDue))
			if !live {
				r.tx(func(ctx context.Context, tx pgx.Tx) error {
					tag, err := tx.Exec(ctx, `update outbox set lease_until = clock_timestamp() - interval '1 second' where id = $1 and lease_token = $2`, due.ID, due.LeaseToken)
					if err == nil && tag.RowsAffected() != 1 {
						return fmt.Errorf("expire lease: row %d no longer has the claimed token", due.ID)
					}
					return err
				})
			}
			r.move(goalRootA, "issue.updated", "backlog")
			if _, exists := outboxRowOf(t, r.pool, notice); exists {
				t.Fatalf("suspension left unleased notice %d in the outbox", notice)
			}
			_, exists := outboxRowOf(t, r.pool, due.ID)
			if live {
				if !exists {
					t.Fatalf("the live lease control failed to leave row %d behind", due.ID)
				}
				t.Logf("the expired-row check rejects retained row %d when its token still has a live lease", due.ID)
				return
			}
			if exists {
				t.Fatalf("expired timer row %d survived suspension with a non-empty lease token", due.ID)
			}
			r.requireEnded(goalRootA)
			r.readmit(goalRootA)
			r.requireStarted(goalRootA)
			at := r.clock.Now().Add(goalHour)
			r.advance(goalHour - time.Microsecond)
			r.drain()
			r.wantPublications("nothing from the expired opening after re-admission", goalRootA)
			r.advance(time.Microsecond)
			r.drain()
			r.wantPublications("the new goal waits a full interval", goalRootA, at)
		})
	}
}

type goalTimerRig struct {
	t            *testing.T
	ctx          context.Context
	pool         *store.Pool
	trees        *store.Store
	records      *record.Postgres
	selectors    *goalTimerSelectors
	cfg          config.Config
	clock        supervise.Clock
	publisher    *goalTimerPublisher
	engine       *workflow.Engine
	runner       *outbox
	projectPause *projectPause
	seq          int64
	seen         int
	// interval is the goal-check cadence the test expects, which a test that sets the project's interval
	// states itself; the rig's helpers wait in whole intervals of it.
	interval time.Duration
}

func newGoalTimerRig(t *testing.T, minutes string, realClock bool) *goalTimerRig {
	t.Helper()
	extra := ""
	if minutes != "" {
		extra = "goal_check_interval_minutes: " + minutes + "\n"
	}
	return newGoalTimerRigWith(t, extra, realClock)
}

func newGoalTimerRigWith(t *testing.T, extra string, realClock bool) *goalTimerRig {
	t.Helper()
	body := strings.Replace(stateGoldenSettingsFile, "  LEGION: {}", "  LEGION: {production_check: off}", 1) + extra
	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path, func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	cfg.AdmissionCap = 4
	cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{}}
	cfg.WorkerWakesPerMinute = 4
	pool := isolatedOutboxPool(t)
	r := &goalTimerRig{t: t, ctx: t.Context(), pool: pool, trees: outboxTreeStore(t, pool), records: record.NewStore(), cfg: cfg, seq: 10,
		interval: goalHour}
	if realClock {
		r.clock = supervise.RealClock{}
	} else {
		var at time.Time
		if err := pool.QueryRow(r.ctx, `select clock_timestamp()`).Scan(&at); err != nil {
			t.Fatalf("read the database's clock: %v", err)
		}
		r.clock = &waveClock{now: at.UTC().Add(time.Hour)}
	}
	r.publisher = &goalTimerPublisher{now: r.clock.Now}
	r.configure(0)
	// Admission gives a slot only under Dispatch's committed delivery rank, as in a running daemon. An
	// order that names no issue ranks every waiting root by its key.
	r.apply(intake.RankOrder{Project: cfg.Project, Revision: 1, Keys: []string{}})
	return r
}

func (r *goalTimerRig) configure(intervalOverride time.Duration) {
	r.t.Helper()
	log := quietLogger()
	sup, _ := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	r.selectors = &goalTimerSelectors{projectRecords: projectRecords{Store: r.records, project: r.cfg.Project, log: log}}
	e := engineConfig(r.cfg, "", nil)
	e.Clock, e.Repositories = r.clock.Now, testRepositories
	if intervalOverride != 0 {
		e.GoalCheckInterval = intervalOverride
	}
	runner := &outbox{pool: r.pool, records: r.selectors, trees: r.trees, supervisor: sup, notices: r.publisher,
		dispatch: &gatePublishDispatch{t: r.t}, project: "legion", dispatchProject: r.cfg.Project, now: r.clock.Now, clock: r.clock,
		log: log, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now,
		runs: func(lane record.OutboxLane) bool { return lane == record.LaneDocuments || lane == record.LaneBoard }}
	r.selectors.wake = runner.wake
	engine, _, handlers := composeWorkflow(r.selectors, r.cfg, e, workflowtest.Core, r.clock.Now, log)
	runner.engine, runner.handlers = engine, handlers
	r.engine, r.runner = engine, runner
	w := &workflowRuntime{pool: r.pool, handlers: handlers}
	a, err := newProjectPause(r.cfg, r.trees, w, r.clock, log, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	a.supervisor = sup
	r.projectPause = a
}

func (r *goalTimerRig) tx(fn func(context.Context, pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(pg.InClass(r.ctx, pg.ClassFacts), r.pool, fn); err != nil {
		r.t.Fatal(err)
	}
}

// seed records a root that already holds a slot, in the given phase and status.
func (r *goalTimerRig) seed(key string, at phase.Phase, status string) {
	r.t.Helper()
	r.seedRoot(key, at, status, true)
}

// seedWaiting records a labelled root that waits in todo for its first slot.
func (r *goalTimerRig) seedWaiting(key string) {
	r.t.Helper()
	r.seedRoot(key, phase.Admitted, "todo", false)
}

// seedAdmitted records a root that waits in todo, then runs an admission pass that starts its work.
func (r *goalTimerRig) seedAdmitted(key string) {
	r.t.Helper()
	r.seedWaiting(key)
	r.apply(intake.ProjectResumed{})
	r.requireStarted(key)
}

func (r *goalTimerRig) seedRoot(key string, at phase.Phase, status string, slotted bool) {
	r.t.Helper()
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: key, Tree: key, Project: r.cfg.Project, Title: key,
			Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main", HandedOver: true,
			Generation: 1, Rank: key, LastDispatchSeq: 1, Status: status, DispatchStatus: status}, at)
		if err != nil || !slotted {
			return err
		}
		slots, err := r.records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		if err := r.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: len(slots), AdmittedAt: r.clock.Now()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, r.cfg.Project, key)
	})
}

// requireStarted fails unless admission has started key's work: its status left todo and it holds a slot.
func (r *goalTimerRig) requireStarted(key string) {
	r.t.Helper()
	if i, slotted := r.issue(key), r.slotted(key); i.Status != "in_progress" || !slotted {
		r.t.Fatalf("admission did not start %s's work: status %q in %s, slot held %t, stopped by %q; want in_progress with a slot",
			key, i.Status, i.Phase, slotted, i.StoppedBy)
	}
}

func (r *goalTimerRig) slotted(key string) bool {
	r.t.Helper()
	var slots []record.Slot
	r.tx(func(ctx context.Context, tx pgx.Tx) (err error) {
		slots, err = r.records.Slots(ctx, tx)
		return err
	})
	return slices.ContainsFunc(slots, func(s record.Slot) bool { return s.Issue == key })
}

func (r *goalTimerRig) seedStarted(key string) {
	r.t.Helper()
	r.seed(key, phase.Implementing, "in_progress")
	approved := 1
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: specOf(key),
			LatestVersion: 1, ApprovedVersion: &approved, ApprovedMark: record.EventMark{Seq: 2, At: r.clock.Now()}})
	})
	r.apply(intake.ProjectResumed{})
}

func (r *goalTimerRig) issue(key string) record.Issue {
	r.t.Helper()
	i := readIssue(r.t, r.pool, key)
	if i == nil {
		r.t.Fatalf("the fixture did not record %s", key)
	}
	return *i
}

func (r *goalTimerRig) goal(key string) *record.GoalCheck {
	r.t.Helper()
	var goal *record.GoalCheck
	r.tx(func(ctx context.Context, tx pgx.Tx) (err error) {
		goal, err = r.records.GoalCheckOf(ctx, tx, key)
		return err
	})
	return goal
}

func (r *goalTimerRig) mustOpen(key string, due time.Time) record.GoalCheck {
	r.t.Helper()
	g := r.goal(key)
	if g == nil || g.Opening == "" || !g.DueAt.Equal(due) {
		r.t.Fatalf("%s's open goal = %+v, want a goal with its timer due at %s", key, g, due)
	}
	return *g
}

func (r *goalTimerRig) apply(fact intake.Fact) {
	r.t.Helper()
	r.seq++
	result, err := intake.ApplyFact(r.ctx, r.pool, "goal-lifecycle-test", fmt.Sprint(r.seq), fact, r.runner.handlers...)
	if err != nil || result.Refusal != nil || result.Duplicate {
		r.t.Fatalf("apply %T (%+v): %+v, %v", fact, fact, result, err)
	}
	settleOwedPasses(r.t, r.pool, r.runner.handlers...)
}

func specOf(key string) string { return "spec-" + key }

func verificationOf(key string) string { return "verification-" + key }

func (r *goalTimerRig) register(key string) {
	r.t.Helper()
	r.apply(intake.GateRegistered{Issue: key, Step: record.DesignStepSpec, ArtifactID: specOf(key), Version: 1, DispatchVersion: 1})
	if r.specOpened(key) {
		r.t.Fatalf("the registration of %s's spec opened its design gate with no approval", key)
	}
}

func (r *goalTimerRig) approve(key string) {
	r.t.Helper()
	r.apply(intake.DispatchArtifact{Key: key, ArtifactID: specOf(key), Kind: intake.DispatchArtifactApproved, Version: 1,
		Actor: dispatch.Actor{Kind: "user", ID: "operator"}, Mark: record.EventMark{Seq: r.seq + 1, At: r.clock.Now()}})
	if !r.specOpened(key) {
		r.t.Fatalf("a person's approval of %s's spec did not open its design gate", key)
	}
}

func (r *goalTimerRig) openDesign(key string) {
	r.t.Helper()
	r.register(key)
	r.approve(key)
}

// specOpened reads the approval half of key's goal: its spec step's own design gate opened once, as the
// engine reads it, whatever other step the tree gates.
func (r *goalTimerRig) specOpened(key string) bool {
	r.t.Helper()
	var opened bool
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		gates, err := r.records.GatesOf(ctx, tx, key)
		spec, registered := gates[record.DesignStepSpec]
		opened = registered && spec.EverOpened
		return err
	})
	return opened
}

// registerVerification registers key's Verification document on the criteria step, with no approval.
func (r *goalTimerRig) registerVerification(key string) {
	r.t.Helper()
	r.apply(intake.GateRegistered{Issue: key, Step: record.DesignStepCriteria, ArtifactID: verificationOf(key), Version: 1, DispatchVersion: 1})
	r.requireVerificationWaits(key)
}

// requireVerificationWaits fails unless key's Verification document is registered on the criteria step
// and still waits for its approval, so the tree's design gate has never opened.
func (r *goalTimerRig) requireVerificationWaits(key string) {
	r.t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	r.tx(func(ctx context.Context, tx pgx.Tx) (err error) {
		gates, err = r.records.GatesOf(ctx, tx, key)
		return err
	})
	verification, registered := gates[record.DesignStepCriteria]
	treeOpened := record.TreeGate{Steps: r.cfg.Gates.Steps(), Rows: gates}.EverOpened()
	if !registered || verification.ArtifactID != verificationOf(key) || verification.ApprovedVersion != nil || verification.EverOpened || treeOpened {
		r.t.Fatalf("premise: %s's Verification document must be registered and wait for its approval, the tree's design gate never opened; got gates %+v",
			key, gates)
	}
}

func (r *goalTimerRig) move(key, kind, status string) {
	r.t.Helper()
	i := r.issue(key)
	r.apply(asTheIssueWorkerReads(r.t, r.pool, intake.DispatchIssue{Key: key, Type: kind, Seq: r.seq + 1, Status: status,
		Title: i.Title, Rank: i.Rank, ResolvedRepo: liveRepo, HandedOver: true, PersonActor: "operator"}))
}

func (r *goalTimerRig) readmit(key string) {
	r.t.Helper()
	old := r.issue(key)
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		if todo := r.seq + 1; !old.TodoClearsHold(todo) {
			return fmt.Errorf("the todo of %s at %d clears no stop: held by %q at %d", key, todo, old.StoppedBy, old.StopSeq)
		}
		_, err := r.records.ResumeStopped(ctx, tx, key)
		return err
	})
	r.move(key, "issue.updated", "todo")
	i := r.issue(key)
	if i.Phase != phase.Admitted || i.Generation <= old.Generation || r.specOpened(key) {
		r.t.Fatalf("a todo after backlog left %s in %s at generation %d with its spec's design gate opened %t; want re-admitted after generation %d, its spec's design gate to open again",
			key, i.Phase, i.Generation, r.specOpened(key), old.Generation)
	}
}

func (r *goalTimerRig) merge(key string, number int) {
	r.t.Helper()
	mergingPhase(r.t, r.pool, key)
	head := fmt.Sprintf("head-%d", number)
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: key, Repo: liveRepo, Number: number,
			Branch: claim.IssueBranch(key), Base: "main", HeadSHA: head, State: record.PullRequestOpen})
	})
	takeObservedMerge(r.t, r.pool, r.records, r.engine, key, liveRepo, number, fmt.Sprintf("merge-%d", number), r.clock.Now())
	if i := r.issue(key); i.Phase != phase.Verifying || i.Merge.Number != number {
		r.t.Fatalf("merge #%d left %s in %s at merge %+v, want verifying at that merge", number, key, i.Phase, i.Merge)
	}
}

func (r *goalTimerRig) closeVerified(key string) {
	r.t.Helper()
	i := r.issue(key)
	remote := dispatch.Issue{Key: key, Title: i.Title, Rank: i.Rank, Status: i.DispatchStatus,
		LastSeq: r.seq, ResolvedRepo: liveRepo, HandedOver: true}
	r.runner.dispatch = &outboxDispatch{issue: remote}
	var receipt dispatch.CloseRecord
	r.runner.closeState = neverAskedToClose
	r.runner.requestClose = func(_ context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
		if issue != key || request.RequestID == "" || request.ExpectedRevision != remote.LastSeq {
			return dispatch.CloseRecord{}, fmt.Errorf("unexpected verified close of %s: %+v", issue, request)
		}
		receipt = dispatch.CloseRecord{Issue: issue, RequestID: request.RequestID, Outcome: closedOutcome, Revision: remote.LastSeq + 1}
		return receipt, nil
	}
	snapshot := deliveredSnapshot(key, func(snapshot *dispatch.WorkflowSnapshot) {
		snapshot.Status, snapshot.Revision = remote.Status, remote.LastSeq
		pull := &snapshot.PullRequests[0]
		pull.Repository, pull.Number, pull.Base, pull.Head, pull.Merge = i.Merge.Repo, i.Merge.Number, i.Merge.Base, i.Merge.Head, i.Merge.SHA
		checks := &snapshot.Checks[0]
		checks.Repository, checks.Head, checks.Checks[0].ID = pull.Repository, pull.Merge, "c-after"
	})
	// A status write admission queued when it started the work is delivered long before the close in
	// a running daemon, and CloseDelivered asks no close while one waits; deliver it first.
	if drained, _ := r.runner.drain(r.ctx, key, []record.OutboxKind{record.OutboxKindDispatchStatus}); !drained {
		r.t.Fatalf("the status writes of %s before its verified close were not delivered", key)
	}
	w := workflowRuntime{pool: r.pool, records: r.records, engine: r.engine}
	if err := w.closeDelivered(r.ctx, snapshot); err != nil {
		r.t.Fatalf("request the verified close of %s: %v", key, err)
	}
	if drained, _ := r.runner.drain(r.ctx, key, []record.OutboxKind{record.OutboxKindDispatchStatus}); !drained || receipt.Outcome != closedOutcome {
		r.t.Fatalf("the verified close of %s was not delivered: drained %t, receipt %+v", key, drained, receipt)
	}
	if before := r.issue(key); before.Phase != phase.Verifying {
		r.t.Fatalf("%s left verification before the event of its verified close: %s", key, before.Phase)
	}
	r.apply(intake.DispatchIssue{Key: key, Type: "issue.closed", Seq: receipt.Revision, Status: record.DoneStatus,
		StatusChanged: true, DaemonActor: true, Title: remote.Title, Rank: remote.Rank, ResolvedRepo: remote.ResolvedRepo, HandedOver: remote.HandedOver})
	if closed := r.issue(key); closed.Phase != phase.Done || closed.Status != record.DoneStatus || closed.LastDispatchSeq != receipt.Revision {
		r.t.Fatalf("Dispatch's verified close of %s left %+v, want done at revision %d", key, closed, receipt.Revision)
	}
}

func (r *goalTimerRig) pauseForTwoIntervals() {
	r.t.Helper()
	notice := r.oneRow(goalRootA, record.OutboxKindNotice)
	timer := r.oneRow(goalRootA, record.OutboxKindGoalCheckDue)
	if _, err := r.projectPause.service.Pause(r.ctx, pauseOperator, "fixture: provider unavailable"); err != nil {
		r.t.Fatalf("pause the project: %v", err)
	}
	r.advance(2 * r.interval)
	r.drain()
	r.wantPublications("two intervals paused", goalRootA)
	if got := r.oneRow(goalRootA, record.OutboxKindNotice); got != notice {
		r.t.Fatalf("pause replaced notice row %d with %d", notice, got)
	}
	if got := r.oneRow(goalRootA, record.OutboxKindGoalCheckDue); got != timer {
		r.t.Fatalf("pause ran the held timer row %d, leaving %d", timer, got)
	}
}

func (r *goalTimerRig) resume(keepOldOpening bool) {
	r.t.Helper()
	if !keepOldOpening {
		if _, _, err := r.projectPause.service.Resume(r.ctx, pauseOperator); err != nil {
			r.t.Fatalf("resume the project: %v", err)
		}
		return
	}
	resumed, err := r.trees.Resume(r.ctx, store.ResumeRequest{Project: r.cfg.Project, By: pauseOperator, At: r.clock.Now(),
		MarkHeld: func(ctx context.Context, tx pgx.Tx, held store.Pause) error {
			_, err := r.records.MarkPauseHeldRows(ctx, tx, r.cfg.Project, held.ID, r.clock.Now())
			return err
		}})
	if err != nil {
		r.t.Fatalf("resume without invalidating the opening: %v", err)
	}
	r.projectPause.applyResumePass(r.ctx, resumed.Pause, fmt.Sprintf("project-resumed:%s:%d", r.cfg.Project, resumed.Pause.ID))
}

func (r *goalTimerRig) advance(by time.Duration) { r.clock.(*waveClock).advance(by) }

func (r *goalTimerRig) drainDue() {
	r.t.Helper()
	if drained, _ := r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindGoalCheckDue}); !drained {
		r.t.Fatal("the goal timer queue did not drain")
	}
}

func (r *goalTimerRig) drain() {
	r.t.Helper()
	r.drainDue()
	if drained, _ := r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindNotice}); !drained {
		r.t.Fatal("the architect notice queue did not drain")
	}
}

func (r *goalTimerRig) executeLeased(row record.OutboxRow) {
	r.t.Helper()
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		leased, err := r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
		if err == nil && !leased {
			return fmt.Errorf("row %d was removed or lost its lease before delivery", row.ID)
		}
		return err
	})
	if err := r.runner.execute(r.ctx, row); err != nil {
		r.t.Fatalf("execute leased %s row %d: %v", row.Kind, row.ID, err)
	}
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
	if _, exists := outboxRowOf(r.t, r.pool, row.ID); exists {
		r.t.Fatalf("row %d still stands after its executor settled", row.ID)
	}
}

func (r *goalTimerRig) rows(key string, kind record.OutboxKind) []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id from outbox where issue = $1 and kind = $2 and
		(kind <> 'notice' or payload->>'kind' = $3) order by id`, key, string(kind), string(record.GoalCheckNotice))
	if err != nil {
		r.t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatal(err)
	}
	return ids
}

func (r *goalTimerRig) oneRow(key string, kind record.OutboxKind) int64 {
	r.t.Helper()
	if rows := r.rows(key, kind); len(rows) == 1 {
		return rows[0]
	} else {
		r.t.Fatalf("%s goal rows of kind %s = %v, want one", key, kind, rows)
		return 0
	}
}

func (r *goalTimerRig) onePending(key string, first int64) error {
	if rows := r.rows(key, record.OutboxKindNotice); !slices.Equal(rows, []int64{first}) {
		return fmt.Errorf("%s's waiting goal checks = %v, want only the first row %d", key, rows, first)
	}
	return nil
}

func (r *goalTimerRig) requireEnded(key string) {
	r.t.Helper()
	if g := r.goal(key); g != nil {
		r.t.Fatalf("%s's goal should have ended, still open: %+v", key, g)
	}
	for _, kind := range []record.OutboxKind{record.OutboxKindGoalCheckDue, record.OutboxKindNotice} {
		if rows := r.rows(key, kind); len(rows) != 0 {
			r.t.Fatalf("ended goal of %s retained %s rows %v", key, kind, rows)
		}
	}
}

func (r *goalTimerRig) runOutbox() func() {
	r.t.Helper()
	ctx, cancel := context.WithCancel(r.ctx)
	done := make(chan struct{})
	runner := r.runner
	go func() {
		defer close(done)
		runner.Run(ctx)
	}()
	stop := func() { cancel(); <-done }
	r.t.Cleanup(stop)
	return stop
}

func (r *goalTimerRig) timerArmed(at time.Time) bool {
	clock := r.clock.(*waveClock)
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return slices.ContainsFunc(clock.timers, func(timer *waveTimer) bool { return !timer.done && timer.due.Equal(at) })
}

func (r *goalTimerRig) waitingOnDocumentsTimer(issue string, at time.Time) bool {
	r.runner.mu.Lock()
	defer r.runner.mu.Unlock()
	return laneWaitingLocked(r.runner, record.LaneKey{Issue: issue, Lane: record.LaneDocuments}) &&
		r.timerArmed(at)
}

func (r *goalTimerRig) awaitPublications(n int) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%d goal checks to reach the architect", n), func() bool {
		return len(r.publisher.publications()) >= n
	})
}

func (r *goalTimerRig) checkPublications(key string, want ...time.Time) error {
	r.t.Helper()
	all := r.publisher.publications()
	got := all[r.seen:]
	r.seen = len(all)
	if len(got) != len(want) {
		return fmt.Errorf("%s got %d goal-check publishes (%+v), want %d at %v", key, len(got), got, len(want), want)
	}
	topic := architectTopic(r.t, key)
	for n, sent := range got {
		if sent.topic != topic || !sent.at.Equal(want[n]) || sent.notice.Role != claim.RoleArchitect ||
			sent.notice.GoalCheck == nil || sent.notice.GoalCheck.Opening == "" ||
			!strings.Contains(sent.notice.Reason, "Run the goal check of "+key+" with skill://legion-goal-check: spec dispatch://"+key+"/spec") ||
			!strings.HasSuffix(sent.notice.Reason, "goal-check document dispatch://"+key+"/artifact/goal-check-md.") {
			return fmt.Errorf("goal-check publish %d: %+v, want topic %s at %s with %s's opening and links", n+1, sent, topic, want[n], key)
		}
	}
	return nil
}

func (r *goalTimerRig) wantPublications(when, key string, want ...time.Time) {
	r.t.Helper()
	if err := r.checkPublications(key, want...); err != nil {
		r.t.Fatalf("%s: %v", when, err)
	}
}

func (r *goalTimerRig) rejectPrematureWake(key string) {
	r.t.Helper()
	if got := r.publisher.publications(); len(got) != 1 || !got[0].at.Equal(r.clock.Now()) {
		r.t.Fatalf("the control must really publish one premature goal check now, got %+v", got)
	}
	if err := r.checkPublications(key); err == nil {
		r.t.Fatal("the no-wake check accepted a premature goal check")
	} else {
		r.t.Log(err)
	}
}

type goalTimerPublication struct {
	topic  string
	at     time.Time
	notice record.Notice
}

type goalTimerPublisher struct {
	outboxPublisher
	now     func() time.Time
	mu      sync.Mutex
	waiting bool
	sent    []goalTimerPublication
	stalls  []goalTimerPublication
}

func (p *goalTimerPublisher) Publish(_ context.Context, topic, _ string, payload any, _ string) (notify.Published, error) {
	notice, ok := payload.(record.Notice)
	if kept, isKept := payload.(json.RawMessage); isKept {
		ok = json.Unmarshal(kept, &notice) == nil
	}
	if ok && notice.Kind == record.GoalCheckNotice {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.waiting {
			return notify.Published{}, notify.ErrHolderUnresponsive
		}
		p.sent = append(p.sent, goalTimerPublication{topic: topic, at: p.now(), notice: notice})
	}
	if ok && notice.Kind == record.TreeStalledNotice {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.stalls = append(p.stalls, goalTimerPublication{topic: topic, at: p.now(), notice: notice})
	}
	return notify.Published{Holder: "ses-goal-architect"}, nil
}

func (p *goalTimerPublisher) publications() []goalTimerPublication {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

// stalled lists the quiet-tree notices published, in order.
func (p *goalTimerPublisher) stalled() []goalTimerPublication {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.stalls)
}

type goalTimerSelectors struct {
	projectRecords
	assumeOpened       string
	ignorePending      bool
	deliverOpening     *record.GoalCheck
	beforeGoalTimerArm func(context.Context, time.Time, time.Time)
}

func (s *goalTimerSelectors) NextDue(ctx context.Context, tx pgx.Tx, issue string, kinds []record.OutboxKind, now time.Time) (time.Time, bool, error) {
	at, found, err := s.projectRecords.NextDue(ctx, tx, issue, kinds, now)
	if err == nil && found && s.beforeGoalTimerArm != nil && slices.Contains(kinds, record.OutboxKindGoalCheckDue) {
		s.beforeGoalTimerArm(ctx, at, now)
	}
	return at, found, err
}

func (s *goalTimerSelectors) withAssumedOpening(key string, gates map[record.DesignStep]record.DesignGate) map[record.DesignStep]record.DesignGate {
	if key != s.assumeOpened {
		return gates
	}
	opened := maps.Clone(gates)
	if opened == nil {
		opened = map[record.DesignStep]record.DesignGate{}
	}
	spec := opened[record.DesignStepSpec]
	spec.Issue, spec.Step, spec.EverOpened = key, record.DesignStepSpec, true
	opened[record.DesignStepSpec] = spec
	return opened
}

func (s *goalTimerSelectors) GatesOf(ctx context.Context, tx pgx.Tx, key string) (map[record.DesignStep]record.DesignGate, error) {
	gates, err := s.projectRecords.GatesOf(ctx, tx, key)
	return s.withAssumedOpening(key, gates), err
}

func (s *goalTimerSelectors) Gates(ctx context.Context, tx pgx.Tx, keys []string) (map[string]map[record.DesignStep]record.DesignGate, error) {
	gates, err := s.projectRecords.Gates(ctx, tx, keys)
	if err == nil && slices.Contains(keys, s.assumeOpened) {
		gates[s.assumeOpened] = s.withAssumedOpening(s.assumeOpened, gates[s.assumeOpened])
	}
	return gates, err
}

func (s *goalTimerSelectors) GoalCheckNoticePending(ctx context.Context, tx pgx.Tx, key, opening string) (bool, error) {
	if s.ignorePending {
		return false, nil
	}
	return s.projectRecords.GoalCheckNoticePending(ctx, tx, key, opening)
}

func (s *goalTimerSelectors) GoalCheckOf(ctx context.Context, tx pgx.Tx, key string) (*record.GoalCheck, error) {
	if g := s.deliverOpening; g != nil && key == g.Issue {
		return g, nil
	}
	return s.projectRecords.GoalCheckOf(ctx, tx, key)
}
