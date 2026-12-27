package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
		r.seed(goalRootA, phase.Admitted, "todo")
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
			r.seed(goalRootA, phase.Admitted, "todo")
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
		t.Run("next change resets the cadence", func(t *testing.T) {
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			r.merge(goalRootA, 42)
			due := r.clock.Now().Add(goalHour)
			r.startNextChange()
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
	})

	t.Run("design opening, through checks close", func(t *testing.T) {
		r := newGoalTimerRig(t, "", false)
		r.seed(goalRootA, phase.Admitted, "todo")
		r.register(goalRootA)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("a full interval with a registered spec and no approval", goalRootA)
		if g := r.goal(goalRootA); g != nil {
			t.Fatalf("a registered spec alone opened a goal: %+v", g)
		}
		r.approve(goalRootA)
		first := r.mustOpen(goalRootA, r.clock.Now().Add(goalHour))
		r.advance(goalHour - time.Microsecond)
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
		r.advance(goalHour)
		r.drain()
		if err := r.onePending(goalRootA, pending); err != nil {
			t.Fatal(err)
		}
		r.wantPublications("the second interval while the first notice waits", goalRootA)

		r.move(goalRootA, "issue.updated", "backlog")
		r.requireEnded(goalRootA)
		r.publisher.waiting = false
		r.advance(2 * goalHour)
		r.drain()
		r.wantPublications("the unknown first publish is recovered in backlog", goalRootA, r.clock.Now())
		r.readmit(goalRootA)
		r.wantPublications("return to todo before the design opens again", goalRootA)
		r.openDesign(goalRootA)
		resumedDue := r.clock.Now().Add(goalHour)
		if g := r.mustOpen(goalRootA, resumedDue); g.Opening == first.Opening {
			t.Fatal("the reopened design reused the parked opening")
		}
		r.advance(goalHour)
		r.drain()
		r.wantPublications("one interval after work restarts", goalRootA, resumedDue)

		r.advance(goalHour)
		r.drainDue()
		r.pauseForTwoIntervals()
		r.resume(false)
		r.drain()
		r.wantPublications("project resume does not release the old notice", goalRootA)
		due := r.clock.Now().Add(goalHour)
		reopened := r.mustOpen(goalRootA, due)
		if !reopened.OpenedAt.Equal(r.clock.Now()) {
			t.Fatalf("the project resume did not open a new goal: %+v", reopened)
		}

		r.merge(goalRootA, 42)
		r.tx(func(ctx context.Context, tx pgx.Tx) error {
			slots, err := r.records.Slots(ctx, tx)
			if err == nil && len(slots) != 0 {
				return fmt.Errorf("verifying still holds admission slots: %+v", slots)
			}
			return err
		})
		r.advance(goalHour)
		r.drain()
		r.wantPublications("verifying with no admission slot", goalRootA, due)

		r.startNextChange()
		r.advance(goalHour / 2)
		r.drain()
		r.wantPublications("a next change keeps the old cadence", goalRootA, due.Add(goalHour))
		if g := r.goal(goalRootA); g == nil || g.Opening != reopened.Opening {
			t.Fatalf("the next change rewrote the open goal: %+v, want opening %s", g, reopened.Opening)
		}

		r.merge(goalRootA, 43)
		r.advance(time.Second)
		const verification = "verification-941"
		i := r.issue(goalRootA)
		r.apply(intake.CloseChecksRead{Issue: goalRootA, Generation: i.Generation, ReadAt: r.clock.Now(),
			Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{
				Issue: goalRootA, VerificationArtifactID: verification,
				Checks: []dispatch.CheckBlock{{BlockID: "c-after", ArtifactID: verification, When: dispatch.CheckAfterMerge,
					ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: i.Merge.SHA}},
					PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsYes}}},
			}}})
		if i := r.issue(goalRootA); i.Phase != phase.Done || i.ClosedOnChecksAt == nil {
			t.Fatalf("the passing checks left %s in %s with closed-on-checks %v; close wait: %s", i.Key, i.Phase, i.ClosedOnChecksAt, i.CloseWait)
		}
		r.requireEnded(goalRootA)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("after the close on checks", goalRootA)
	})

	t.Run("a person closes the root", func(t *testing.T) {
		r := newGoalTimerRig(t, "", false)
		r.seed(goalRootB, phase.Admitted, "todo")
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
				t.Fatalf("suspension deleted live leased row %d before its own finish", row.ID)
			}
		}
		r.readmit(goalRootA)
		r.openDesign(goalRootA)
		want := r.clock.Now().Add(goalHour)
		fresh := r.mustOpen(goalRootA, want)
		if fresh.Opening == old.Opening {
			t.Fatal("re-admission did not mint a new opening")
		}
		r.executeLeased(due)
		if g := r.mustOpen(goalRootA, want); g.Opening != fresh.Opening {
			t.Fatalf("the leased timer changed the opening: %+v", g)
		}
		r.executeLeased(notice)
		r.wantPublications("the cancelled leased notice finishes without a new send", goalRootA)
		enqueueOutbox(t, r.pool, r.selectors, mustOutboxRow(t, goalRootA, record.Notice{
			Kind: record.GoalCheckNotice, Role: claim.RoleArchitect, GoalCheck: &record.NoticeGoalCheck{Opening: old.Opening},
		}, r.clock.Now()))
		r.drain()
		r.wantPublications("an old opening without an end marker still sends nothing", goalRootA)
		r.advance(goalHour)
		r.drain()
		r.wantPublications("only the new opening reaches the architect", goalRootA, want)
	})
}

func TestACancelledGoalCheckRecoversOnlyItsUnknownFirstPublish(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"unknown", "unsent", "not-stored", "recorded", "unknown-past-window", "unknown-receipt-timeout"} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			topologies := []string{"backlog-no-claim"}
			if strings.HasPrefix(answer, "unknown") {
				topologies = append(topologies, "reparented", "missing-tree", "missing-root", "missing-issue")
			}
			for _, topology := range topologies {
				t.Run(topology, func(t *testing.T) {
					t.Parallel()
					r := newGoalTimerRig(t, "", false)
					r.seedStarted(goalRootA)
					const artifact = "0c34d00c-61b9-4844-be6c-1ef49e9b2d8f"
					r.tx(func(ctx context.Context, tx pgx.Tx) error {
						return r.records.PutPlan(ctx, tx, record.PlanVersion{Issue: goalRootA, Generation: 1,
							Version: 7, ArtifactID: artifact, Source: record.PlanSourceOwner, GivenAt: r.clock.Now()}, nil, nil)
					})
					r.runner.dispatch = goalPlanDispatch{Client: r.runner.dispatch, artifact: artifact}
					r.advance(goalHour)
					r.drainDue()
					id := r.oneRow(goalRootA, record.OutboxKindNotice)
					listener := &wireListener{}
					if answer == "not-stored" {
						listener.answers = map[int]wireAnswer{1: {status: http.StatusTooManyRequests}}
					}
					server := httptest.NewServer(listener)
					t.Cleanup(server.Close)
					r.runner.notices = notify.New(server.URL, "")
					r.runner.queueWorkerEvent = (&workflowRuntime{records: r.records, dispatchProject: r.cfg.Project, stateRun: stateTestRun}).queueWorkerEvent
					heal := func() {}
					if strings.HasPrefix(answer, "unknown") {
						heal = refuseWorkerNotices(t, r.pool, 0)
					}
					if answer == "recorded" {
						r.runner.failFinish = func(record.OutboxRow) error { return errors.New("finish unavailable") }
					}
					if answer != "unsent" {
						r.drain()
						if _, exists := outboxRowOf(t, r.pool, id); !exists {
							t.Fatal("the first run did not retain the row whose answer cancellation must settle")
						}
					}
					heal()
					before := listener.envelopes()
					r.move(goalRootA, "issue.updated", "backlog")
					r.requireEnded(goalRootA)
					if topology == "reparented" {
						r.seed(goalRootB, phase.Implementing, "in_progress")
					}
					r.tx(func(ctx context.Context, tx pgx.Tx) error {
						var err error
						switch topology {
						case "reparented":
							_, err = tx.Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, goalRootA, goalRootB)
						case "missing-tree":
							_, err = tx.Exec(ctx, `update issues set tree = '' where key = $1`, goalRootA)
						case "missing-root":
							_, err = tx.Exec(ctx, `update issues set tree = $2 where key = $1`, goalRootA, goalRootB)
						case "missing-issue":
							_, err = tx.Exec(ctx, `delete from issues where key = $1`, goalRootA)
						}
						return err
					})
					if answer == "unknown-past-window" {
						r.advance(record.RecoveryWindow + time.Second)
					} else {
						r.advance(outboxLease + time.Second)
					}
					if answer == "unknown-receipt-timeout" {
						listener.mu.Lock()
						listener.receiptTimeoutAt = 2
						listener.mu.Unlock()
					}
					r.configure(0)
					sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
					r.runner.supervisor = sup
					r.runner.notices = notify.New(server.URL, "")
					r.runner.queueWorkerEvent = (&workflowRuntime{records: r.records, dispatchProject: r.cfg.Project, stateRun: stateTestRun}).queueWorkerEvent
					r.drain()
					sent := listener.envelopes()
					if answer == "unknown" || answer == "unknown-receipt-timeout" {
						sameEnvelopeAgain(t, "the cancelled goal check", sent)
						if sent[1].topic != architectTopic(t, goalRootA) {
							t.Fatalf("recovery went to %s, want the original goal architect", sent[1].topic)
						}
					} else if len(sent) != len(before) {
						t.Fatalf("cancelled %s row sent %d requests after %d before cancellation", answer, len(sent), len(before))
					}
					if rows := r.rows(goalRootA, record.OutboxKindNotice); len(rows) != 0 {
						t.Fatalf("cancelled %s goal retained notice rows %v after their own run", answer, rows)
					}
					if answer != "unsent" && (len(before) != 1 || before[0].topic != architectTopic(t, goalRootA)) {
						t.Fatalf("the first goal send = %+v, want one send to its original architect", before)
					}
					notices := eventsOfKind(workerLane(t, r.pool), workerevent.Notice)
					want := 0
					if answer == "unknown" || answer == "recorded" {
						want = 1
					}
					if len(notices) != want {
						t.Fatalf("%s cancellation recorded notices %+v, want %d", answer, notices, want)
					}
					if want == 1 && (notices[0].Notice != string(record.GoalCheckNotice) ||
						notices[0].TextSHA256 != workerevent.TextDigest(sent[0].payload)) {
						t.Fatalf("recorded notice %+v does not name the goal check's original bytes", notices[0])
					}
					if listener.takenCopies(architectTopic(t, goalRootA)) > 1 {
						t.Fatal("the recovery created another logical delivery")
					}
					if calls := append(runtime.CallsOf("Spawn"), runtime.CallsOf("Resume")...); len(calls) != 0 {
						t.Fatalf("answer recovery woke an architect: %+v", calls)
					}
					for _, key := range []string{goalRootA, goalRootB} {
						if _, found := sup.Machine(mustClaimToken(t, key, claim.RoleArchitect)); found {
							t.Fatalf("answer recovery created %s's architect", key)
						}
					}
				})
			}
		})
	}
}

func TestAGoalCheckCancellationAndFirstIntentUseOneOrder(t *testing.T) {
	t.Parallel()
	for _, intentFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("intent-first-%t", intentFirst), func(t *testing.T) {
			t.Parallel()
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			r.advance(goalHour)
			r.drainDue()
			id := r.oneRow(goalRootA, record.OutboxKindNotice)
			var row record.OutboxRow
			r.tx(func(ctx context.Context, tx pgx.Tx) error {
				var ok bool
				var err error
				row, ok, err = r.records.ClaimRow(ctx, tx, id, r.clock.Now(), outboxLease)
				if err == nil && !ok {
					return fmt.Errorf("the goal-check row %d was not claimable", id)
				}
				return err
			})
			payload, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatal(err)
			}
			notice := payload.(record.Notice)
			held := &heldGoalPublish{Store: r.runner.records, intentFirst: intentFirst,
				reached: make(chan struct{}), resume: make(chan struct{})}
			r.runner.records = held
			listener := &wireListener{maybeStored: 1}
			server := httptest.NewServer(listener)
			t.Cleanup(server.Close)
			r.runner.notices = notify.New(server.URL, "")
			pid := floorRunnerBackend(t, r.runner)
			t.Cleanup(held.letGo)
			topic := architectTopic(t, goalRootA)
			published := make(chan error, 1)
			go func() {
				_, err := r.runner.publishTo(r.ctx, row, topic,
					noticeSummary(notice.Kind, row.Issue), notice, notice.PublishKey(row))
				published <- err
			}()
			testwait.Receive(t, "the publish's committed permission boundary", held.reached)
			if intentFirst {
				r.move(goalRootA, "issue.updated", "backlog")
				r.requireEnded(goalRootA)
			}
			var hasIntent bool
			if err := r.pool.QueryRow(r.ctx, `select first_publish is not null from outbox where id = $1`, id).Scan(&hasIntent); err != nil {
				t.Fatal(err)
			}
			if hasIntent != intentFirst || len(listener.envelopes()) != 0 {
				t.Fatalf("before resuming: first intent %t, HTTP sends %+v; want intent %t and no HTTP send",
					hasIntent, listener.envelopes(), intentFirst)
			}
			if intentFirst {
				held.letGo()
			} else {
				cancelling, err := r.pool.BeginTx(pg.WithoutWriteBound(r.ctx), pgx.TxOptions{})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = cancelling.Rollback(context.Background()) }()
				if _, err := r.records.EndGoalCheck(r.ctx, cancelling, goalRootA); err != nil {
					t.Fatal(err)
				}
				held.letGo()
				awaitFloorRunnerLock(t, cancelling, pid, "the first intent to wait on cancellation's logical key", published)
				if err := cancelling.Commit(r.ctx); err != nil {
					t.Fatal(err)
				}
				r.requireEnded(goalRootA)
			}
			err = testwait.Receive(t, "the publish after cancellation", published)
			if !intentFirst {
				if !errors.Is(err, record.ErrNoticeEnded) {
					t.Fatalf("the cancellation-first publish = %v, want its logical end", err)
				}
				if err := r.pool.QueryRow(r.ctx, `select first_publish is not null from outbox where id = $1`, id).Scan(&hasIntent); err != nil {
					t.Fatal(err)
				}
				if hasIntent || len(listener.envelopes()) != 0 {
					t.Fatalf("cancellation-first created an intent %t or sent %+v", hasIntent, listener.envelopes())
				}
				if err := r.runner.finishEndedNotice(r.ctx, row, err); err != nil {
					t.Fatal(err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "503") {
					t.Fatalf("the intent-first publish = %v, want the listener's unknown answer", err)
				}
				if err := r.runner.retry(r.ctx, row, err); err != nil {
					t.Fatal(err)
				}
				r.advance(outboxLease + time.Second)
				r.configure(0)
				r.runner.notices = notify.New(server.URL, "")
				r.runner.queueWorkerEvent = (&workflowRuntime{records: r.records, dispatchProject: r.cfg.Project, stateRun: stateTestRun}).queueWorkerEvent
				r.drain()
				sameEnvelopeAgain(t, "the intent that won before cancellation", listener.envelopes())
				if notices := eventsOfKind(workerLane(t, r.pool), workerevent.Notice); len(notices) != 1 {
					t.Fatalf("recovered intent recorded %+v, want its one role notice", notices)
				}
			}
			if _, exists := outboxRowOf(t, r.pool, id); exists {
				t.Fatal("the cancelled row survived its own lease-checked finish")
			}
		})
	}
}

func TestANoticesFirstIntentRereadsItsLogicalFloor(t *testing.T) {
	t.Parallel()
	r := newGoalTimerRig(t, "", false)
	row := leasedOutboxRow(t, r.pool, r.records, mustOutboxRow(t, goalRootA,
		record.Notice{Kind: "task-stopped", Role: claim.RoleArchitect}, r.clock.Now()))
	held := &heldGoalPublish{Store: r.runner.records, reached: make(chan struct{}), resume: make(chan struct{})}
	r.runner.records = held
	listener := &wireListener{}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	r.runner.notices = notify.New(server.URL, "")
	t.Cleanup(held.letGo)
	topic := architectTopic(t, goalRootA)
	published := make(chan error, 1)
	go func() {
		published <- r.runner.publish(r.ctx, row, topic, "stopped", "original bytes", record.OutboxKey(row.ID))
	}()
	testwait.Receive(t, "the preliminary send gate before the floor changed", held.reached)
	floor := r.clock.Now().Add(time.Hour)
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		if err := record.LockNoticeSend(ctx, tx, row.ID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update outbox set retry_after_at = $2 where id = $1`, row.ID, floor)
		return err
	})
	held.letGo()
	err := testwait.Receive(t, "the send after its floor changed", published)
	var deferred sendDeferred
	if !errors.As(err, &deferred) || !deferred.at.Equal(floor) {
		t.Fatalf("the locked first intent = %v, want a deferral until %s", err, floor)
	}
	var hasIntent bool
	if err := r.pool.QueryRow(r.ctx, `select first_publish is not null from outbox where id = $1`, row.ID).Scan(&hasIntent); err != nil {
		t.Fatal(err)
	}
	if hasIntent || len(listener.envelopes()) != 0 {
		t.Fatalf("a floored first intent was kept %t or sent %+v", hasIntent, listener.envelopes())
	}
	if err := r.runner.retry(r.ctx, row, err); err != nil {
		t.Fatal(err)
	}
	var next time.Time
	if err := r.pool.QueryRow(r.ctx, `select next_at from outbox where id = $1`, row.ID).Scan(&next); err != nil {
		t.Fatal(err)
	}
	if !next.Equal(floor) {
		t.Fatalf("the deferral rescheduled at %s, want the unchanged absolute floor %s", next, floor)
	}
}

type heldGoalPublish struct {
	record.Store
	intentFirst bool
	reach, once sync.Once
	reached     chan struct{}
	resume      chan struct{}
}

func (s *heldGoalPublish) holdOnCommit(ctx context.Context) {
	s.reach.Do(func() {
		pg.OnCommit(ctx, func() {
			close(s.reached)
			<-s.resume
		})
	})
}

func (s *heldGoalPublish) letGo() { s.once.Do(func() { close(s.resume) }) }

func (s *heldGoalPublish) OutboxSendState(ctx context.Context, tx pgx.Tx, id int64, lease string) (record.OutboxSendState, error) {
	state, err := s.Store.OutboxSendState(ctx, tx, id, lease)
	if err == nil && !s.intentFirst {
		s.holdOnCommit(ctx)
	}
	return state, err
}

func (s *heldGoalPublish) KeepFirstPublish(ctx context.Context, tx pgx.Tx, id int64, lease string, first record.FirstPublish, now time.Time) (record.FirstPublish, error) {
	kept, err := s.Store.KeepFirstPublish(ctx, tx, id, lease, first, now)
	if err == nil && s.intentFirst {
		s.holdOnCommit(ctx)
	}
	return kept, err
}

func TestAGoalCheckCancelledDuringItsPlanReadStartsNoSend(t *testing.T) {
	t.Parallel()
	r := newGoalTimerRig(t, "", false)
	r.seedStarted(goalRootA)
	const artifact = "0c34d00c-61b9-4844-be6c-1ef49e9b2d8f"
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPlan(ctx, tx, record.PlanVersion{Issue: goalRootA, Generation: 1,
			Version: 7, ArtifactID: artifact, Source: record.PlanSourceOwner, GivenAt: r.clock.Now()}, nil, nil)
	})
	var cancelled bool
	r.runner.dispatch = goalPlanDispatch{Client: r.runner.dispatch, artifact: artifact, onApproval: func() {
		cancelled = true
		r.move(goalRootA, "issue.updated", "backlog")
	}}
	r.advance(goalHour)
	r.drain()
	if !cancelled {
		t.Fatal("the goal-check notice did not read its plan")
	}
	r.requireEnded(goalRootA)
	r.wantPublications("cancellation while reading the plan starts no send", goalRootA)
	if rows := r.rows(goalRootA, record.OutboxKindNotice); len(rows) != 0 {
		t.Fatalf("cancelled notice rows %v survived their own finish", rows)
	}
}

type goalPlanDispatch struct {
	dispatch.Client
	artifact   string
	onApproval func()
}

func (d goalPlanDispatch) Approval(_ context.Context, id string) (dispatch.Approval, error) {
	if d.onApproval != nil {
		d.onApproval()
	}
	if id != d.artifact {
		return dispatch.Approval{}, fmt.Errorf("unexpected goal plan artifact %q", id)
	}
	return dispatch.Approval{IssueKey: goalRootA, Slug: "corrective-work", LatestVersion: 8}, nil
}

func TestTheGoalCheckIntervalIsTheProjectSetting(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, minutes string
		interval      time.Duration
		ignore        bool
	}{
		{"control: setting ignored", "30", 30 * time.Minute, true},
		{"30 minutes", "30", 30 * time.Minute, false},
		{"default 60 minutes", "", time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGoalTimerRig(t, tc.minutes, false)
			if tc.ignore {
				r.configure(time.Hour)
			}
			r.seedStarted(goalRootA)
			if tc.ignore {
				r.advance(tc.interval)
				r.drain()
				if err := r.checkPublications(goalRootA, r.clock.Now()); err == nil {
					t.Fatal("the cadence check accepted the ignored setting")
				} else {
					t.Log(err)
				}
				r.advance(tc.interval)
				r.drain()
				r.wantPublications("the ignored setting delivers at 60 minutes", goalRootA, r.clock.Now())
				return
			}
			for range 3 {
				r.advance(tc.interval - time.Microsecond)
				r.drain()
				r.wantPublications("before the configured interval elapses", goalRootA)
				r.advance(time.Microsecond)
				r.drain()
				r.wantPublications("at the configured interval", goalRootA, r.clock.Now())
			}
		})
	}
}

func TestADaemonDownForThreeIntervalsSendsOneGoalCheck(t *testing.T) {
	t.Parallel()
	r := newGoalTimerRig(t, "", false)
	r.seedStarted(goalRootA)
	first := r.mustOpen(goalRootA, r.clock.Now().Add(goalHour))
	r.advance(3 * goalHour)
	bootAt := r.clock.Now()
	r.configure(0)
	stop := r.runOutbox()
	r.awaitPublications(1)
	next := bootAt.Add(goalHour)
	testwait.Eventually(t, "the restarted documents lane to arm the next goal check", func() bool {
		return r.timerArmed(next)
	})
	if g := r.mustOpen(goalRootA, next); g.Opening != first.Opening {
		t.Fatalf("restart replaced the opening: %+v", g)
	}
	r.wantPublications("restart catches up once", goalRootA, bootAt)
	r.advance(goalHour - time.Microsecond)
	r.wantPublications("no intervening catch-up", goalRootA)
	r.advance(time.Microsecond)
	r.awaitPublications(2)
	stop()
	r.wantPublications("the next interval after restart", goalRootA, next)
}

func TestAGoalCheckFiresOnTheDaemonsOwnClock(t *testing.T) {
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
			if _, exists := outboxRowOf(t, r.pool, notice); !exists {
				t.Fatalf("suspension deleted notice %d before its own finish", notice)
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
			r.openDesign(goalRootA)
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
	r := &goalTimerRig{t: t, ctx: t.Context(), pool: pool, trees: outboxTreeStore(t, pool), records: record.NewStore(), cfg: cfg, seq: 10}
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

func (r *goalTimerRig) seed(key string, at phase.Phase, status string) {
	r.t.Helper()
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: key, Tree: key, Project: r.cfg.Project, Title: key,
			Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main", HandedOver: true,
			Generation: 1, Rank: key, LastDispatchSeq: 1, Status: status, DispatchStatus: status}, at)
		if err != nil {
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

func (r *goalTimerRig) register(key string) {
	r.t.Helper()
	r.apply(intake.GateRegistered{Issue: key, Step: record.DesignStepSpec, ArtifactID: specOf(key), Version: 1, DispatchVersion: 1})
	if r.designOpened(key) {
		r.t.Fatalf("the registration of %s's spec opened its design with no approval", key)
	}
}

func (r *goalTimerRig) approve(key string) {
	r.t.Helper()
	r.apply(intake.DispatchArtifact{Key: key, ArtifactID: specOf(key), Kind: intake.DispatchArtifactApproved, Version: 1,
		Actor: dispatch.Actor{Kind: "user", ID: "operator"}, Mark: record.EventMark{Seq: r.seq + 1, At: r.clock.Now()}})
	if !r.designOpened(key) {
		r.t.Fatalf("a person's approval of %s's spec did not open its design", key)
	}
}

func (r *goalTimerRig) openDesign(key string) {
	r.t.Helper()
	r.register(key)
	r.approve(key)
}

func (r *goalTimerRig) designOpened(key string) bool {
	r.t.Helper()
	var opened bool
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		gates, err := r.records.GatesOf(ctx, tx, key)
		opened = record.TreeGate{Steps: r.cfg.Gates.Steps(), Rows: gates}.EverOpened()
		return err
	})
	return opened
}

func (r *goalTimerRig) move(key, kind, status string) {
	r.t.Helper()
	i := r.issue(key)
	r.apply(intake.DispatchIssue{Key: key, Type: kind, Seq: r.seq + 1, Status: status, StatusChanged: true,
		Title: i.Title, Rank: i.Rank, ResolvedRepo: liveRepo, HandedOver: true, PersonActor: "operator"})
}

func (r *goalTimerRig) readmit(key string) {
	r.t.Helper()
	old := r.issue(key)
	r.move(key, "issue.updated", "todo")
	i := r.issue(key)
	if i.Phase != phase.Admitted || i.Generation <= old.Generation || r.designOpened(key) {
		r.t.Fatalf("a todo after backlog left %s in %s at generation %d with its design opened %t; want re-admitted after generation %d, its design to open again",
			key, i.Phase, i.Generation, r.designOpened(key), old.Generation)
	}
	if g := r.goal(key); g != nil {
		r.t.Fatalf("re-admission before its design opened again opened %+v", g)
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
	r.apply(intake.PullRequestMerged{Repo: liveRepo, Number: number, HeadSHA: head, Base: "main",
		MergeSHA: fmt.Sprintf("merge-%d", number), MergedAt: r.clock.Now()})
	if i := r.issue(key); i.Phase != phase.Verifying || i.Merge.Number != number {
		r.t.Fatalf("merge #%d left %s in %s at merge %+v, want verifying at that merge", number, key, i.Phase, i.Merge)
	}
}

func (r *goalTimerRig) startNextChange() {
	r.t.Helper()
	r.advance(goalHour / 2)
	before := r.issue(goalRootA)
	r.move(goalRootA, "issue.updated", "todo")
	after := r.issue(goalRootA)
	if before.Phase != phase.Verifying || after.Generation <= before.Generation || !record.OnNextChange(after) || !r.designOpened(goalRootA) {
		r.t.Fatalf("next change did not take %s from verifying into a new generation with its design still opened: before %s, gen %d; after %+v",
			goalRootA, before.Phase, before.Generation, after)
	}
}

func (r *goalTimerRig) pauseForTwoIntervals() {
	r.t.Helper()
	notice := r.oneRow(goalRootA, record.OutboxKindNotice)
	timer := r.oneRow(goalRootA, record.OutboxKindGoalCheckDue)
	if _, err := r.projectPause.service.Pause(r.ctx, pauseOperator, "fixture: provider unavailable"); err != nil {
		r.t.Fatalf("pause the project: %v", err)
	}
	r.advance(2 * goalHour)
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
		if !errors.Is(err, record.ErrNoticeEnded) {
			r.t.Fatalf("execute leased %s row %d: %v", row.Kind, row.ID, err)
		}
		if err := r.runner.finishEndedNotice(r.ctx, row, err); err != nil {
			r.t.Fatalf("finish ended notice %d: %v", row.ID, err)
		}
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
	if rows := r.rows(key, record.OutboxKindGoalCheckDue); len(rows) != 0 {
		r.t.Fatalf("ended goal of %s retained timer rows %v", key, rows)
	}
	for _, id := range r.rows(key, record.OutboxKindNotice) {
		r.tx(func(ctx context.Context, tx pgx.Tx) error {
			state, err := r.records.OutboxSendState(ctx, tx, id, "")
			if err == nil && !state.Ended {
				return fmt.Errorf("ended goal of %s retained live notice row %d", key, id)
			}
			return err
		})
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
}

func (p *goalTimerPublisher) Publish(_ context.Context, topic, _ string, payload any, _ string) (string, error) {
	notice, ok := payload.(record.Notice)
	if kept, isKept := payload.(json.RawMessage); isKept {
		ok = json.Unmarshal(kept, &notice) == nil
	}
	if ok && notice.Kind == record.GoalCheckNotice {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.waiting {
			return "", notify.ErrHolderUnresponsive
		}
		p.sent = append(p.sent, goalTimerPublication{topic: topic, at: p.now(), notice: notice})
	}
	return "ses-goal-architect", nil
}

func (p *goalTimerPublisher) publications() []goalTimerPublication {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.sent)
}

type goalTimerSelectors struct {
	projectRecords
	assumeOpened  string
	ignorePending bool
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

func (s *goalTimerSelectors) GoalCheckNoticePending(ctx context.Context, tx pgx.Tx, key, opening string, except int64) (bool, error) {
	if s.ignorePending {
		return false, nil
	}
	return s.projectRecords.GoalCheckNoticePending(ctx, tx, key, opening, except)
}
