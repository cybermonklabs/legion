package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type solRollback17978Dispatch struct {
	*keyedReplayDispatch
	committedKey string
}

func (d *solRollback17978Dispatch) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, key string) (dispatch.Issue, error) {
	if key == d.committedKey {
		d.sends = append(d.sends, fmt.Sprintf("%s at %d", key, issue.LastSeq))
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusConflict, Code: dispatch.IdempotencyKeyCommitted, Message: "committed; the answer is unavailable", Echoed: true}
	}
	return d.keyedReplayDispatch.SetStatusAtKeyed(ctx, issue, status, key)
}

func TestSol17978RollbackAtRetakeAndReplayBoundaries(t *testing.T) {
	const key, spec, person = "LEGION-208", "the-spec", "smoke"
	for _, scenario := range []string{"at_the_same_reading", "stored_answer_after_a_later_edit", "committed_without_the_answer"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			board := approvalBoard(key, spec, spec, person, false)
			client := &solRollback17978Dispatch{keyedReplayDispatch: &keyedReplayDispatch{approvalStatusDispatch: board, answers: map[string]dispatch.Issue{}}}
			write := record.PersonHandoverStatusWrite("todo", "backlog")
			write.ApprovalSeq = 3
			row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, key, write, time.Now()))
			op := fmt.Sprintf("legion:outbox:%d:4", row.ID)
			board.issue.LastSeq = 4
			board.events = append(board.events, issueEvent(key, 4, "issue.updated", dispatch.Actor{Kind: "user", ID: "editor"},
				map[string]any{"key": key, "title": "edited", "status": "backlog", "changed": []string{"title"}}))
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := records.KeepFirstReading(ctx, tx, row.ID, row.LeaseToken, 3); err != nil {
					return err
				}
				_, _, err := records.RecordOwnWriteAsker(ctx, tx, record.OwnWriteAsker{Issue: key, ReadingSeq: 4, Status: "todo", Requester: record.RequesterPerson, Person: person, Operation: op})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if scenario != "at_the_same_reading" {
				answer, err := board.SetStatusAtKeyed(ctx, board.issue, "todo", op)
				if err != nil || answer.LastSeq != 5 || board.issue.LastSeq != 5 {
					t.Fatalf("premise: accepted write at sequence 5: %+v, %v", answer, err)
				}
				client.answers[op] = answer
			}
			if scenario == "stored_answer_after_a_later_edit" {
				board.issue.LastSeq = 6
			}
			runner := &outbox{pool: pool, dispatchProject: "LEGION", records: records, dispatch: client, log: quietLogger(),
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			if scenario == "committed_without_the_answer" {
				client.committedKey = op
				if err := runner.execute(ctx, row); err == nil || permanentRefusal(row, err) {
					t.Errorf("before event 5 is visible, execute = %v; want a retryable error that keeps the row", err)
				}
				board.events = append(board.events, issueEvent(key, 5, "issue.updated", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(key)},
					map[string]any{"key": key, "title": key, "status": "todo", "rank": "A", "labels": []string{dispatch.LegionLabel}, "changed": []string{"status"}}))
			}
			if err := runner.execute(ctx, row); err != nil {
				t.Fatalf("retry: %v", err)
			}
			want := []string{op + " at 4"}
			if scenario == "committed_without_the_answer" {
				want = append(want, want[0])
			}
			if !slices.Equal(client.sends, want) || !slices.Equal(board.statuses, []string{"todo"}) || len(board.messages) != 0 {
				t.Errorf("writes = %v, sends = %v, comments = %v; want one todo, %v, and no comments", board.statuses, client.sends, board.messages, want)
			}
			if landed := ownWriteLandings(t, pool, key); len(landed) != 1 || landed[4] != 5 {
				t.Errorf("landings = %v; want the record read at 4 and landed at 5", landed)
			}
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				landed, err := record.OwnWriteLanded(ctx, records, tx, key, "todo", 3)
				if err == nil && !landed {
					t.Error("the approval gate cannot see the landed handover")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
