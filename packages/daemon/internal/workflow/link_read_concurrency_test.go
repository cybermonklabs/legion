package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestNativeLinkWritersSerializeBothRenameSpellings(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"native against native", "native against upgraded legacy", "legacy attaches before native"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			records := record.NewStore()
			first, second := clearedIssue("LEGION-301"), clearedIssue("LEGION-302")
			first.Repo, first.GitHubRepo = "old/widgets", "old/widgets"
			second.Repo, second.GitHubRepo, second.Rank = "new/widgets", "new/widgets", "V"
			seedIssue(t, pool, first)
			seedIssue(t, pool, second)
			renamed := ghrepo.MustRenames(ghrepo.MustRename("old/widgets", "new/widgets"))
			engine := New(records, Config{Project: "LEGION", RepositoryRenames: renamed, Repositories: testRepositories}, nil, testCore)
			engine.UseNativeLinks(NativeLinks{Owns: func(key string) bool { return key == first.Key || key == second.Key }})
			read := func(issue record.Issue) intake.DispatchIssue {
				return intake.DispatchIssue{Key: issue.Key, Seq: 5, Observed: true, LinksKnown: true,
					Links: []intake.PullRequestLink{{Repo: issue.Repo, Number: 5}}}
			}
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			var aTicket, bTicket int64
			seedRecord(t, pool, func(tx pgx.Tx) error {
				var err error
				aTicket, err = records.LinkReadTicket(ctx, tx)
				if err != nil {
					return err
				}
				bTicket, err = records.LinkReadTicket(ctx, tx)
				return err
			})
			attachLegacy := func(tx pgx.Tx) error {
				if err := record.TakePullRequestKeys(ctx, tx, []int{5}); err != nil {
					return err
				}
				return recordtest.SeedPullRequestLinks(ctx, tx, second.Key, record.PullRequestLink{Repo: second.Repo, Number: 5})
			}
			if name == "legacy attaches before native" {
				seedRecord(t, pool, attachLegacy)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					result, err := engine.TakeReadLinks(ctx, tx, read(first), aTicket)
					if err == nil && (len(result.Held) != 1 || result.Held[0].Issue != second.Key) {
						t.Errorf("native read reports %+v, want the already recorded legacy alias holder", result)
					}
					return err
				})
				if got := storedLinks(t, pool, first.Key); len(got) != 0 {
					t.Fatalf("native read wrote an alias beside the legacy holder: %+v", got)
				}
				return
			}
			a, err := pool.Begin(ctx)
			check(err)
			defer a.Rollback(ctx)
			wrote, err := engine.TakeReadLinks(ctx, a, read(first), aTicket)
			check(err)
			if wrote.Stale || len(wrote.Freed)+len(wrote.Held) != 0 {
				t.Fatalf("the first read stopped before the commit boundary: %+v", wrote)
			}
			b, err := pool.Begin(ctx)
			check(err)
			defer b.Rollback(ctx)
			var waiter int
			check(b.QueryRow(ctx, "select pg_backend_pid()").Scan(&waiter))
			type outcome struct {
				result LinkRead
				err    error
			}
			done := make(chan outcome, 1)
			native := name == "native against native"
			go func() {
				if native {
					result, err := engine.TakeReadLinks(ctx, b, read(second), bTicket)
					done <- outcome{result: result, err: err}
					return
				}
				done <- outcome{err: attachLegacy(b)}
			}()
			var early *outcome
			testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "alias writer's number lock wait or unprotected write", func() bool {
				select {
				case result := <-done:
					early = &result
					return true
				default:
				}
				var waiting bool
				check(pool.QueryRow(ctx, `select exists(select 1 from pg_locks
					where pid = $1 and locktype = 'advisory' and classid = 1208005 and objid = 5 and not granted)`, waiter).Scan(&waiting))
				return waiting
			})
			if early != nil {
				check(early.err)
				check(b.Commit(ctx))
				if native {
					check(a.Commit(ctx))
					var count int
					check(pool.QueryRow(ctx, "select count(*) from pull_request_links where number = 5").Scan(&count))
					t.Fatalf("two native writes finished their alias checks before either committed; number 5 now has %d owners", count)
				}
				seedRecord(t, pool, func(tx pgx.Tx) error { return recordtest.ReleasePullRequestLinks(ctx, tx, second.Key) })
				check(a.Commit(ctx))
				var freed int64
				check(pool.QueryRow(ctx, `select link_freed_seq from processed_events
					where source = 'pull-request-link-freed' and event_id = 'new/widgets#5'`).Scan(&freed))
				t.Fatalf("legacy attached and freed before the native commit with mark %d after ticket %d; native links = %+v",
					freed, aTicket, storedLinks(t, pool, first.Key))
			}
			check(a.Commit(ctx))
			secondResult := testwait.Receive(t, "second alias writer after the first commit", done)
			check(secondResult.err)
			check(b.Commit(ctx))
			if native {
				if held := secondResult.result.Held; len(held) != 1 || held[0].Issue != first.Key || held[0].Repo != first.Repo {
					t.Fatalf("the second native read saw %+v, want the first native holder under its alias", secondResult.result)
				}
				if links := storedLinks(t, pool, second.Key); len(links) != 0 {
					t.Fatalf("the second native issue holds %+v after the first commit, want none", links)
				}
			} else if links := storedLinks(t, pool, second.Key); len(links) != 1 || links[0].Repo != second.Repo {
				t.Fatalf("the legacy path did not resume its own alias after native commit: %+v", links)
			}
			if links := storedLinks(t, pool, first.Key); len(links) != 1 || links[0].Repo != first.Repo {
				t.Fatalf("the first issue holds %+v, want only its own alias", links)
			}
		})
	}
}

func TestARenameRecordsDebtForALinkHeldByAnotherIssue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	records := record.NewStore()
	first, second := clearedIssue("LEGION-301"), clearedIssue("LEGION-302")
	const from, to = "old/widgets", "new/widgets"
	const revision = 5
	first.Repo, first.GitHubRepo = from, from
	second.Repo, second.GitHubRepo, second.Rank = to, to, "V"
	seedIssue(t, pool, first)
	seedIssue(t, pool, second)
	renames := ghrepo.MustRenames(ghrepo.MustRename(from, to))
	engine := New(records, Config{Project: first.Project, RepositoryRenames: renames, Repositories: testRepositories}, nil, testCore)
	engine.UseNativeLinks(NativeLinks{Owns: func(key string) bool { return key == first.Key }})
	take := func(repo string) {
		t.Helper()
		var ticket int64
		seedRecord(t, pool, func(tx pgx.Tx) (err error) {
			ticket, err = records.LinkReadTicket(ctx, tx)
			return err
		})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			read := intake.DispatchIssue{Key: first.Key, Seq: revision, Observed: true, LinksKnown: true,
				Links: []intake.PullRequestLink{{Repo: repo, Number: 5}}}
			result, err := engine.TakeReadLinks(ctx, tx, read, ticket)
			if err == nil && (result.Stale || len(result.Held)+len(result.Freed) != 0) {
				t.Errorf("take %s#5 at revision %d: %+v", repo, revision, result)
			}
			return err
		})
		if links := storedLinks(t, pool, first.Key); len(links) != 1 || links[0].Repo != repo || links[0].Number != 5 {
			t.Fatalf("read at revision %d recorded %+v, want %s#5", revision, links, repo)
		}
	}
	take(from)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return recordtest.SeedPullRequestLinks(ctx, tx, second.Key, record.PullRequestLink{Repo: to, Number: 5})
	})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := record.RenameIssueRepository(ctx, tx, first.Key, from, to)
		return err
	})
	if links := storedLinks(t, pool, first.Key); len(links) != 0 {
		t.Fatalf("the rename left %+v on the read's issue while another issue held the destination", links)
	}
	if links := storedLinks(t, pool, second.Key); len(links) != 1 || links[0].Repo != to || links[0].Number != 5 {
		t.Fatalf("the rename changed the destination holder's links to %+v", links)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error { return recordtest.ReleasePullRequestLinks(ctx, tx, second.Key) })
	seedRecord(t, pool, func(tx pgx.Tx) error {
		owed, err := records.LinksOwed(ctx, tx, first.Project)
		if err == nil && (len(owed) != 1 || owed[0].Key != first.Key || owed[0].Through != revision) {
			t.Fatalf("after the destination holder released the link, debt = %+v, want only %s at revision %d", owed, first.Key, revision)
		}
		return err
	})
	take(to)
}

func TestNativeLinkWriteRetriesWhenALateRowWasOutsideTheLockSet(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	pool := migratedPool(t)
	records := record.NewStore()
	issue := clearedIssue("LEGION-301")
	seedIssue(t, pool, issue)
	engine := New(records, Config{Project: "LEGION", Repositories: testRepositories}, nil, testCore)
	engine.UseNativeLinks(NativeLinks{Owns: func(key string) bool { return key == issue.Key }})
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	var ticket int64
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		ticket, err = records.LinkReadTicket(ctx, tx)
		return err
	})
	blocker, err := pool.Begin(ctx)
	check(err)
	defer blocker.Rollback(t.Context())
	_, err = blocker.Exec(ctx, `select legion_take_pull_request_keys(array[8])`)
	check(err)
	writer, err := pool.Begin(ctx)
	check(err)
	defer writer.Rollback(t.Context())
	var pid int
	check(writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid))
	done := make(chan error, 1)
	go func() {
		_, err := engine.TakeReadLinks(ctx, writer, intake.DispatchIssue{Key: issue.Key, Seq: 5, Observed: true, LinksKnown: true,
			Links: []intake.PullRequestLink{{Repo: issue.Repo, Number: 8}}}, ticket)
		done <- err
	}()
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "the native writer to wait on number 8 after listing held numbers", func() bool {
		var waiting bool
		check(pool.QueryRow(ctx, `select exists (select 1 from pg_locks
			where pid = $1 and locktype = 'advisory' and classid = 1208005 and objid = 8 and not granted)`, pid).Scan(&waiting))
		return waiting
	})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := records.LockPullRequestLinkWrites(ctx, tx, issue.Key, []int{10}); err != nil {
			return err
		}
		return recordtest.SeedPullRequestLinks(ctx, tx, issue.Key, record.PullRequestLink{Repo: issue.Repo, Number: 10})
	})
	check(blocker.Commit(ctx))
	if err := testwait.Receive(t, "native writer after an unplanned number appeared", done); err == nil {
		check(writer.Commit(ctx))
		t.Fatalf("writer did not retry after number 10 appeared outside its lock set and left %+v", storedLinks(t, pool, issue.Key))
	}
	check(writer.Rollback(ctx))
	if links := storedLinks(t, pool, issue.Key); len(links) != 1 || links[0].Number != 10 {
		t.Fatalf("the late number 10 changed when its lock was missing: %+v", links)
	}
}
