//go:build outbox_fence_integration

package outboxread_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// This binary imports record, whose init registers the real outbox decoder. The
// ordinary outboxread tests need an empty registry or install their own decoder.
func TestMain(m *testing.M) {
	os.Exit(testpg.Main("legion_outbox_fence_test", m.Run))
}

const (
	fenceProject = "TEST"
	fenceIssueA  = "TEST-1"
	fenceIssueB  = "TEST-2"
	fenceChildA  = "TEST-3"
	fenceLease   = "outbox-fence-test"
	fenceHead    = "0123456789abcdef0123456789abcdef01234567"
	fencePodUID  = "fence-pod-uid"
	fenceReplace = "replace-fence-pod-"
)

// TestALockReadableStatementInAFencedTransactionTouchesOnlyHeldTrees exercises
// the writers, not copies of their SQL. For example, A's status write matches
// B's drop candidate except for its issue. Another connection locks A before
// B runs: even a foreign SELECT FOR UPDATE with no subsequent write fails.
// Release recording and replacement completion check their own writes instead of a wake-row
// rewrite: neither operation edits a queued wake now.
func TestALockReadableStatementInAFencedTransactionTouchesOnlyHeldTrees(t *testing.T) {
	testdb.RequireUnderBazel(t)
	for _, tc := range fencedOutboxWriters() {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := testpg.CloneStore(t, "outbox_fence")
			st.Pool().UseProject(fenceProject)
			if st.Pool().Config().MaxConns < 2 {
				t.Fatal("the fence test needs two database connections, one for each tree")
			}
			now := time.Now().UTC().Truncate(time.Microsecond)
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, $1, $4, 'tree A', 'implementing', 1, 'in_progress', 'A', 1),
				       ($2, $2, $4, 'tree B', 'implementing', 1, 'in_progress', 'B', 1),
				       ($3, $1, $4, 'in tree A', 'implementing', 1, 'in_progress', 'C', 1)`,
				fenceIssueA, fenceIssueB, fenceChildA, fenceProject); err != nil {
				t.Fatal(err)
			}
			a := plantFencedOutboxRow(t, st, tc, fenceIssueA, now, false)
			unreadable := plantFencedOutboxRow(t, st, tc, fenceChildA, now, true)
			b := plantFencedOutboxRow(t, st, tc, fenceIssueB, now, false)
			if tc.setup != nil {
				if err := tc.setup(ctx, st, now); err != nil {
					t.Fatalf("seed the writer's prerequisites: %v", err)
				}
			}
			aBefore := fencedOutboxSnapshot(t, st, a.ID)
			unreadableBefore := fencedOutboxSnapshot(t, st, unreadable.ID)
			bBefore := fencedOutboxSnapshot(t, st, b.ID)
			if aBefore == "" || unreadableBefore == "" || bBefore == "" {
				t.Fatal("all three seeded rows must be visible before the writer runs")
			}

			err := store.TransactScoped(ctx, st.Pool(), "check the outbox issue write fence", treelock.ForIssues(fenceIssueB), func(ctx context.Context, tx pgx.Tx) error {
				if err := requireOutboxFenceB(ctx, tx); err != nil {
					return err
				}
				// Check the real trigger before holding the row from the other connection.
				// The savepoint handles an expected SQL error without a fallback to exclusive.
				err := pgx.BeginFunc(ctx, tx, func(sp pgx.Tx) error {
					_, err := sp.Exec(ctx, `update outbox set attempts = attempts + 1 where id = $1`, a.ID)
					return err
				})
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "LGT01" {
					return fmt.Errorf("direct write to A: got %v, want the outbox trigger's LGT01", err)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}

			other, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer other.Rollback(context.Background())
			for _, row := range []record.OutboxRow{a, unreadable} {
				var locked int64
				if err := other.QueryRow(ctx, `select id from outbox where id = $1 for update nowait`, row.ID).Scan(&locked); err != nil || locked != row.ID {
					t.Fatalf("lock tree A's row %d: got %d, %v", row.ID, locked, err)
				}
			}
			err = store.TransactScoped(ctx, st.Pool(), tc.name, treelock.ForIssues(fenceIssueB), func(ctx context.Context, tx pgx.Tx) error {
				if err := requireOutboxFenceB(ctx, tx); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `set local lock_timeout = '150ms'`); err != nil {
					return err
				}
				if tc.runOnStore != nil {
					return tc.runOnStore(ctx, st, b, now)
				}
				return tc.run(ctx, tx, b, now)
			})
			if err != nil {
				t.Fatalf("writer under B's fence (A's rows are locked): %v", err)
			}
			bAfter := fencedOutboxSnapshot(t, st, b.ID)
			if tc.check != nil {
				tc.check(t, st, b)
				if bAfter != bBefore {
					t.Errorf("the readable B row changed: before %s, after %s", bBefore, bAfter)
				}
			} else if bAfter == bBefore {
				t.Errorf("the readable B sibling did not change: %s", bAfter)
			}
			if got := fencedOutboxSnapshot(t, st, a.ID); got != aBefore {
				t.Errorf("the readable A row changed: before %s, after %s", aBefore, got)
			}
			if got := fencedOutboxSnapshot(t, st, unreadable.ID); got != unreadableBefore {
				t.Errorf("the unreadable A row changed: before %s, after %s", unreadableBefore, got)
			}
		})
	}
}

func requireOutboxFenceB(ctx context.Context, tx pgx.Tx) error {
	var fence string
	if err := tx.QueryRow(ctx, `select coalesce(current_setting('legion.fence', true), '')`).Scan(&fence); err != nil {
		return err
	}
	if want := "trees:" + fenceIssueB + ";issues:;project:" + fenceProject; fence != want {
		return fmt.Errorf("transaction fence = %q, want %q (only B, no exclusive retry)", fence, want)
	}
	return nil
}

func fencedOutboxSnapshot(t *testing.T, st *store.Store, id int64) string {
	t.Helper()
	var snapshot string
	err := st.Pool().QueryRow(t.Context(), `select to_jsonb(outbox)::text from outbox where id = $1`, id).Scan(&snapshot)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	return snapshot
}

func plantFencedOutboxRow(t *testing.T, st *store.Store, tc fencedOutboxWriter, issue string, now time.Time, unreadable bool) record.OutboxRow {
	t.Helper()
	row, err := record.NewOutboxRow(issue, tc.payload(issue), now.Add(tc.due))
	if err != nil {
		t.Fatal(err)
	}
	if tc.heldCatchUp {
		row.NextAt = record.CatchUpHeldAt
	}
	if tc.leased || unreadable {
		until := now.Add(time.Hour)
		row.LeaseToken, row.LeaseUntil = fenceLease, &until
		if tc.queuedAgain {
			row.LeaseToken += "+queued-again"
		}
	}
	var crit string
	if unreadable {
		// A newer writer's field that this build does not understand. Give the row
		// a nonzero attempt count and an active lease as preservation sentinels.
		crit = `{"crit":["futureField"],"futureField":1}`
		row.Attempts, row.LastError = 3, "unreadable row's previous error"
	} else {
		crit = `{}`
	}
	if err := st.Pool().QueryRow(t.Context(), `insert into outbox
		(kind, issue, payload, attempts, next_at, last_error, created_at, lease_token, lease_until, lane)
		values ($1, $2, $3::jsonb || $4::jsonb, $5, $6, $7, $8, $9, $10, $11) returning id, payload`,
		string(row.Kind), issue, string(row.Payload), crit, row.Attempts, row.NextAt, row.LastError,
		now, row.LeaseToken, row.LeaseUntil, string(record.LaneOf(row.Kind))).Scan(&row.ID, &row.Payload); err != nil {
		t.Fatal(err)
	}
	if _, refusal := record.DecodeOutboxPayload(row); (refusal != nil) != unreadable {
		t.Fatalf("row %d (%s %s) readability: got %v, want unreadable = %t", row.ID, row.Kind, issue, refusal, unreadable)
	}
	return row
}

type fencedOutboxWriter struct {
	name                             string
	payload                          func(string) record.OutboxPayload
	due                              time.Duration
	leased, heldCatchUp, queuedAgain bool
	setup                            func(context.Context, *store.Store, time.Time) error
	run                              func(context.Context, pgx.Tx, record.OutboxRow, time.Time) error
	runOnStore                       func(context.Context, *store.Store, record.OutboxRow, time.Time) error
	check                            func(*testing.T, *store.Store, record.OutboxRow)
}

// The operations that run outside tree scope are not called here:
// countIntakeGiveUp, EnqueueGatedSteps, EnqueueProjectController,
// FinishStateRows, MarkPauseHeldRows, Resume and ExpeditePauseStops.
// RenameIssueRepository and CancelIssueRelease take the exclusive barrier.
// TestAnEndedObligationDropsOnlyItsReadableUnleasedPoints in workflowcore checks DropEndedCorePoints.
func fencedOutboxWriters() []fencedOutboxWriter {
	records := record.NewStore()
	start := func(issue string) record.OutboxPayload {
		return record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: 1, Task: "Implement."}
	}
	mergeRead := func(issue string) record.OutboxPayload {
		return record.MergeRead{Issue: issue, Generation: 3, Requester: record.RequesterPerson, Request: "issue.updated todo by user:a-person"}
	}
	catchUp := func(string) record.OutboxPayload {
		return record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "the tree", CatchUp: &record.CatchUp{Generation: 1, Launch: 1}}
	}
	markedStart := func(issue string) record.OutboxPayload {
		return record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleMerger, Phase: phase.Merging, Generation: 1, Task: "Merge.", NeedsSlot: true}
	}
	release := func(issue string) record.OutboxPayload {
		return record.IssueRelease{Tree: issue, Generation: 1, TreeGeneration: 1}
	}
	workspaceTaken := func(string) record.OutboxPayload {
		return record.Notice{Kind: record.WorkspaceTakenNotice, Role: claim.RoleArchitect, Reason: "The pod is gone."}
	}
	bindSlots := func(ctx context.Context, st *store.Store, now time.Time) error {
		return store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			for _, issue := range []string{fenceIssueA, fenceIssueB} {
				if err := records.BindSlot(ctx, tx, issue, record.SlotBinding{Tree: issue, Generation: 1,
					Task: "task", PullRequest: 42, ReviewEntry: 1, Head: fenceHead, ApprovedAt: now}); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return []fencedOutboxWriter{
		{name: "DropStatusWrites", payload: func(string) record.OutboxPayload {
			return record.OrdinaryStatusWrite("testing", "in_progress", "")
		}, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			return records.DropStatusWrites(ctx, tx, row.Issue)
		}},
		{name: "DropSetBacksOver", payload: func(string) record.OutboxPayload {
			return record.ReassertStatusWrite("testing", "in_progress", 7)
		}, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			return records.DropSetBacksOver(ctx, tx, row.Issue, "in_progress")
		}},
		{name: "DropRetroQueued", payload: func(issue string) record.OutboxPayload {
			return record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleReviewer, Generation: 1, Task: "Rate the run.", RetroRun: 3}
		}, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			return records.DropRetroQueued(ctx, tx, row.Issue, 3)
		}},
		{name: "DropCatchUps", payload: catchUp, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			_, err := records.DropCatchUps(ctx, tx, row.Issue)
			return err
		}},
		{name: "ReleaseHeldCatchUp", payload: catchUp, heldCatchUp: true, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			_, err := record.ReleaseHeldCatchUp(ctx, tx, row.ID, record.CatchUpLetOut{At: now, Turns: 2})
			return err
		}},
		{name: "TakeOverMergeRead", payload: mergeRead, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			return records.TakeOverMergeRead(ctx, tx, row.Issue, claim.RoleArchitect, "the later request", "")
		}},
		{name: "RefreshMergeRead", payload: mergeRead, due: time.Hour, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			_, err := records.RefreshMergeRead(ctx, tx, row.Issue, now)
			return err
		}},
		{name: "CancelMergeRead", payload: mergeRead, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			return records.CancelMergeRead(ctx, tx, row.Issue)
		}},
		{name: "MarkMergeUnreadTold", payload: mergeRead, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			return records.MarkMergeUnreadTold(ctx, tx, row.ID, now)
		}},
		{name: "CheckpointMergeRead", payload: mergeRead, leased: true, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			_, err := store.CheckpointMergeRead(ctx, tx, row.ID, fenceLease, json.RawMessage(`{"stage":"links"}`))
			return err
		}},
		{name: "ClaimRow", payload: start, due: -time.Minute, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			_, _, err := records.ClaimRow(ctx, tx, row.ID, now, time.Minute)
			return err
		}},
		{name: "RenewOutboxLease", payload: start, leased: true, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			_, _, err := records.RenewOutboxLease(ctx, tx, row.ID, fenceLease, now.Add(2*time.Hour))
			return err
		}},
		{name: "ExpediteOutbox", payload: start, due: time.Hour, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			_, err := records.ExpediteOutbox(ctx, tx, row, now)
			return err
		}},
		{name: "FinishLeasedOutbox", payload: start, leased: true, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			return records.FinishLeasedOutbox(ctx, tx, row.ID, fenceLease)
		}},
		{name: "FinishLeasedOutboxQueuedAgain", payload: start, leased: true, queuedAgain: true, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			return records.FinishLeasedOutbox(ctx, tx, row.ID, fenceLease)
		}},
		{name: "RetryOutbox", payload: start, leased: true, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			return records.RetryOutbox(ctx, tx, row.ID, fenceLease, now.Add(time.Minute), "retry the B row", nil)
		}},
		{name: "DropOutboxRow", payload: start, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			_, err := records.DropOutboxRow(ctx, tx, row)
			return err
		}},
		{name: "DropOutboxRows", payload: start, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			return records.DropOutboxRows(ctx, tx, []int64{row.ID})
		}},
		{name: "EnqueueStart", payload: start, due: time.Hour, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			replacement, err := record.NewOutboxRow(row.Issue, record.SuperviseRequest{Op: "start", Tree: row.Issue,
				Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: 1, Task: "Implement again."}, now)
			if err != nil {
				return err
			}
			return records.EnqueueStart(ctx, tx, replacement)
		}},
		{name: "EnqueueDesignGates", leased: true, payload: func(issue string) record.OutboxPayload {
			return record.DesignGatesPublish{Issue: issue, Gates: []record.DesignGateDocument{{Step: record.DesignStepSpec, ArtifactID: "artifact-1"}}}
		}, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			return records.EnqueueDesignGates(ctx, tx, record.DesignGatesPublish{Issue: row.Issue,
				Gates: []record.DesignGateDocument{{Step: record.DesignStepSpec, ArtifactID: "artifact-2"}}}, now)
		}},
		{name: "EnqueueRoleHolders", due: time.Hour, payload: func(issue string) record.OutboxPayload {
			return record.RoleHoldersPublish{Issue: issue}
		}, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			_, err := store.EnqueueRoleHolders(ctx, tx, fenceProject, row.Issue, now)
			return err
		}},
		{name: "EnqueueGatewayClass", due: time.Hour, leased: true, payload: func(issue string) record.OutboxPayload {
			return record.GatewayClass{Issue: issue, SandboxUID: "uid-1"}
		}, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			trigger, err := record.NewOutboxRow(row.Issue, record.GatewayClass{Issue: row.Issue, SandboxUID: "uid-1"}, now)
			if err != nil {
				return err
			}
			return records.Enqueue(ctx, tx, trigger)
		}},
		{name: "EnqueueTaskBranch", payload: func(string) record.OutboxPayload {
			return record.TaskBranch{Generation: 2, Task: "b", Heads: map[string]string{"legion/TEST-2.a": fenceHead}}
		}, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			newer, err := record.NewOutboxRow(row.Issue, record.TaskBranch{Generation: 2, Task: "b"}, now)
			if err != nil {
				return err
			}
			return records.Enqueue(ctx, tx, newer)
		}},
		{name: "CheckpointTaskBranch", leased: true, payload: func(string) record.OutboxPayload {
			return record.TaskBranch{Generation: 2, Task: "b"}
		}, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			_, _, err := store.CheckpointTaskBranch(ctx, tx, row.ID, fenceLease, map[string]string{"legion/TEST-2.a": fenceHead})
			return err
		}},
		{name: "ClearSlotBinding", payload: markedStart, setup: bindSlots, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			return records.ClearSlotBinding(ctx, tx, row.Issue)
		}},
		{name: "ClearTreeGeneration", payload: markedStart, setup: bindSlots, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			_, err := records.ClearTreeGeneration(ctx, tx, row.Issue, 1,
				func(context.Context, pgx.Tx, string, record.KeptDecisions, []record.QueuedChanges) error { return nil })
			return err
		}},
		{name: "NameUndeliveredHookPrompt", due: time.Hour, payload: func(issue string) record.OutboxPayload {
			return record.UndeliveredHookPrompts{Role: claim.RoleTester, Paragraphs: []string{"first"}}.Message(issue)
		}, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, now time.Time) error {
			_, _, err := records.NameUndeliveredHookPrompt(ctx, tx, row.Issue, claim.RoleTester, "second", now, time.Hour)
			return err
		}},
		{name: "DropUnfencedCheckWakes", payload: func(string) record.OutboxPayload {
			return record.CheckWakeDue{Look: 2, OpenedAt: time.Unix(1, 0).UTC(), Reason: "the tester's own wake"}
		}, run: func(ctx context.Context, tx pgx.Tx, row record.OutboxRow, _ time.Time) error {
			return records.DropUnfencedCheckWakes(ctx, tx, record.ProductionCheck{
				Issue: row.Issue, OpenedAt: time.Unix(1, 0).UTC(), Generation: 1,
			})
		}},
		{name: "RecordPodRelease", payload: release, setup: seedFencedRelease, check: checkFencedRelease, runOnStore: func(ctx context.Context, st *store.Store, row record.OutboxRow, now time.Time) error {
			id, wrote, err := st.RecordPodRelease(ctx, store.PodRelease{Project: "test", Issue: row.Issue, Generation: 1, At: now})
			if err == nil && (!wrote || id == 0) {
				return fmt.Errorf("record the release of %s: id %d, wrote %t, want a fresh record", row.Issue, id, wrote)
			}
			return err
		}},
		{name: "FinishPodReplacement", payload: workspaceTaken, setup: seedFencedReplacement, check: checkFencedReplacement, runOnStore: func(ctx context.Context, st *store.Store, row record.OutboxRow, now time.Time) error {
			finish, err := st.FinishPodReplacement(ctx, "test", row.Issue, fenceReplace+row.Issue, nil, func([]store.PodReplacement) (*store.IdleReleaseRow, error) {
				notice, err := record.NewOutboxRow(row.Issue, workspaceTaken(row.Issue), now)
				if err != nil {
					return nil, err
				}
				return &store.IdleReleaseRow{Kind: string(notice.Kind), Lane: string(record.LaneOf(notice.Kind)), Payload: notice.Payload}, nil
			})
			if err == nil && (!finish.Found || !finish.Told) {
				return fmt.Errorf("finish the replacement of %s: %+v, want a finished record and its notice", row.Issue, finish)
			}
			return err
		}},
	}
}

func seedFencedRelease(ctx context.Context, st *store.Store, _ time.Time) error {
	marks, err := st.Pool().Exec(ctx, `insert into issue_releases
		(project, issue, generation, boundary_row, started_row, role, first_row, last_row, kind, committed)
		select 'test', issue, 1, id, 0, '', id, id, 'unowned', true from outbox
		where kind = 'issue_release' and issue in ($1, $2)`, fenceIssueA, fenceIssueB)
	if err == nil && marks.RowsAffected() != 2 {
		return fmt.Errorf("seeded %d release marks, want one per root", marks.RowsAffected())
	}
	return err
}

func checkFencedRelease(t *testing.T, st *store.Store, row record.OutboxRow) {
	t.Helper()
	var all, forB int
	err := st.Pool().QueryRow(t.Context(), `select count(*), count(*) filter
		(where r.issue = $1 and m.boundary_row = $2 and r.generation = 1)
		from pod_releases r left join issue_releases m on m.id = r.issue_release_id
		where r.project = 'test'`, row.Issue, row.ID).Scan(&all, &forB)
	if err != nil || all != 1 || forB != 1 {
		t.Fatalf("release records = %d total, %d for B's mark, err %v; want one record for B alone", all, forB, err)
	}
}

func seedFencedReplacement(ctx context.Context, st *store.Store, _ time.Time) error {
	for _, issue := range []string{fenceIssueA, fenceIssueB} {
		if err := st.RecordPodReplacement(ctx, "test", store.PodReplacement{
			Operation: fenceReplace + issue, Issue: issue, PodUID: fencePodUID,
			Act: runtime.PodAct(fencePodUID), Record: []byte(`{}`),
		}); err != nil {
			return err
		}
	}
	return nil
}

func checkFencedReplacement(t *testing.T, st *store.Store, row record.OutboxRow) {
	t.Helper()
	var all, forA int
	err := st.Pool().QueryRow(t.Context(), `select count(*), count(*) filter (where issue = $1)
		from pod_replacements where project = 'test'`, fenceIssueA).Scan(&all, &forA)
	if err != nil || all != 1 || forA != 1 {
		t.Fatalf("standing replacement records = %d total, %d for A, err %v; want A alone", all, forA, err)
	}
	var notice record.OutboxRow
	notice.Issue = row.Issue
	var notices int
	err = st.Pool().QueryRow(t.Context(), `select id, kind, payload, lane, count(*) over () from outbox
		where issue = $1 and id <> $2`, row.Issue, row.ID).Scan(&notice.ID, &notice.Kind, &notice.Payload, &notice.Lane, &notices)
	if err != nil || notices != 1 {
		t.Fatalf("new notices for %s = %d, err %v; want exactly one", row.Issue, notices, err)
	}
	payload, refusal := record.DecodeOutboxPayload(notice)
	if n, ok := payload.(record.Notice); refusal != nil || !ok || n.Kind != record.WorkspaceTakenNotice || notice.Lane != record.LaneBoard {
		t.Fatalf("new row for %s = %+v, payload %+v, refusal %v; want a readable workspace-taken notice in the board lane", row.Issue, notice, payload, refusal)
	}
}
