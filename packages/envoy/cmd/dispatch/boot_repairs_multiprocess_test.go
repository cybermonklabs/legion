//go:build multiprocess && testhooks

package main

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
)

func TestEachBootRepairResumesOnTheOtherProcessAfterItsHolderIsKilled(t *testing.T) {
	t.Parallel()
	for _, job := range bootRepairTakeovers {
		t.Run(job.name, func(t *testing.T) {
			t.Parallel()
			db := storetest.OpenFrom(t, "multiprocess boot repairs: release schema", func(dsn string) error {
				code, out, errOut := runReleaseCommand(t, migrateEnv(t, dsn), "migrate")
				if code != 0 {
					return fmt.Errorf("migrate: exit %d:\n%s%s", code, out, errOut)
				}
				return nil
			})
			dsn := databaseURLOf(t, db)
			env := migrateEnv(t, dsn)
			delete(env, "DATABASE_URL")
			env["DISPATCH_MIGRATE_STEP"] = "on"
			env["DISPATCH_TEST_BOOT_REPAIR_RETRY"] = takeoverRepairRetry.String()
			env["DISPATCH_TEST_HOLD_DECISIONS_STEP"] = "1"
			var issuer *oidctest.Issuer
			if job.name == "retire-plain-refresh-tokens" {
				issuer = oidctest.New(t)
				issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), cookieClientID, cookieClientSecret, multiprocessServerURL+"/auth/callback")
				maps.Copy(env, cookieSignIn(t, issuer))
				env["DISPATCH_SERVER_URL"] = multiprocessServerURL
			}
			job.seed(t, db)
			if job.rule != "" {
				env["DISPATCH_PARENT_STATUS_RULE_PROJECTS"] = job.rule
				rerun := maps.Clone(env)
				rerun["DATABASE_URL"] = dsn
				code, out, errOut := runReleaseCommand(t, rerun, "migrate")
				if code != 0 || !parentStatusRepairFinishedWithoutChanges(out+errOut) {
					t.Fatalf("migrate: exit %d, want 0 and a complete parent status repair finished record with reopened=0 failed=0:\n%s%s", code, out, errOut)
				}
				migrateSQL(t, db, job.plant)
			}
			migrateSQL(t, db, bootRepairUpdateWitness+job.triggers)
			dispatchSlots.reserve(t, 2)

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
						t.Logf("%s errors: %q", name, rawLines(p.linesMatching(logLineStarting("").at("ERROR"))))
					}
				}
			}()
			for _, p := range processes {
				waitReadyz(t, p)
			}
			const leaseNamespace = int32(0x4C4F4F50)
			holderNow := func() string {
				t.Helper()
				return migrateRead[string](t, db, `
					select coalesce((select split_part(owner.application_name, '/', 1)
						from pg_locks l join pg_stat_activity owner using (pid)
						where l.locktype = 'advisory' and l.granted and l.objsubid = 2
						  and l.classid = $1::oid and l.objid = hashtext($2)::oid
						  and owner.datname = current_database()
						  and split_part(owner.application_name, '/', 1) in ('repair-a', 'repair-b')
						  and exists (select from pg_stat_activity writer
						    where writer.datname = current_database()
						      and writer.application_name = coalesce(nullif($4, ''), split_part(owner.application_name, '/', 1))
						      and `+lockwaittest.WaitingOn("transactionid")+`
						      and $3 = any(pg_blocking_pids(writer.pid)))), '')`,
					leaseNamespace, job.name, blocker, job.writer)
			}
			leaseHeld := func() bool {
				t.Helper()
				return migrateRead[bool](t, db, `
					select exists (select from pg_locks l join pg_stat_activity owner using (pid)
						where l.locktype = 'advisory' and l.granted and l.objsubid = 2
						  and l.classid = $1::oid and l.objid = hashtext($2)::oid
						  and owner.datname = current_database()
						  and split_part(owner.application_name, '/', 1) in ('repair-a', 'repair-b'))`,
					leaseNamespace, job.name)
			}
			writesBy := func(name string) int {
				return migrateRead[int](t, db, `select coalesce(sum(writes), 0) from boot_repair_updates where writer = $1`, name)
			}
			unheld := testwait.Now()
			holder := testwait.Until(t, job.name+" holder to wait on the later unit", func() (string, bool) {
				if job.leaseGap != 0 {
					if leaseHeld() {
						unheld = testwait.Now()
					} else if gap := testwait.Now().Sub(unheld); gap > job.leaseGap {
						t.Fatalf("%s has had no lease holder for %v", job.name, gap.Round(time.Millisecond))
					}
				}
				holder := holderNow()
				return holder, holder != ""
			})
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
			stuck := migrateRead[[]int32](t, db, `select coalesce(array_agg(pid), '{}') from pg_stat_activity
				where datname = current_database() and application_name = $2 and $1 = any(pg_blocking_pids(pid))
				  and `+lockwaittest.WaitingOn("transactionid"), blocker, cmp.Or(job.writer, holder))
			processes[holder].kill(t)
			migrateSQL(t, db, `select pg_terminate_backend(pid) from pg_stat_activity
				where datname = current_database() and (split_part(application_name, '/', 1) = $1 or pid = any($2))`, holder, stuck)
			testwait.Eventually(t, "the killed holder's database sessions to disconnect", func() bool {
				return migrateRead[bool](t, db, `select not exists (select from pg_stat_activity
					where datname = current_database() and (split_part(application_name, '/', 1) = $1 or pid = any($2)))`, holder, stuck)
			})
			var survivor string
			testwait.Eventually(t, job.name+" to resume on the other process and wait on the later unit", func() bool {
				survivor = holderNow()
				return survivor != "" && survivor != holder
			})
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
			if job.after != nil {
				job.after(t, db, processes[survivor])
			}
		})
	}
}

func parentStatusRepairFinishedWithoutChanges(output string) bool {
	return slices.ContainsFunc(dispatchlog.ServerLinesEitherForm(output),
		logLine("dispatch: parent status repair finished", "reopened", "0", "failed", "0").holds)
}

func TestParentStatusRepairFinishedWithoutChangesReadsEveryServerLogForm(t *testing.T) {
	t.Parallel()
	t.Run("plain-report-only", func(t *testing.T) {
		t.Parallel()
		const output = "migrate: AsksOutsideAnchorArtifactIndex count=0\nmigrate: completed release build test-build\n"
		if parentStatusRepairFinishedWithoutChanges(output) {
			t.Errorf("parentStatusRepairFinishedWithoutChanges(%q) = true, want false", output)
		}
	})
	for _, form := range []struct {
		name    string
		handler func(io.Writer) slog.Handler
	}{
		{"text", func(w io.Writer) slog.Handler { return slog.NewTextHandler(w, nil) }},
		{"slogJSON", func(w io.Writer) slog.Handler { return slog.NewJSONHandler(w, nil) }},
		{"Cloud", logging.NewCloudHandler},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			render := func(t *testing.T, message string, attrs ...slog.Attr) string {
				t.Helper()
				var written strings.Builder
				record := slog.NewRecord(time.Date(2026, 12, 18, 17, 51, 17, 21_000_000, time.UTC), slog.LevelInfo, message, 0)
				record.AddAttrs(attrs...)
				if err := form.handler(&written).Handle(context.Background(), record); err != nil {
					t.Fatal(err)
				}
				return written.String()
			}
			const message = "dispatch: parent status repair finished"
			complete := render(t, message, slog.Int("reopened", 0), slog.Int("failed", 0))
			for _, row := range []struct {
				name, output string
				want         bool
			}{
				{"complete", complete, true},
				{"wrong-reopened", render(t, message, slog.Int("reopened", 1), slog.Int("failed", 0)), false},
				{"missing-reopened", render(t, message, slog.Int("failed", 0)), false},
				{"wrong-failed", render(t, message, slog.Int("reopened", 0), slog.Int("failed", 1)), false},
				{"missing-failed", render(t, message, slog.Int("reopened", 0)), false},
				{"message-prefix", render(t, "not dispatch: parent status repair finished", slog.Int("reopened", 0), slog.Int("failed", 0)), false},
				{"message-suffix", render(t, "dispatch: parent status repair finished again", slog.Int("reopened", 0), slog.Int("failed", 0)), false},
				{"message-in-attribute", render(t, "dispatch: another repair finished", slog.String("detail", message), slog.Int("reopened", 0), slog.Int("failed", 0)), false},
				{"fields-on-separate-records", render(t, message, slog.Int("reopened", 0)) + render(t, message, slog.Int("failed", 0)), false},
				{"incomplete-trailing-record", strings.TrimSuffix(complete, "\n"), false},
				{"mixed-migrate-report-and-log", "migrate: AsksOutsideAnchorArtifactIndex count=0\n" + complete + "migrate: completed release build test-build\n", true},
			} {
				t.Run(row.name, func(t *testing.T) {
					t.Parallel()
					if got := parentStatusRepairFinishedWithoutChanges(row.output); got != row.want {
						t.Errorf("parentStatusRepairFinishedWithoutChanges(%q) = %t, want %t", row.output, got, row.want)
					}
				})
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
		insert into boot_repair_updates values (tg_table_name, to_jsonb(new)->>tg_argv[0],
			(select reset_val from pg_settings where name = 'application_name'), 1)
		on conflict (relation, row_key) do update set writes = boot_repair_updates.writes + 1, writer = excluded.writer;
		return new;
	end $$;
`

const bootRepairTwoIssues = migrateProject + `
	insert into issues (key, project_key, number, title, created_by, rank)
	values ('REL-2', 'REL', 2, 'Later issue', '{"kind":"session","id":"old"}', 'V');`

const bootRepairPlan = "00000000-0000-0000-0000-000000000001"

const (
	takeoverRepairRetry = 100 * time.Millisecond
	takeoverLeaseGap    = bootRepairRetryMaxMultiplier*takeoverRepairRetry*11/10 + 15*time.Second
)

var bootRepairTakeovers = []struct {
	name        string
	seed        func(*testing.T, *store.Store)
	triggers    string
	lock        string
	done        string
	first       int
	rule, plant string
	writer      string
	leaseGap    time.Duration
	after       func(t *testing.T, db *store.Store, survivor *dispatchProcess)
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
		lock:     `select pg_backend_pid() from artifact_reviews where id = '00000000-0000-0000-0000-000000000001' for no key update`,
		done:     `select count(*) from artifact_reviews where content_sha256_source = 'backfill' and content_sha256 = artifact_version_text_sha256(artifact_id, version)`,
	},
	{
		name: "fill-task-run-starts", first: 1, leaseGap: takeoverLeaseGap,
		seed: func(t *testing.T, db *store.Store) {
			migrateSQL(t, db, migrateProject+`
				insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
				values ('`+bootRepairPlan+`', 'REL-1', 'REL', 'plan', 'plan.md', 'doc', false, '{"kind":"session","id":"old"}');`)
			migrateSQL(t, db, `insert into artifact_versions (artifact_id, number, markdown)
				select $1::uuid, n, $2 from generate_series(1, 2) n`, bootRepairPlan, ":::plan_task{#review steps=\"tester\"}\nReview the change.\n:::\n")
			migrateSQL(t, db, `insert into artifact_version_forms (version_id) select id from artifact_versions where artifact_id = $1`, bootRepairPlan)
		},
		triggers: `create trigger repair_count after update of task_run_starts on artifact_version_forms for each row execute function record_boot_repair_update('version_id');`,
		lock: `select pg_backend_pid() from artifact_version_forms f join artifact_versions v on v.id = f.version_id
			where v.artifact_id = '` + bootRepairPlan + `' and v.number = 2 for no key update of f`,
		done: `select count(*) from artifact_version_forms f join artifact_versions v on v.id = f.version_id
			where v.artifact_id = '` + bootRepairPlan + `' and f.task_run_starts is not null`,
		after: func(t *testing.T, db *store.Store, survivor *dispatchProcess) {
			survivor.WaitForOutput(t, taskRunStartsEndedLine)
			if owed, err := store.TaskRunStartsOwed(testwait.Context(t), db.Pool); err != nil || owed {
				t.Errorf("TaskRunStartsOwed after the survivor's end = %t, %v; want false", owed, err)
			}
		},
	},
	{
		name: "issue-ask-repair", first: 1,
		seed: func(t *testing.T, db *store.Store) {
			migrateSQL(t, db, bootRepairTwoIssues+`
				update issues set status = 'done', closed_at = now() - interval '1 day';
				insert into asks (issue_key, author, question, state)
				select key, '{"kind":"session","id":"old"}', 'Still open?', 'open' from issues;`)
			ctx := poolguard.WithTransactionTracking(testwait.Context(t))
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
	{
		name: "parent-status-repair-once-ready", first: 1, rule: "REL", writer: core.IssuePatchApplicationName,
		seed: func(t *testing.T, db *store.Store) {
			migrateSQL(t, db, migrateProject+`
				insert into issues (key, project_key, number, title, parent_key, created_by, rank) values
				('REL-2', 'REL', 2, 'Open work under REL-1', 'REL-1', '{"kind":"session","id":"old"}', 'V'),
				('REL-3', 'REL', 3, 'A second parent', null, '{"kind":"session","id":"old"}', 'W'),
				('REL-4', 'REL', 4, 'Open work under REL-3', 'REL-3', '{"kind":"session","id":"old"}', 'X');`)
		},
		plant: `update issues set status = 'done', closed_at = now() where key in ('REL-1', 'REL-3');`,
		triggers: `create trigger repair_count after update of status on issues for each row
			when (old.status = 'done' and new.status <> 'done') execute function record_boot_repair_update('key');`,
		lock: `select pg_backend_pid() from issues where key = 'REL-3' for no key update`,
		done: `select count(*) from issues where key in ('REL-1', 'REL-3') and status <> 'done'`,
		after: func(t *testing.T, db *store.Store, survivor *dispatchProcess) {
			requireRepairBootComments(t, db, "REL-1", "REL-3")
			const finished = `msg="dispatch: parent status repair finished" reopened=1 failed=0`
			testwait.Eventually(t, "the survivor to log the end of its parent status repair", func() bool {
				return strings.Contains(survivor.Output.String(), finished)
			})
		},
	},
}
