//go:build multiprocess

package main

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled(t *testing.T) {
	t.Parallel()
	for _, job := range bootRepairTakeovers {
		t.Run(job.name, func(t *testing.T) {
			dispatchSlots.reserve(t, 2)
			dsn := storetest.Empty(t)
			env := migrateEnv(t, dsn)
			releaseResult(t, env, 0, "", "migrate")
			delete(env, "DATABASE_URL")
			env["DISPATCH_MIGRATE_STEP"] = "on"
			env["DISPATCH_TEST_BOOT_REPAIR_RETRY"] = "100ms"
			// The seeded asks have no nodes, so the decisions step's tick would lock REL-2's owner
			// and then wait on the ask row the test holds. A repair waiting on that owner lock is
			// blocked by the tick, not by the test, and can time out and hand its lease over before
			// the test finds it.
			env["DISPATCH_TEST_HOLD_DECISIONS_STEP"] = "1"
			db := openReleaseDB(t, dsn)
			var issuer *oidctest.Issuer
			if job.name == "retire-plain-refresh-tokens" {
				issuer = oidctest.New(t)
				issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), cookieClientID, cookieClientSecret, multiprocessServerURL+"/auth/callback")
				maps.Copy(env, cookieSignIn(issuer))
				env["DISPATCH_SERVER_URL"] = multiprocessServerURL
			}
			job.seed(t, db)
			migrateSQL(t, db, bootRepairUpdateWitness+job.triggers)

			ctx := testwait.Context(t)
			hold, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = hold.Rollback(ctx) }()
			var blocker int32
			if err := hold.QueryRow(ctx, job.lock).Scan(&blocker); err != nil {
				t.Fatalf("hold the later unit: %v", err)
			}
			start := func(name string) *dispatchProcess {
				return startDispatchProcessWith(t, releaseDSN(t, dsn, "application_name", name), dispatchOptions{
					Env: env, SigningKey: multiprocessSigningKey,
				})
			}
			processes := map[string]*dispatchProcess{"repair-a": start("repair-a"), "repair-b": start("repair-b")}
			defer func() {
				if t.Failed() {
					for name, p := range processes {
						t.Logf("%s errors: %q", name, p.logLines("level=ERROR"))
					}
				}
			}()
			for _, p := range processes {
				waitReadyz(t, p)
			}
			// Identify the process by both its lease and the write waiting on the test's row.
			waitForHolder := func(otherThan string) string {
				t.Helper()
				return testwait.Until(t, job.name+" holder to wait on the later unit", func() (string, bool) {
					const leaseNamespace = int32(0x4C4F4F50) // duty.leaseNamespace
					holder := migrateRead[string](t, db, `
						select coalesce((select owner.application_name
							from pg_locks l join pg_stat_activity owner using (pid)
							where l.locktype = 'advisory' and l.granted and l.objsubid = 2
							  and l.classid = $1::oid and l.objid = hashtext($2)::oid
							  and owner.datname = current_database()
							  and owner.application_name in ('repair-a', 'repair-b')
							  and exists (select from pg_stat_activity writer
							    where writer.datname = current_database() and writer.application_name = owner.application_name
							      and $3 = any(pg_blocking_pids(writer.pid)))), '')`, leaseNamespace, job.name, blocker)
					return holder, holder != "" && holder != otherThan
				})
			}
			writesBy := func(name string) int {
				return migrateRead[int](t, db, `select coalesce(sum(writes), 0) from boot_repair_updates where writer = $1`, name)
			}
			holder := waitForHolder("")
			for name, process := range processes {
				if name != holder {
					testwait.Eventually(t, "the other process to miss the held lease", func() bool {
						return countLease(process, "dispatch duty: leased pass skipped", job.name) > 0
					})
					break
				}
			}
			if got := writesBy(holder); got != job.first || migrateRead[int](t, db, job.done) != job.first {
				t.Fatalf("before kill %s committed %d updates; want %d effects, with the later unit still blocked", holder, got, job.first)
			}
			if issuer != nil && !slices.Equal(issuer.RevocationRequests(), []string{"plain-a", "plain-b"}) {
				t.Fatalf("before kill issuer revocations = %v; want both requests, but only the first clear committed", issuer.RevocationRequests())
			}
			processes[holder].kill(t)
			// Stand in for Postgres noticing the dead client. A backend blocked on a row
			// lock can keep running after SIGKILL until the lock is released, and could
			// then commit an autocommit statement on behalf of the dead process.
			migrateSQL(t, db, `select pg_terminate_backend(pid) from pg_stat_activity
				where datname = current_database() and application_name = $1`, holder)
			testwait.Eventually(t, "the killed holder's database sessions to disconnect", func() bool {
				return migrateRead[bool](t, db, `select not exists (select from pg_stat_activity
					where datname = current_database() and application_name = $1)`, holder)
			})
			survivor := waitForHolder(holder)
			if err := hold.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, job.name+" to finish on the survivor", func() bool {
				return migrateRead[int](t, db, job.done) == job.first+1
			})
			if duplicate := migrateRead[int](t, db, `select count(*) from boot_repair_updates where writes <> 1`); duplicate != 0 ||
				writesBy(holder) != job.first || writesBy(survivor) != 1 {
				t.Fatalf("update witness: %d duplicate rows, %s wrote %d times and %s wrote %d times; want 0, %d and 1",
					duplicate, holder, writesBy(holder), survivor, writesBy(survivor), job.first)
			}
			if issuer != nil {
				if got, want := issuer.RevocationRequests(), []string{"plain-a", "plain-b", "plain-b"}; !slices.Equal(got, want) {
					t.Fatalf("issuer revocations = %v, want %v: only the revoke whose clear did not commit repeats", got, want)
				}
			}
		})
	}
}

const bootRepairUpdateWitness = `
	create table boot_repair_updates (
		relation text, row_key text, writer text, writes integer,
		primary key (relation, row_key)
	);
	create function record_boot_repair_update() returns trigger language plpgsql as $$
	begin
		insert into boot_repair_updates values (tg_table_name, to_jsonb(new)->>tg_argv[0], current_setting('application_name'), 1)
		on conflict (relation, row_key) do update set writes = boot_repair_updates.writes + 1, writer = excluded.writer;
		return new;
	end $$;
`

const bootRepairTwoIssues = migrateProject + `
	insert into issues (key, project_key, number, title, created_by, rank)
	values ('REL-2', 'REL', 2, 'Later issue', '{"kind":"session","id":"old"}', 'V');`

var bootRepairTakeovers = []struct {
	name     string
	seed     func(*testing.T, *store.Store)
	triggers string
	lock     string
	done     string
	first    int
}{
	{
		name: "retire-plain-refresh-tokens", first: 1,
		seed: func(t *testing.T, db *store.Store) {
			migrateSQL(t, db, `insert into people (email, refresh_token, confirmed_at) values
				('a@example.com', 'plain-a', now()), ('b@example.com', 'plain-b', now())`)
		},
		triggers: `create trigger repair_count after update of refresh_token on people for each row execute function record_boot_repair_update('email');`,
		lock:     `select pg_backend_pid() from people where email = 'b@example.com' for no key update`,
		done:     `select count(*) from people where email in ('a@example.com', 'b@example.com') and refresh_token is null and confirmed_at is null`,
	},
	{
		name: "restore-decided-wordings", first: 1,
		seed: func(t *testing.T, db *store.Store) {
			migrateSQL(t, db, bootRepairTwoIssues+`
				insert into asks (id, issue_key, author, question, state, answer)
				select ('00000000-0000-0000-0000-00000000000' || n)::uuid, 'REL-' || n, '{"kind":"session","id":"old"}',
					'Tuesday?', 'answered', '{"user":"alice","selected":["Yes"],"at":"2026-10-10T09:00:00Z"}'
				from generate_series(1, 2) n;
				insert into events (issue_key, seq, type, actor, payload, notify)
				select issue_key, 1, 'ask.answered', '{"kind":"user","id":"alice"}', jsonb_build_object('id', id), false from asks;
				insert into events (issue_key, seq, type, actor, payload, notify)
				select issue_key, 2, 'ask.edited', author, jsonb_build_object('id', id, 'previous', jsonb_build_object('question', 'Monday?')), false from asks;`)
		},
		triggers: `create trigger repair_count after update of question on asks for each row execute function record_boot_repair_update('id');`,
		lock:     `select pg_backend_pid() from asks where issue_key = 'REL-2' for no key update`,
		done:     `select count(*) from asks where question = 'Monday?'`,
	},
	{
		name: "fill-review-content-hashes", first: 500,
		seed:     func(t *testing.T, db *store.Store) { seedLegacyBootReviews(t, db, 501) },
		triggers: `create trigger repair_count after update of content_sha256 on artifact_reviews for each row execute function record_boot_repair_update('id');`,
		// The fill takes its batches in docs.ReviewOrder, newest first: the seed writes its 501
		// reviews in one transaction, so review 1 is the last of that order and the later unit.
		lock: `select pg_backend_pid() from artifact_reviews where id = '00000000-0000-0000-0000-000000000001' for no key update`,
		done: `select count(*) from artifact_reviews where content_sha256_source = 'backfill' and content_sha256 = artifact_version_text_sha256(artifact_id, version)`,
	},
	{
		name: "rename-repositories", first: 1,
		seed: func(t *testing.T, db *store.Store) {
			migrateSQL(t, db, `insert into people (email, member_kind) values ('alice', 'full')`)
			seedRenamedIssue(t, testwait.Context(t), db)
			migrateSQL(t, db, `update projects set default_repo = 'sjawhar/legion' where key = 'INFRA'`)
		},
		// This line normally gives up on a locked row after five seconds. The fixture keeps
		// it waiting until the test reads the lease and kills the holder.
		triggers: `
			create function wait_for_boot_repair_test() returns trigger language plpgsql as $$
			begin perform set_config('lock_timeout', '0', true); return null; end $$;
			create trigger repair_wait before update of default_repo on projects for each statement execute function wait_for_boot_repair_test();
			create trigger repair_count after update of default_repo on projects for each row execute function record_boot_repair_update('key');
			create trigger repair_count after update of repo on issues for each row execute function record_boot_repair_update('key');`,
		lock: `select pg_backend_pid() from projects where key = 'INFRA' for no key update`,
		done: `select (select count(*) from issues where repo = 'cybermonklabs/legion') +
			(select count(*) from projects where default_repo = 'cybermonklabs/legion')`,
	},
	{
		name: "issue-ask-repair", first: 1,
		seed: func(t *testing.T, db *store.Store) {
			migrateSQL(t, db, bootRepairTwoIssues+`
				update issues set status = 'done', closed_at = now() - interval '1 day';
				insert into asks (issue_key, author, question, state)
				select key, '{"kind":"session","id":"old"}', 'Still open?', 'open' from issues;`)
			// Append through the broker, as the older close would have done. The next event
			// takes its sequence from the issue's last_seq, which a raw insert does not advance.
			ctx := store.WithTransactionTracking(testwait.Context(t))
			tx, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			broker := events.NewBroker()
			author := model.Actor{Kind: "session", ID: "old"}
			closer := model.Actor{Kind: "user", ID: "alice"}
			for _, issue := range []string{"REL-1", "REL-2"} {
				var ask string
				if err := tx.QueryRow(ctx, `select id::text from asks where issue_key = $1`, issue).Scan(&ask); err != nil {
					t.Fatal(err)
				}
				opened := model.NewAskEventPayload(model.Ask{
					ID: ask, IssueKey: &issue, Author: author, Question: "Still open?", State: "open",
				}, model.ReferenceChanges{}, "")
				for _, event := range []model.Event{
					{IssueKey: &issue, Type: "ask.opened", Actor: author, Payload: opened},
					{IssueKey: &issue, Type: "issue.closed", Actor: closer, Payload: map[string]any{"key": issue, "status": "done"}},
				} {
					if _, err := broker.Append(ctx, tx, event); err != nil {
						t.Fatalf("append %s for %s: %v", event.Type, issue, err)
					}
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		},
		triggers: `create trigger repair_count after update of state on asks for each row execute function record_boot_repair_update('id');`,
		lock:     `select pg_backend_pid() from asks where issue_key = 'REL-2' for no key update`,
		done:     `select count(*) from asks where state = 'resolved' and resolution->>'kind' = 'withdrawn' and resolution->'actor'->>'id' = 'alice'`,
	},
}
