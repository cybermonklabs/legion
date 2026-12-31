package admit

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type parkedAnswerRow struct {
	id      int64
	kind    record.OutboxKind
	issue   string
	payload record.OutboxPayload
}

func parkedAnswerRows(t *testing.T, pool *pgxpool.Pool, after int64) []parkedAnswerRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, kind, issue, payload from outbox where id > $1 and `+notStateRows+`
		and kind not in ($2, $3) order by id`, after, string(record.OutboxKindCorePoint), string(record.OutboxKindStepRecord))
	if err != nil {
		t.Fatalf("list the outbox after row %d: %v", after, err)
	}
	defer rows.Close()
	var got []parkedAnswerRow
	for rows.Next() {
		var row record.OutboxRow
		if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			t.Fatalf("scan the outbox: %v", err)
		}
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode outbox row %d: %v", row.ID, err)
		}
		got = append(got, parkedAnswerRow{id: row.ID, kind: row.Kind, issue: row.Issue, payload: payload})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox: %v", err)
	}
	return got
}

func lastOutboxRow(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox`).Scan(&id); err != nil {
		t.Fatalf("read the last outbox row: %v", err)
	}
	return id
}

// A person stops a running root by moving it to Backlog or Icebox and then answers an ask that is
// open on it. The answer writes no status, starts no session and queues nothing for any agent of
// the tree. The daemon keeps it, and the person's own move to todo starts the root's architect with
// a task that names that answer.
func TestAnAnswerOnAStoppedRootIsKeptForTheArchitectThePersonsTodoStarts(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := seedStopTree(t, nil)
			rig.personMove(ownerRoot, status, true)
			settleOwedPasses(t, rig.pool, rig.admission)
			stopped := issue(t, rig.pool, ownerRoot)
			if stopped.StoppedBy != ownerRoot || stopped.Phase != phase.Done || stopped.DispatchStatus != status || !record.ParkedTree(stopped) {
				t.Fatalf("premise: the person's move must stop %s at %s: %+v", ownerRoot, status, stopped)
			}
			priorSlots, mark := slots(t, rig.pool), lastOutboxRow(t, rig.pool)

			const ask = "ask-1"
			ref := "dispatch://" + ownerRoot + "/ask/" + ask
			answer := intake.DispatchAskClosed{Key: ownerRoot, Ask: ask, Kind: record.AskQuestion, State: "answered", Actor: alice}
			if _, err := applyRankedFact(t, ctx, rig.pool, "dispatch", status+"-answered", answer, rig.engine, rig.admission); err != nil {
				t.Fatalf("apply the person's answer: %v", err)
			}
			settleOwedPasses(t, rig.pool, rig.admission)

			for _, row := range parkedAnswerRows(t, rig.pool, mark) {
				switch payload := row.payload.(type) {
				case record.ControllerNotice:
					// The relay of the person's decision to the project's controller, whose session runs anyway.
					if payload.Kind != record.ParkedDecisionNotice || payload.Ref != ref {
						t.Errorf("the answer on stopped %s queued controller notice %+v; want at most the relay of %s", ownerRoot, payload, ref)
					}
				default:
					t.Errorf("the answer on stopped %s queued %s row %d for %s: %+v; want no status write, start, stop or message",
						ownerRoot, row.kind, row.id, row.issue, payload)
				}
			}
			after := issue(t, rig.pool, ownerRoot)
			if after.StoppedBy != ownerRoot || after.Phase != stopped.Phase || after.Status != stopped.Status ||
				after.DispatchStatus != stopped.DispatchStatus || after.Generation != stopped.Generation || after.HandoutSeq != stopped.HandoutSeq {
				t.Fatalf("the answer changed stopped %s: before %+v, after %+v", ownerRoot, stopped, after)
			}
			if got := slots(t, rig.pool); len(got) != len(priorSlots) {
				t.Fatalf("the answer changed the slots: before %+v, after %+v", priorSlots, got)
			}
			inTx(t, rig.pool, func(tx pgx.Tx) {
				kept, err := record.NewStore().ParkedDecisions(ctx, tx, ownerRoot)
				if err != nil || len(kept) != 1 || kept[0].Ref != ref || kept[0].Decision != record.DecisionAskAnswered {
					t.Fatalf("decisions kept for %s after the answer = %+v, %v; want the answer %s", ownerRoot, kept, err, ref)
				}
			})

			mark = lastOutboxRow(t, rig.pool)
			rig.personMove(ownerRoot, "todo", true)
			settleOwedPasses(t, rig.pool, rig.admission)
			resumed := issue(t, rig.pool, ownerRoot)
			if resumed.StoppedBy != "" || resumed.Generation != stopped.Generation+1 || resumed.Phase == phase.Done {
				t.Fatalf("the person's todo did not resume %s: %+v", ownerRoot, resumed)
			}
			var starts []record.SuperviseRequest
			for _, row := range parkedAnswerRows(t, rig.pool, mark) {
				if start, ok := row.payload.(record.SuperviseRequest); ok && row.issue == ownerRoot && start.Op == "start" && start.Role == claim.RoleArchitect {
					starts = append(starts, start)
				}
			}
			told := ref + " (ask-answered by user:alice)"
			if len(starts) != 1 || !strings.Contains(starts[0].Task, told) || starts[0].Kept == nil ||
				len(starts[0].Kept.Decisions) != 1 || starts[0].Kept.Decisions[0].Ref != ref {
				t.Fatalf("the architect starts the person's todo queued for %s = %+v; want one whose task names %q and keeps that answer", ownerRoot, starts, told)
			}
		})
	}
}
