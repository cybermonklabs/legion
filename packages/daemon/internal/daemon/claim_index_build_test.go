package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/claimseed"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// At about six rows per page this adds roughly 2.7 GB of heap: the build must scan it,
// while the boot's whole-table reads must still fit its 30 s budget. The measured run
// checks both bounds rather than crediting time spent waiting for a transaction to a scan.
const claimBuildBulk = 2_000_000

// Pinned from git show 0aa49c56:packages/daemon/internal/record/launches.go.
const claimBuildBaseStepAgents = `select token from claims where issue = $1 and state <> 'retired'
	union
	select token from claims where role = 'architect' and tree = (select tree from issues where key = $1) and state <> 'retired'
	order by token`

type claimBuildRig struct {
	t        *testing.T
	ctx      context.Context
	cfg      config.Config
	st       *store.Store
	observer *pgx.Conn
	writer   *pgx.Conn
	idle     []supervise.Claim
	measured bool
}

func newClaimBuildRig(t *testing.T) *claimBuildRig {
	t.Helper()
	cfg := testConfig(t)
	st, err := store.Open(context.Background(), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	r := &claimBuildRig{t: t, ctx: testwait.Context(t), cfg: cfg, st: st, measured: os.Getenv("LEGION_CLAIMS_MEASURE") == "1"}
	if _, err := st.Pool().Exec(r.ctx, `drop index claims_architect;
		alter index claims_live reset (deduplicate_items);
		alter index claims_issue reset (deduplicate_items);
		delete from schema_version where version = 20261212194018`); err != nil {
		t.Fatalf("put the clone back to the base: %v", err)
	}
	if _, err := st.Pool().Exec(r.ctx, claimseed.Visible); err != nil {
		t.Fatalf("seed INFRA's claims: %v", err)
	}
	if r.measured {
		if _, err := st.Pool().Exec(r.ctx, claimseed.Retired(claimBuildBulk)); err != nil {
			t.Fatalf("seed %d retired claims of bulk: %v", claimBuildBulk, err)
		}
		var bytes int64
		if err := st.Pool().QueryRow(r.ctx, "select pg_relation_size('claims')").Scan(&bytes); err != nil {
			t.Fatal(err)
		}
		t.Logf("the large seed adds %d bulk claims; claims heap: %d bytes (%d pages)", claimBuildBulk, bytes, bytes/8192)
	}
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		issue := fmt.Sprintf("%s-%d", cfg.Project, i)
		token, err := claim.NewToken(project, issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		c := supervise.Claim{Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
			Generation: 1, ServingGeneration: 1, TreeEpoch: 1, State: supervise.StateIdle,
			Session: fmt.Sprintf("ses-build-%d", i), SessionFile: fmt.Sprintf("/sessions/build-%d.jsonl", i),
			PluginContract: api.DaemonAPIVersion(), Locator: pluginTestLocator(token)}
		if err := st.PutClaim(r.ctx, c); err != nil {
			t.Fatalf("seed the daemon's idle claim: %v", err)
		}
		r.idle = append(r.idle, c)
		if _, err := st.Pool().Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, state)
			values ($1, 'build-writes', 'WRITE-1', $2, 'tester', 1, 'ready')`, fmt.Sprintf("build-ready-%d", i), fmt.Sprintf("WRITE-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	r.observer = databaseSession(t, cfg.PostgresDSN, "legion test: observes the daemon's index build")
	r.writer = databaseSession(t, cfg.PostgresDSN, "legion test: writes beside the daemon's index build")
	return r
}

func (r *claimBuildRig) hold(snapshot bool) (pgx.Tx, int32) {
	r.t.Helper()
	conn := databaseSession(r.t, r.cfg.PostgresDSN, "legion test: holds the daemon's index build")
	options, statement := pgx.TxOptions{}, `insert into claims (token, project, tree, issue, role, generation, state)
		values ('build-hold-' || pg_backend_pid(), 'build-holds', 'HOLD-1', 'HOLD-1', 'tester', 1, 'idle')`
	if snapshot {
		options.IsoLevel, statement = pgx.RepeatableRead, "select count(*) from schema_version"
	}
	tx, err := conn.BeginTx(r.ctx, options)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(r.ctx, statement); err != nil {
		r.t.Fatal(err)
	}
	return tx, int32(conn.PgConn().PID())
}

func (r *claimBuildRig) index() (found, valid bool, oid int64) {
	r.t.Helper()
	err := r.observer.QueryRow(r.ctx, `select i.indisvalid and i.indisready and i.indislive, i.indexrelid::bigint
		from pg_index i where i.indrelid = 'claims'::regclass and i.indexrelid = to_regclass('claims_architect')`).Scan(&valid, &oid)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, false, 0
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return true, valid, oid
}

func (r *claimBuildRig) requireIndex(valid bool) int64 {
	r.t.Helper()
	found, got, oid := r.index()
	if !found || got != valid {
		r.t.Fatalf("claims_architect present = %v, valid = %v, want present and valid = %v", found, got, valid)
	}
	return oid
}

func (r *claimBuildRig) phase(phase string, holder int32) int32 {
	r.t.Helper()
	pid := testwait.Until(r.t, "the daemon's claims index build in "+phase, func() (int32, bool) {
		var pid int32
		err := r.observer.QueryRow(r.ctx, `select pid from pg_stat_progress_create_index where relid = 'claims'::regclass
			and phase = $1 and ($2::int = 0 or $2::int = any(pg_blocking_pids(pid)))`, phase, holder).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			r.t.Fatal(err)
		}
		return pid, true
	})
	r.requireIndex(false)
	return pid
}

func (r *claimBuildRig) writes(row int, builder int32) bool {
	r.t.Helper()
	for _, write := range []struct {
		name, sql string
		args      []any
	}{
		{"insert", `insert into claims (token, project, tree, issue, role, generation, state)
			values ($1, 'build-writes', 'WRITE-1', $2, 'tester', 1, 'idle')`, []any{fmt.Sprintf("build-insert-%d", row), fmt.Sprintf("WRITE-%d", row)}},
		{"ready to working", "update claims set state = 'working' where token = $1 and state = 'ready'", []any{fmt.Sprintf("build-ready-%d", row)}},
	} {
		ctx, cancel := context.WithCancel(r.ctx)
		done := make(chan error, 1)
		go func() {
			tag, err := r.writer.Exec(ctx, write.sql, write.args...)
			if err == nil && tag.RowsAffected() != 1 {
				err = fmt.Errorf("affected %d rows, want one", tag.RowsAffected())
			}
			done <- err
		}()
		queued := testwait.Until(r.t, "the second connection's "+write.name+" to commit or queue", func() (bool, bool) {
			if len(done) > 0 {
				return false, true
			}
			var blocked bool
			if err := r.observer.QueryRow(r.ctx, "select $1::int = any(pg_blocking_pids($2))", builder, int32(r.writer.PgConn().PID())).Scan(&blocked); err != nil {
				r.t.Fatal(err)
			}
			return blocked, blocked
		})
		if queued {
			cancel()
			_ = testwait.Receive(r.t, "the queued write to be cancelled", done)
			r.t.Errorf("row %d: the second connection's %s queued behind the build or migration backend %d, want it to commit while the hold stands", row, write.name, builder)
			return false
		}
		err := testwait.Receive(r.t, "the second connection's "+write.name, done)
		cancel()
		if err != nil {
			r.t.Fatalf("row %d: the second connection's %s: %v", row, write.name, err)
		}
	}
	var inserted, moved string
	if err := r.observer.QueryRow(r.ctx, `select (select state from claims where token = $1), (select state from claims where token = $2)`,
		fmt.Sprintf("build-insert-%d", row), fmt.Sprintf("build-ready-%d", row)).Scan(&inserted, &moved); err != nil {
		r.t.Fatal(err)
	}
	if inserted != "idle" || moved != "working" {
		r.t.Fatalf("row %d: committed claims read %q and %q, want idle and working", row, inserted, moved)
	}
	return true
}

func (r *claimBuildRig) agents(valid bool) {
	r.t.Helper()
	trace := &claimsTrace{}
	config := r.observer.Config().Copy()
	config.Tracer = trace
	conn, err := pgx.ConnectConfig(r.ctx, config)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(r.ctx)
	tx, err := conn.BeginTx(r.ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	mark := trace.mark()
	got, err := record.NewStore().StepAgentClaims(r.ctx, tx, "INFRA-7")
	if err != nil {
		r.t.Fatal(err)
	}
	sent := trace.since(mark)
	if len(sent) != 1 {
		r.t.Fatalf("StepAgentClaims sent %d statements, want its one read", len(sent))
	}
	rows, err := tx.Query(r.ctx, claimBuildBaseStepAgents, "INFRA-7")
	if err != nil {
		r.t.Fatal(err)
	}
	want, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatal(err)
	}
	if !slices.EqualFunc(got, want, func(a claim.Token, b string) bool { return string(a) == b }) || len(want) == 0 {
		r.t.Fatalf("StepAgentClaims = %v, want 0aa49c56's tokens on the same rows: %v", got, want)
	}
	var raw []byte
	if err := tx.QueryRow(r.ctx, "explain (format json) "+sent[0].SQL, sent[0].Args...).Scan(&raw); err != nil {
		r.t.Fatal(err)
	}
	uses := false
	for _, node := range pgplan.IndexScans(r.t, pgplan.OnePlan(r.t, raw), "claims") {
		uses = uses || node.Index == "claims_architect"
	}
	if uses != valid {
		r.t.Fatalf("StepAgentClaims plan uses claims_architect = %v, want %v while valid = %v; plan: %s", uses, valid, valid, raw)
	}
}

func (r *claimBuildRig) row(d *daemon, row int, builder int32, valid bool, grant string) {
	r.t.Helper()
	r.requireIndex(valid)
	if status, body := d.request(http.MethodGet, "/readyz", nil, false); status != http.StatusOK {
		r.t.Fatalf("row %d: GET /readyz = %d %s, want 200", row, status, body)
	}
	c := r.idle[row-1]
	if got := d.claim(c.Token).State; got != "idle" {
		r.t.Fatalf("row %d: seeded claim %s is %s, want idle before its suspension", row, c.Token, got)
	}
	status, body := d.request(http.MethodPost, "/legion/v1/agents/suspend", api.ClaimRequest{
		GrantID: grant, Issue: c.Issue, Role: string(c.Role),
	}, false)
	if status != http.StatusOK {
		r.t.Fatalf("row %d: POST /legion/v1/agents/suspend = %d %s, want 200", row, status, body)
	}
	var state, by string
	if err := r.observer.QueryRow(r.ctx, "select state, suspended_by from claims where token = $1", string(c.Token)).Scan(&state, &by); err != nil {
		r.t.Fatal(err)
	}
	if state != "suspended" || by != "controller" {
		r.t.Fatalf("row %d: the daemon's committed suspension reads %s by %s", row, state, by)
	}
	if row != 1 && !r.writes(row, builder) {
		r.t.FailNow()
	}
	r.agents(valid)
	r.requireIndex(valid)
	r.t.Logf("state-table row %d: /readyz 200; daemon suspension, second-connection insert and ready-to-working committed; StepAgentClaims matches 0aa49c56; claims_architect valid=%v", row, valid)
}

func (r *claimBuildRig) duration(logged *syncBuffer) {
	r.t.Helper()
	line := testwait.Until(r.t, "the builder's INFO end line", func() (map[string]any, bool) {
		for _, message := range []string{claimIndexBuildEnded, claimIndexBuildRetried, claimIndexBuildRefused} {
			if lines := loggedMessages(r.t, logged.String(), message); len(lines) != 0 {
				return lines[len(lines)-1], true
			}
		}
		return nil, false
	})
	if line["msg"] != claimIndexBuildEnded || line["level"] != "INFO" {
		found, valid, _ := r.index()
		r.t.Fatalf("the next boot left claims_architect present=%v valid=%v; builder: %v", found, valid, line)
	}
	took, err := time.ParseDuration(fmt.Sprint(line["took"]))
	if err != nil {
		r.t.Fatalf("read the build's duration from its INFO line: %v", err)
	}
	r.t.Logf("the builder's INFO end line: %v (duration %s)", line, took)
	if r.measured && took < time.Second {
		r.t.Fatalf("the build on %d bulk claims took %s, want at least one second", claimBuildBulk, took)
	}
}

// An index built before serving makes the held writer stop the boot; a plain build
// in a migration also queues the independent insert. Neither can pass the first row.
func TestTheClaimIndexBuildsWhileTheDaemonServes(t *testing.T) {
	t.Parallel()
	r := newClaimBuildRig(t)
	holding, holder := r.hold(false)
	logged := &syncBuffer{}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.githubAPI = repositoriesGitHub(t)
	o.claimIndexRetry = func(int) time.Duration { return 24 * time.Hour }
	began := time.Now()
	boot := startBoot(t, r.cfg, o, slog.New(slog.NewJSONHandler(logged, nil)))
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	d := &daemon{t: t, cfg: r.cfg, base: r.cfg.DaemonURL, transport: transport, client: &http.Client{Transport: transport, Timeout: time.Second}}
	builder := testwait.Until(t, "the build or migration to wait behind the first writer", func() (int32, bool) {
		var pid int32
		err := r.observer.QueryRow(r.ctx, `select pid from pg_stat_activity where datname = current_database()
			and $1::int = any(pg_blocking_pids(pid)) order by pid limit 1`, holder).Scan(&pid)
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, false
		}
		if err != nil {
			t.Fatal(err)
		}
		return pid, true
	})
	writes := r.writes(1, builder)
	ready := testwait.Holds(testwait.Bounded(t, max(time.Until(began.Add(30*time.Second)), 0), 10*time.Second), time.Millisecond, func() bool {
		response, err := d.client.Get(d.base + "/readyz")
		if err != nil {
			return false
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	})
	if !ready {
		t.Errorf("GET /readyz gave no 200 within the boot's 30 s budget while the first writer's hold stood")
	}
	if !writes || !ready {
		t.Logf("the daemon's log:\n%s", logged.String())
		t.FailNow()
	}
	grant := (&handoffRow{t: t, d: d}).controllerGrant()
	r.phase("waiting for writers before build", holder)
	r.row(d, 1, builder, false, grant)
	next, nextHolder := r.hold(false)
	if err := holding.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	holding, holder = next, nextHolder
	if r.measured {
		builder = r.phase("building index: scanning table", 0)
		scanBegan := time.Now()
		r.row(d, 2, builder, false, grant)
		var phase string
		if err := r.observer.QueryRow(r.ctx, "select phase from pg_stat_progress_create_index where pid = $1", builder).Scan(&phase); err != nil || phase != "building index: scanning table" {
			t.Fatalf("the scan row ended after %s in phase %q (%v), want both writes to commit while scanning table", time.Since(scanBegan), phase, err)
		}
	}
	builder = r.phase("waiting for writers before validation", holder)
	r.row(d, 3, builder, false, grant)
	next, nextHolder = r.hold(true)
	if err := holding.Commit(r.ctx); err != nil {
		t.Fatal(err)
	}
	holding, holder = next, nextHolder
	builder = r.phase("waiting for old snapshots", holder)
	r.row(d, 4, builder, false, grant)
	if err := holding.Rollback(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.duration(logged)
	r.row(d, 5, builder, true, grant)
	if err := boot.stop(t); err != nil {
		t.Fatalf("stop the daemon: %v", err)
	}
}

// A cancelled build leaves an INVALID index, whose name alone must not make a
// later boot skip it. The long retry pause keeps the first boot from repairing it.
func TestACancelledClaimIndexBuildIsBuiltAgainAtTheNextBoot(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{true, false} {
		name := "the daemon stops during the build"
		if cancelled {
			name = "pg_cancel_backend then the daemon stops"
		}
		t.Run(name, func(t *testing.T) {
			r := newClaimBuildRig(t)
			holding, holder := r.hold(true)
			logged := &syncBuffer{}
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.claimIndexRetry = func(int) time.Duration { return 24 * time.Hour }
			began := time.Now()
			d := startDaemonLogging(t, r.cfg, o, slog.New(slog.NewJSONHandler(logged, nil)))
			if time.Since(began) > 30*time.Second {
				t.Fatal("GET /readyz gave no 200 within the boot's 30 s budget")
			}
			if status, body := d.request(http.MethodGet, "/readyz", nil, false); status != http.StatusOK {
				t.Fatalf("GET /readyz = %d %s, want 200", status, body)
			}
			builder := r.phase("waiting for old snapshots", holder)
			if cancelled {
				var sent bool
				if err := r.observer.QueryRow(r.ctx, "select pg_cancel_backend($1)", builder).Scan(&sent); err != nil || !sent {
					t.Fatalf("cancel backend %d = %v, %v", builder, sent, err)
				}
				testwait.Eventually(t, "the builder to log its cancelled attempt", func() bool {
					return len(loggedMessages(t, logged.String(), claimIndexBuildRetried)) != 0
				})
			}
			d.stop()
			testwait.Eventually(t, "the stopped build's backend to leave pg_stat_activity", func() bool {
				var alive bool
				if err := r.observer.QueryRow(r.ctx, "select exists (select 1 from pg_stat_activity where pid = $1)", builder).Scan(&alive); err != nil {
					t.Fatal(err)
				}
				return !alive
			})
			leftover := r.requireIndex(false)
			t.Logf("at the stop claims_architect is INVALID, oid %d", leftover)
			if err := holding.Rollback(r.ctx); err != nil {
				t.Fatal(err)
			}
			rebindHeldPorts(t, &r.cfg)
			logged = &syncBuffer{}
			began = time.Now()
			d = startDaemonLogging(t, r.cfg, o, slog.New(slog.NewJSONHandler(logged, nil)))
			if time.Since(began) > 30*time.Second {
				t.Fatal("the next boot's GET /readyz gave no 200 within its 30 s budget")
			}
			if status, body := d.request(http.MethodGet, "/readyz", nil, false); status != http.StatusOK {
				t.Fatalf("the next boot's GET /readyz = %d %s, want 200", status, body)
			}
			r.duration(logged)
			if rebuilt := r.requireIndex(true); rebuilt == leftover {
				t.Fatalf("the next boot kept the INVALID index's oid %d, want it dropped and built again", leftover)
			}
			r.agents(true)
			d.stop()
		})
	}
}
