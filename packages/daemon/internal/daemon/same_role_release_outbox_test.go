package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func sameRoleReleaseRun(t *testing.T, rig oneStartRig, task string, change func(context.Context, pgx.Tx, record.Store, record.Run) error) {
	t.Helper()
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		at := record.StepPlace{Task: task, Kind: record.PlaceStep, Place: 1}
		run, found, err := records.LatestRun(ctx, tx, rig.issue.Key, at)
		if err != nil || !found || run.Mark != record.RunOpen || run.Role != claim.RoleImplementer || run.Ref.Generation() != 1 || run.Claim == "" {
			t.Fatalf("%s has run %+v (found %t, err %v); want its own open generation 1 implementer run", task, run, found, err)
		}
		return change(ctx, tx, records, run)
	}); err != nil {
		t.Fatal(err)
	}
}

func stopSameRoleReleaseRun(t *testing.T, rig oneStartRig, task string) {
	t.Helper()
	sameRoleReleaseRun(t, rig, task, func(ctx context.Context, tx pgx.Tx, records record.Store, run record.Run) error {
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
		return records.StopTask(ctx, tx, run.Ref.Task(), "cancelled after queueing")
	})
}

func sameRoleReleaseStart(t *testing.T, rig oneStartRig, task string, edit func(*record.SuperviseRequest)) entryStartRow {
	t.Helper()
	var token claim.Token
	sameRoleReleaseRun(t, rig, task, func(ctx context.Context, tx pgx.Tx, records record.Store, run record.Run) error {
		start := record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree, Role: run.Role, Claim: run.Claim,
			Generation: run.Ref.Generation(), Phase: phase.Implementing, PlanTask: task, Entry: run.Entry.Entry,
			Task: "Build task " + task + ".", RoundNamed: true}
		if edit != nil {
			edit(&start)
		}
		var err error
		token, err = start.ClaimOf("legion", rig.issue.Key)
		if err != nil {
			return err
		}
		if start.PlanTask == "" {
			row, err := record.NewOutboxRow(rig.issue.Key, start, time.Now())
			if err != nil {
				return err
			}
			return records.Enqueue(ctx, tx, row)
		}
		return workflow.StartOrOwe(ctx, tx, records, rig.issue.Key, start, time.Now())
	})
	var matched []entryStartRow
	for _, row := range roleStartRows(t, rig.pool, rig.issue.Key, claim.RoleImplementer) {
		got, err := row.request.ClaimOf("legion", rig.issue.Key)
		if err != nil {
			t.Fatal(err)
		}
		if got == token {
			matched = append(matched, row)
		}
	}
	if len(matched) != 1 {
		t.Fatalf("queued starts for %s = %+v; want one", token, matched)
	}
	return matched[0]
}

// Force the executor to decide before it records StartedBy. The supervisor's later read must not hide an outbox fault.
func TestOutboxStartCannotBorrowTheLiveSameRoleTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, stale, live              string
		legacy, wrongClaim, staleEntry bool
	}{
		{name: "cancelled a before live b", stale: "a", live: "b"},
		{name: "cancelled b after live a", stale: "b", live: "a"},
		{name: "unnamed legacy start", stale: "a", live: "b", legacy: true},
		{name: "a task with b claim", stale: "a", live: "b", wrongClaim: true},
		{name: "b with an earlier entry", stale: "a", live: "b", staleEntry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOneStartRig(t)
			seedStartFenceTasks(t, rig, 1, claim.RoleImplementer)
			liveToken := mustClaimToken(t, rig.issue.Key, claim.Role("impl-"+tc.live))
			task := tc.stale
			if tc.staleEntry {
				task = tc.live
			}
			stale := sameRoleReleaseStart(t, rig, task, func(start *record.SuperviseRequest) {
				switch {
				case tc.legacy:
					start.PlanTask, start.Claim = "", ""
				case tc.wrongClaim:
					start.Claim = liveToken
				case tc.staleEntry:
					start.Entry--
				}
			})
			stopSameRoleReleaseRun(t, rig, tc.stale)
			issue := readIssue(t, rig.pool, rig.issue.Key)
			if issue.Phase != phase.Implementing || !issue.RunsAt(phase.Implementing, claim.RoleImplementer) {
				t.Fatalf("issue stands at %s with steps %+v; want the sibling's live implementation", issue.Phase, issue.Running)
			}
			if err := rig.runner.execute(t.Context(), stale.row); err != nil {
				t.Fatal(err)
			}
			staleToken, err := stale.request.ClaimOf("legion", rig.issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			if m, found := rig.sup.Machine(staleToken); found {
				t.Errorf("stale start row %d reached claim %s: %+v", stale.row.ID, staleToken, m.Claim())
			}
			if len(rig.rt.CallsOf("Spawn")) != 0 {
				t.Error("a stale outbox row spawned a process")
			}
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().FinishOutbox(ctx, tx, stale.row.ID, "")
			}); err != nil {
				t.Fatal(err)
			}
			live := sameRoleReleaseStart(t, rig, tc.live, nil)
			if err := rig.runner.execute(t.Context(), live.row); err != nil {
				t.Fatal(err)
			}
			entry := int64(3)
			if tc.live == "a" {
				entry = 4
			}
			assertTaskStart(t, rig, liveToken, tc.live, entry)
		})
	}
}

// A retro the close kept running on its entry (record.RunRetro.Entry above 0) decides a start of
// the retro phase on its own record, which names no task (stepStandsIn), so the plan task the start
// names is judged on the run its claim's entry is read on (startEntry). b's implementer runs b's
// step on entry 3 and is that retro's agent: a start of task a on b's claim and entry 3, which the
// retro and the entry alone pass, finishes before StartedBy and reaches no claim. The control is
// b's own start, which reaches the claim with b's task; a start that names no task, an earlier
// writer's, keeps the retro's and the entry's judgement alone and reaches it too.
func TestARetainedRetroStartStandsOnlyForTheTaskOfItsClaimsRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, task string
		reaches    bool
	}{
		{name: "task a on b's claim and entry", task: "a"},
		{name: "control: task b on its own claim and entry", task: "b", reaches: true},
		{name: "an unnamed earlier writer's start", reaches: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newOneStartRig(t)
			seedStartFenceTasks(t, rig, 1, claim.RoleImplementer)
			const entry = 3
			agent := mustClaimToken(t, rig.issue.Key, "impl-b")
			started := time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				if err := records.MarkRunStarted(ctx, tx, rig.issue.Key, 1, rig.issue.Tree, started.Add(-time.Hour), true); err != nil {
					return err
				}
				if err := records.MarkRetroStarted(ctx, tx, rig.issue.Key, 1, started); err != nil {
					return err
				}
				return records.OpenRetroAfterClose(ctx, tx, rig.issue.Key, 1, rig.issue.Tree, started,
					started.Add(workflow.RetroAfterCloseBound), agent, entry)
			}); err != nil {
				t.Fatalf("open the retro of run 1 on b's entry %d: %v", entry, err)
			}
			token := runTaskStart(t, rig, tc.task, claim.RoleImplementer, "impl-b", phase.Retro, entry)
			if token != agent {
				t.Fatalf("the start ran on %s, want the retro's agent %s", token, agent)
			}
			if tc.reaches {
				assertTaskStart(t, rig, token, tc.task, entry)
				return
			}
			if m, found := rig.sup.Machine(token); found {
				t.Errorf("task a's retro start on b's claim and entry %d reached %s: %+v", entry, token, m.Claim())
			}
			if len(rig.rt.CallsOf("Spawn")) != 0 {
				t.Error("task a's retro start on b's claim and entry spawned a process")
			}
		})
	}
}

// Queue while the run is open, then invalidate it before its existing claim registers ready.
// The outbox has already run; only the send-time fence can retire the old pending delivery.
func TestPendingDeliveryCannotBorrowTheLiveSameRoleTask(t *testing.T) {
	t.Parallel()
	guidance := stepGuidanceAfterMarker(t, claim.RoleImplementer, phase.Implementing, 6)
	for _, tc := range []struct {
		name, stale, live string
		reenter           bool
	}{
		{name: "cancelled a before live b", stale: "a", live: "b"},
		{name: "cancelled b after live a", stale: "b", live: "a"},
		{name: "right task but an earlier entry", stale: "a", live: "b", reenter: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newOneStartRig(t)
			seedStartFenceTasks(t, rig, 1, claim.RoleImplementer)
			rig.sup.deps.StepStands = (&workflowRuntime{pool: rig.pool, records: record.NewStore()}).stepStands
			stale := sameRoleReleaseStart(t, rig, tc.stale, nil)
			live := sameRoleReleaseStart(t, rig, tc.live, nil)
			for _, start := range []entryStartRow{stale, live} {
				if err := rig.runner.execute(t.Context(), start.row); err != nil {
					t.Fatal(err)
				}
				assertTaskStart(t, rig, start.request.Claim, start.request.PlanTask, start.request.Entry)
			}
			if tc.reenter {
				sameRoleReleaseRun(t, rig, tc.stale, func(ctx context.Context, tx pgx.Tx, records record.Store, run record.Run) error {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
						return err
					}
					now := time.Now()
					_, err := records.StartRun(ctx, tx, run.Ref.Task(), record.TaskPlace{Kind: record.PlaceStep, Position: 1},
						record.RunStart{Claim: run.Claim, StartedAt: now, Entry: record.RunEntry{Entry: 5, Task: "Replacement a."},
							Record: func(ref record.StepRef) record.StepRecord {
								return record.StepRecord{ID: workflow.StepID(rig.issue.Key, 1, ref.Place(), ref.Starts()), Task: "a", Step: 1,
									Kind: record.PlaceStep, Role: string(run.Role), Agent: string(run.Claim), Generation: 1, StartedAt: &now}
							}})
					return err
				})
			} else {
				stopSameRoleReleaseRun(t, rig, tc.stale)
			}
			for _, start := range []entryStartRow{stale, live} {
				token := start.request.Claim
				m, found := rig.sup.Machine(token)
				if !found || m.Claim().Pending == nil {
					t.Fatalf("%s lost its queued task before the send fence", token)
				}
				pending := *m.Claim().Pending
				task := "Build task " + start.request.PlanTask + "."
				if start.request.Task != task || pending.Task != task {
					t.Fatalf("%s queued %q and holds %q before ready, want the raw task %q in both", token, start.request.Task, pending.Task, task)
				}
				conn := fake.NewConn()
				rig.sup.deps.Conns.(*fake.Conns).Register(token, conn)
				generation := m.Claim().Generation
				session := "ses-" + start.request.PlanTask
				for _, event := range []supervise.Event{
					supervise.StreamHello{Claim: token, Generation: generation},
					supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: "/tmp/" + session + ".jsonl"},
					supervise.RequestReady{Claim: token, Generation: generation, Session: session},
				} {
					if err := m.Handle(t.Context(), event); err != nil {
						t.Fatalf("%s %T: %v", token, event, err)
					}
				}
				if start.request.PlanTask == tc.stale {
					testwait.Eventually(t, "stale delivery to retire or go out", func() bool {
						return m.Claim().Pending == nil || len(conn.Prompts()) != 0
					})
					if sent := conn.Prompts(); len(sent) != 0 {
						t.Errorf("stale %s entry %d was sent to %s: %+v", tc.stale, pending.Entry, token, sent)
					}
					continue
				}
				testwait.Eventually(t, "live sibling's own delivery to be sent", func() bool { return len(conn.Prompts()) != 0 })
				want := task + guidance
				if sent := conn.Prompts(); len(sent) != 1 || sent[0].DeliveryID != pending.ID || sent[0].Message != want {
					t.Errorf("%s received %+v; want only its delivery %s with %q", token, sent, pending.ID, want)
				}
			}
		})
	}
}

func TestOnlyTheRecordedWorkerCanTakeAnOldPhaseRetroDelivery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		foreign, ended, wantSend bool
	}{
		{name: "recorded owner after close", wantSend: true},
		{name: "another claim of the same role", foreign: true},
		{name: "recorded owner after the actual end", ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := retroClosedChild()
			r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), issue})
			r.sup.deps.StepStands = (&workflowRuntime{pool: r.pool, records: r.records}).stepStands
			owner := mustClaimToken(t, issue.Key, claim.RoleImplementer)
			target := owner
			if tc.foreign {
				target = mustClaimToken(t, issue.Key, claim.Role("implementer-2"))
			}
			m := launchedClaimAs(t, r.sup, issue.Tree, issue.Key, claim.RoleImplementer, "ses-retro-test", target)
			run := r.openRetroOnEntry(issue, owner, retroPhaseEntry)
			if tc.ended {
				r.endRetroAfterClose(issue, run, record.RetroOutcomePassed, record.RetroEndReport)
			}
			conn, found := r.sup.deps.Conns.Conn(target)
			if !found {
				t.Fatal("the target claim has no worker stream")
			}
			stream := conn.(*fake.Conn)
			if err := m.Handle(t.Context(), supervise.RequestDeliver{Claim: target, Task: "Finish the recorded retro.",
				Phase: phase.Retro, Generation: run, ID: "outbox:4116", Row: 4116}); err != nil {
				t.Fatal(err)
			}
			m.Wait()
			prompts := stream.Prompts()
			if (tc.wantSend && (len(prompts) != 1 || prompts[0].DeliveryID != "outbox:4116")) || (!tc.wantSend && len(prompts) != 0) {
				t.Fatalf("closed run %d's retro owner %s, target %s, prompts %+v; want one prompt: %t", run, owner, target, prompts, tc.wantSend)
			}
		})
	}
}

// TestAMergeQueueNoticeGoesOnlyWhileTheIssueStandsInMerging runs B's queued merge-queue removal
// through the outbox executor, which judges it by workflow.MergingAt at each attempt. While the
// issue stands in merging the notice reaches the claim of B's merge run, not the role's own claim.
// Once task a works its implementation again and the issue stands in implementing, the notice is
// finished undelivered, though B's merge run is still open: MergingAt reads the issue's phase, as
// main does.
func TestAMergeQueueNoticeGoesOnlyWhileTheIssueStandsInMerging(t *testing.T) {
	t.Parallel()
	rig := newOneStartRig(t)
	seedStartFenceTasks(t, rig, 1, claim.RoleImplementer)
	records, key := record.NewStore(), rig.issue.Key
	worker := mustClaimToken(t, key, claim.Role("merger-b"))
	decoy := mustClaimToken(t, key, claim.RoleMerger)
	m := launchedClaimAs(t, rig.sup, rig.issue.Tree, key, claim.RoleMerger, "ses-b-merger", worker)
	launchedClaimAs(t, rig.sup, rig.issue.Tree, key, claim.RoleMerger, "ses-other-merger", decoy)
	pr := record.PullRequest{Issue: key, Repo: rig.issue.GitHubRepo, Number: 45, HeadSHA: "head-b", Base: "main",
		State: record.PullRequestOpen, Failing: []string{}}
	now := time.Now()
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if pr.Repo == "" {
			pr.Repo = issue.GitHubRepo
		}
		plan, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		version := plan.Version
		version.Version++
		var steps []record.PlanStep
		for i := range plan.Tasks {
			task := &plan.Tasks[i]
			task.PlanVersion = version.Version
			steps = append(steps, plan.Steps[task.Task]...)
			if task.Task == "b" {
				task.Needs = []string{"a"}
				pr.Branch = task.BranchOf(key)
			}
		}
		if err := records.PutPlan(ctx, tx, version, plan.Tasks, steps); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			run, found, err := records.LatestRun(ctx, tx, key, record.StepPlace{Task: id, Kind: record.PlaceStep, Place: 1})
			if err != nil || !found {
				t.Fatalf("find task %s's implementation run: found %t, %v", id, found, err)
			}
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		a, b := storedTaskID(t, tx, records, key, 1, "a"), storedTaskID(t, tx, records, key, 1, "b")
		if err := records.MoveTask(ctx, tx, a, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskDone); err != nil {
			return err
		}
		place := record.TaskPlace{Kind: record.PlaceMerge}
		if err := records.MoveTask(ctx, tx, b, place, record.TaskRunning); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, pr); err != nil {
			return err
		}
		if _, err := records.StartRun(ctx, tx, b, place, record.RunStart{Claim: worker, StartedAt: now,
			PullRequestRead: true, PullRequest: &pr, Entry: record.RunEntry{Entry: 7, Task: "Merge b."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: "b", Kind: record.PlaceMerge,
					Role: string(claim.RoleMerger), Agent: string(worker), Generation: 1, StartedAt: &now}
			}}); err != nil {
			return err
		}
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Merging})
	}); err != nil {
		t.Fatal(err)
	}
	applyFact(t, rig.pool, "outbox", "live-b-merge-queue-read", intake.MergeQueueReadDone{Issue: key, Repo: pr.Repo, Number: pr.Number, Head: pr.HeadSHA}, rig.engine)
	row := record.OutboxRow{Kind: record.OutboxKindMergeQueueRemoval, Issue: key}
	if err := rig.pool.QueryRow(t.Context(), `select id, payload from outbox where issue = $1 and kind = $2`, key, row.Kind).
		Scan(&row.ID, &row.Payload); err != nil {
		t.Fatalf("own open B merge did not produce a removal notice: %v", err)
	}
	publish := func(want bool) func(t *testing.T) {
		return func(t *testing.T) {
			t.Helper()
			publisher := &holderPublisher{}
			publisher.holdBy(func() string { return m.Claim().Session })
			rig.runner.notices = publisher
			if err := rig.runner.execute(t.Context(), row); err != nil {
				t.Error(err)
			}
			wantTopic := notify.RoleTopicPrefix + string(worker)
			attempts, delivered := publisher.snapshot()
			if !want {
				if attempts != 0 || len(delivered) != 0 {
					t.Fatalf("B's queued merge-queue removal made %d publishes %+v while the issue stands in implementing; want none", attempts, delivered)
				}
				return
			}
			if attempts != 1 || len(delivered) != 1 || delivered[0].topic != wantTopic {
				t.Fatalf("B's queued merge-queue removal made %d publishes %+v; want one only to %s, not %s", attempts, delivered, wantTopic, decoy)
			}
		}
	}
	t.Run("the issue stands in merging", publish(true))
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		a := storedTaskID(t, tx, records, key, 1, "a")
		if err := records.MoveTask(ctx, tx, a, place, record.TaskRunning); err != nil {
			return err
		}
		token := mustClaimToken(t, key, claim.Role("impl-a"))
		if _, err := records.StartRun(ctx, tx, a, place, record.RunStart{Claim: token, StartedAt: now, Entry: record.RunEntry{Entry: 5, Task: "Build a again."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: "a", Step: 1, Kind: record.PlaceStep,
					Role: string(claim.RoleImplementer), Agent: string(token), Generation: 1, StartedAt: &now}
			}}); err != nil {
			return err
		}
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Implementing})
	}); err != nil {
		t.Fatal(err)
	}
	t.Run("the issue stands in implementing", publish(false))
}
