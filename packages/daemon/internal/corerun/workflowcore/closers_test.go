package workflowcore_test

import (
	"context"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// closer is the production event that ends an obligation kind the workflow core opens, the daemon
// entry point that applies that event, and a drive of that entry point through the adapter over
// Postgres that answers whether the kind's obligation is still live after it.
type closer struct {
	event, entry string
	liveAfter    func(t *testing.T) int
}

// closers is each obligation kind the workflow core opens (workflow.OpenedKinds), with its closer.
var closers = map[string]closer{
	workflow.ObligationStep: {
		event: "delivered (workflow.NewDelivered)",
		entry: "internal/daemon workflowRuntime.owedTaskDelivered: the runner's Apply under workflowcore.DeliveredKey",
		liveAfter: func(t *testing.T) int {
			r, report := planned(t)
			first := r.apply(report.Key, workflow.NewReport(0, report))
			var owed core.EffectID
			for _, effect := range workflowEffects(first.Effects) {
				if effect.Kind == workflow.EffectOweTask {
					owed = effect.ID
				}
			}
			if live := liveOf(r, workflow.ObligationStep); owed == 0 || live != 1 {
				t.Fatalf("the planner's report owed %d with %d live step obligations, want an owe_task and its one obligation: the row's own premise", owed, live)
			}
			r.apply(workflowcore.DeliveredKey(owed), workflow.NewDelivered(0, owed))
			return liveOf(r, workflow.ObligationStep)
		},
	},
	"start": {
		event: "agent_available (workflow.NewAgentAvailable)",
		entry: "workflowcore.Events.AgentAvailable, the hand-on of each fact of the engine's handlers after its settle's starts (events.go)",
		liveAfter: func(t *testing.T) int {
			r, plannedReport := plannedRig(t)
			implementer := r.load(workflow.Event{}).Tasks[0].Line[1].Claim
			wait := workflow.Owe{Claim: implementer, Role: "implementer", Task: "default", Place: 2, Phase: workflow.Implementing,
				Report: plannedReport, Reason: "its agent works task b"}
			r.carry("busy", func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].Wait = 2, workflow.WaitAgent },
				awaitAgent(r, wait), waitOpens(wait))
			return liveOf(r, "start")
		},
	},
	workflow.ObligationRound: {
		event: "the next reviewer report (workflow.NewReport)",
		entry: "workflowcore.Completion applies the report through the runner",
		liveAfter: func(t *testing.T) int {
			r, completion := reviewingRig(t, nil)
			const first = "handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:pass"
			applyReviewCompletion(r, first, completion(first))
			id := roundEntry(t, r).ID
			liveEpisode := func() int {
				return r.count(`select count(*) from core_live_obligations
					where core = $1 and issue = $2 and kind = $3 and subject = $4 and episode = $5`,
					workflowcore.Name, issueKey, id.Kind, id.Subject, id.Episode)
			}
			if live := liveEpisode(); live != 1 {
				t.Fatalf("the first review report left %d live rows for %+v, want 1", live, id)
			}
			r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 2, Task: "review again", Given: "review again"})
			const again = "handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:2:c3:pass"
			report := completion(again)
			report.Entry = 2
			applyReviewCompletion(r, again, report)
			return liveEpisode()
		},
	},
	"technical_read": {
		event: "work point (workflow.NewWorkPoint)",
		entry: "core_point outbox lane: the runner's DeliverPoint, routed by the composed step",
		liveAfter: func(t *testing.T) int {
			r, id := openedTechnicalRead(t)
			r.clock.Advance(30*time.Minute - time.Millisecond)
			if n, err := r.daemon().Sweep(t.Context()); n != 0 || err != nil {
				t.Fatalf("before the 30-minute bound got %d points, %v; want none", n, err)
			}
			requireTechnicalNotices(t, r, id, 0)
			r.clock.Advance(time.Millisecond)
			if n, err := r.daemon().Sweep(t.Context()); n != 1 || err != nil {
				t.Fatalf("at the 30-minute bound got %d points, %v; want one", n, err)
			}
			requireTechnicalNotices(t, r, id, 1)
			if h := r.holding(id); h.open || len(h.points) != 0 {
				t.Fatalf("the point left its obligation or points: %+v", h)
			}
			row := technicalReviewerRow(t, r)
			if row.Decision.Deferred != (workflow.DeferredStuck{}) {
				t.Fatalf("the point did not clear the persisted wait: %+v", row.Decision.Deferred)
			}
			return liveOf(r, "technical_read")
		},
	},
}

func TestATechnicalReadAnswerCancelsItsWorkPoint(t *testing.T) {
	t.Parallel()
	r, id := openedTechnicalRead(t)
	pr := workflow.PullRequest{State: workflow.PullRequestOpen, Repo: "sjawhar/legion", Number: 42,
		Task: "default", Head: "c3", Mergeability: workflow.MergeabilityMergeable}
	r.apply("merge-state-answer", workflow.NewPullRequest(0, workflow.PullRequestEvent{Task: "default",
		Cause: workflow.CauseMergeState, PullRequest: pr}))
	if h := r.holding(id); h.open || len(h.points) != 0 || len(h.live) != 0 {
		t.Fatalf("the decisive merge-state answer left the wait: %+v", h)
	}
	if d := technicalReviewerRow(t, r).Decision.Deferred; d != (workflow.DeferredStuck{}) {
		t.Fatalf("the decisive merge-state answer left the reviewer's wait: %+v", d)
	}
	r.clock.Advance(30 * time.Minute)
	if n, err := r.daemon().Sweep(t.Context()); n != 0 || err != nil {
		t.Fatalf("after the answer, the point lane applied %d points, %v; want none", n, err)
	}
}

func TestATechnicalReadOutlivesSerialTestingAndRunnerRestart(t *testing.T) {
	t.Parallel()
	r, id := openedTechnicalRead(t)
	// Stage the task's place without starting a worker, whose task-delivery point would share the lane.
	stand := func(at int) {
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			return standTask(ctx, tx, "default", contractStep(at), record.TaskRunning)
		})
		if s := r.load(workflow.Event{}); s.Tasks[0].At != int64(at) {
			t.Fatalf("the fixture did not put the task at place %d: %+v", at, s.Tasks[0])
		}
		if points := payloads[record.CorePoint](r, record.OutboxKindCorePoint); len(points) != 1 ||
			points[0].Obligation != refOf(id) || points[0].Point != string(composed.PointWork) {
			t.Fatalf("at place %d the fixture queued %+v; want only the work point of %+v", at, points, id)
		}
	}
	stand(3)
	r.clock.Advance(30 * time.Minute)
	if n, err := r.daemon().Sweep(t.Context()); n != 1 || err != nil {
		t.Fatalf("the due point in serial testing applied %d points, %v; want one", n, err)
	}
	requireTechnicalNotices(t, r, id, 0)
	got := r.holding(id)
	if !got.open || len(got.points) != 1 || got.points[0].Due != ms(epoch.Add(31*time.Minute)) ||
		got.entry.WorkPoint != ms(epoch.Add(30*time.Minute)) || technicalReviewerRow(t, r).Decision.Deferred.Episode != id.Episode {
		t.Fatalf("serial testing did not keep the original episode and persist its retry: %+v", got)
	}
	stand(4)
	r.clock.Advance(time.Minute)
	if n, err := r.daemon().Sweep(t.Context()); n != 1 || err != nil {
		t.Fatalf("after release and restart, the lane applied %d points, %v; want the retry", n, err)
	}
	requireTechnicalNotices(t, r, id, 1)
	if h := r.holding(id); h.open || len(h.points) != 0 || len(h.live) != 0 {
		t.Fatalf("the retry left the wait open: %+v", h)
	}
}

func TestSettleWithdrawsATechnicalReadWhoseRowWasCleared(t *testing.T) {
	t.Parallel()
	r, id := openedTechnicalRead(t)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update phases set decision = null where issue = $1 and role = 'reviewer'`, issueKey)
		return err
	})
	if d := technicalReviewerRow(t, r).Decision.Deferred; d != (workflow.DeferredStuck{}) || liveOf(r, id.Kind) != 1 {
		t.Fatalf("the fixture did not clear the row while leaving the obligation: %+v", d)
	}
	r.apply("settle-after-entry", workflow.NewSettle(0))
	if h := r.holding(id); h.open || len(h.points) != 0 || len(h.live) != 0 {
		t.Fatalf("settle left the obligation after its phase decision was cleared: %+v", h)
	}
	requireTechnicalNotices(t, r, id, 0)
}

func openedTechnicalRead(t *testing.T) (*rig, composed.ID) {
	t.Helper()
	r, report := reviewingRig(t, &record.PullRequest{
		Number: 42, State: record.PullRequestOpen, HeadSHA: "c3", ConflictingHead: "c3",
		MergeState: record.MergeStateDirty, Mergeability: record.MergeabilityConflicting, CheckedHead: "c3",
		CheckRuns: []record.AttemptRun{{Name: "unit", ID: 1, Head: "c3", Conclusion: record.RunSucceeded}},
	})
	const key = "handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:pass"
	applyReviewCompletion(r, key, report(key))
	select {
	case read := <-r.reads:
		if read.Repo != "sjawhar/legion" || read.Number != 42 {
			t.Fatalf("the report asked for the wrong merge-state read: %+v", read)
		}
	default:
		t.Fatal("the reviewer's completion did not ask for a merge-state read")
	}
	row := technicalReviewerRow(t, r)
	id := composed.ID{Kind: "technical_read", Subject: issueKey + "/default/4/technical-read", Episode: row.Decision.Deferred.Episode}
	if id.Episode == 0 || liveOf(r, id.Kind) != 1 {
		t.Fatalf("the report did not persist one live technical read and its identity: %+v", row.Decision.Deferred)
	}
	h := r.holding(id)
	if !h.open || len(h.points) != 1 || h.points[0].Due != ms(epoch.Add(30*time.Minute)) || h.points[0].Point != "work" {
		t.Fatalf("the technical read did not persist just its 30-minute work point: %+v", h)
	}
	return r, id
}

func technicalReviewerRow(t *testing.T, r *rig) workflow.Row {
	t.Helper()
	for _, row := range r.load(workflow.Event{}).Rows {
		if row.Task == "default" && row.Place == 4 && row.Role == workflow.Reviewer {
			return row
		}
	}
	t.Fatal("the completed reviewer's row did not load back")
	return workflow.Row{}
}

func requireTechnicalNotices(t *testing.T, r *rig, id composed.ID, want int) {
	t.Helper()
	var stuck []record.Notice
	for _, n := range payloads[record.Notice](r, record.OutboxKindNotice) {
		if n.Kind == workflow.NoticeReviewStuck {
			stuck = append(stuck, n)
		}
	}
	if len(stuck) != want {
		t.Fatalf("got %d review-stuck notices, want %d: %+v", len(stuck), want, stuck)
	}
	if want == 1 && (stuck[0].Summary != "the wait for a merge-state answer expired" ||
		stuck[0].Topic != "notifications.role.legion-legion-legion-208-reviewer" || !strings.Contains(stuck[0].Reason, "sjawhar/legion#42")) {
		t.Fatalf("the notice did not name the expired wait of this reviewer: %+v", stuck[0])
	}
	if got := r.acts(id); got != (acts{}) {
		t.Fatalf("the technical read emitted ordinary obligation notices: %+v", got)
	}
}

// liveOf is the count of the issue's live workflow obligations of kind.
func liveOf(r *rig, kind string) int {
	return r.count(`select count(*) from core_live_obligations where core = $1 and issue = $2 and kind = $3`, workflowcore.Name, issueKey, kind)
}

// Match workflow.OpenedKinds and check that each production entry point ends the
// obligation it answers, even if it opens a new episode of that kind.
func TestEveryKindTheCoreOpensHasAProductionCloser(t *testing.T) {
	t.Parallel()
	var rows []string
	for kind := range closers {
		rows = append(rows, kind)
	}
	sort.Strings(rows)
	kinds := slices.Clone(workflow.OpenedKinds)
	sort.Strings(kinds)
	if !slices.Equal(rows, kinds) {
		t.Fatalf("closers has rows for %v, want one for each kind the core opens, %v", rows, kinds)
	}
	for _, kind := range kinds {
		c := closers[kind]
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			if live := c.liveAfter(t); live != 0 {
				t.Fatalf("after %s through %s, %d matching %s obligations remain live, want 0", c.event, c.entry, live, kind)
			}
		})
	}
}
