package main

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openWakeIssues(t *testing.T, issues int) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `insert into projects (key, name, default_assignee) values ('WAK', 'Wakes', 'alice')`); err != nil {
		t.Fatalf("make the project: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		select 'WAK-' || g, 'WAK', g, 'An issue the backlink count counts ' || g, '{"kind":"user","id":"alice"}', 'A'
		from generate_series(1, $1::int) g
	`, issues); err != nil {
		t.Fatalf("make the issues: %v", err)
	}
	return database
}

func storedCountOfWAK1(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce((select count from issue_backlink_counts where issue_key = 'WAK-1' and part = ''), -1)
	`).Scan(&count); err != nil {
		t.Fatalf("read WAK-1's stored count: %v", err)
	}
	return count
}

// TestTheServerCountsAWriteOnItsMarksWake holds configureWakes' wake of the issue backlink count's
// mark loop: a server whose fill has ended and whose marks are all counted stores the count of an
// issue a committed comment cites.
//
// Control: configureWakes without `backlinkMarksWake = listenerHub.Wake(refs.BacklinkMarksChannel)`
// leaves the write's raw mark in the inbox. The loop's probe reads only the issue marks a pass has
// taken, so the count is never stored and the wait for it gives up.
func TestTheServerCountsAWriteOnItsMarksWake(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openWakeIssues(t, 2)
	process := startDispatchProcess(t, database.Pool.Config().ConnString())
	process.waitHealthy(t)
	testwait.Until(t, "the count's fill to end and every mark to be counted", func() (string, bool) {
		var ended, counted bool
		if err := database.Pool.QueryRow(ctx, `
			select exists (select 1 from issue_backlink_count_definitions where fill_ended_at is not null),
			  not exists (select 1 from issue_backlink_marks)
			  and not exists (select 1 from issue_backlink_mark_queue)
			  and not exists (select 1 from issue_backlink_issue_marks)
		`).Scan(&ended, &counted); err != nil {
			t.Fatalf("read the fill's end and the marks: %v", err)
		}
		return fmt.Sprintf("fill ended %t, every mark counted %t\n%s", ended, counted, process.Output.String()), ended && counted
	})

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var comment string
	if err := tx.QueryRow(ctx, `
		insert into comments (issue_key, author, body) values ('WAK-2', '{"kind":"user","id":"alice"}', 'cites WAK-1')
		returning id::text
	`).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	if _, err := tx.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', $1, 'issue', 'WAK-1', 'mentions')`, comment); err != nil {
		t.Fatalf("cite WAK-1: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	testwait.Until(t, "the server to store WAK-1's count of the comment that cites it", func() (string, bool) {
		count := storedCountOfWAK1(t, database)
		return fmt.Sprintf("WAK-1's stored count is %d\n%s", count, process.Output.String()), count == 1
	})
}

// TestEachReleaseOfAClaimWakesTheMarkLoop holds configureWakes' two wakes of a claim's release. The
// mark loop runs with the wakes configureWakes makes and a probe that never ticks, so once a pass has
// skipped an issue, only a release's notice makes the loop pass again. Another transaction holds
// WAK-1's claim while a write cites WAK-1; the loop's pass tries the claim and skips WAK-1; the other
// transaction then commits with the notice a release sends, and the loop counts WAK-1:
//
//   - a-count: the notice of a count stored under another definition, on BacklinkCountsChannel;
//   - a-release: the notice of a claim let go with no count to notify, on BacklinkClaimsChannel.
//
// Control: with configureWakes' Handle of the row's channel gone the loop never passes again, and the
// wait for WAK-1's count gives up.
func TestEachReleaseOfAClaimWakesTheMarkLoop(t *testing.T) {
	t.Parallel()
	for _, release := range []struct{ name, channel, payload string }{
		{"a-count", refs.BacklinkCountsChannel, `{"i":"WAK-1","d":"another-definition","g":1}`},
		{"a-release", refs.BacklinkClaimsChannel, ""},
	} {
		t.Run(release.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			database := openWakeIssues(t, 1)
			exec := func(what, statement string, args ...any) {
				t.Helper()
				if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
					t.Fatalf("%s: %v", what, err)
				}
			}

			claims := storetest.NewCommitBetweenReads("public.issue_backlink_count_claims c where c.issue_key = $1 for update skip locked")
			identity := refs.NewBacklinkIdentity(storetest.Traced(t, database.Pool, claims, nil), "backlink-wakes", slog.New(slog.DiscardHandler))
			if err := identity.Refresh(ctx); err != nil {
				t.Fatalf("register the count definition: %v", err)
			}
			state := &startupState{
				backlinks: identity,
				appCtx:    &routes.AppContext{},
				listenerHub: &pglisten.Hub{Owner: "dispatch", Dial: func(ctx context.Context) (*pgx.Conn, error) {
					return database.Pool.Dedicated(ctx, "dispatch-backlink-wakes")
				}},
			}
			state.configureWakes()
			const marker = "dispatch_test_backlink_wakes"
			var markers atomic.Int64
			state.listenerHub.Handle(marker, func(string) { markers.Add(1) })
			var loops sync.WaitGroup
			loops.Go(func() { state.listenerHub.Run(ctx) })
			loops.Go(func() {
				refs.RunBacklinkMarks(ctx, identity, state.wakes.backlinkMarks, state.wakes.backlinkMarksMembers, nil)
			})
			t.Cleanup(func() {
				cancel()
				loops.Wait()
			})
			counted := func(what string, want int) {
				t.Helper()
				testwait.Until(t, what, func() (int, bool) {
					count := storedCountOfWAK1(t, database)
					return count, count == want
				})
			}
			counted("the loop to count WAK-1 before any write cites it", 0)
			testwait.Until(t, "the hub to hand over every notice sent so far (the markers it has handed over)", func() (int64, bool) {
				exec("notify a marker", `select pg_catalog.pg_notify($1, '')`, marker)
				handed := markers.Load()
				return handed, handed > 0
			})

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction that holds WAK-1's claim: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			held, err := holder.Exec(ctx, `select 1 from issue_backlink_count_claims where issue_key = 'WAK-1' for update`)
			if err != nil || held.RowsAffected() != 1 {
				t.Fatalf("hold WAK-1's claim: %d rows, %v", held.RowsAffected(), err)
			}
			tried := make(chan struct{})
			claims.Arm(func() { close(tried) })
			exec("cite WAK-1", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', gen_random_uuid()::text, 'issue', 'WAK-1', 'mentions')`)
			testwait.Receive(t, "the loop's pass to try WAK-1's claim, which another transaction holds", tried)
			if _, err := holder.Exec(ctx, `select pg_catalog.pg_notify($1, $2)`, release.channel, release.payload); err != nil {
				t.Fatalf("notify the release: %v", err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("let WAK-1's claim go: %v", err)
			}
			counted("the loop, woken by the release's notice, to count the write that cites WAK-1", 1)
		})
	}
}
