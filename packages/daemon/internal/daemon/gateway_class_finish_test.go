package daemon

// A gateway_class row whose write landed and whose finish did not commit runs again once its lease
// lapses, with the daemon still running, and writes what the record needs then: the whole daemon
// over the real Sandbox runtime and the package's Kubernetes stand-in, with the daemon's database
// connection under the row's finish ended as broken_connection_test.go ends one.

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	legionruntime "github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// applicationDSN names the daemon's backends without changing its pool configuration.
func applicationDSN(t *testing.T, dsn, application string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		// url.Parse's error, and the error it wraps, can quote the URL's password, so none of it is printed.
		t.Fatal("the test database's DSN does not parse")
	}
	query := parsed.Query()
	query.Set("application_name", application)
	parsed.RawQuery = query.Encode()
	return parsed.String()
}

// A row of the boot's scan for a marked Sandbox of a key with no record takes the label and the
// counter off, or, where a first P1 record of the key committed before the row ran, raises the
// record past the template's counter and takes the label off; its write lands, and the test ends
// the daemon's database connection under the finish that would commit the row's end, so the row
// keeps its lease. Where the key had no record before the row ran, a first P0 record of the key
// commits after that, whose own row finds no counter on the template and writes the label. When
// the boot's row runs again after its lease lapses, with the daemon still running and no second
// boot, it reads the Sandbox and the record again, and the Sandbox ends with the record's class at
// a counter of at least the record's.
func TestAGatewayClassRowRunAgainAfterItsFinishFailedWritesTheCurrentRecord(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// before is the record of the key committed before the boot, none where nil; after the
		// record committed once the row's finish failed.
		before, after *record.Priority
		wantLabel     string
	}{
		{name: "a first P0 record after the landed removal", after: new(record.P0), wantLabel: "high"},
		{name: "a first P1 record before the row ran", before: new(record.P1), wantLabel: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			proof := newLiveProofOn(t, workflowNATS(t))
			proof.cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
			application := "legion-daemon-" + strings.ToLower(randomSuffix(t))
			proof.cfg.PostgresDSN = applicationDSN(t, proof.cfg.PostgresDSN, application)
			key := proof.cfg.Project + "-5"
			token := mustProjectToken(t, proof.project, key)
			name := sandbox.SandboxName(token)
			marked := markedSandbox(name, "uid-marked", key, "high", "2")
			marked["metadata"].(map[string]any)["labels"].(map[string]any)["legion.dev/project"] = proof.project
			api := newMarkAPI(t, marked)
			pool := proof.st.Pool()

			commit := func(priority record.Priority) {
				t.Helper()
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := seedIssueAt(ctx, tx, proof.records, recordOutOfWorkflow(proof.cfg.Project, key, priority), phase.Done)
					return err
				}); err != nil {
					t.Fatalf("record %s: %v", key, err)
				}
				proof.board.prioritize(key, liveDispatchPriority{own: new(int(priority) - 1), resolved: new(int(priority) - 1)})
			}
			proof.board.lists = true
			proof.board.place(key, "done", "", false)
			// The Sandbox is an operator's spawn of the key, whose tree's lifecycle stands open, so
			// the boot's sweep of orphaned Sandboxes keeps it, as it keeps every Sandbox of a live tree.
			if _, err := proof.st.OpenTreeLifecycle(context.Background(), proof.project, key, treelifecycle.AuthorityOperator); err != nil {
				t.Fatalf("open the lifecycle of %s: %v", key, err)
			}
			if tc.before != nil {
				commit(*tc.before)
			}

			// The first patch of the mark lands and its answer is held until the test holds the
			// row, so the finish that follows waits on the test's lock.
			patched, answer := make(chan struct{}), make(chan struct{})
			// The held patch's answer goes out at the end of the test whatever way it ends: a test that
			// fails first would leave the handler blocked, and the server's close would wait on it.
			var answerOnce, once sync.Once
			answerHeld := func() { answerOnce.Do(func() { close(answer) }) }
			t.Cleanup(answerHeld)
			api.held = func() {
				first := false
				once.Do(func() { first = true })
				if first {
					close(patched)
					<-answer
				}
			}
			logs := &logtest.Buffer{}
			log := slog.New(slog.NewJSONHandler(logs, nil))
			o := overrides{listen: heldListen, clock: stillClock{}, workflowTokens: &workflowTokenRecorder{}, githubAPI: admissionIssuesGitHub(t),
				outboxSweep: time.Second,
				runtime: func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
					_ func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, _ func() []ghrepo.Repository,
					held func() bool) (legionruntime.Runtime, error) {
					opts := issueSandboxOptions(t, st, log)
					opts.Project, opts.Conns, opts.StreamURL = proof.project, listener, address
					opts.ProjectReleaseHolds = held
					rt, err := sandbox.New(ctx, sandboxRESTConfig(api.url), opts)
					if err != nil {
						return nil, err
					}
					listener.SetLauncherResolver(rt.LauncherResolver())
					return rt, nil
				}}
			proof.d = startDaemonLogging(t, proof.cfg, o, log)

			testwait.Receive(t, "the boot's row to land its patch", patched)
			holder, err := pool.BeginTx(context.Background(), pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			var row int64
			if err := holder.QueryRow(context.Background(), `select id from outbox where kind = $1 and issue = $2 for update`,
				string(record.OutboxKindGatewayClass), key).Scan(&row); err != nil {
				t.Fatalf("hold the boot's row of %s: %v", key, err)
			}
			answerHeld()
			// Other daemon transactions can be waiting on locks at the same time. End only
			// the outbox delete waiting on the row this test holds, before releasing the row.
			blocker := int32(holder.Conn().PgConn().PID())
			// pg_terminate_backend only signals the backend, whose exit on a loaded machine can take
			// longer than any wait given to that call: the poll signals the backend once, then waits for
			// that backend, named by its pid and start, to leave pg_stat_activity.
			var signalled int32
			var started time.Time
			testwait.WithinPolling(t, gatewayClassFinishBudget, 10*time.Millisecond, "the blocked outbox delete's backend to end", func() bool {
				if signalled == 0 {
					var pid int32
					var sent bool
					err := pool.QueryRow(t.Context(), `select pid, backend_start, pg_terminate_backend(pid)
						from pg_stat_activity
						where application_name = $1 and datname = current_database()
						  and query like 'delete from outbox where id = %'
						  and $2::int = any(pg_blocking_pids(pid)) and `+lockwaittest.Waiting,
						application, blocker).Scan(&pid, &started, &sent)
					if errors.Is(err, pgx.ErrNoRows) {
						return false
					}
					if err != nil || !sent {
						t.Fatalf("signal the gateway row's blocked backend to end: signalled=%t, %v", sent, err)
					}
					signalled = pid
				}
				var present bool
				if err := pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity where pid = $1 and backend_start = $2)`,
					signalled, started).Scan(&present); err != nil {
					t.Fatalf("read whether the gateway row's blocked backend %d ended: %v", signalled, err)
				}
				return !present
			})
			if err := holder.Rollback(context.Background()); err != nil {
				t.Fatal(err)
			}
			testwait.WithinPolling(t, gatewayClassFinishBudget, 10*time.Millisecond, "the row's finish to fail on its ended connection", func() bool {
				for _, line := range loggedMessages(t, logs.String(), "outbox row finish not recorded; it runs again when its lease expires") {
					if line["row"] == float64(row) {
						return true
					}
				}
				return false
			})
			label, counter := api.templateMark(name)
			if label != "" || (tc.before == nil && counter != "") {
				t.Fatalf("the landed write left the template at %q %q, want its label off", label, counter)
			}
			if rows := gatewayRows(t, pool); len(rows) != 1 || rows[0].id != row || !rows[0].leased {
				t.Fatalf("the row whose finish failed left %+v, want it alone, still leased", rows)
			}
			if tc.after != nil {
				commit(*tc.after)
			}

			// The failed finish left a live lease. Shorten that lease without releasing it,
			// so the running daemon's sweep must still wait for it and reclaim the same row.
			var leaseUntil time.Time
			if err := pool.QueryRow(t.Context(), `update outbox
				set lease_until = least(lease_until, statement_timestamp() + interval '2 seconds')
				where id = $1 and lease_token <> '' and lease_until > statement_timestamp()
				returning lease_until`, row).Scan(&leaseUntil); err != nil {
				t.Fatalf("shorten the live lease of row %d: %v", row, err)
			}

			testwait.Eventually(t, "every gateway_class row to end, the boot's after its lease lapsed", func() bool {
				return len(gatewayRows(t, pool)) == 0
			})
			if now := time.Now(); now.Before(leaseUntil) {
				t.Fatalf("the boot's row ended at %s, before its lease lapsed at %s", now, leaseUntil)
			}
			stored, err := proof.st.GatewayClass(context.Background(), proof.project, key)
			if err != nil {
				t.Fatal(err)
			}
			label, counter = api.templateMark(name)
			seq, _ := strconv.ParseInt(counter, 10, 64)
			if label != tc.wantLabel || counter == "" || seq < stored.Seq {
				t.Fatalf("the Sandbox ends at %q, counter %q, want %q at a counter of at least the record's %d", label, counter, tc.wantLabel, stored.Seq)
			}
			if count, _ := boots(t, proof.cfg); count != 1 {
				t.Fatalf("the project records %d boots, want the one: the row ran again with no restart", count)
			}
		})
	}
}

// mustProjectToken is the claim token of key's implementer under project.
func mustProjectToken(t *testing.T, project, key string) claim.Token {
	t.Helper()
	token, err := claim.NewToken(project, key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

// recordOutOfWorkflow is a first record of key at its own priority, out of the workflow (done), so
// nothing of the daemon launches a role of it: what the test reads is its gateway class alone.
func recordOutOfWorkflow(project, key string, priority record.Priority) record.Issue {
	return record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Project: project, Tree: key,
		Title: key, Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", Priority: priority,
		Resolved: record.Resolved{Priority: priority, Known: true}}
}
