package daemon

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type pendingOutboxFixture struct {
	record.Store
	issue string
	rows  []record.OutboxRow
}

func (s pendingOutboxFixture) PendingStatusWritesOf(_ context.Context, _ pgx.Tx, issue string) ([]record.OutboxRow, error) {
	if issue != s.issue {
		return nil, nil
	}
	return s.rows, nil
}

func criticalReaderRow(t *testing.T, row record.OutboxRow) record.OutboxRow {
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

func enqueueReaderRow(t *testing.T, pool *store.Pool, records *record.Postgres, row record.OutboxRow) int64 {
	t.Helper()
	var id int64
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func testRecordOutboxReaders(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	t.Run("record.eachSetBack", func(t *testing.T) {
		row := mustOutboxRow(t, "LEGION-208", record.ReassertStatusWrite("testing", "in_progress", 1), time.Now())
		row.ID = 1
		bad := criticalReaderRow(t, row)
		bad.ID = 2
		ids, err := record.SupersededSetBacks(ctx, pendingOutboxFixture{issue: row.Issue, rows: []record.OutboxRow{bad, row}}, nil, row.Issue, 2)
		if err != nil || !reflect.DeepEqual(ids, []int64{1}) {
			t.Fatalf("setbacks = %v, %v; want only readable row 1", ids, err)
		}
	})
	t.Run("record.RoleRuns-and-QueuedLookStarts", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		now := time.Now()
		issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Generation: 3, TreeGeneration: 3}
		token, err := claim.NewToken("legion", issue.Key, claim.RoleTester)
		if err != nil {
			t.Fatal(err)
		}
		row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester, Generation: 3, Task: "a look", CheckLook: 2, CheckOpenedAt: now}, now)
		good := enqueueReaderRow(t, pool, records, row)
		bad := criticalReaderRow(t, row)
		badID := enqueueReaderRow(t, pool, records, bad)
		t.Run("RoleRuns", func(t *testing.T) {
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				runs, err := records.RoleRuns(ctx, tx, []record.RoleRunKey{record.RunKey(token, issue, claim.RoleTester)})
				if err != nil {
					return err
				}
				queued := runs[token].Queued
				if len(queued) != 2 || queued[0].ID != good || queued[0].Unreadable != nil || queued[1].ID != badID || queued[1].Unreadable == nil || !reflect.DeepEqual(queued[1].Request, record.SuperviseRequest{}) {
					t.Fatalf("queued starts = %#v, want readable then opaque", queued)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
		t.Run("QueuedLookStarts", func(t *testing.T) {
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				starts, opaque, err := records.QueuedLookStarts(ctx, tx, issue.Key, claim.RoleTester)
				if err != nil {
					return err
				}
				if !opaque || len(starts) != 1 || starts[0].CheckLook != 2 {
					t.Fatalf("look starts = %#v, opaque %v", starts, opaque)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
		var unchanged bool
		if err := pool.QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, badID, string(bad.Payload)).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("unreadable start unchanged = %v, %v", unchanged, err)
		}
	})
	t.Run("record.pauseHeldClaim", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		now := time.Now()
		if _, err := pool.Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION', $1, 'operator', 'test')`, now.Add(-time.Minute)); err != nil {
			t.Fatal(err)
		}
		payload := record.OnePayloadOfEachKind("LEGION-208", now)[record.OutboxKindCapPrompt]
		row := mustOutboxRow(t, "LEGION-208", payload, now.Add(-time.Minute))
		good := enqueueReaderRow(t, pool, records, row)
		bad := criticalReaderRow(t, row)
		badID := enqueueReaderRow(t, pool, records, bad)
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			rows, err := records.PauseHeldRows(ctx, tx, "LEGION", now)
			if err != nil {
				return err
			}
			if len(rows) != 2 || rows[0].ID != good || rows[0].Claim != claim.Token(payload.(record.CapPrompt).Claim) || rows[1].ID != badID || rows[1].Claim != "" {
				t.Fatalf("paused rows = %#v, want readable claim and opaque row", rows)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("record.NameUndeliveredHookPrompt", func(t *testing.T) {
		for _, opaque := range []bool{false, true} {
			t.Run(map[bool]string{false: "readable", true: "unreadable"}[opaque], func(t *testing.T) {
				pool := isolatedOutboxPool(t)
				records := record.NewStore()
				now := time.Now()
				row := mustOutboxRow(t, "LEGION-208", record.UndeliveredHookPrompts{Role: claim.RoleTester, Paragraphs: []string{"first"}}.Message("LEGION-208"), now.Add(time.Minute))
				if opaque {
					row = criticalReaderRow(t, row)
				}
				id := enqueueReaderRow(t, pool, records, row)
				var opened bool
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					_, opened, err = records.NameUndeliveredHookPrompt(ctx, tx, row.Issue, claim.RoleTester, "second", now, time.Hour)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if opened != opaque {
					t.Fatalf("opened = %v, want %v", opened, opaque)
				}
				if opaque {
					var unchanged bool
					if err := pool.QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, id, string(row.Payload)).Scan(&unchanged); err != nil || !unchanged {
						t.Fatalf("unreadable row unchanged = %v, %v", unchanged, err)
					}
				}
			})
		}
	})
	t.Run("record.queuedChanges", func(t *testing.T) {
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		issue := bootIssue("LEGION-208", "LEGION-208", "in_progress", phase.Implementing)
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := seedIssueAt(ctx, tx, records, issue, phase.Implementing)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		row := mustOutboxRow(t, issue.Key, record.Notice{Kind: "basis-changes-requested", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-100/spec", Reason: "name the rollback path"}, time.Now())
		bad := criticalReaderRow(t, row)
		badID := enqueueReaderRow(t, pool, records, bad)
		goodID := enqueueReaderRow(t, pool, records, row)
		var selected []record.QueuedChanges
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := records.ClearGeneration(ctx, tx, issue, func(_ context.Context, _ pgx.Tx, _ string, _ record.KeptDecisions, rows []record.QueuedChanges) error {
				selected = append(selected, rows...)
				return nil
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if len(selected) != 1 || selected[0].Row != goodID {
			t.Fatalf("changes = %#v, want only readable row %d", selected, goodID)
		}
		var unchanged bool
		if err := pool.QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, badID, string(bad.Payload)).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("unreadable changes row unchanged = %v, %v", unchanged, err)
		}
	})
	t.Run("record.countIntakeGiveUp", func(t *testing.T) {
		for _, opaque := range []bool{false, true} {
			t.Run(map[bool]string{false: "readable", true: "unreadable"}[opaque], func(t *testing.T) {
				pool := isolatedOutboxPool(t)
				records := record.NewStore()
				st, err := store.Open(ctx, pool.Config().ConnString())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(st.Close)
				controller, err := st.MintController(ctx, "legion", []byte("capability"))
				if err != nil {
					t.Fatal(err)
				}
				if ok, err := st.RegisterController(ctx, "legion", controller, "ses_controller", []byte("secret"), time.Now(), 0); err != nil || !ok {
					t.Fatalf("register controller: %v, %v", ok, err)
				}
				now := time.Now()
				first := record.NoticeGiveUp{ID: 1, Consumer: "consumer", Subject: "subject"}
				row := mustOutboxRow(t, "LEGION", record.ControllerNotice{Kind: record.IntakeGaveUpNotice, Count: 1, GiveUps: []record.NoticeGiveUp{first}}, now.Add(time.Minute))
				if opaque {
					row = criticalReaderRow(t, row)
				}
				id := enqueueReaderRow(t, pool, records, row)
				var got record.IntakeFailure
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					got, _, err = records.RecordUndecodable(ctx, tx, record.IntakeMessage{Project: "LEGION", Consumer: "consumer", Subject: "subject", StreamSeq: 2, StoredAt: now, Payload: []byte(`{}`)}, 1, "test", now)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if (got.NoticeID != id) != opaque {
					t.Fatalf("old notice %d, named notice %d, unreadable=%v", id, got.NoticeID, opaque)
				}
				if opaque {
					var unchanged bool
					if err := pool.QueryRow(ctx, `select payload = $2::jsonb from outbox where id = $1`, id, string(row.Payload)).Scan(&unchanged); err != nil || !unchanged {
						t.Fatalf("unreadable notice unchanged = %v, %v", unchanged, err)
					}
				}
			})
		}
	})
}
