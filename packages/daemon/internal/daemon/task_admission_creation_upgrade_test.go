package daemon

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestTaskAdmissionCreationOrderThroughUpgrade(t *testing.T) {
	t.Parallel()
	testdb.RequireUnderBazel(t)
	const creationMigration = 20261226161920
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	creation := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == creationMigration })
	if creation < 1 {
		t.Fatalf("creation migration %d does not follow a legacy schema", creationMigration)
	}

	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	client := dispatch.New(board.base, api.DaemonAPIVersion(), dispatch.BearerTransport(board.token, nil))
	for _, tc := range []struct {
		name, project, status string
		mixed                 bool
	}{
		{name: "mixed todo", project: "UPTOD", status: "todo", mixed: true},
		{name: "all NULL active", project: "UPACT", status: "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			issues := creationUpgradeIssues(t, board, client, tc.project, tc.status)
			later, older := issues[0], issues[1]
			pool := creationUpgradePool(t, tc.project)
			if n, err := pool.PG().Migrate(ctx, all[:creation]); err != nil || n != creation {
				t.Fatalf("apply the legacy schema: %d of %d migrations, %v", n, creation, err)
			}
			for _, issue := range issues {
				if tc.mixed && issue.Key == later.Key {
					continue
				}
				seq := issue.LastSeq
				if tc.status == "in_progress" {
					seq--
				}
				if _, err := pool.Exec(ctx, `insert into dispatch_issues
					(key, project, dispatch_seq, status, status_seq, labels, labels_seq, rank, rank_seq)
					values ($1, $2, $3, $4, $3, $5, $3, 'A', $3)`, issue.Key, tc.project, seq, issue.Status, issue.Labels); err != nil {
					t.Fatalf("store the legacy Dispatch copy of %s: %v", issue.Key, err)
				}
			}
			if n, err := pool.PG().Migrate(ctx, all); err != nil || n != len(all)-creation {
				t.Fatalf("upgrade the legacy schema: %d of %d migrations, %v", n, len(all)-creation, err)
			}

			w := tickRuntimeIn(t, pool, client, tc.project)
			w.repositories = newRepositories(tc.project, ghrepo.Renames{})
			w.life = ctx
			w.issueReconcileWake = make(chan struct{}, 1)
			if err := w.configureTaskWorkflow(config.Config{Project: tc.project}, client); err != nil {
				t.Fatalf("configure the task workflow and relist hook: %v", err)
			}
			var rereads []string
			w.admission.UseTaskReader(func(key string) {
				rereads = append(rereads, key)
				var slotted bool
				if err := pool.QueryRow(ctx, `select exists(select 1 from slots where issue = $1)`, key).Scan(&slotted); err != nil || !slotted {
					t.Errorf("admitted task reread of %s saw a committed slot = %t, %v", key, slotted, err)
				}
			})
			if tc.mixed {
				mirror := blockers.NewMirror(w.records, tc.project)
				if _, err := intake.ApplyFact(ctx, pool, "dispatch", "observed-"+later.Key, intake.ObservedIssue(later), mirror); err != nil {
					t.Fatalf("apply the Dispatch issue read for %s: %v", later.Key, err)
				}
			}
			if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
				for i, issue := range issues {
					root := record.Issue{Key: issue.Key, Tree: issue.Key, Project: tc.project, Title: issue.Title,
						Phase: phase.Admitted, Generation: 1, Status: issue.Status, DispatchStatus: issue.Status,
						Rank: "A", HandedOver: true, LastDispatchSeq: issue.LastSeq,
						Repo: issue.ResolvedRepo, GitHubRepo: issue.ResolvedRepo, DefaultBranch: "main"}
					if _, err := seedIssueAt(ctx, tx, w.records, root, phase.Admitted); err != nil {
						return err
					}
					moved := later.CreatedAt.Add(time.Duration(i+1) * time.Hour)
					if tag, err := tx.Exec(ctx, `update issues set moved_at = $2 where key = $1`, issue.Key, moved); err != nil || tag.RowsAffected() != 1 {
						return fmt.Errorf("record the movement date of %s: %v (%v)", issue.Key, err, tag)
					}
					if tc.status == "in_progress" {
						if err := openTreeTx(ctx, tx, tc.project, issue.Key); err != nil {
							return err
						}
					}
				}
				return w.records.PutRankState(ctx, tx, tc.project, record.RankState{
					Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: time.Now().UTC()},
				})
			}); err != nil {
				t.Fatalf("record the two unslotted contenders: %v", err)
			}

			before := creationUpgradeCopies(t, w, later.Key, older.Key)
			if before[1].CreatedAt != nil || tc.mixed != (before[0].CreatedAt != nil) ||
				(tc.mixed && !before[0].CreatedAt.Equal(later.CreatedAt)) {
				t.Fatalf("unexpected creation facts in the upgraded store: %+v", before)
			}
			if err := w.reconcileTaskAdmission(ctx, nil, false); err != nil {
				t.Fatalf("reconcile admission before the listing: %v", err)
			}
			slots, starts := creationUpgradeGrants(t, pool)
			if len(slots) != 0 || len(starts) != 0 || len(rereads) != 0 {
				t.Errorf("before the Dispatch listing, contested admission persisted slots %+v, architect starts %+v, rereads %v; want none", slots, starts, rereads)
			}

			if !w.issueReconcileOwed.all {
				t.Fatal("contested admission did not schedule a fresh Dispatch listing")
			}
			select {
			case <-w.issueReconcileWake:
				w.reconcileOwed(ctx)
			default:
				t.Fatal("the scheduled Dispatch listing did not wake the reconciler")
			}
			if w.owesIssueReconcile() {
				t.Error("the Dispatch HTTP listing did not settle the owed reconciliation")
			}
			after := creationUpgradeCopies(t, w, later.Key, older.Key)
			for i, copy := range after {
				if copy.CreatedAt == nil || !copy.CreatedAt.Equal(issues[i].CreatedAt) {
					t.Errorf("the Dispatch listing left creation of %s at %v, want %s", copy.Key, copy.CreatedAt, issues[i].CreatedAt)
				}
				if tc.status == "in_progress" {
					copy.CreatedAt = nil
					if !reflect.DeepEqual(copy, before[i]) {
						t.Errorf("the listing changed the active mirror beyond creation: before %+v, after %+v", before[i], copy)
					}
				}
			}

			slots, starts = creationUpgradeGrants(t, pool)
			if len(slots) != 1 || slots[0].Index != 0 || slots[0].Issue != older.Key {
				t.Errorf("slots after the Dispatch listing = %+v, want slot 0 for earlier-created %s", slots, older.Key)
			}
			if len(rereads) == 0 || slices.ContainsFunc(rereads, func(key string) bool { return key != older.Key }) {
				t.Errorf("admitted issue rereads = %v, want only %s after its grant", rereads, older.Key)
			}
			if tc.status == "todo" && (len(starts) != 1 || starts[0].Issue != older.Key ||
				starts[0].Entry != 1 || !strings.Contains(starts[0].Task, older.Key)) {
				t.Errorf("queued architect starts = %+v, want the first turn for %s with its issue in the prompt", starts, older.Key)
			}
		})
	}
}

func creationUpgradePool(t *testing.T, project string) *store.Pool {
	t.Helper()
	dsn := testdb.PlainDatabase(t, "legion_creation_upgrade")
	cfg, err := pg.PoolConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	pool := store.NewPool(raw)
	pool.UseProject(project)
	t.Cleanup(pool.Close)
	return pool
}

func creationUpgradeIssues(t *testing.T, board *scratchDispatch, client *dispatch.HTTPClient, project, status string) []dispatch.Issue {
	t.Helper()
	const repo = "acme/widgets"
	scratchProject(t, board.base, project, repo)
	keys := []string{
		createBlockersIssue(t, board.base, project, "Release the build cache", "", nil),
		createBlockersIssue(t, board.base, project, "Prepare the data export", "", nil),
	}
	if keys[0] >= keys[1] {
		t.Fatalf("Dispatch issued keys %v out of local key order", keys)
	}
	ctx := t.Context()
	source, err := pgx.Connect(ctx, board.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = source.Close(context.Background()) })
	later := time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)
	var issues []dispatch.Issue
	for i, key := range keys {
		movedByPerson(t, board.base, key, status)
		created := later.Add(-time.Duration(i) * time.Hour)
		if tag, err := source.Exec(ctx, `update issues set created_at = $2 where key = $1`, key, created); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set scratch Dispatch creation of %s: %v (%v)", key, err, tag)
		}
		issue, err := client.IssueRow(ctx, key)
		if err != nil || issue.Key != key || issue.Project != project || issue.Status != status || issue.LastSeq < 2 ||
			!issue.HandedOver || issue.ResolvedRepo != repo || !issue.CreatedAt.Equal(created) {
			t.Fatalf("read the scratch Dispatch issue %s at %s: %+v, %v", key, created, issue, err)
		}
		issues = append(issues, issue)
	}
	return issues
}

func creationUpgradeCopies(t *testing.T, w *workflowRuntime, keys ...string) []record.DispatchIssueRow {
	t.Helper()
	var copies []record.DispatchIssueRow
	if err := store.TransactWith(t.Context(), w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		copies, err = w.records.DispatchIssuesOf(ctx, tx, keys)
		return err
	}); err != nil {
		t.Fatalf("read the upgraded Dispatch copies: %v", err)
	}
	if len(copies) != len(keys) {
		t.Fatalf("the daemon has Dispatch copies %+v, want both %v", copies, keys)
	}
	for i, copy := range copies {
		if copy.Key != keys[i] {
			t.Fatalf("the daemon has Dispatch copies %+v, want %v in key order", copies, keys)
		}
	}
	return copies
}

type creationUpgradeStart struct {
	Issue string
	Entry int64
	Task  string
}

func creationUpgradeGrants(t *testing.T, pool *store.Pool) ([]record.Slot, []creationUpgradeStart) {
	t.Helper()
	ctx := t.Context()
	var slots []record.Slot
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		slots, err = record.NewStore().Slots(ctx, tx)
		return err
	}); err != nil {
		t.Fatalf("read committed admission slots: %v", err)
	}
	rows, err := pool.Query(ctx, `select issue, coalesce((payload->>'entry')::bigint, 0), coalesce(payload->>'task', '')
		from outbox where kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect' order by id`)
	if err != nil {
		t.Fatalf("read committed architect starts: %v", err)
	}
	starts, err := pgx.CollectRows(rows, pgx.RowToStructByPos[creationUpgradeStart])
	if err != nil {
		t.Fatalf("decode committed architect starts: %v", err)
	}
	return slots, starts
}
