package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

var sjsJoinedAfter = []string{sjsJoined, sjsFinished, sjsRetro, sjsSelfHeld, sjsMerging}

const (
	sjsJoined    = "LEGION-536"
	sjsNoticed   = "LEGION-542"
	sjsLater     = "LEGION-543"
	sjsFinished  = "LEGION-544"
	sjsRetro     = "LEGION-545"
	sjsMerging   = "LEGION-546"
	sjsSelfHeld  = "LEGION-547"
	sjsRetroHeld = "LEGION-548"
)

// TestADelayedRootStopLeavesAMemberThatJoinedItsTreeAfterItRunning is review round 3's same-tree case
// (5): gcParent, the root of its own tree, is stopped in Dispatch by a person's backlog or by the
// removal of its legion label. After that stop committed, sjsJoined is put under gcParent, by a
// reparent or by its creation, and runs in gcParent's tree with a working implementer and an open
// flow run. Only then does the move reach the daemon's issue worker. Dispatch did not notify
// sjsJoined, so the root's leave must leave it as it runs: no stop mark, no stop fence of gcParent,
// its phase, its flow run and its claim kept, and no request that ends its session or suspends it,
// also after the daemon's walk and after the linger the root's leave began expires. gcSibling, a
// running member of the tree before the stop, is the control: the stop marks it and ends its flow
// run and its session. sjsNoticed, another member before the stop, takes the stop from its own
// notice before the root's move arrives, so the root's leave finds its claim standing. It stays
// stopped, and the linger's expiry closes it with gcParent and gcSibling. sjsFinished joins the tree
// after the stop as sjsJoined does, and is done before the expiry, which closes it with the tree.
// sjsLater is created beneath gcParent while the tree lingers: no work of it starts, so the expiry
// ends none.
// sjsRetro and sjsMerging join after the stop as sjsJoined does: sjsRetro's retro is open at the
// deadline and ends after it, and sjsMerging merges on an open pull request. Neither the close that
// follows the last retro nor the hand-over of the tree's unfinished members ends their work.
// sjsSelfHeld joins after the stop too and is then held by a stop of its own, so the close takes it.
// sjsRetroHeld, which the stop marked, is the control of the retro path: it closes once its retro ends.
func TestADelayedRootStopLeavesAMemberThatJoinedItsTreeAfterItRunning(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name    string
		status  string
		labeled bool
		changed string
		cause   record.StopCause
	}{
		{name: "person's backlog", status: "backlog", labeled: true, changed: "status", cause: record.StopBacklog},
		{name: "label removal", status: "in_progress", labeled: false, changed: "labels", cause: record.StopLabelRemoved},
	} {
		for _, created := range []bool{false, true} {
			join := "reparent"
			if created {
				join = "creation"
			}
			t.Run(stop.name+"/"+join, func(t *testing.T) {
				t.Parallel()
				r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
				r.queue.work.dispatch = sjsBoard{r.board}
				r.runningMember(sjsJoined, gcParent, "Y9")
				r.runningMember(sjsNoticed, gcParent, "Y8")
				r.runningMember(sjsFinished, gcParent, "Y6")
				r.runningMember(sjsRetro, gcParent, "Y5")
				r.runningMember(sjsSelfHeld, gcParent, "Y4")
				r.runningMember(sjsRetroHeld, gcParent, "Y3")
				r.mergingMember(sjsMerging, gcParent, "Y2")
				r.board.mu.Lock()
				for _, key := range sjsJoinedAfter {
					r.board.issues[key].parent = ""
				}
				r.board.mu.Unlock()
				for _, key := range []string{gcSibling, sjsJoined, sjsNoticed, sjsFinished, sjsRetro, sjsSelfHeld, sjsRetroHeld, sjsMerging} {
					if _, err := r.pool.Exec(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
						values ('LEGION', $1, now(), 'admission')`, key); err != nil {
						t.Fatalf("open the flow run of %s: %v", key, err)
					}
				}
				r.board.mu.Lock()
				r.board.issues[gcParent].status, r.board.issues[gcParent].labeled = stop.status, stop.labeled
				r.board.mu.Unlock()
				labels := []string{}
				if stop.labeled {
					labels = []string{dispatch.LegionLabel}
				}
				payload := map[string]any{"key": gcParent, "title": gcParent, "status": stop.status, "rank": "T", "labels": labels,
					"resolved_repo": gcRepo, "changed": []string{stop.changed}}
				if !stop.labeled {
					payload["legion_label_change"] = "removed"
				}
				move := r.board.store(gcParent, "issue.updated", gcPerson, payload)
				for _, key := range sjsJoinedAfter {
					if created {
						r.createAfterStop(key, gcParent, false)
					} else {
						r.joinAfterStop(key, gcParent, false)
					}
				}
				r.readAll(r.notices(gcPerson, string(stop.cause), move.Revision, sjsNoticed))
				r.readAll([]intake.IssueHint{move})
				var until time.Time
				for _, stage := range []string{"after the root's stop, which reached the daemon after " + sjsJoined + " joined its tree", "after the daemon's walk",
					"after the linger's expiry", "after the close that follows the last retro"} {
					switch stage {
					case "after the daemon's walk":
						r.walk()
					case "after the close that follows the last retro":
						ended := until.Add(time.Minute)
						r.endRetro(sjsRetro, ended)
						r.endRetro(sjsRetroHeld, ended)
						r.runLingerClose(gcParent, &ended)
						r.requireRunning(stage, sjsRetro)
						r.requireRunning(stage, sjsMerging)
						if removes := r.outbox(sjsRetroHeld)[string(record.OutboxKindWorkspaceRemove)]; removes == 0 {
							t.Errorf("%s: %s, which the stop marked and whose retro ended after the deadline, has no workspace removal; want the close of it", stage, sjsRetroHeld)
						}
					case "after the linger's expiry":
						r.board.put(sjsLater, "in_progress", gcParent, true)
						r.readWithAdmission(r.board.store(sjsLater, "issue.created", gcPerson, map[string]any{"key": sjsLater, "title": sjsLater,
							"status": "in_progress", "rank": "Y7", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "parent": gcParent}))
						if claims, open := r.claimsOf(sjsLater), r.openFlowRuns(sjsLater); claims != 0 || open != 0 {
							t.Errorf("%s: %s, created beneath %s while its tree lingers, holds %d claims and %d open flow runs; want no work started",
								stage, sjsLater, gcParent, claims, open)
						}
						if _, err := r.pool.Exec(t.Context(), `update issues set status = 'done', dispatch_status = 'done' where key = $1`, sjsFinished); err != nil {
							t.Fatalf("finish %s: %v", sjsFinished, err)
						}
						if _, err := r.pool.Exec(t.Context(), `update issues set stopped_by = key where key = $1`, sjsSelfHeld); err != nil {
							t.Fatalf("hold %s by its own stop: %v", sjsSelfHeld, err)
						}
						r.openRetro(sjsRetro)
						r.openRetro(sjsRetroHeld)
						until = r.runLingerClose(gcParent, nil)
						if removes := r.outbox(sjsSelfHeld)[string(record.OutboxKindWorkspaceRemove)]; removes == 0 {
							t.Errorf("%s: %s, which joined the tree after the stop and is held by a stop of its own, has no workspace removal; want the linger's close of it", stage, sjsSelfHeld)
						}
						r.requireRunning(stage, sjsMerging)
						if removes := r.outbox(sjsFinished)[string(record.OutboxKindWorkspaceRemove)]; removes == 0 {
							t.Errorf("%s: %s, which joined the tree after the stop and is done, has no workspace removal; want the linger's close of it", stage, sjsFinished)
						}
						for _, key := range []string{gcParent, gcSibling, sjsNoticed} {
							if removes := r.outbox(key)[string(record.OutboxKindWorkspaceRemove)]; removes == 0 {
								t.Errorf("%s: %s, in the tree when the stop committed, has no workspace removal; want the linger's close of it", stage, key)
							}
						}
						if got := readIssue(t, r.pool, sjsNoticed); got == nil || got.StoppedBy != gcParent {
							t.Errorf("%s: %s, which took the stop from its own notice, stands as %+v; want it stopped by %s", stage, sjsNoticed, got, gcParent)
						}
						if claims, open := r.claimsOf(sjsLater), r.openFlowRuns(sjsLater); claims != 0 || open != 0 {
							t.Errorf("%s: %s holds %d claims and %d open flow runs; want none", stage, sjsLater, claims, open)
						}
						if closes, removes := r.treeCloses(sjsJoined), r.outbox(sjsJoined)[string(record.OutboxKindWorkspaceRemove)]; closes != 0 || removes != 0 {
							t.Errorf("%s: %s, which joined the tree after the stop, has %d tree_close rows and %d workspace removals; want none", stage, sjsJoined, closes, removes)
						}
						if state := r.implementerState(sjsJoined); state != "working" {
							t.Errorf("%s: the implementer claim of %s stands %q, want it working", stage, sjsJoined, state)
						}
					}
					r.requireUntouched(stage, sjsJoined, "")
					if ends := r.sessionEnds(sjsJoined, 0); ends != 0 {
						t.Errorf("%s: %d requests end the session of %s, which joined the tree of %s after its stop; want none", stage, ends, sjsJoined, gcParent)
					}
					if seen, found := r.stopsSeen(sjsJoined)[gcParent]; found {
						t.Errorf("%s: %s holds the stop fence of %s at %d, which joined its tree after the stop; want none", stage, sjsJoined, gcParent, seen.BySeq)
					}
					if open := r.openFlowRuns(sjsJoined); open != 1 {
						t.Errorf("%s: %s has %d open flow runs, want its one run kept", stage, sjsJoined, open)
					}
					if got := readIssue(t, r.pool, gcSibling); got == nil || got.StoppedBy != gcParent {
						t.Errorf("%s: the member %s, in the tree when the stop committed, stands as %+v; want it stopped by %s", stage, gcSibling, got, gcParent)
					}
					if open := r.openFlowRuns(gcSibling); open != 0 {
						t.Errorf("%s: the member %s, in the tree when the stop committed, has %d open flow runs; want its run ended", stage, gcSibling, open)
					}
					if ends := r.sessionEnds(gcSibling, 0); ends == 0 {
						t.Errorf("%s: no request ends the session of %s, in the tree when the stop committed; want its session ended", stage, gcSibling)
					}
				}
			})
		}
	}
}

func TestAParentStopUsesDispatchWhenBothChildrenChangedTrees(t *testing.T) {
	t.Parallel()
	for _, recovered := range []bool{false, true} {
		name := "delivered event"
		if recovered {
			name = "restart without a stop event"
		}
		t.Run(name, func(t *testing.T) {
			r := newGCRig(t, gcLocal, gcShapes[0], gcParent, "")
			r.queue.work.dispatch = sjsBoard{r.board}
			r.runningMember(sjsJoined, gcUnrelated, "Y9")
			r.runningMember(sjsLater, gcParent, "Y8")
			r.runningMember(sjsSelfHeld, gcParent, "Y7")
			var heldRun int64
			if err := r.pool.QueryRow(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
				values ('LEGION', $1, now(), 'admission') returning id`, sjsSelfHeld).Scan(&heldRun); err != nil {
				t.Fatal(err)
			}
			if _, err := r.pool.Exec(t.Context(), `update issues set stopped_by = key where key = $1`, sjsSelfHeld); err != nil {
				t.Fatal(err)
			}
			r.board.reparent(sjsJoined, gcStopped)
			r.board.reparent(sjsLater, gcUnrelated)
			if recovered {
				r.halt()
				r.board.store(gcParent, "comment.created", gcPerson, map[string]any{"body": "Keep the current tree."})
				r.board.setStatus(gcParent, "backlog")
				r.start()
				r.queue.work.dispatch = sjsBoard{r.board}
				r.read(intake.IssueHint{Issue: gcParent, Reload: true})
			} else {
				r.board.setStatus(gcParent, "backlog")
				move := r.board.store(gcParent, "issue.updated", gcPerson, map[string]any{
					"key": gcParent, "title": gcParent, "status": "backlog", "rank": "T",
					"labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"},
				})
				r.read(move)
			}
			if ends := r.sessionEnds(sjsJoined, 0); ends != 1 {
				t.Errorf("end-session requests for the child moved into Dispatch's subtree: got %d, want 1", ends)
			}
			for _, key := range []string{sjsLater, gcUnrelated} {
				if ends := r.sessionEnds(key, 0); ends != 0 {
					t.Errorf("end-session requests for %s outside Dispatch's subtree: got %d, want 0", key, ends)
				}
			}
			var stillOpen bool
			if err := r.pool.QueryRow(t.Context(), `select ended_at is null from flow_runs where id = $1`, heldRun).Scan(&stillOpen); err != nil || !stillOpen {
				t.Errorf("the earlier stop's flow run %d no longer stands open: %v", heldRun, err)
			}
			if held := readIssue(t, r.pool, sjsSelfHeld); held == nil || held.StoppedBy != sjsSelfHeld {
				t.Errorf("the parent replaced %s's earlier stop: %+v", sjsSelfHeld, held)
			}
			if ends := r.sessionEnds(sjsSelfHeld, 0); ends != 0 {
				t.Errorf("end-session requests added by the parent for the previously held child: got %d, want 0", ends)
			}
		})
	}
}

func (r *gcRig) runLingerClose(root string, retrosEnded *time.Time) time.Time {
	r.t.Helper()
	var row record.OutboxRow
	var until time.Time
	if err := r.pool.QueryRow(r.t.Context(), `select o.id, o.kind, o.issue, o.payload, i.linger_until from outbox o join issues i on i.key = o.issue
		where o.issue = $1 and o.kind = $2 order by o.id desc limit 1`, root, string(record.OutboxKindLingerClose)).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &until); err != nil {
		r.t.Fatalf("read the linger close of %s: %v", root, err)
	}
	now := until.Add(time.Minute)
	if retrosEnded != nil {
		var close record.LingerClose
		if err := json.Unmarshal(row.Payload, &close); err != nil {
			r.t.Fatalf("read the linger close of %s: %v", root, err)
		}
		close.RetrosEnded = retrosEnded
		payload, err := json.Marshal(close)
		if err != nil {
			r.t.Fatal(err)
		}
		row.Payload, now = payload, retrosEnded.Add(24*time.Hour)
	}
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Clock: func() time.Time { return now }}, quietLogger(), workflowtest.Core)
	runner := &outbox{log: quietLogger(), pool: r.pool, records: r.records, handlers: []intake.Handler{engine}, engine: engine}
	if err := runner.execute(r.t.Context(), row); err != nil {
		r.t.Fatalf("run the linger close of %s at %s, past its deadline %s: %v", root, now, until, err)
	}
	return until
}

func (r *gcRig) mergingMember(key, tree, rank string) {
	r.t.Helper()
	issue := r.running(key, tree, tree, rank)
	issue.Phase = phase.Merging
	putOutboxIssue(r.t, r.pool, r.records, issue)
	gcClaim(r.t, r.pool, key, tree)
	r.board.put(key, "in_progress", tree, false)
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: gcRepo, Number: 46,
			Branch: "legion/" + key, HeadSHA: "head-" + key, Failing: []string{}, MergeState: record.MergeStateClean})
	}); err != nil {
		r.t.Fatalf("open the pull request of %s: %v", key, err)
	}
}

func (r *gcRig) openRetro(key string) {
	r.t.Helper()
	opened := time.Now()
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, key, 1, gcParent, opened.Add(-time.Hour), false); err != nil {
			return err
		}
		if err := r.records.MarkRetroStarted(ctx, tx, key, 1, opened); err != nil {
			return err
		}
		return r.records.OpenRetroAfterClose(ctx, tx, key, 1, gcParent, opened, mustClaimToken(r.t, key, claim.RoleImplementer), 0)
	}); err != nil {
		r.t.Fatalf("open the retro of %s: %v", key, err)
	}
}

func (r *gcRig) endRetro(key string, ended time.Time) {
	r.t.Helper()
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := r.records.EndRetroAfterClose(ctx, tx, key, 1, ended, record.RetroOutcomePassed, record.RetroEndReport)
		return err
	}); err != nil {
		r.t.Fatalf("end the retro of %s: %v", key, err)
	}
}

func (r *gcRig) requireRunning(stage, key string) {
	r.t.Helper()
	if closes, removes := r.treeCloses(key), r.outbox(key)[string(record.OutboxKindWorkspaceRemove)]; closes != 0 || removes != 0 {
		r.t.Errorf("%s: %s, which joined the tree after the stop, has %d tree_close rows and %d workspace removals; want none", stage, key, closes, removes)
	}
	if open := r.openFlowRuns(key); open != 1 {
		r.t.Errorf("%s: %s has %d open flow runs, want its one run kept", stage, key, open)
	}
	if state := r.implementerState(key); state != "working" {
		r.t.Errorf("%s: the implementer claim of %s stands %q, want it working", stage, key, state)
	}
	var handed int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from handovers where issue = $1`, key).Scan(&handed); err != nil {
		r.t.Fatalf("read the hand-overs of %s: %v", key, err)
	}
	if got := readIssue(r.t, r.pool, key); handed != 0 || got == nil || got.Generation != 1 || got.StoppedBy != "" {
		r.t.Errorf("%s: %s has %d hand-overs and stands as %+v; want none, at generation 1 with no stop", stage, key, handed, got)
	}
}

func (r *gcRig) treeCloses(key string) int {
	r.t.Helper()
	var closes int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'op' = 'tree_close'`,
		key, string(record.OutboxKindSupervise)).Scan(&closes); err != nil {
		r.t.Fatalf("read the tree_close rows of %s: %v", key, err)
	}
	return closes
}

func (r *gcRig) claimsOf(key string) int {
	r.t.Helper()
	var claims int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from claims where issue = $1`, key).Scan(&claims); err != nil {
		r.t.Fatalf("read the claims of %s: %v", key, err)
	}
	return claims
}

func (r *gcRig) implementerState(key string) string {
	r.t.Helper()
	var state string
	if err := r.pool.QueryRow(r.t.Context(), `select state from claims where issue = $1 and role = $2`, key, string(claim.RoleImplementer)).Scan(&state); err != nil {
		r.t.Fatalf("read the implementer claim of %s: %v", key, err)
	}
	return state
}

func (r *gcRig) openFlowRuns(key string) int {
	r.t.Helper()
	var open int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from flow_runs where issue = $1 and ended_at is null`, key).Scan(&open); err != nil {
		r.t.Fatalf("read the open flow runs of %s: %v", key, err)
	}
	return open
}

type sjsBoard struct{ *gcBoard }

func (b sjsBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	issue, err := b.gcBoard.IssueRow(ctx, key)
	issue.Project = "LEGION"
	return issue, err
}

func (b sjsBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	events, err := b.EventsAfter(ctx, key, after)
	if err != nil {
		return dispatch.EventPage{}, err
	}
	page := dispatch.EventPage{Events: events, Last: after}
	for _, raw := range events {
		var head struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			return dispatch.EventPage{}, err
		}
		page.Last = head.Seq
	}
	return page, nil
}
