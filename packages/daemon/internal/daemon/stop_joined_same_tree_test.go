package daemon

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

const sjsJoined = "LEGION-536"

// TestADelayedRootStopLeavesAMemberThatJoinedItsTreeAfterItRunning is review round 3's same-tree case
// (5): gcParent, the root of its own tree, is stopped in Dispatch by a person's backlog or by the
// removal of its legion label. After that stop committed, sjsJoined is put under gcParent, by a
// reparent or by its creation, and runs in gcParent's tree with a working implementer and an open
// flow run. Only then does the move reach the daemon's issue worker. Dispatch did not notify
// sjsJoined, so the root's leave must leave it as it runs: no stop mark, no stop fence of gcParent,
// its phase, its flow run and its claim kept, and no request that ends its session or suspends it,
// also after the daemon's walk. gcSibling, a running member of the tree before the stop, is the
// control: the stop marks it and ends its flow run and its session.
func TestADelayedRootStopLeavesAMemberThatJoinedItsTreeAfterItRunning(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name    string
		status  string
		labeled bool
		changed string
	}{
		{name: "person's backlog", status: "backlog", labeled: true, changed: "status"},
		{name: "label removal", status: "in_progress", labeled: false, changed: "labels"},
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
				r.board.mu.Lock()
				r.board.issues[sjsJoined].parent = ""
				r.board.mu.Unlock()
				for _, key := range []string{gcSibling, sjsJoined} {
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
				if created {
					r.createAfterStop(sjsJoined, gcParent, false)
				} else {
					r.joinAfterStop(sjsJoined, gcParent, false)
				}
				r.readAll([]intake.IssueHint{move})
				for _, stage := range []string{"after the root's stop, which reached the daemon after " + sjsJoined + " joined its tree", "after the daemon's walk"} {
					if stage == "after the daemon's walk" {
						r.walk()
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
