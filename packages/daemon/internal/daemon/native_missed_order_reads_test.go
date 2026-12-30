package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type missedAttemptBoard struct {
	*missedOrderBoard
	closes int
}

func (b *missedAttemptBoard) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (b *missedAttemptBoard) CloseTaskRelease(_ context.Context, issue, task string, asked dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	slot := b.snapshot.Tasks[0]
	if issue != writeChild || task != slot.Key || asked.TeamRun != slot.TeamRun || asked.Attempt != slot.Attempt {
		return dispatch.TaskRelease{}, fmt.Errorf("the release of %s/%s names %+v, not the open attempt %+v", issue, task, asked, slot)
	}
	b.closes++
	closed := time.Now()
	slot.ClosedAt, slot.ReleaseID = &closed, uuid.NewString()
	b.snapshot.Tasks = []dispatch.WorkflowTaskSlot{slot}
	return dispatch.TaskRelease{Task: task, ReleaseID: slot.ReleaseID, ClosedAt: &closed}, nil
}

func (r missedReopenRig) openAttempt() *missedAttemptBoard {
	r.t.Helper()
	board := &missedAttemptBoard{missedOrderBoard: r.orders}
	var team string
	if err := r.w.pool.QueryRow(r.t.Context(), `insert into task_issue_custody (issue) values ($1) returning team_run::text`, writeChild).Scan(&team); err != nil {
		r.t.Fatal(err)
	}
	r.served.Tasks = []dispatch.WorkflowTaskSlot{{ID: "slot-build", Key: "build", Role: "implementer", TeamRun: team, Attempt: uuid.NewString()}}
	r.w.bootStore, r.w.dispatch, r.queue.client = openOutboxStore(r.t, r.w.pool), board, board
	r.queue.apply = func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		if snapshot.Issue != writeChild {
			return nil
		}
		return r.w.applyTaskSnapshot(ctx, snapshot, nil, nil)
	}
	return board
}

func (r missedReopenRig) settled() string {
	r.t.Helper()
	r.finishWork()
	issue := readIssue(r.t, r.w.pool, writeChild)
	var failures []string
	for _, defect := range r.defects() {
		if defect.Open() {
			failures = append(failures, fmt.Sprintf("%s found in %d", defect.Result, defect.Generation))
		}
	}
	return fmt.Sprintf("tree %s, generation %d, re-admitted in %d at %d, stopped by %q at %d, %s at %s, Dispatch shows %s, open failures %v",
		issue.Tree, issue.Generation, issue.ReadmittedGeneration, issue.ReadmittedSeq, issue.StoppedBy, issue.StopSeq, issue.Status, issue.Phase, issue.DispatchStatus, failures)
}

func (r missedReopenRig) readUntilTaken(seq int64) {
	r.t.Helper()
	var err error
	for range 6 {
		err = r.take(seq)
		r.finishWork()
		if err == nil {
			return
		}
	}
	r.t.Errorf("the read of %s at %d is still refused after six reads: %v", r.event(seq).Type, seq, err)
}

func missedOrderUnlabelled(seq int64, status string, fields map[string]any) json.RawMessage {
	if fields == nil {
		fields = map[string]any{}
	}
	fields["labels"] = []string{}
	return missedOrderMove(seq, status, fields)
}

func missedOrderRooted(raw json.RawMessage) json.RawMessage {
	return json.RawMessage(strings.ReplaceAll(string(raw), `"parent":"`+writeRoot+`"`, `"parent":null`))
}

func missedOrderSessionMove(seq int64, status string) json.RawMessage {
	return nativeStatusMove(writeChild, seq, dispatch.Actor{Kind: "session", ID: "ses-other"}, status,
		map[string]any{"parent": writeRoot, "rank": "B", "changed": []string{"status", "closed_at"}, "closed_at": nil})
}

func TestReadsAndListingsThatMissedEventsSettleAsInOrder(t *testing.T) {
	t.Parallel()
	parkedAndResumed := []json.RawMessage{missedOrderBegin(), missedOrderMove(2, "backlog", nil), missedOrderMove(3, "todo", nil)}
	attempt := func(r missedReopenRig) { r.openAttempt() }
	for _, tc := range []struct {
		name    string
		open    bool
		taken   int64
		start   func(missedReopenRig)
		history []json.RawMessage
		late    func(missedReopenRig)
	}{
		{name: "a child's park and todo in one read while its attempt is open", open: true, taken: 1, start: attempt, history: parkedAndResumed,
			late: func(r missedReopenRig) {
				r.show(3)
				r.readUntilTaken(3)
			}},
		{name: "a root's park and todo in one read while its attempt is open", open: true, taken: 1,
			start: func(r missedReopenRig) {
				putOutboxIssue(r.t, r.w.pool, r.w.records, record.Issue{Key: writeChild, Tree: writeChild, Project: "CAPTURE", Title: writeChild,
					Phase: phase.Implementing, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1, HandedOver: true,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
				r.openAttempt()
			},
			history: []json.RawMessage{missedOrderRooted(parkedAndResumed[0]), missedOrderRooted(parkedAndResumed[1]), missedOrderRooted(parkedAndResumed[2])},
			late: func(r missedReopenRig) {
				r.show(3)
				r.readUntilTaken(3)
			}},
		{name: "a stop of a closed child before the todo that only listings show", taken: 2,
			start: func(r missedReopenRig) {
				r.show(2)
				r.mirror()
			},
			history: []json.RawMessage{missedOrderBegin(), missedReopenClose(2), missedOrderSessionMove(3, "in_progress"), listedProofNotice(4, 9), missedOrderMove(5, "todo", nil)},
			late: func(r missedReopenRig) {
				r.show(5)
				for range 6 {
					r.list()
					r.finishWork()
				}
			}},
		{name: "a withdrawal read before the stop that keeps its failure", taken: 2,
			history: append(missedOrderClosed(), missedReopenTodo(4), missedOrderSessionMove(5, "in_progress"), missedOrderWithdrawal(6), listedProofNotice(7, 9)),
			late: func(r missedReopenRig) {
				r.show(6)
				r.readUntilTaken(6)
				r.show(7)
				r.readUntilTaken(7)
			}},
		{name: "a todo that follows a close nothing verified, before the removal of the parent", open: true, taken: 1,
			history: []json.RawMessage{missedOrderBegin(), missedOrderMove(2, "todo", nil), missedOrderUnverified(3), missedReopenTodo(4), listedProofNotice(5, 9),
				missedOrderMove(6, "todo", map[string]any{"changed": []string{"parent"}, "parent": nil})},
			late: func(r missedReopenRig) {
				r.show(5)
				r.takeNoticeAlone(5)
				r.show(6)
				r.readUntilTaken(6)
			}},
		{name: "a todo under a root whose tree is over, below the stop that a walk took", taken: 2,
			start: func(r missedReopenRig) {
				putOutboxIssue(r.t, r.w.pool, r.w.records, lingeringProofRoot())
				parent := writeRoot
				putOutboxIssue(r.t, r.w.pool, r.w.records, record.Issue{Key: writeChild, Tree: writeRoot, Project: "CAPTURE", Title: writeChild, Parent: &parent,
					Phase: phase.Done, Generation: 2, Status: "todo", DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 2,
					Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			},
			history: []json.RawMessage{missedOrderUnlabelled(1, "in_progress", nil), missedOrderUnlabelled(2, "todo", nil),
				json.RawMessage(strings.Replace(string(missedOrderSessionMove(3, "in_progress")), `"labels":["`+dispatch.LegionLabel+`"]`, `"labels":[]`, 1)),
				missedOrderMove(4, "in_progress", map[string]any{"changed": []string{"labels"}, "legion_label_change": "added"}),
				missedOrderMove(5, "todo", nil), listedProofNotice(6, 9)},
			late: func(r missedReopenRig) {
				r.show(6)
				r.takeNoticeAlone(6)
				r.forgetNotice(6)
				r.readUntilTaken(6)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var inOrder string
			for _, run := range []struct {
				name string
				read func(missedReopenRig)
			}{
				{"each event delivered in order", func(r missedReopenRig) {
					for seq := tc.taken + 1; seq <= int64(len(r.history)); seq++ {
						r.show(seq)
						r.readUntilTaken(seq)
					}
				}},
				{"late", tc.late},
			} {
				t.Run(run.name, func(t *testing.T) {
					r := newMissedOrderRig(t, tc.open, slices.Clone(tc.history))
					if tc.start != nil {
						tc.start(r)
					}
					run.read(r)
					got := r.settled()
					t.Logf("READS %s / %s: %s, notice taken %t", tc.name, run.name, got, r.processed(noticeOf(r)))
					if inOrder == "" {
						inOrder = got
					} else if got != inOrder {
						t.Errorf("the child stands at\n\t%s\nwant, as each event delivered in order leaves it,\n\t%s", got, inOrder)
					}
				})
			}
		})
	}
}

func noticeOf(r missedReopenRig) int64 {
	for seq := int64(1); seq <= int64(len(r.history)); seq++ {
		if r.event(seq).Type == intake.StopReachedEventType {
			return seq
		}
	}
	return 1
}
