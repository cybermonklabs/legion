package record

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Every write of an issue through PutStanding that moves the issue's gateway class (Issue.StartsNow)
// raises its fencing counter gateway_class_seq by one in the same upsert and queues one
// gateway_class outbox row targeting the issue with no Sandbox uid, keyed by the issue. A first
// write of a P0 record queues one row and leaves the counter at the column default 1; a first
// write of a P1 record queues none and leaves it at 1; a write that leaves the class unchanged
// (a title change, a P0 set under a P0 ancestor, resolved unknown P0 to resolved known P0) raises
// nothing and queues none; and a rolled-back transaction leaves neither row nor raised counter.
// Both paths of PutStanding — state events off and state events on (PublishState) — keep the same
// rule.
func TestAWriteThatMovesAnIssueToOrFromP0QueuesItsGatewayClassRow(t *testing.T) {
	const testStateRun = "5e0c8a7d-2b4f-4d61-9c3e-8f1a6b2d7e94"
	withPriority := func(base Issue, own Priority, resolved Resolved) Issue {
		base.Priority = own
		base.Resolved = resolved
		return base
	}
	base := func(key string) Issue {
		issue := issueFixture(key)
		issue.Priority = NoPriority
		issue.Resolved = Resolved{}
		return issue
	}
	readSeq := func(t *testing.T, st *store.Store, key string) int64 {
		t.Helper()
		var seq int64
		if err := st.Pool().QueryRow(context.Background(), `select gateway_class_seq from issues where key = $1`, key).Scan(&seq); err != nil {
			t.Fatalf("read gateway_class_seq of %s: %v", key, err)
		}
		return seq
	}
	gatewayRows := func(t *testing.T, st *store.Store, key string) []OutboxRow {
		t.Helper()
		rows, err := st.Pool().Query(context.Background(), `select id, kind, issue, payload, next_at from outbox
			where kind = $1 and issue = $2 order by id`, string(OutboxKindGatewayClass), key)
		if err != nil {
			t.Fatalf("read gateway_class rows of %s: %v", key, err)
		}
		defer rows.Close()
		var out []OutboxRow
		for rows.Next() {
			var row OutboxRow
			if err := rows.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.NextAt); err != nil {
				t.Fatalf("scan gateway_class row of %s: %v", key, err)
			}
			out = append(out, row)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate gateway_class rows of %s: %v", key, err)
		}
		return out
	}

	type testCase struct {
		name     string
		before   *Issue
		after    Issue
		rollBack bool
		wantRows int
		wantSeq  int64
	}

	for _, stateEvents := range []bool{false, true} {
		mode := "state events off"
		if stateEvents {
			mode = "state events on"
		}
		t.Run(mode, func(t *testing.T) {
			cases := []testCase{
				{
					name:     "own P1 to own P0",
					before:   new(withPriority(base("LEGION-101"), P1, Resolved{Priority: P1, Known: true})),
					after:    withPriority(base("LEGION-101"), P0, Resolved{Priority: P0, Known: true}),
					wantRows: 1,
					wantSeq:  2,
				},
				{
					name:     "own P0 to own P1",
					before:   new(withPriority(base("LEGION-102"), P0, Resolved{Priority: P0, Known: true})),
					after:    withPriority(base("LEGION-102"), P1, Resolved{Priority: P1, Known: true}),
					wantRows: 1,
					wantSeq:  2,
				},
				{
					name:     "no own priority, resolved P2 to resolved P0 from another issue",
					before:   new(withPriority(base("LEGION-103"), NoPriority, Resolved{Priority: P2, From: "OTHER-1", Known: true})),
					after:    withPriority(base("LEGION-103"), NoPriority, Resolved{Priority: P0, From: "OTHER-2", Known: true}),
					wantRows: 1,
					wantSeq:  2,
				},
				{
					name:     "resolved P0 to resolved P1",
					before:   new(withPriority(base("LEGION-104"), NoPriority, Resolved{Priority: P0, From: "OTHER-2", Known: true})),
					after:    withPriority(base("LEGION-104"), NoPriority, Resolved{Priority: P1, From: "OTHER-2", Known: true}),
					wantRows: 1,
					wantSeq:  2,
				},
				{
					name:     "resolved P0 from an ancestor to own P0",
					before:   new(withPriority(base("LEGION-105"), NoPriority, Resolved{Priority: P0, From: "LEGION-1", Known: true})),
					after:    withPriority(base("LEGION-105"), P0, Resolved{Priority: P0, Known: true}),
					wantRows: 0,
					wantSeq:  1,
				},
				{
					name:     "resolved unknown with own P0 to own P2",
					before:   new(withPriority(base("LEGION-106"), P0, Resolved{})),
					after:    withPriority(base("LEGION-106"), P2, Resolved{}),
					wantRows: 1,
					wantSeq:  2,
				},
				{
					name:     "resolved unknown own P0 to resolved known P0",
					before:   new(withPriority(base("LEGION-107"), P0, Resolved{})),
					after:    withPriority(base("LEGION-107"), P0, Resolved{Priority: P0, Known: true}),
					wantRows: 0,
					wantSeq:  1,
				},
				{
					name:     "a known null over a resolved P0",
					before:   new(withPriority(base("LEGION-108"), P0, Resolved{Priority: P0, Known: true})),
					after:    withPriority(base("LEGION-108"), P0, Resolved{Known: true}),
					wantRows: 1,
					wantSeq:  2,
				},
				{
					name:   "a title change of a P0 issue",
					before: new(withPriority(base("LEGION-109"), P0, Resolved{Priority: P0, Known: true})),
					after: func() Issue {
						i := withPriority(base("LEGION-109"), P0, Resolved{Priority: P0, Known: true})
						i.Title = "a new title"
						return i
					}(),
					wantRows: 0,
					wantSeq:  1,
				},
				{
					name:     "a first write of a P0 record",
					before:   nil,
					after:    withPriority(base("LEGION-110"), P0, Resolved{Priority: P0, Known: true}),
					wantRows: 1,
					wantSeq:  1,
				},
				{
					name:     "a first write of a P1 record",
					before:   nil,
					after:    withPriority(base("LEGION-111"), P1, Resolved{Priority: P1, Known: true}),
					wantRows: 0,
					wantSeq:  1,
				},
				{
					name:     "a rolled-back transaction",
					before:   new(withPriority(base("LEGION-112"), P1, Resolved{Priority: P1, Known: true})),
					after:    withPriority(base("LEGION-112"), P0, Resolved{Priority: P0, Known: true}),
					rollBack: true,
					wantRows: 0,
					wantSeq:  1,
				},
			}

			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					ctx := context.Background()
					st := migratedStore(t)
					records := NewStore()
					if stateEvents {
						records.PublishState(testStateRun, nil)
					}
					if tc.before != nil {
						inTx(t, st, func(tx pgx.Tx) {
							must(t, writeIssue(ctx, tx, records, *tc.before))
						})
						// Clear any rows queued by seeding the starting record so only the write
						// under test is measured below.
						if _, err := st.Pool().Exec(ctx, `delete from outbox`); err != nil {
							t.Fatalf("clear seeded outbox rows: %v", err)
						}
					}

					var reportedKey string
					tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
					must(t, err)
					defer func() { _ = tx.Rollback(ctx) }()
					written, err := records.PutStandingNotingGatewayClass(ctx, tx, tc.after, PhaseCopy{Phase: phase.Admitted})
					reportedKey = written.GatewayKey
					must(t, err)
					if tc.rollBack {
						must(t, tx.Rollback(ctx))
					} else {
						must(t, tx.Commit(ctx))
					}

					rows := gatewayRows(t, st, tc.after.Key)
					if len(rows) != tc.wantRows {
						t.Fatalf("queued %d gateway_class rows (%+v), want %d", len(rows), rows, tc.wantRows)
					}
					if tc.wantRows == 1 {
						row := rows[0]
						if row.Issue != tc.after.Key {
							t.Errorf("row.Issue = %q, want %q", row.Issue, tc.after.Key)
						}
						decoded, err := DecodeOutboxPayload(row)
						must(t, err)
						wantPayload := GatewayClass{Issue: tc.after.Key}
						if decoded != wantPayload {
							t.Errorf("decoded payload = %#v, want %#v", decoded, wantPayload)
						}
						if reportedKey != tc.after.Key {
							t.Errorf("PutStandingNotingGatewayClass reported key %q, want %q", reportedKey, tc.after.Key)
						}
					} else if !tc.rollBack && reportedKey != "" {
						t.Errorf("PutStandingNotingGatewayClass reported key %q when no row was queued, want empty", reportedKey)
					}
					if gotSeq := readSeq(t, st, tc.after.Key); gotSeq != tc.wantSeq {
						t.Fatalf("gateway_class_seq = %d, want %d", gotSeq, tc.wantSeq)
					}
				})
			}
		})
	}

	t.Run("GatewayClassKey keys an issue of the project by the issue and every other target by the project", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			project string
			target  GatewayClass
			want    string
		}{
			{"issue of the daemon's project", "LEGION", GatewayClass{Issue: "LEGION-208"}, "LEGION-208"},
			{"issue of another project", "LEGION", GatewayClass{Issue: "OTHER-5"}, "LEGION"},
			{"the project controller", "LEGION", GatewayClass{Controller: true}, "LEGION"},
			{"a Sandbox named by its name", "LEGION", GatewayClass{Sandbox: "legion-legion-unmapped"}, "LEGION"},
		} {
			if got := GatewayClassKey(tc.project, tc.target); got != tc.want {
				t.Errorf("%s: GatewayClassKey(%q, %+v) = %q, want %q", tc.name, tc.project, tc.target, got, tc.want)
			}
		}
	})
}

// A write of an issue's standing says whether it moved the over mark of the issue's queued claims
// (StandingWrite.OverMoved): whether it moved the issue's status into or out of done, triage and
// icebox, the statuses that take an issue out of the workflow for good (LeftWorkflowForGood), a
// first write of the issue counting as a move from no status. Backlog parks an issue in the
// workflow, so a move into or out of it alone moves nothing, and neither does a move between two of
// the three. The daemon's writer tells the claims' machines of a move once the write commits
// (internal/daemon's projectRecords).
//
// Each case holds a queued claim of the issue before the write, whose mark the store's trigger
// moves in the write's own statement (issues_status_moves_claims_over), so the answer is held to
// what the store did: OverMoved is true exactly where that claim's mark moved. Both paths of the
// write, state events off and on, read the status before the write in the read that locks the
// issue's row (lockedIssueBeforeWrite), and both are run. The fault it catches is an answer read
// from another rule than the trigger's: OutOfWorkflow, which counts backlog, fails the backlog
// cases, and an answer that ignores the status before the write fails the first writes and the
// moves between two of the three.
func TestAStandingWriteSaysWhetherItMovedItsClaimsOverMark(t *testing.T) {
	const testStateRun = "0d6b2f7e-4c1a-4b8e-9f3d-2a5e7c1b8d46"
	for _, stateEvents := range []bool{false, true} {
		mode := "state events off"
		if stateEvents {
			mode = "state events on"
		}
		t.Run(mode, func(t *testing.T) {
			ctx := context.Background()
			st := migratedStore(t)
			records := NewStore()
			if stateEvents {
				records.PublishState(testStateRun, nil)
			}
			over := func(t *testing.T, token string) bool {
				t.Helper()
				var over bool
				if err := st.Pool().QueryRow(ctx, `select over from claims where token = $1`, token).Scan(&over); err != nil {
					t.Fatalf("read the over mark of %s: %v", token, err)
				}
				return over
			}
			for i, tc := range []struct {
				name          string
				before, after string
				moved         bool
			}{
				{"to do to done", "todo", "done", true},
				{"in progress to triage", "in_progress", "triage", true},
				{"done to to do", "done", "todo", true},
				{"icebox to backlog", "icebox", "backlog", true},
				{"a first write at done", "", "done", true},
				{"a first write at icebox", "", "icebox", true},
				{"to do to in progress", "todo", "in_progress", false},
				{"done to triage", "done", "triage", false},
				{"backlog to to do", "backlog", "todo", false},
				{"in progress to backlog", "in_progress", "backlog", false},
				{"a first write at to do", "", "todo", false},
				{"a first write at backlog", "", "backlog", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					key := fmt.Sprintf("LEGION-%d", 301+i)
					token := fmt.Sprintf("legion-legion-legion-%d-implementer", 301+i)
					issue := issueFixture(key)
					if tc.before != "" {
						issue.Status = tc.before
						inTx(t, st, func(tx pgx.Tx) { must(t, writeIssue(ctx, tx, records, issue)) })
					}
					if _, err := st.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session,
						session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
						values ($1, 'legion', $2, $2, 'implementer', 1, 'ses-1', '', 'queued', 0, 0, 0, 0)`, token, key); err != nil {
						t.Fatalf("store the queued claim of %s: %v", key, err)
					}
					before := over(t, token)
					issue.Status = tc.after
					var written StandingWrite
					inTx(t, st, func(tx pgx.Tx) {
						var err error
						written, err = records.PutStandingNotingGatewayClass(ctx, tx, issue, PhaseCopy{Phase: phase.Admitted})
						must(t, err)
					})
					after := over(t, token)
					if written.OverMoved != tc.moved {
						t.Errorf("the write answered OverMoved %t, want %t", written.OverMoved, tc.moved)
					}
					if (before != after) != tc.moved {
						t.Errorf("the store moved the queued claim's mark from %t to %t, want it moved %t", before, after, tc.moved)
					}
				})
			}
		})
	}
}

// Repeated triggers of one payload keep one row, at the earliest time any trigger requested.
// Both enqueue entry points keep the same rule, including an explicitly supplied creation time.
func TestGatewayClassEnqueuesKeepOnePayloadAtTheEarlierTime(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"enqueue", "enqueue with created_at", "enqueue id"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			records := NewStore()
			now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
			var firstID int64
			for i, due := range []time.Time{now.Add(time.Minute), now, now.Add(2 * time.Minute)} {
				row, err := NewOutboxRow("LEGION-208", GatewayClass{Issue: "LEGION-208", SandboxUID: "uid-1"}, due)
				must(t, err)
				if mode == "enqueue with created_at" {
					row.CreatedAt = now.Add(-time.Minute)
				}
				inTx(t, st, func(tx pgx.Tx) {
					if mode != "enqueue id" {
						must(t, records.Enqueue(ctx, tx, row))
						return
					}
					id, err := records.EnqueueID(ctx, tx, row)
					must(t, err)
					if i == 0 {
						firstID = id
					} else if id != firstID {
						t.Errorf("enqueue %d returned row %d, want the existing row %d", i+1, id, firstID)
					}
				})
			}
			var count int
			var nextAt time.Time
			must(t, st.Pool().QueryRow(ctx, `select count(*), min(next_at) from outbox where kind = 'gateway_class'`).Scan(&count, &nextAt))
			if count != 1 || !nextAt.Equal(now) {
				t.Fatalf("repeated payload left %d rows, earliest due at %s, want one due at %s", count, nextAt, now)
			}
		})
	}
}

// A trigger during a leased run marks that same row queued again without releasing its lease.
// Finishing that run frees the row due at once instead of deleting the later trigger.
func TestGatewayClassEnqueuedDuringItsRunIsFreedByItsFinish(t *testing.T) {
	t.Parallel()
	for _, withID := range []bool{false, true} {
		t.Run(fmt.Sprintf("enqueue id %t", withID), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			st := migratedStore(t)
			records := NewStore()
			now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
			row, err := NewOutboxRow("LEGION-208", GatewayClass{Issue: "LEGION-208", SandboxUID: "uid-1"}, now)
			must(t, err)
			var running OutboxRow
			inTx(t, st, func(tx pgx.Tx) {
				must(t, records.Enqueue(ctx, tx, row))
				var id int64
				must(t, tx.QueryRow(ctx, `select id from outbox where kind = 'gateway_class'`).Scan(&id))
				var claimed bool
				running, claimed, err = records.ClaimRow(ctx, tx, id, now, time.Minute)
				must(t, err)
				if !claimed {
					t.Fatal("the gateway-class lane did not claim its due row")
				}
			})
			row.NextAt = now.Add(time.Minute)
			for range 2 {
				inTx(t, st, func(tx pgx.Tx) {
					if withID {
						id, err := records.EnqueueID(ctx, tx, row)
						must(t, err)
						if id != running.ID {
							t.Errorf("enqueue returned row %d, want running row %d", id, running.ID)
						}
					} else {
						must(t, records.Enqueue(ctx, tx, row))
					}
				})
			}
			read := func() OutboxRow {
				t.Helper()
				rows, err := st.Pool().Query(ctx, `select `+outboxColumns+` from outbox where kind = 'gateway_class'`)
				must(t, err)
				held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OutboxRow, error) { return scanOutbox(row) })
				must(t, err)
				if len(held) != 1 {
					t.Fatalf("the payload has %d rows, want one", len(held))
				}
				return held[0]
			}
			marked := read()
			if marked.ID != running.ID || marked.LeaseToken != running.LeaseToken+queuedAgainMark || marked.LeaseUntil == nil {
				t.Fatalf("queued-again row = %+v, want running row %d with its lease marked once", marked, running.ID)
			}
			inTx(t, st, func(tx pgx.Tx) {
				held, err := records.OutboxLeased(ctx, tx, running.ID, running.LeaseToken)
				must(t, err)
				if !held {
					t.Fatal("the queued-again mark stopped the running lane from holding its lease")
				}
				must(t, records.FinishLeasedOutbox(ctx, tx, running.ID, running.LeaseToken))
			})
			freed := read()
			if freed.ID != running.ID || freed.LeaseToken != "" || freed.LeaseUntil != nil ||
				freed.Attempts != 0 || freed.LastError != "" || freed.NextAt.After(now) {
				t.Fatalf("finished row = %+v, want row %d freed and due at once", freed, running.ID)
			}
		})
	}
}

// A replacement Sandbox has its own payload even when its target is unchanged.
func TestGatewayClassEnqueuesKeepDifferentSandboxUIDsApart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC()
	for _, uid := range []string{"uid-1", "uid-2"} {
		row, err := NewOutboxRow("LEGION-208", GatewayClass{Issue: "LEGION-208", SandboxUID: uid}, now)
		must(t, err)
		inTx(t, st, func(tx pgx.Tx) { must(t, records.Enqueue(ctx, tx, row)) })
	}
	var count int
	must(t, st.Pool().QueryRow(ctx, `select count(*) from outbox where kind = 'gateway_class'`).Scan(&count))
	if count != 2 {
		t.Fatalf("two Sandbox uids left %d rows, want two", count)
	}
}

// RaiseGatewayClass raises an issue record's fencing counter past a template's counter only when
// the stored counter is below the template's, or equal to it while the template's label disagrees
// with the stored class. Each raise keeps the record's class unchanged, answers the stored class,
// its cause and the counter after the call, writes nothing for a missing or another project's
// record, and holds the row's lock against a concurrent PutStanding.
func TestRaiseGatewayClassPassesTheTemplatesCounter(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()

	seed := func(t *testing.T, key, project string, own Priority, resolved Resolved, seq int64) {
		t.Helper()
		issue := issueFixture(key)
		issue.Project = project
		issue.Priority = own
		issue.Resolved = resolved
		inTx(t, st, func(tx pgx.Tx) {
			must(t, writeIssue(ctx, tx, records, issue))
			if _, err := tx.Exec(ctx, `update issues set gateway_class_seq = $2 where key = $1`, key, seq); err != nil {
				t.Fatalf("set gateway_class_seq of %s to %d: %v", key, seq, err)
			}
		})
	}
	readSeq := func(t *testing.T, key string) int64 {
		t.Helper()
		var seq int64
		if err := st.Pool().QueryRow(ctx, `select gateway_class_seq from issues where key = $1`, key).Scan(&seq); err != nil {
			t.Fatalf("read gateway_class_seq of %s: %v", key, err)
		}
		return seq
	}

	seed(t, "LEGION-10", "LEGION", P0, Resolved{Priority: P0, Known: true}, 3)
	seed(t, "LEGION-11", "LEGION", P1, Resolved{Priority: P1, Known: true}, 3)
	seed(t, "LEGION-12", "LEGION", NoPriority, Resolved{Priority: P0, From: "LEGION-1", Known: true}, 5)
	seed(t, "OTHER-1", "OTHER", P0, Resolved{Priority: P0, Known: true}, 3)

	t.Run("record at 3 and template at 3 with the record's label is unchanged", func(t *testing.T) {
		got, err := st.RaiseGatewayClass(ctx, "legion", "LEGION-10", 3, true)
		must(t, err)
		want := runtime.GatewayClass{Recorded: true, High: true, Seq: 3, OwnPriority: "P0", ResolvedKnown: true, ResolvedPriority: "P0"}
		if got != want {
			t.Fatalf("RaiseGatewayClass = %+v, want %+v", got, want)
		}
		if seq := readSeq(t, "LEGION-10"); seq != 3 {
			t.Fatalf("stored seq = %d, want 3", seq)
		}
	})

	t.Run("record at 3 and template at 3 with the other label raises to 4", func(t *testing.T) {
		got, err := st.RaiseGatewayClass(ctx, "legion", "LEGION-10", 3, false)
		must(t, err)
		want := runtime.GatewayClass{Recorded: true, High: true, Seq: 4, OwnPriority: "P0", ResolvedKnown: true, ResolvedPriority: "P0"}
		if got != want {
			t.Fatalf("RaiseGatewayClass = %+v, want %+v", got, want)
		}
		if seq := readSeq(t, "LEGION-10"); seq != 4 {
			t.Fatalf("stored seq = %d, want 4", seq)
		}
	})

	t.Run("record at 3 and template at 7 raises to 8 and keeps class", func(t *testing.T) {
		got, err := st.RaiseGatewayClass(ctx, "legion", "LEGION-11", 7, true)
		must(t, err)
		want := runtime.GatewayClass{Recorded: true, High: false, Seq: 8, OwnPriority: "P1", ResolvedKnown: true, ResolvedPriority: "P1"}
		if got != want {
			t.Fatalf("RaiseGatewayClass = %+v, want %+v", got, want)
		}
		if seq := readSeq(t, "LEGION-11"); seq != 8 {
			t.Fatalf("stored seq = %d, want 8", seq)
		}
		if stored := readIssue(t, st, records, "LEGION-11"); stored.StartsNow() {
			t.Fatalf("RaiseGatewayClass changed LEGION-11's class to high")
		}
	})

	t.Run("record at 5 and template at 3 is unchanged and answers 5 and its class", func(t *testing.T) {
		got, err := st.RaiseGatewayClass(ctx, "legion", "LEGION-12", 3, false)
		must(t, err)
		want := runtime.GatewayClass{Recorded: true, High: true, Seq: 5, ResolvedKnown: true, ResolvedPriority: "P0", PriorityFrom: "LEGION-1"}
		if got != want || got.Cause() != "P0 from LEGION-1" {
			t.Fatalf("RaiseGatewayClass = %+v (cause %q), want %+v", got, got.Cause(), want)
		}
		if seq := readSeq(t, "LEGION-12"); seq != 5 {
			t.Fatalf("stored seq = %d, want 5", seq)
		}
	})

	t.Run("missing record and another project's record answer no record and write nothing", func(t *testing.T) {
		for _, key := range []string{"LEGION-999", "OTHER-1"} {
			got, err := st.RaiseGatewayClass(ctx, "legion", key, 7, true)
			must(t, err)
			if got != (runtime.GatewayClass{}) || got.Cause() != "no record" {
				t.Fatalf("RaiseGatewayClass(%s) = %+v (cause %q), want zero/no record", key, got, got.Cause())
			}
		}
		if seq := readSeq(t, "OTHER-1"); seq != 3 {
			t.Fatalf("OTHER-1 seq = %d, want 3 unchanged", seq)
		}
		var count int
		if err := st.Pool().QueryRow(ctx, `select count(*) from issues where key = 'LEGION-999'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("RaiseGatewayClass created a record for LEGION-999")
		}
	})

	t.Run("raise holds the row lock against a concurrent PutStanding", func(t *testing.T) {
		seed(t, "LEGION-20", "LEGION", P1, Resolved{Priority: P1, Known: true}, 3)
		locked := make(chan struct{})
		release := make(chan struct{})
		tx1Done := make(chan error, 1)
		go func() {
			tx1Done <- store.Transact(ctx, st.Pool(), func(txCtx context.Context, _ pgx.Tx) error {
				got, err := st.RaiseGatewayClass(txCtx, "legion", "LEGION-20", 7, true)
				if err != nil {
					return err
				}
				if got.Seq != 8 || got.High {
					return fmt.Errorf("tx1 raise = %+v, want Seq 8 and High false", got)
				}
				close(locked)
				<-release
				return nil
			})
		}()
		testwait.Receive(t, "RaiseGatewayClass to hold the row lock", locked)

		tx2Done := make(chan error, 1)
		go func() {
			promoted := issueFixture("LEGION-20")
			promoted.Priority = P0
			promoted.Resolved = Resolved{Priority: P0, Known: true}
			tx2Done <- store.Transact(ctx, st.Pool(), func(txCtx context.Context, tx pgx.Tx) error {
				return writeIssue(txCtx, tx, records, promoted)
			})
		}()

		testwait.Eventually(t, "PutStanding to wait on RaiseGatewayClass's row lock", func() bool {
			var waiting int
			err := st.Pool().QueryRow(ctx, `select count(*) from pg_stat_activity
				where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting)
			return err == nil && waiting > 0
		})
		select {
		case err := <-tx2Done:
			t.Fatalf("PutStanding returned (%v) while RaiseGatewayClass still held the row lock", err)
		default:
		}

		close(release)
		must(t, testwait.Receive(t, "tx1 commit", tx1Done))
		must(t, testwait.Receive(t, "tx2 PutStanding after tx1 committed", tx2Done))

		// PutStanding ran after tx1 committed counter 8, so its P1->P0 write raised it to 9.
		if got := readSeq(t, "LEGION-20"); got != 9 {
			t.Fatalf("gateway_class_seq after RaiseGatewayClass (3->8) then PutStanding (P1->P0) = %d, want 9", got)
		}
	})

	t.Run("PutStanding holds the row lock against a concurrent RaiseGatewayClass", func(t *testing.T) {
		seed(t, "LEGION-21", "LEGION", P1, Resolved{Priority: P1, Known: true}, 3)
		locked := make(chan struct{})
		release := make(chan struct{})
		tx1Done := make(chan error, 1)
		go func() {
			promoted := issueFixture("LEGION-21")
			promoted.Priority = P0
			promoted.Resolved = Resolved{Priority: P0, Known: true}
			tx1Done <- store.Transact(ctx, st.Pool(), func(txCtx context.Context, tx pgx.Tx) error {
				if err := writeIssue(txCtx, tx, records, promoted); err != nil {
					return err
				}
				close(locked)
				<-release
				return nil
			})
		}()
		testwait.Receive(t, "PutStanding to hold the row lock", locked)

		type raiseResult struct {
			got runtime.GatewayClass
			err error
		}
		tx2Done := make(chan raiseResult, 1)
		go func() {
			// Template at 4 with label absent disagrees with the committed P0 at 4, so once
			// PutStanding commits, RaiseGatewayClass must see High=true at 4 and raise to 5.
			got, err := st.RaiseGatewayClass(ctx, "legion", "LEGION-21", 4, false)
			tx2Done <- raiseResult{got: got, err: err}
		}()

		testwait.Eventually(t, "RaiseGatewayClass to wait on PutStanding's row lock", func() bool {
			var waiting int
			err := st.Pool().QueryRow(ctx, `select count(*) from pg_stat_activity
				where datname = current_database() and `+lockwaittest.Waiting).Scan(&waiting)
			return err == nil && waiting > 0
		})
		select {
		case res := <-tx2Done:
			t.Fatalf("RaiseGatewayClass returned (%+v, %v) while PutStanding still held the row lock", res.got, res.err)
		default:
		}

		close(release)
		must(t, testwait.Receive(t, "tx1 PutStanding commit", tx1Done))
		res := testwait.Receive(t, "tx2 RaiseGatewayClass after PutStanding committed", tx2Done)
		must(t, res.err)
		if !res.got.Recorded || !res.got.High || res.got.Seq != 5 {
			t.Fatalf("RaiseGatewayClass after concurrent PutStanding = %+v, want Recorded=true, High=true, Seq=5", res.got)
		}
		if got := readSeq(t, "LEGION-21"); got != 5 {
			t.Fatalf("stored seq = %d, want 5", got)
		}
	})
}
