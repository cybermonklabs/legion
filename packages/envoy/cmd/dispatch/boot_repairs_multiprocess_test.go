//go:build multiprocess

package main

import (
	"cmp"
	"encoding/binary"
	"io"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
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
			if job.rule != "" {
				// The rule lists a project the seed made, so migrate runs again with it listed: it
				// records this build's parent status receipt, which a step-on process is ready on.
				// The plant then leaves what the once-ready repair reopens.
				env["DISPATCH_PARENT_STATUS_RULE_PROJECTS"] = job.rule
				rerun := maps.Clone(env)
				rerun["DATABASE_URL"], rerun["DISPATCH_TEST_HOOKS"] = dsn, "1"
				releaseResult(t, rerun, 0, `parent status repair finished" reopened=0 failed=0`, "migrate")
				migrateSQL(t, db, job.plant)
			}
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
			relays := map[string]*backendRelay{}
			start := func(name string) *dispatchProcess {
				relays[name] = startBackendRelay(t, releaseDSN(t, dsn, "application_name", name))
				return startDispatchProcessWith(t, relays[name].url, dispatchOptions{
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
			// Identify the process by its lease and the write waiting on the test's row. The lease,
			// which only the job's runner holds, names the process whose relay carries its backend,
			// and the write must be another of that process's backends, since an issue write shows
			// job.writer's name in either process. The write must also carry the process's name, or
			// job.writer's where the job writes under another, since other work of that process can
			// wait on the same row. Only a row lock's wait counts: a create index concurrently of
			// the same process also waits behind the test's open transaction (Lock/virtualxid), and
			// can do so while the first unit is still in flight.
			holderNow := func() string {
				t.Helper()
				const leaseNamespace = int32(0x4C4F4F50) // duty.leaseNamespace
				owner := migrateRead[int32](t, db, `
					select coalesce((select l.pid
						from pg_locks l join pg_stat_activity owner using (pid)
						where l.locktype = 'advisory' and l.granted and l.objsubid = 2
						  and l.classid = $1::oid and l.objid = hashtext($2)::oid
						  and owner.datname = current_database()), 0)`,
					leaseNamespace, job.name)
				for name, relay := range relays {
					backends := relay.backends()
					if slices.Contains(backends, owner) && migrateRead[bool](t, db, `
						select exists (select from pg_stat_activity writer
							where writer.datname = current_database() and writer.pid = any($1)
							  and writer.application_name = $2
							  and `+lockwaittest.WaitingOn("transactionid")+`
							  and $3 = any(pg_blocking_pids(writer.pid)))`,
						backends, cmp.Or(job.writer, name), blocker) {
						return name
					}
				}
				return ""
			}
			writesBy := func(name string) int {
				return migrateRead[int](t, db, `select coalesce(sum(writes), 0) from boot_repair_updates where writer = $1`, name)
			}
			var holder string
			testwait.Eventually(t, job.name+" holder to wait on the later unit", func() bool {
				holder = holderNow()
				return holder != ""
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
			// The holder's backends waiting on the test's row are taken by its relay and their row
			// wait before the kill, so a later wait of the survivor's on that row, or an index
			// build's virtualxid wait, is not taken with them.
			stuck := migrateRead[[]int32](t, db, `select coalesce(array_agg(pid), '{}') from pg_stat_activity
				where datname = current_database() and pid = any($2) and $1 = any(pg_blocking_pids(pid))
				  and `+lockwaittest.WaitingOn("transactionid"), blocker, relays[holder].backends())
			processes[holder].kill(t)
			// Stand in for Postgres noticing the dead client. A backend blocked on a row
			// lock can keep running after SIGKILL until the lock is released, and could
			// then commit an autocommit statement on behalf of the dead process.
			migrateSQL(t, db, `select pg_terminate_backend(pid) from pg_stat_activity
				where datname = current_database() and (application_name = $1 or pid = any($2))`, holder, stuck)
			testwait.Eventually(t, "the killed holder's database sessions to disconnect", func() bool {
				return migrateRead[bool](t, db, `select not exists (select from pg_stat_activity
					where datname = current_database() and (application_name = $1 or pid = any($2)))`, holder, stuck)
			})
			// The other process tries the job's lease again at most 6.4 s apart under
			// DISPATCH_TEST_BOOT_REPAIR_RETRY, and a tenth more with jitter, so it takes the job
			// within a minute of the kill or does not resume it at all.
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

// backendRelay carries one process's connections to Postgres and holds the backend process id the
// server names for each of them (BackendKeyData) while it is open, so a row can tell which
// process a backend serves. pg_stat_activity cannot say (connectionRelay): an issue write's
// transaction shows api.IssuePatchApplicationName in either process.
type backendRelay struct {
	url  string
	mu   sync.Mutex
	pids map[int32]struct{}
}

// startBackendRelay starts a relay to the database databaseURL names, until the test ends, and
// returns it with url, the same URL through the relay.
func startBackendRelay(t *testing.T, databaseURL string) *backendRelay {
	t.Helper()
	target, err := url.Parse(databaseURL)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the database URL does not parse")
	}
	relay := &backendRelay{pids: make(map[int32]struct{})}
	through := *target
	through.Host = listenPostgresProxy(t, func(client net.Conn) { relay.serve(client, target.Host) })
	relay.url = through.String()
	return relay
}

// serve forwards one connection. It forwards the server's messages one at a time up to the first
// ReadyForQuery, holding the backend's id from BackendKeyData before the client can send a query,
// then copies both ways until either side closes, and drops the id. restoreStartup answers an
// SSLRequest with 'N', so the messages it reads are never encrypted.
func (r *backendRelay) serve(client net.Conn, upstream string) {
	defer func() { _ = client.Close() }()
	startup, _, err := restoreStartup(client)
	if err != nil {
		return
	}
	server, err := net.Dial("tcp", upstream)
	if err != nil {
		return
	}
	defer func() { _ = server.Close() }()
	if _, err := server.Write(startup); err != nil {
		return
	}
	go func() {
		_, _ = io.Copy(server, client)
		_ = server.Close()
	}()
	var pid int32
	defer func() {
		r.mu.Lock()
		delete(r.pids, pid)
		r.mu.Unlock()
	}()
	for {
		frame, err := restoreFrame(server)
		if err != nil {
			return
		}
		if frame[0] == 'K' && len(frame) >= 9 {
			pid = int32(binary.BigEndian.Uint32(frame[5:9]))
			r.mu.Lock()
			r.pids[pid] = struct{}{}
			r.mu.Unlock()
		}
		if _, err := client.Write(frame); err != nil {
			return
		}
		if frame[0] == 'Z' {
			break
		}
	}
	_, _ = io.Copy(client, server)
}

// backends is the id of each backend whose connection the relay holds open.
func (r *backendRelay) backends() []int32 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Collect(maps.Keys(r.pids))
}

// bootRepairUpdateWitness counts each row's updates by the process that wrote them: the name its
// session connected with (reset_val), which an issue write's transaction-local
// api.IssuePatchApplicationName does not change.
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

var bootRepairTakeovers = []struct {
	name     string
	seed     func(*testing.T, *store.Store)
	triggers string
	lock     string
	done     string
	first    int
	// rule, where set, is DISPATCH_PARENT_STATUS_RULE_PROJECTS for migrate's second run and the
	// processes, and plant is the SQL run after that run.
	rule, plant string
	// writer, where set, is the application_name the job's waiting write carries in place of
	// its process's.
	writer string
	// after, where set, checks what the survivor finished.
	after func(t *testing.T, db *store.Store, survivor *dispatchProcess)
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
		name: "issue-ask-repair", first: 1,
		seed: func(t *testing.T, db *store.Store) {
			migrateSQL(t, db, bootRepairTwoIssues+`
				update issues set status = 'done', closed_at = now() - interval '1 day';
				insert into asks (issue_key, author, question, state)
				select key, '{"kind":"session","id":"old"}', 'Still open?', 'open' from issues;`)
			// Append through the broker, as the older close would have done. The next event
			// takes its sequence from the issue's last_seq, which a raw insert does not advance.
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
		// Two parents of REL, each closed over open work after migrate's run recorded the receipt:
		// the holder reopens REL-1, then waits on REL-3's row, and the survivor reopens REL-3. An
		// issue write names its transaction api.IssuePatchApplicationName under the test hooks;
		// the processes' task progress reconcile, which also waits on REL-3's row, keeps theirs.
		name: "parent-status-repair-once-ready", first: 1, rule: "REL", writer: api.IssuePatchApplicationName,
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
