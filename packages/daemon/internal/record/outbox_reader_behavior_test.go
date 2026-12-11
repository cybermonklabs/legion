package record

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
)

type pendingStatusFixture struct {
	Store
	rows []OutboxRow
}

func (s pendingStatusFixture) PendingStatusWrites(context.Context, pgx.Tx, string) ([]OutboxRow, error) {
	return s.rows, nil
}

func unreadableCriticalRow(t *testing.T, row OutboxRow) OutboxRow {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(row.Payload, &fields); err != nil {
		t.Fatal(err)
	}
	fields["crit"] = json.RawMessage(`["probeKey"]`)
	fields["probeKey"] = json.RawMessage(`1`)
	var err error
	row.Payload, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestUnreadableRecordReadersKeepTheirRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	t.Run("eachSetBack", func(t *testing.T) {
		row, err := NewOutboxRow("LEGION-208", ReassertStatusWrite("testing", "in_progress", 1), now)
		if err != nil {
			t.Fatal(err)
		}
		row.ID = 1
		bad := unreadableCriticalRow(t, row)
		bad.ID = 2
		var ids []int64
		err = eachSetBack(ctx, pendingStatusFixture{rows: []OutboxRow{bad, row}}, nil, "LEGION-208", func(id int64, _ StatusWrite) { ids = append(ids, id) })
		if err != nil || !reflect.DeepEqual(ids, []int64{1}) {
			t.Fatalf("setbacks = %v, %v; want only readable row 1", ids, err)
		}
	})
	t.Run("pauseHeldClaim", func(t *testing.T) {
		payload := OnePayloadOfEachKind("LEGION-208", now)[OutboxKindCapPrompt]
		row, err := NewOutboxRow("LEGION-208", payload, now)
		if err != nil {
			t.Fatal(err)
		}
		want := payload.(CapPrompt).Claim
		if got := pauseHeldClaim("legion", row, "", ""); got != want {
			t.Fatalf("readable claim = %q, want %q", got, want)
		}
		if got := pauseHeldClaim("legion", unreadableCriticalRow(t, row), "", ""); got != "" {
			t.Fatalf("unreadable claim = %q, want opaque", got)
		}
	})
	t.Run("RoleRuns-and-QueuedLookStarts", func(t *testing.T) {
		st := migratedStore(t)
		records := NewStore()
		issue := Issue{Key: "LEGION-208", Tree: "LEGION-208", Generation: 3, TreeGeneration: 3}
		token, err := claim.NewToken("legion", issue.Key, claim.RoleTester)
		if err != nil {
			t.Fatal(err)
		}
		row, err := NewOutboxRow(issue.Key, SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Generation: 3, Task: "a look", CheckLook: 2, CheckOpenedAt: now}, now)
		if err != nil {
			t.Fatal(err)
		}
		bad := unreadableCriticalRow(t, row)
		var badID int64
		inTx(t, st, func(tx pgx.Tx) {
			if _, err := records.EnqueueID(ctx, tx, row); err != nil {
				t.Fatal(err)
			}
			badID, err = records.EnqueueID(ctx, tx, bad)
			if err != nil {
				t.Fatal(err)
			}
		})
		inTx(t, st, func(tx pgx.Tx) {
			runs, err := records.RoleRuns(ctx, tx, []RoleRunKey{RunKey(token, issue, claim.RoleTester)})
			if err != nil {
				t.Fatal(err)
			}
			queued := runs[token].Queued
			if len(queued) != 2 || queued[0].Unreadable != nil || queued[1].ID != badID || queued[1].Unreadable == nil || !reflect.DeepEqual(queued[1].Request, SuperviseRequest{}) {
				t.Fatalf("queued starts = %#v, want one readable and one opaque", queued)
			}
			starts, opaque, err := records.QueuedLookStarts(ctx, tx, issue.Key, claim.RoleTester)
			if err != nil || !opaque || len(starts) != 1 || starts[0].CheckLook != 2 {
				t.Fatalf("look starts = %#v, opaque %v, %v", starts, opaque, err)
			}
		})
		var unchanged bool
		if err := st.Pool().QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, badID, string(bad.Payload)).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("unreadable start unchanged = %v, %v", unchanged, err)
		}
	})
	t.Run("queuedChanges", func(t *testing.T) {
		st := migratedStore(t)
		records := NewStore()
		row, err := NewOutboxRow("LEGION-208", Notice{Kind: "basis-changes-requested", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-100/spec", Reason: "name the rollback path"}, now)
		if err != nil {
			t.Fatal(err)
		}
		bad := unreadableCriticalRow(t, row)
		var goodID, badID int64
		inTx(t, st, func(tx pgx.Tx) {
			badID, err = records.EnqueueID(ctx, tx, bad)
			if err != nil {
				t.Fatal(err)
			}
			goodID, err = records.EnqueueID(ctx, tx, row)
			if err != nil {
				t.Fatal(err)
			}
		})
		inTx(t, st, func(tx pgx.Tx) {
			got, err := queuedChanges(ctx, tx, clearedIssue, "LEGION-208")
			if err != nil || len(got) != 1 || got[0].Row != goodID {
				t.Fatalf("queued changes = %#v, %v; want only %d", got, err, goodID)
			}
		})
		var unchanged bool
		if err := st.Pool().QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, badID, string(bad.Payload)).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("unreadable change unchanged = %v, %v", unchanged, err)
		}
	})
	t.Run("countIntakeGiveUp", func(t *testing.T) {
		for _, opaque := range []bool{false, true} {
			t.Run(map[bool]string{false: "readable", true: "unreadable"}[opaque], func(t *testing.T) {
				st := migratedStore(t)
				records := NewStore()
				first := NoticeGiveUp{ID: 1, Consumer: "consumer", Subject: "subject"}
				row, err := NewOutboxRow("LEGION", ControllerNotice{Kind: IntakeGaveUpNotice, Count: 1, GiveUps: []NoticeGiveUp{first}}, now.Add(time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				if opaque {
					row = unreadableCriticalRow(t, row)
				}
				var id, result int64
				inTx(t, st, func(tx pgx.Tx) {
					id, err = records.EnqueueID(ctx, tx, row)
					if err != nil {
						t.Fatal(err)
					}
					result, err = records.countIntakeGiveUp(ctx, tx, "LEGION", NoticeGiveUp{ID: 2, Consumer: "consumer", Subject: "subject"}, now)
					if err != nil {
						t.Fatal(err)
					}
				})
				if (id != result) != opaque {
					t.Fatalf("old row %d, result %d, opaque %v", id, result, opaque)
				}
				if opaque {
					var unchanged bool
					if err := st.Pool().QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, id, string(row.Payload)).Scan(&unchanged); err != nil || !unchanged {
						t.Fatalf("unreadable row unchanged = %v, %v", unchanged, err)
					}
				}
			})
		}
	})
	t.Run("NameUndeliveredHookPrompt", func(t *testing.T) {
		for _, opaque := range []bool{false, true} {
			t.Run(map[bool]string{false: "readable", true: "unreadable"}[opaque], func(t *testing.T) {
				st := migratedStore(t)
				records := NewStore()
				row, err := NewOutboxRow("LEGION-208", UndeliveredHookPrompts{Role: claim.RoleTester, Paragraphs: []string{"first"}}.Message("LEGION-208"), now.Add(time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				row.CreatedAt = now
				if opaque {
					row = unreadableCriticalRow(t, row)
				}
				var id int64
				var opened bool
				inTx(t, st, func(tx pgx.Tx) {
					id, err = records.EnqueueID(ctx, tx, row)
					if err != nil {
						t.Fatal(err)
					}
					_, opened, err = records.NameUndeliveredHookPrompt(ctx, tx, row.Issue, claim.RoleTester, "second", now, time.Hour)
					if err != nil {
						t.Fatal(err)
					}
				})
				if opened != opaque {
					t.Fatalf("opened=%v, want %v", opened, opaque)
				}
				if opaque {
					var unchanged bool
					if err := st.Pool().QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, id, string(row.Payload)).Scan(&unchanged); err != nil || !unchanged {
						t.Fatalf("unreadable row unchanged = %v, %v", unchanged, err)
					}
				}
			})
		}
	})
}
