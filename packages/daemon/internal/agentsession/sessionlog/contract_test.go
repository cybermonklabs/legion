package sessionlog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func mustAppend(t *testing.T, l *PG, sid uuid.UUID, ev event.Event, opts AppendOpts) (int64, bool) {
	t.Helper()
	seq, dup, err := l.AppendInput(testwait.Context(t), sid, testOwner, ev, opts)
	if err != nil {
		t.Fatal(err)
	}
	return seq, dup
}

func mustWrite(t *testing.T, l *PG, sid uuid.UUID, epoch int64, evs ...event.Event) []int64 {
	t.Helper()
	seqs, err := l.Write(testwait.Context(t), sid, epoch, evs...)
	if err != nil {
		t.Fatal(err)
	}
	return seqs
}

func registeredToolWorkspace(t *testing.T, l *PG, id string) (uuid.UUID, event.ToolStarted) {
	t.Helper()
	ctx := testwait.Context(t)
	dir, err := canonicalDirectory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ws := &event.WorkspaceRef{ExecutorID: id, Dir: dir}
	sid, err := l.Create(ctx, testOwner, SessionSpec{Agent: "implementer", Workspace: ws})
	if err != nil {
		t.Fatal(err)
	}
	incarnation, err := l.RegisterExecutor(ctx, Executor{ID: id, URL: "http://127.0.0.1:1", Token: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return sid, event.ToolStarted{ExecutorID: id, WorkspaceDir: dir, ExecutorIncarnation: incarnation.String()}
}

func TestExecutorStartRequiresLiveRegistrationAndClaimedWorkspace(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	sid, valid := registeredToolWorkspace(t, l, "claimed")
	_, other := registeredToolWorkspace(t, l, "other")
	epoch := acquire(t, l, sid, "driver")
	valid.CallID = "tool"
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolPlanned, event.AuthorDriver,
		event.ToolPlanned{Turn: 1, CallID: valid.CallID, Name: "bash", Placement: event.PlacementExecutor}))

	refuse := func(t *testing.T, b event.ToolStarted, reason string) {
		t.Helper()
		_, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, b))
		if !errors.Is(err, ErrWriter) || !strings.Contains(err.Error(), reason) {
			t.Fatalf("tool start %+v: %v, want ErrWriter naming %q", b, err, reason)
		}
	}
	for _, tc := range []struct {
		name, reason string
		change       func(*event.ToolStarted)
	}{
		{"omitted incarnation", "registration", func(b *event.ToolStarted) { b.ExecutorIncarnation = "" }},
		{"malformed incarnation", "registration", func(b *event.ToolStarted) { b.ExecutorIncarnation = "not-a-uuid" }},
		{"unknown incarnation", "registration", func(b *event.ToolStarted) { b.ExecutorIncarnation = uuid.NewString() }},
		{"wrong directory", "workspace", func(b *event.ToolStarted) { b.WorkspaceDir = other.WorkspaceDir }},
		{"wrong executor", "workspace", func(b *event.ToolStarted) {
			b.ExecutorID, b.ExecutorIncarnation = other.ExecutorID, other.ExecutorIncarnation
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := valid
			tc.change(&b)
			refuse(t, b, tc.reason)
		})
	}
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`update executors set expires_at = '-infinity' where id = $1`, valid.ExecutorID))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	refuse(t, valid, "registration")
	next, err := l.RegisterExecutor(ctx, Executor{ID: valid.ExecutorID, URL: "http://127.0.0.1:1", Token: "test"})
	if err != nil {
		t.Fatal(err)
	}
	valid.ExecutorIncarnation = next.String()
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, valid))
}

func isPermissionDenied(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

func unfinished(t *testing.T, l *PG, sid uuid.UUID) bool {
	t.Helper()
	var u bool
	err := l.pool.Read(testwait.Context(t), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select unfinished from sessions where id = $1`, sid)).Scan(&u)
	})
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// Each role's login does its part of one turn: the gateway creates the session, stores its
// definition and appends the input; the executor registers itself and writes its start, chunk and
// result; the driver takes the lease, reads the definition and the executor's token, and writes
// the turn; the reader reads it all back. The reader cannot append and cannot read an executor's
// token, and the gateway cannot take a lease.
func TestEachRoleDoesItsPartOfATurn(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	dsn := testdb.Database(t, "legion_sessionlog")
	admin, _ := openLogAt(t, dsn, time.Minute)
	logins := map[string]*PG{}
	for _, role := range []string{"driver", "gateway", "executor", "reader"} {
		name := "agentsession_test_" + role + "_" + hex.EncodeToString(uuid.New().NodeID())
		password := hex.EncodeToString(uuid.New().NodeID())
		err := admin.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, pg.Write(fmt.Sprintf(`create role %s login password '%s' in role agentsession_%s`, name, password, role)))
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			drop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = admin.pool.Write(drop, func(ctx context.Context, tx pg.Tx) error {
				_, err := tx.Exec(ctx, pg.Write("drop role "+name))
				return err
			})
		})
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		u.User = url.UserPassword(name, password)
		l, err := Open(ctx, u.String(), Config{Lease: time.Minute, Log: slog.New(slog.NewTextHandler(new(testlog.Buffer), nil))})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(l.Close)
		logins[role] = l
	}
	gw, drv, exe, rd := logins["gateway"], logins["driver"], logins["executor"], logins["reader"]
	for role, l := range logins {
		if err := l.CheckSchema(ctx); err != nil {
			t.Fatalf("the %s login's schema check: %v", role, err)
		}
	}

	definition := []byte("---\nmodel: m\n---\nthe role\x00")
	digest, err := gw.PutAgentDefinition(ctx, "implementer", definition)
	if err != nil {
		t.Fatal(err)
	}
	const workdir = "/workspace"
	servers := []mcpclient.ServerSpec{{Name: "client", Type: mcpclient.TypeHTTP, URL: "https://example.test/mcp", Headers: map[string]string{"X-Fixture-Key": "inert"}}}
	sid, err := gw.Create(ctx, testOwner, SessionSpec{Agent: "implementer", AgentDigest: digest, Key: "session-new-1",
		Workspace: &event.WorkspaceRef{ExecutorID: "exec-1", Dir: workdir}, MCPServers: servers})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := drv.MCPServers(ctx, sid); err != nil || len(got) != 1 || got[0].Headers["X-Fixture-Key"] != "inert" {
		t.Fatalf("driver did not read the ACP session's credential row: %v", err)
	}
	for role, l := range map[string]*PG{"gateway": gw, "executor": exe, "reader": rd} {
		if _, err := l.MCPServers(ctx, sid); !isPermissionDenied(err) {
			t.Fatalf("the %s login's read of MCP credentials: %v, want permission denied", role, err)
		}
	}
	mustAppend(t, gw, sid, input(t, "d1", true, "do it"), AppendOpts{})
	endpoint := Executor{ID: "exec-1", URL: "http://127.0.0.1:1", Token: "secret", Workdir: "/executor-workspace"}
	first, err := exe.RegisterExecutor(ctx, endpoint)
	if err != nil || first == uuid.Nil {
		t.Fatalf("the executor registered incarnation %s, %v", first, err)
	}
	incarnation, err := exe.RegisterExecutor(ctx, endpoint)
	if err != nil || incarnation == uuid.Nil || incarnation == first {
		t.Fatalf("the executor registered incarnation %s on restart, %v; want a new one", incarnation, err)
	}
	if dir, err := gw.ExecutorWorkdir(ctx, endpoint.ID); err != nil || dir != endpoint.Workdir {
		t.Fatalf("the gateway read the executor workspace as %q, %v", dir, err)
	}
	if _, err := gw.ResolveExecutor(ctx, endpoint.ID); !isPermissionDenied(err) {
		t.Fatalf("the gateway's read of an executor's token: %v, want permission denied", err)
	}
	ids := []string{"exec-1"}
	if got, err := exe.ExecutorIncarnations(ctx, ids); err != nil || got["exec-1"] != incarnation {
		t.Fatalf("the executor read its incarnation as %v, %v", got, err)
	}

	epoch := acquire(t, drv, sid, "driver")
	if name, body, err := drv.AgentDefinition(ctx, digest); err != nil || name != "implementer" || !bytes.Equal(body, definition) {
		t.Fatalf("the driver read the definition %q %q, %v", name, body, err)
	}
	if e, err := drv.ResolveExecutor(ctx, "exec-1"); err != nil || e.Token != "secret" || e.Incarnation != incarnation {
		t.Fatalf("the driver resolved the executor %+v, %v", e, err)
	}
	mustWrite(t, drv, sid, epoch,
		mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1, InputSeqs: []int64{1}}),
		mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: "c1", Name: "bash", Placement: event.PlacementExecutor}))
	start := event.ToolStarted{CallID: "c1", ExecutorID: "exec-1", WorkspaceDir: workdir, ExecutorIncarnation: first.String()}
	if _, err := exe.Write(ctx, sid, epoch, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start)); !errors.Is(err, ErrWriter) ||
		!strings.Contains(err.Error(), "registration") {
		t.Fatalf("the superseded executor could start a tool: %v", err)
	}
	start.ExecutorIncarnation = incarnation.String()
	mustWrite(t, exe, sid, epoch, mustEvent(t, event.KindToolStarted, event.AuthorExecutor, start))
	chunk := mustEvent(t, event.KindOutputChunk, event.AuthorExecutor, event.OutputChunk{CallID: "c1"})
	chunk.Raw = []byte("out\x00")
	result := mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: "c1", Status: event.StatusOK, Result: event.TextResult("out", false)})
	if _, err := exe.AppendResult(ctx, sid, chunk, result); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, drv, sid, epoch,
		mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 2, Model: "m"}),
		mustEvent(t, event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 1, Code: event.CodeDone, InputSeqs: []int64{1}}))

	snap, err := rd.Load(ctx, sid)
	if err != nil || snap.Head.HeadSeq != 7 || len(snap.Tail) != 7 || len(snap.Head.PendingInputs) != 0 {
		t.Fatalf("the reader loaded seq %d with %d events, pending %v, %v", snap.Head.HeadSeq, len(snap.Tail), snap.Head.PendingInputs, err)
	}
	if out, err := rd.Chunks(ctx, sid, "c1", 0, 1); err != nil || string(out) != "out\x00" {
		t.Fatalf("the reader read the chunks %q, %v", out, err)
	}

	if _, _, err := rd.AppendInput(ctx, sid, testOwner, input(t, "d2", true, "x"), AppendOpts{}); !isPermissionDenied(err) {
		t.Fatalf("the reader's append: %v, want permission denied", err)
	}
	if _, err := gw.Acquire(ctx, sid, "gateway"); !isPermissionDenied(err) {
		t.Fatalf("the gateway's acquire: %v, want permission denied", err)
	}
	if _, err := rd.ResolveExecutor(ctx, "exec-1"); !isPermissionDenied(err) {
		t.Fatalf("the reader's read of an executor's token: %v, want permission denied", err)
	}
	var where string
	err = rd.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select url from executors where id = 'exec-1'`)).Scan(&where)
	})
	if err != nil || where != "http://127.0.0.1:1" {
		t.Fatalf("the reader's read of an executor's url: %q, %v", where, err)
	}
	if _, err := rd.ExecutorIncarnations(ctx, ids); !isPermissionDenied(err) {
		t.Fatalf("the reader's read of an executor's incarnation: %v, want permission denied", err)
	}
	if err := exe.RemoveExecutor(ctx, "exec-1"); err != nil {
		t.Fatalf("the executor removing a registration: %v", err)
	}
	if _, err := drv.ResolveExecutor(ctx, "exec-1"); !errors.Is(err, ErrNoExecutor) {
		t.Fatalf("the driver's read of a removed registration: %v, want ErrNoExecutor", err)
	}
}

// Migrate takes a database through every migration of its set, a second one included, each once.
func TestMigrateAppliesEveryMigrationOfItsSet(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l, err := Open(ctx, testdb.Database(t, "legion_sessionlog"), Config{Log: slog.New(slog.NewTextHandler(new(testlog.Buffer), nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	names, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil || len(names) == 0 {
		t.Fatalf("the embedded migrations: %v, %v", names, err)
	}
	set := fstest.MapFS{"migrations/29991231235959_second.up.sql": {Data: []byte("create table second_migration (id integer)")}}
	for _, name := range names {
		text, err := fs.ReadFile(migrationFiles, name)
		if err != nil {
			t.Fatal(err)
		}
		set[name] = &fstest.MapFile{Data: text}
	}
	all, err := loadMigrations(set)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := l.migrate(ctx, all); err != nil || n != len(names)+1 {
		t.Fatalf("migrate a set with a second migration: applied %d, %v; want %d", n, err, len(names)+1)
	}
	if n, err := l.migrate(ctx, all); err != nil || n != 0 {
		t.Fatalf("migrate the set again: applied %d, %v; want 0", n, err)
	}
}

// A migrate that finds every version recorded, and a migration another process recorded after the
// read, commit no write transaction that wrote nothing (platform/pg's no-write warning).
func TestMigrateCommitsNoWriteThatWritesNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	lines := new(testlog.Buffer)
	l, err := Open(ctx, testdb.Database(t, "legion_sessionlog"), Config{Log: slog.New(slog.NewTextHandler(lines, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	all, err := loadMigrations(migrationFiles)
	if err != nil || len(all) == 0 {
		t.Fatalf("the embedded migrations: %v, %v", all, err)
	}
	if n, err := l.migrate(ctx, all); err != nil || n != len(all) {
		t.Fatalf("migrate an empty database: applied %d, %v; want %d", n, err, len(all))
	}
	if n, err := l.migrate(ctx, all); err != nil || n != 0 {
		t.Fatalf("migrate again: applied %d, %v; want 0", n, err)
	}
	if ran, err := l.apply(ctx, all[0]); err != nil || ran {
		t.Fatalf("apply a migration recorded after the read: ran %v, %v; want false, nil", ran, err)
	}
	for class, count := range l.pool.ClassCounts() {
		if count.WriteNoWrite != 0 {
			t.Errorf("class %s: %d write transactions committed with no write statement, want 0", class, count.WriteNoWrite)
		}
	}
	if strings.Contains(lines.String(), "no write statement") {
		t.Errorf("the pool logged a write that wrote nothing:\n%s", lines.String())
	}
}

// Processes that migrate one empty database at once apply each migration once between them, and
// none fails or commits a write that wrote nothing.
func TestConcurrentMigratesOfAnEmptyDatabase(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	all, err := loadMigrations(migrationFiles)
	if err != nil || len(all) == 0 {
		t.Fatalf("the embedded migrations: %v, %v", all, err)
	}
	const rounds, processes = 6, 4
	for round := range rounds {
		dsn := testdb.Database(t, "legion_sessionlog")
		var logs [processes]*PG
		for i := range processes {
			l, err := Open(ctx, dsn, Config{Log: slog.New(slog.NewTextHandler(new(testlog.Buffer), nil))})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(l.Close)
			logs[i] = l
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var applied [processes]int
		var errs [processes]error
		for i := range processes {
			wg.Go(func() {
				<-start
				applied[i], errs[i] = logs[i].Migrate(ctx)
			})
		}
		close(start)
		wg.Wait()
		total := 0
		for i := range processes {
			if errs[i] != nil {
				t.Errorf("round %d, process %d: %v", round, i, errs[i])
			}
			total += applied[i]
		}
		if total != len(all) {
			t.Errorf("round %d: the processes applied %v, %d in all, want %d", round, applied, total, len(all))
		}
		if err := logs[0].CheckSchema(ctx); err != nil {
			t.Errorf("round %d: CheckSchema after the migrations: %v", round, err)
		}
		for i, l := range logs {
			for class, count := range l.pool.ClassCounts() {
				if count.WriteNoWrite != 0 {
					t.Errorf("round %d, process %d, class %s: %d writes committed with no write statement", round, i, class, count.WriteNoWrite)
				}
			}
		}
	}
}

// Processes whose search path puts an otherwise empty schema ahead of the one that holds
// schema_version find the recorded versions under the migration lock too: a pending migration
// they contend for runs once between them.
func TestConcurrentMigratesFindTheLedgerThroughTheSearchPath(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	embedded, err := loadMigrations(migrationFiles)
	if err != nil || len(embedded) == 0 {
		t.Fatalf("the embedded migrations: %v, %v", embedded, err)
	}
	set := fstest.MapFS{"migrations/29991231235959_second.up.sql": {Data: []byte("create table second_migration (id integer)")}}
	names, err := fs.Glob(migrationFiles, "migrations/*.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		text, err := fs.ReadFile(migrationFiles, name)
		if err != nil {
			t.Fatal(err)
		}
		set[name] = &fstest.MapFile{Data: text}
	}
	all, err := loadMigrations(set)
	if err != nil {
		t.Fatal(err)
	}
	const rounds, processes = 6, 4
	for round := range rounds {
		dsn := testdb.Database(t, "legion_sessionlog")
		setup, err := Open(ctx, dsn, Config{Log: slog.New(slog.NewTextHandler(new(testlog.Buffer), nil))})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(setup.Close)
		if n, err := setup.migrate(ctx, embedded); err != nil || n != len(embedded) {
			t.Fatalf("round %d: migrate an empty database: applied %d, %v; want %d", round, n, err, len(embedded))
		}
		if err := setup.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, pg.Write(`create schema ahead`))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		query := u.Query()
		query.Set("search_path", "ahead,public")
		u.RawQuery = query.Encode()
		var logs [processes]*PG
		for i := range processes {
			l, err := Open(ctx, u.String(), Config{Log: slog.New(slog.NewTextHandler(new(testlog.Buffer), nil))})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(l.Close)
			logs[i] = l
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		var applied [processes]int
		var errs [processes]error
		for i := range processes {
			wg.Go(func() {
				<-start
				applied[i], errs[i] = logs[i].migrate(ctx, all)
			})
		}
		close(start)
		wg.Wait()
		total := 0
		for i := range processes {
			if errs[i] != nil {
				t.Errorf("round %d, process %d: %v", round, i, errs[i])
			}
			total += applied[i]
		}
		if total != 1 {
			t.Errorf("round %d: the processes applied %v, %d in all, want the one pending migration once", round, applied, total)
		}
		recorded, err := logs[0].recordedVersions(ctx)
		if err != nil || len(recorded) != len(all) {
			t.Errorf("round %d: recorded versions %v, %v; want all %d", round, recorded, err, len(all))
		}
	}
}

// The extension migrations upgrade a database that already holds sessions at the core schema.
// Another change may widen the event kinds before they run, and hook_ran keeps that widening.
func TestExtensionMigrationsUpgradeExistingSessions(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l, err := Open(ctx, testdb.Database(t, "legion_sessionlog"), Config{Log: slog.New(slog.NewTextHandler(new(testlog.Buffer), nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	all, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	const firstExtension = 20270102044222
	cutoff := slices.IndexFunc(all, func(m migration) bool { return m.version == firstExtension })
	hookRan := slices.IndexFunc(all, func(m migration) bool { return strings.HasSuffix(m.name, "_hook_ran.up.sql") })
	if cutoff <= 0 || hookRan < cutoff {
		t.Fatalf("extension migrations at %d and %d of %d", cutoff, hookRan, len(all))
	}
	if _, err := l.migrate(ctx, all[:cutoff]); err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) error {
		return l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
			_, err := tx.Exec(ctx, pg.Write(query, args...))
			return err
		})
	}
	kinds := func() []string {
		t.Helper()
		return eventKinds(t, l)
	}
	core := kinds()
	if !slices.Contains(core, "tool_result") || slices.Contains(core, "hook_ran") {
		t.Fatalf("core event kinds: %v", core)
	}
	// The other change writes its list as one array literal, which hook_ran must still read.
	widened := append(slices.Clone(core), "rewind_requested")
	if err := exec(fmt.Sprintf(`alter table events drop constraint events_kind_check,
		add constraint events_kind_check check (kind = any ('{%s}'::text[]))`, strings.Join(widened, ","))); err != nil {
		t.Fatal(err)
	}
	parent, child := uuid.New(), uuid.New()
	const path = "/installed/roles/agents/worker.md"
	if err := exec(`insert into sessions
		(id, parent_id, root_id, depth, detached, agent, agent_digest, owner, ancestors, definition_origin, definition_digest)
		values ($1, null, $1, 0, false, 'client', 'sha256:client', 'service:test', '{}', 'embedded:client', 'sha256:client'),
		       ($2, $1, $1, 1, false, 'worker', 'sha256:worker', 'service:test', array[$1]::uuid[], $3, 'sha256:worker')`,
		parent, child, path); err != nil {
		t.Fatal(err)
	}
	if n, err := l.migrate(ctx, all); err != nil || n != len(all)-cutoff {
		t.Fatalf("applied %d extension migrations: %v; want %d", n, err, len(all)-cutoff)
	}
	want := append(slices.Clone(widened), "hook_ran")
	slices.Sort(want)
	if got := kinds(); !slices.Equal(got, want) {
		t.Fatalf("event kinds after the upgrade: %v, want %v", got, want)
	}
	// Run again on its own output, hook_ran reads the list it wrote and changes nothing.
	if err := exec(all[hookRan].sql); err != nil {
		t.Fatal(err)
	}
	if got := kinds(); !slices.Equal(got, want) {
		t.Fatalf("event kinds after hook_ran ran twice: %v, want %v", got, want)
	}
	if n, err := l.migrate(ctx, all); err != nil || n != 0 {
		t.Fatalf("a second upgrade applied %d migrations: %v", n, err)
	}
	if err := exec(`update sessions set agent_models = '{fake/m1}' where id = $1`, child); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		id             uuid.UUID
		origin, digest string
		client         bool
		models         []string
	}{
		{parent, "embedded:client", "sha256:client", true, nil},
		{child, path, "sha256:worker", false, []string{"fake/m1"}},
	} {
		snap, err := l.Load(ctx, tc.id)
		if err != nil {
			t.Fatal(err)
		}
		h := snap.Head
		if h.Spec.AgentOrigin != tc.origin || h.DefinitionOrigin != tc.origin ||
			h.DefinitionDigest != tc.digest || h.Spec.AgentDigest != tc.digest ||
			h.Spec.HasClientDefinition() != tc.client || !slices.Equal(h.Spec.AgentModels, tc.models) {
			t.Fatalf("wrong provenance for %v: %+v", tc.id, h)
		}
	}
	// Only a child pinned to a deployment file may carry model selectors, and never an empty list.
	for _, tc := range []struct {
		id     uuid.UUID
		models string
	}{{parent, "{fake/m1}"}, {child, "{}"}} {
		err := exec(`update sessions set agent_models = $2::text[] where id = $1`, tc.id, tc.models)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "sessions_agent_models_follow_pinned_definition" {
			t.Fatalf("agent_models %s on %v: %v; want the pinned-definition check to refuse", tc.models, tc.id, err)
		}
	}
}

// eventKinds reads the kinds events_kind_check allows from the 'kind'::text literals PostgreSQL
// shows for it, in a list or in a term another migration wrapped around it.
func eventKinds(t *testing.T, l *PG) []string {
	t.Helper()
	var def string
	if err := l.pool.Read(testwait.Context(t), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select pg_catalog.pg_get_constraintdef(oid) from pg_catalog.pg_constraint
			where conrelid = 'events'::regclass and conname = 'events_kind_check'`)).Scan(&def)
	}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range regexp.MustCompile(`'([a-z_]+)'::text`).FindAllStringSubmatch(def, -1) {
		got = append(got, m[1])
	}
	slices.Sort(got)
	return slices.Compact(got)
}

// eventKindAllowed evaluates events_kind_check's own predicate for one kind.
func eventKindAllowed(t *testing.T, l *PG, kind string) bool {
	t.Helper()
	var allowed *bool
	if err := l.pool.Read(testwait.Context(t), pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		var def string
		if err := tx.QueryRow(ctx, pg.Read(`select pg_catalog.pg_get_constraintdef(oid) from pg_catalog.pg_constraint
			where conrelid = 'events'::regclass and conname = 'events_kind_check'`)).Scan(&def); err != nil {
			return err
		}
		predicate, ok := strings.CutPrefix(strings.TrimSuffix(def, " NOT VALID"), "CHECK ")
		if !ok {
			return fmt.Errorf("events_kind_check is %q", def)
		}
		return tx.QueryRow(ctx, pg.Read("select "+predicate+" from (select $1::text as kind) as events", kind)).Scan(&allowed)
	}); err != nil {
		t.Fatal(err)
	}
	return allowed != nil && *allowed
}

// The branch slice's fork migration (INFRA-9156) adds rewind_requested by wrapping the kind check
// it finds, and hook_ran rewrites the list it reads. Either may reach a database first, also after
// a change that wrote the list as one array literal, and each keeps the kind the other added.
func TestHookRanAndAWrappedKindApplyInEitherOrder(t *testing.T) {
	t.Parallel()
	// The kind-check statement of the branch slice's 20270102045706_fork_lineage migration, as it
	// is written there.
	const wrap = `do $$
declare
    current_check text;
begin
    select regexp_replace(regexp_replace(pg_get_constraintdef(c.oid), ' NOT VALID$', ''), '^CHECK ', '')
    into strict current_check
    from pg_constraint c where c.conrelid = 'public.events'::regclass and c.conname = 'events_kind_check';
    execute format('alter table public.events drop constraint events_kind_check,
        add constraint events_kind_check check (%s or kind = %L)', current_check, 'rewind_requested');
end
$$`
	all, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	hookRan := slices.IndexFunc(all, func(m migration) bool { return strings.HasSuffix(m.name, "_hook_ran.up.sql") })
	if hookRan <= 0 {
		t.Fatalf("hook_ran at %d of %d migrations", hookRan, len(all))
	}
	for _, tc := range []struct {
		name                    string
		arrayLiteral, wrapFirst bool
	}{
		{"rewind_requested_first", false, true},
		{"hook_ran_first", false, false},
		{"wrapped_array_literal", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			l, err := Open(ctx, testdb.Database(t, "legion_sessionlog"), Config{Log: slog.New(slog.NewTextHandler(new(testlog.Buffer), nil))})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(l.Close)
			if _, err := l.migrate(ctx, all[:hookRan]); err != nil {
				t.Fatal(err)
			}
			core := eventKinds(t, l)
			if !slices.Contains(core, "tool_result") || slices.Contains(core, "hook_ran") || slices.Contains(core, "rewind_requested") {
				t.Fatalf("event kinds before either migration: %v", core)
			}
			exec := func(query string) {
				t.Helper()
				if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
					_, err := tx.Exec(ctx, pg.Write(query))
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.arrayLiteral {
				exec(fmt.Sprintf(`alter table events drop constraint events_kind_check,
					add constraint events_kind_check check (kind = any ('{%s}'::text[]))`, strings.Join(core, ",")))
			}
			if tc.wrapFirst {
				exec(wrap)
			}
			if n, err := l.migrate(ctx, all); err != nil || n != len(all)-hookRan {
				t.Fatalf("applied %d migrations from hook_ran on: %v; want %d", n, err, len(all)-hookRan)
			}
			if !tc.wrapFirst {
				exec(wrap)
			}
			for _, kind := range append(slices.Clone(core), "hook_ran", "rewind_requested") {
				if !eventKindAllowed(t, l, kind) {
					t.Fatalf("a kind-check migration dropped a kind the other added: events_kind_check refuses %s", kind)
				}
			}
			if eventKindAllowed(t, l, "not_a_kind") {
				t.Fatal("events_kind_check allows an unknown kind")
			}
		})
	}
}

// The branch slice's fork migration (INFRA-9156) makes sessions.agent_models and its check itself
// when it reaches a database first. The agent_models migration then applies and keeps one check.
func TestAgentModelsAppliesAfterTheForkMadeTheColumn(t *testing.T) {
	t.Parallel()
	all, err := loadMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(all, func(m migration) bool { return strings.HasSuffix(m.name, "_agent_models.up.sql") })
	if at <= 0 {
		t.Fatalf("agent_models at %d of %d migrations", at, len(all))
	}
	ctx := testwait.Context(t)
	l, err := Open(ctx, testdb.Database(t, "legion_sessionlog"), Config{Log: slog.New(slog.NewTextHandler(new(testlog.Buffer), nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	if _, err := l.migrate(ctx, all[:at]); err != nil {
		t.Fatal(err)
	}
	if err := l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`alter table sessions add column agent_models text[],
			add constraint sessions_agent_models_follow_pinned_definition check (
				agent_models is null or (cardinality(agent_models) > 0 and agent_digest <> ''
					and definition_digest = agent_digest and definition_origin like '/%'))`))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n, err := l.migrate(ctx, all); err != nil || n != len(all)-at {
		t.Fatalf("applied %d migrations from agent_models on: %v; want %d", n, err, len(all)-at)
	}
	var checks int
	if err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Read(`select count(*) from pg_catalog.pg_constraint
			where conrelid = 'sessions'::regclass and conname = 'sessions_agent_models_follow_pinned_definition'`)).Scan(&checks)
	}); err != nil {
		t.Fatal(err)
	}
	if checks != 1 {
		t.Fatalf("sessions has %d agent_models checks, want 1", checks)
	}
}

func TestWindowDefinitionCheckpointGate(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l := openLog(t, time.Minute)
	body := []byte("---\nmodel: test\n---\nDefinition fixture.")
	digest, err := l.PutAgentDefinition(ctx, "worker", body)
	if err != nil {
		t.Fatal(err)
	}
	const path = "/installed/agents/worker.md"
	create := func(actor event.Actor, spec SessionSpec) uuid.UUID {
		sid, err := l.Create(ctx, actor, spec)
		if err != nil {
			t.Fatal(err)
		}
		return sid
	}
	parent := create(event.Person("parent@example.com"), SessionSpec{Agent: "worker"})
	client := create(event.Person("client@example.com"), SessionSpec{Agent: "worker", AgentDigest: digest, AgentOrigin: "embedded:worker"})
	child := create(event.SessionActor(parent), SessionSpec{Parent: &parent, Agent: "worker", AgentDigest: digest, AgentOrigin: path, Depth: 1})
	load := func(id uuid.UUID) Head {
		s, err := l.Load(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return s.Head
	}
	appendWindow := func(id uuid.UUID, epoch int64, origin, digest string) ([]int64, error) {
		return l.Write(ctx, id, epoch, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{
			Method: event.MethodOpen, Definition: &event.WindowDefinition{Origin: origin, Digest: digest},
		}))
	}
	epoch := acquire(t, l, parent, "driver")
	clientEpoch := acquire(t, l, client, "driver")
	childEpoch := acquire(t, l, child, "driver")
	for _, tc := range []struct {
		id             uuid.UUID
		epoch          int64
		origin, digest string
	}{
		{parent, epoch, path, "sha256:unstored"},
		{parent, epoch, "relative.md", digest},
		{client, clientEpoch, path, digest},
		{child, childEpoch, path, digest},
	} {
		before := load(tc.id)
		if _, err := appendWindow(tc.id, tc.epoch, tc.origin, tc.digest); !errors.Is(err, ErrWriter) {
			t.Fatalf("accepted invalid definition checkpoint %+v: %v", tc, err)
		}
		if got := load(tc.id); got.DefinitionOrigin != before.DefinitionOrigin ||
			got.DefinitionDigest != before.DefinitionDigest || got.CheckpointSeq != before.CheckpointSeq {
			t.Fatalf("rejected window changed its head: before=%+v after=%+v", before, got)
		}
	}
	seqs, err := appendWindow(parent, epoch, path, digest)
	if err != nil || len(seqs) != 1 {
		t.Fatalf("valid checkpoint: %v, %v", seqs, err)
	}
	if got := load(parent); got.DefinitionOrigin != path || got.DefinitionDigest != digest || got.CheckpointSeq != seqs[0] {
		t.Fatalf("valid checkpoint did not advance provenance and checkpoint together: %+v", got)
	}
}

// CheckSchema refuses a database that has not applied every embedded migration, an empty one or
// one whose newest migration's record is gone, and passes a migrated one.
func TestCheckSchemaRefusesAnOlderDatabase(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	l, err := Open(ctx, testdb.Database(t, "legion_sessionlog"), Config{Log: slog.New(slog.NewTextHandler(new(testlog.Buffer), nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.Close)
	if err := l.CheckSchema(ctx); !errors.Is(err, ErrSchemaOld) {
		t.Fatalf("an empty database: %v, want ErrSchemaOld", err)
	}
	if _, err := l.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := l.CheckSchema(ctx); err != nil {
		t.Fatalf("a migrated database: %v", err)
	}
	err = l.pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		_, err := tx.Exec(ctx, pg.Write(`delete from schema_version where version = (select max(version) from schema_version)`))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.CheckSchema(ctx); !errors.Is(err, ErrSchemaOld) {
		t.Fatalf("a database missing its newest migration: %v, want ErrSchemaOld", err)
	}
}

// The gateway's kinds keep their rules: a delivery id each, a repeat answered first whatever the
// options say, IfIdle and IfBusy judged on the open turn and the waiting wake inputs, WakeWhenAllOf
// judged on the delivery ids present, a workspace_set that sets the head's workspace, and a close
// that marks the session. Children leaves out a detached child.
func TestTheGatewaysInputsKeepTheirRules(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)

	mustAppend(t, l, sid, input(t, "quiet", false, "x"), AppendOpts{IfIdle: true})
	if _, _, err := l.AppendInput(ctx, sid, testOwner, input(t, "b0", false, "x"), AppendOpts{IfBusy: true}); !errors.Is(err, ErrIdle) {
		t.Fatalf("IfBusy on an idle session: %v, want ErrIdle", err)
	}
	wake, _ := mustAppend(t, l, sid, input(t, "w1", true, "x"), AppendOpts{})
	if _, _, err := l.AppendInput(ctx, sid, testOwner, input(t, "w2", true, "x"), AppendOpts{IfIdle: true}); !errors.Is(err, ErrBusy) {
		t.Fatalf("IfIdle with a wake input waiting: %v, want ErrBusy", err)
	}
	if seq, dup := mustAppend(t, l, sid, input(t, "w1", true, "x"), AppendOpts{IfIdle: true}); !dup || seq != wake {
		t.Fatalf("a repeat with IfIdle on a busy session answered %d, %v; want %d, true", seq, dup, wake)
	}
	mustAppend(t, l, sid, input(t, "b1", false, "x"), AppendOpts{IfBusy: true})
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1, InputSeqs: []int64{wake}}))
	if _, _, err := l.AppendInput(ctx, sid, testOwner, input(t, "w3", true, "x"), AppendOpts{IfIdle: true}); !errors.Is(err, ErrBusy) {
		t.Fatalf("IfIdle with a turn open: %v, want ErrBusy", err)
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 1, Code: event.CodeDone, InputSeqs: []int64{wake}}))
	if _, _, err := l.AppendInput(ctx, sid, testOwner, input(t, "b2", false, "x"), AppendOpts{IfBusy: true}); !errors.Is(err, ErrIdle) {
		t.Fatalf("IfBusy after the turn ended: %v, want ErrIdle", err)
	}
	mustAppend(t, l, sid, input(t, "w4", true, "x"), AppendOpts{IfIdle: true})

	parent := newSession(t, l)
	all := []string{"child-end:a", "child-end:b"}
	first, _ := mustAppend(t, l, parent, input(t, "child-end:a", true, "a ended"), AppendOpts{WakeWhenAllOf: all})
	last, _ := mustAppend(t, l, parent, input(t, "child-end:b", false, "b ended"), AppendOpts{WakeWhenAllOf: all})
	evs, err := l.Range(ctx, parent, first, last)
	if err != nil {
		t.Fatal(err)
	}
	var wakes []bool
	for _, ev := range evs {
		in, err := event.Decode[event.Input](ev.Body)
		if err != nil {
			t.Fatal(err)
		}
		wakes = append(wakes, in.Wake)
	}
	snap, err := l.Load(ctx, parent)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(wakes, []bool{false, true}) || !slices.Equal(snap.Head.PendingInputs, []int64{last}) {
		t.Fatalf("child ends stored with wake %v and pending %v; want [false true] and [%d]", wakes, snap.Head.PendingInputs, last)
	}

	ref := &event.WorkspaceRef{ExecutorID: "exec-1", Dir: "/work/x"}
	set := mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{DeliveryID: "ws-1", Workspace: ref, Reason: event.WorkspacePause})
	closing := mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "close-1", Reason: "done"})
	for range 2 {
		mustAppend(t, l, parent, set, AppendOpts{})
		mustAppend(t, l, parent, closing, AppendOpts{})
	}
	snap, err = l.Load(ctx, parent)
	if err != nil || snap.Head.HeadSeq != last+2 || snap.Head.Spec.Workspace == nil || *snap.Head.Spec.Workspace != *ref || !snap.Head.ClosePending {
		t.Fatalf("after a workspace and a close sent twice: seq %d (want %d), workspace %+v, close %v, %v",
			snap.Head.HeadSeq, last+2, snap.Head.Spec.Workspace, snap.Head.ClosePending, err)
	}
	mustAppend(t, l, parent, mustEvent(t, event.KindWorkspaceSet, event.AuthorGateway, event.WorkspaceSet{DeliveryID: "ws-2", Reason: event.WorkspaceRelease}), AppendOpts{})
	if snap, err = l.Load(ctx, parent); err != nil || snap.Head.Spec.Workspace != nil {
		t.Fatalf("after a release the workspace is %+v, %v", snap.Head.Spec.Workspace, err)
	}
	if _, _, err := l.AppendInput(ctx, parent, testOwner, mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{}), AppendOpts{}); !errors.Is(err, ErrWriter) {
		t.Fatalf("a cancel with no delivery id: %v, want ErrWriter", err)
	}

	var children []uuid.UUID
	for i, detached := range []bool{false, true, false} {
		child, err := l.Create(ctx, testOwner, SessionSpec{Parent: &parent, Key: fmt.Sprint("call-", i), Detached: detached, Agent: "a", AgentDigest: "d", Depth: 1})
		if err != nil {
			t.Fatal(err)
		}
		if !detached {
			children = append(children, child)
		}
	}
	if got, err := l.Children(ctx, parent); err != nil || !slices.Equal(got, children) {
		t.Fatalf("children %v, %v; want %v", got, err, children)
	}
}

// IfBusy must read the turn state under the session row's lock. An append that starts while the
// turn still looks open, but waits behind its end, must see the committed end and refuse the input.
func TestIfBusyRacesATurnEnd(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1}))
	opts := AppendOpts{IfBusy: true}
	before, _ := mustAppend(t, l, sid, input(t, "before", false, "x"), opts)
	end := mustEvent(t, event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 1, Code: event.CodeDone})
	in := input(t, "racing", false, "x")
	done := make(chan error, 1)
	var ended int64
	if err := l.pool.Write(ctx, func(ending context.Context, tx pg.Tx) error {
		seqs, err := l.Write(ending, sid, epoch, end)
		if err != nil {
			return err
		}
		ended = seqs[0]
		var holder int32
		if err := tx.QueryRow(ending, pg.Observe(`select pg_backend_pid()`)).Scan(&holder); err != nil {
			return err
		}
		go func() {
			_, _, err := l.AppendInput(ctx, sid, testOwner, in, opts)
			done <- err
		}()
		testwait.Eventually(t, "IfBusy append to wait for the turn end's session lock", func() bool {
			select {
			case err := <-done:
				t.Fatalf("IfBusy append answered before the turn end committed: %v", err)
			default:
			}
			var waiting bool
			err := l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
				return tx.QueryRow(ctx, pg.Observe(`select exists (
					select 1 from pg_stat_activity where datname = current_database()
					  and $1 = any(pg_blocking_pids(pid))
					  and query like '%for no key update%')`, holder)).Scan(&waiting)
			})
			if err != nil {
				t.Fatal(err)
			}
			return waiting
		})
		return nil
	}); err != nil {
		t.Fatalf("commit turn end: %v", err)
	}
	if err := testwait.Receive(t, "IfBusy append to see the committed turn end", done); !errors.Is(err, ErrIdle) {
		t.Fatalf("IfBusy append after the turn end returned %v, want ErrIdle", err)
	}
	if seq := actorHead(t, l, sid).HeadSeq; before >= ended || seq != ended {
		t.Fatalf("input before turn end at %d; turn ended at %d; head after refusal at %d", before, ended, seq)
	}
}

// Follow yields every commit's {session, seq}, with the owner of the lease live at the commit, a
// repeat commits none, and after its connection is cut it yields uuid.Nil once and listens again.
func TestFollowYieldsEveryCommit(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	follow, err := l.Follow(ctx, "contract-test")
	if err != nil {
		t.Fatal(err)
	}
	next := func(what string) Notice {
		t.Helper()
		select {
		case n, open := <-follow:
			if !open {
				t.Fatalf("Follow's channel closed while waiting for %s", what)
			}
			return n
		case <-ctx.Done():
			t.Fatalf("gave up waiting for %s", what)
		}
		return Notice{}
	}
	sid := newSession(t, l)
	mustAppend(t, l, sid, input(t, "q1", false, "x"), AppendOpts{})
	mustAppend(t, l, sid, input(t, "q1", false, "x"), AppendOpts{})
	mustAppend(t, l, sid, input(t, "q2", false, "x"), AppendOpts{})
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindModelReply, event.AuthorDriver, event.ModelReply{Turn: 1, Step: 1, Model: "m"}))
	mustAppend(t, l, sid, input(t, "q3", false, "barrier"), AppendOpts{})
	got := []Notice{next("the first commit"), next("the second commit"), next("the step append"), next("the barrier")}
	if want := []Notice{{Session: sid, Seq: 1}, {Session: sid, Seq: 2}, {Session: sid, Seq: 3, Owner: "driver"},
		{Session: sid, Seq: 4, Owner: "driver"}}; !slices.Equal(got, want) {
		t.Fatalf("Follow yielded %v, want %v", got, want)
	}
	var cut int
	err = l.pool.Read(ctx, pg.ReadCommitted, func(ctx context.Context, tx pg.Tx) error {
		return tx.QueryRow(ctx, pg.Observe(`select count(pg_terminate_backend(pid)) from pg_stat_activity
			where datname = current_database() and application_name = $1`, listenApplication+" contract-test")).Scan(&cut)
	})
	if err != nil || cut != 1 {
		t.Fatalf("cut Follow's connection: %d, %v", cut, err)
	}
	if n := next("the redial's marker"); n.Session != uuid.Nil {
		t.Fatalf("after the cut Follow yielded %v, want the uuid.Nil marker", n)
	}
	mustAppend(t, l, sid, input(t, "q4", false, "x"), AppendOpts{})
	if n := next("a commit after the redial"); n != (Notice{Session: sid, Seq: 5, Owner: "driver"}) {
		t.Fatalf("after the redial Follow yielded %v, want {%s 5 driver}", n, sid)
	}
}

// A definition is stored once under the SHA-256 of its exact bytes, and an executor's record is
// replaced by its next registration.
func TestTheRegistriesKeepDefinitionsAndExecutors(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	body := []byte("---\nmodel: m\n---\nbody \xff\x00")
	sum := sha256.Sum256(body)
	first, err := l.PutAgentDefinition(ctx, "implementer", body)
	if err != nil || first != "sha256:"+hex.EncodeToString(sum[:]) {
		t.Fatalf("put: %q, %v", first, err)
	}
	if again, err := l.PutAgentDefinition(ctx, "renamed", body); err != nil || again != first {
		t.Fatalf("put again: %q, %v; want %q", again, err, first)
	}
	if name, got, err := l.AgentDefinition(ctx, first); err != nil || name != "implementer" || !bytes.Equal(got, body) {
		t.Fatalf("get: %q %q, %v", name, got, err)
	}
	if _, _, err := l.AgentDefinition(ctx, "sha256:none"); !errors.Is(err, ErrNoDefinition) {
		t.Fatalf("get of an unknown digest: %v, want ErrNoDefinition", err)
	}
	for _, e := range []Executor{
		{ID: "exec-1", URL: "http://127.0.0.1:1", Token: "one"},
		{ID: "exec-1", URL: "http://127.0.0.1:2", Token: "two"},
	} {
		incarnation, err := l.RegisterExecutor(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		e.Incarnation = incarnation
		if got, err := l.ResolveExecutor(ctx, e.ID); err != nil || got != e {
			t.Fatalf("resolve after registering %+v: %+v, %v", e, got, err)
		}
	}
	if _, err := l.ResolveExecutor(ctx, "none"); !errors.Is(err, ErrNoExecutor) {
		t.Fatalf("resolve of an unknown executor: %v, want ErrNoExecutor", err)
	}
}

// A compaction request and a close request committed while no Wake listens are found by the first
// sweep of a Wake started later, and a checkpoint, a compaction_failed and a session's end each
// answer theirs.
func TestRequestsCommittedWithNoWakeListeningAreSwept(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	compact, closing := newSession(t, l), newSession(t, l)
	mustAppend(t, l, compact, mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: "c1", Method: event.MethodSoft}), AppendOpts{})
	mustAppend(t, l, closing, mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "x1", Reason: "done"}), AppendOpts{})
	woken, err := l.Wake(ctx)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[uuid.UUID]bool{}
	for !seen[compact] || !seen[closing] {
		select {
		case n := <-woken:
			seen[n.Session] = true
		case <-ctx.Done():
			t.Fatalf("the first sweep yielded %v; want the compacting and the closing sessions", seen)
		}
	}
	epoch := acquire(t, l, compact, "driver")
	mustWrite(t, l, compact, epoch, mustEvent(t, event.KindCheckpoint, event.AuthorDriver, event.Checkpoint{Method: event.MethodSoft}))
	answered := unfinished(t, l, compact)
	mustAppend(t, l, compact, mustEvent(t, event.KindCompactRequested, event.AuthorGateway, event.CompactRequested{DeliveryID: "c2"}), AppendOpts{})
	asked := unfinished(t, l, compact)
	mustWrite(t, l, compact, epoch, mustEvent(t, event.KindCompactionFailed, event.AuthorDriver,
		event.CompactionFailed{Order: []event.Method{event.MethodSoft}, Attempts: []event.Attempt{{Method: event.MethodSoft, Reason: "provider_error"}}}))
	failed := unfinished(t, l, compact)
	closeEpoch := acquire(t, l, closing, "driver")
	mustWrite(t, l, closing, closeEpoch, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeClosed}))
	if answered || !asked || failed || unfinished(t, l, closing) {
		t.Fatalf("unfinished after the checkpoint %v, after a second request %v, after its failure %v, after the end %v; want false, true, false, false",
			answered, asked, failed, unfinished(t, l, closing))
	}
}

// The driver starts the calls it places, writing their tool_started fenced by its epoch, and the
// executor starts the calls placed on it; neither starts the other's.
func TestEachPlacementStartsItsOwnCalls(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid, registered := registeredToolWorkspace(t, l, "placement")
	epoch := acquire(t, l, sid, "driver")
	plan := func(call string, placement event.Placement) event.Event {
		return mustEvent(t, event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{Turn: 1, CallID: call, Name: "task", Placement: placement})
	}
	start := func(call string, author event.Author) event.Event {
		body := event.ToolStarted{CallID: call}
		if author == event.AuthorExecutor {
			body = registered
			body.CallID = call
		}
		return mustEvent(t, event.KindToolStarted, author, body)
	}
	mustWrite(t, l, sid, epoch, plan("in-driver", event.PlacementDriver), plan("in-executor", event.PlacementExecutor))
	if _, err := l.Write(ctx, sid, epoch, start("in-executor", event.AuthorDriver)); !errors.Is(err, ErrWriter) {
		t.Fatalf("the driver starting an executor's call: %v, want ErrWriter", err)
	}
	if _, err := l.Write(ctx, sid, epoch, start("in-driver", event.AuthorExecutor)); !errors.Is(err, ErrWriter) {
		t.Fatalf("the executor starting a driver's call: %v, want ErrWriter", err)
	}
	mustWrite(t, l, sid, epoch, start("in-driver", event.AuthorDriver), start("in-executor", event.AuthorExecutor))
	if _, err := l.Write(ctx, sid, epoch-1, start("in-driver", event.AuthorDriver)); !errors.Is(err, ErrFenced) {
		t.Fatalf("a driver start at a stale epoch: %v, want ErrFenced", err)
	}
}

func TestHookFactAndRefusalCommitTogether(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolPlanned, event.AuthorDriver,
		event.ToolPlanned{Turn: 1, CallID: "blocked", Name: "write", Placement: event.PlacementExecutor}))
	const hookRan event.Kind = "hook_ran"
	fact, err := event.New(hookRan, event.AuthorDriver, map[string]any{
		"hook_id": "guard", "call_id": "blocked", "verdict": "deny", "reason": "bad\x00byte",
	})
	if err != nil {
		t.Fatal(err)
	}
	refusal := mustEvent(t, event.KindToolResult, event.AuthorDriver,
		event.ToolResult{CallID: "blocked", Status: event.StatusError, Result: event.TextResult("guard denied", true)})
	if _, err := l.Write(ctx, sid, epoch-1, fact, refusal); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale hook fact and refusal: %v, want ErrFenced", err)
	}
	executorFact := fact
	executorFact.Author = event.AuthorExecutor
	if _, err := l.Write(ctx, sid, epoch, executorFact); !errors.Is(err, ErrWriter) {
		t.Fatalf("executor hook fact: %v, want ErrWriter", err)
	}
	seqs := mustWrite(t, l, sid, epoch, fact, refusal)
	evs, err := l.Range(ctx, sid, seqs[0], seqs[1])
	if err != nil || len(evs) != 2 || evs[0].Kind != hookRan || evs[1].Kind != event.KindToolResult {
		t.Fatalf("hook fact and adjacent refusal: %v, %v", evs, err)
	}
	body, err := event.Decode[struct{ Reason string }](evs[0].Body)
	if err != nil || body.Reason != "bad�byte" {
		t.Fatalf("stored hook reason: %q, %v", body.Reason, err)
	}
}

func TestOnlyImmediateDriverTaskCanSetInheritedHooks(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	parent := newSession(t, l)
	actor := event.SessionActor(parent)
	child, err := l.Create(ctx, actor, SessionSpec{Parent: &parent, Agent: "reviewer", Depth: 1})
	if err != nil {
		t.Fatal(err)
	}
	task := event.Event{Kind: event.KindInput, Author: event.AuthorDriver,
		Body: []byte(`{"delivery_id":"task","source":"parent","wake":true,"items":[],"inherited_hooks":[{"id":"parent-guard"}]}`)}
	for _, tc := range []struct {
		name   string
		author event.Author
		actor  event.Actor
		opts   AppendOpts
	}{
		{"without the task option", event.AuthorDriver, actor, AppendOpts{}},
		{"via relaying service", event.AuthorDriver, event.Actor{Kind: actor.Kind, ID: actor.ID, Via: "relay"}, AppendOpts{ParentTask: true}},
		{"via gateway author", event.AuthorGateway, actor, AppendOpts{ParentTask: true}},
	} {
		in := task
		in.Author = tc.author
		if _, _, err := l.AppendInput(ctx, child, tc.actor, in, tc.opts); !errors.Is(err, ErrWriter) {
			t.Fatal(tc.name, ": inherited hooks must be refused, got", err)
		}
	}
	seq, dup, err := l.AppendInput(ctx, child, actor, task, AppendOpts{ParentTask: true})
	if err != nil || seq != 1 || dup {
		t.Fatalf("real parent task: seq %d duplicate %t, %v", seq, dup, err)
	}
	task.Body = []byte(`{"delivery_id":"later","source":"parent","wake":true,"items":[],"inherited_hooks":[]}`)
	if _, _, err := l.AppendInput(ctx, child, actor, task, AppendOpts{ParentTask: true}); !errors.Is(err, ErrWriter) {
		t.Fatalf("later parent input with inherited_hooks: %v, want ErrWriter", err)
	}
}

func TestPinnedChildModelSelectorsStayInOrder(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	parent := newSession(t, l)
	models := []string{"first/model", "@fallback:low"}
	child, err := l.Create(ctx, event.SessionActor(parent), SessionSpec{
		Parent: &parent, Agent: "roles:worker", AgentDigest: "sha256:fixture",
		AgentOrigin: "/installed/roles/agents/worker.md", AgentModels: models, Depth: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := l.Load(ctx, child)
	if err != nil || !slices.Equal(snap.Head.Spec.AgentModels, models) {
		t.Fatalf("reloaded model selectors %v, %v; want %v", snap.Head.Spec.AgentModels, err, models)
	}
}

// A stop with no code defaults to cancelled. An invalid code is refused, and an accepted stop
// refuses a later start of its turn's calls.
func TestACancelAppliedDefaultsToCancelledAndStopsLaterStarts(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	for turn, call := range map[int]string{1: "c1", 2: "c2"} {
		mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolPlanned, event.AuthorDriver,
			event.ToolPlanned{Turn: turn, CallID: call, Name: "bash", Placement: event.PlacementExecutor}))
	}
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindCancelApplied, event.AuthorDriver,
		event.CancelApplied{Turn: 1, Code: event.CodeCostLimit}))
	old := event.Event{Kind: event.KindCancelApplied, Author: event.AuthorDriver, Body: []byte(`{"turn":2,"killed":[]}`)}
	oldSeq := mustWrite(t, l, sid, epoch, old)[0]
	evs, err := l.Range(ctx, sid, oldSeq, oldSeq)
	if err != nil || len(evs) != 1 {
		t.Fatalf("range: %d events, %v", len(evs), err)
	}
	if stop, err := event.Decode[event.CancelApplied](evs[0].Body); err != nil || stop.Code != event.CodeCancelled {
		t.Fatalf("missing code decoded as %q (%v), want cancelled", stop.Code, err)
	}
	for _, call := range []string{"c1", "c2"} {
		start := mustEvent(t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{CallID: call})
		if _, err := l.Write(ctx, sid, epoch, start); !errors.Is(err, ErrCancelled) {
			t.Fatalf("a start of %s after its turn stopped: %v, want ErrCancelled", call, err)
		}
	}
	if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindCancelApplied, event.AuthorDriver,
		event.CancelApplied{Turn: 3, Code: event.CodeDone})); !errors.Is(err, ErrWriter) {
		t.Fatalf("a stop for done: %v, want ErrWriter", err)
	}
	empty := event.Event{Kind: event.KindCancelApplied, Author: event.AuthorDriver, Body: []byte(`{"turn":3,"code":""}`)}
	if _, err := l.Write(ctx, sid, epoch, empty); !errors.Is(err, ErrWriter) {
		t.Fatalf("a stop with an explicitly empty code: %v, want ErrWriter", err)
	}
}

func TestExecutorStopSurvivesTerminalResultAndRegistration(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid, registered := registeredToolWorkspace(t, l, "exec-1")
	epoch := acquire(t, l, sid, "driver")
	first := uuid.MustParse(registered.ExecutorIncarnation)
	endpoint := Executor{ID: registered.ExecutorID, URL: "http://127.0.0.1:1", Token: "secret"}
	start := func(turn int, calls ...string) {
		t.Helper()
		mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: turn}))
		for _, call := range calls {
			body := registered
			body.CallID = call
			mustWrite(t, l, sid, epoch,
				mustEvent(t, event.KindToolPlanned, event.AuthorDriver,
					event.ToolPlanned{Turn: turn, CallID: call, Name: "bash", Placement: event.PlacementExecutor}),
				mustEvent(t, event.KindToolStarted, event.AuthorExecutor, body))
		}
	}
	mayHaveRun := func(call string) event.Event {
		return mustEvent(t, event.KindToolResult, event.AuthorDriver, event.ToolResult{
			CallID: call, Status: event.StatusMayHaveRun, Result: event.TextResult("could not confirm the stop", true),
		})
	}
	checkStops := func(incarnation uuid.UUID, want ...ExecutorStop) {
		t.Helper()
		if got, err := l.ExecutorStops(ctx, endpoint.ID, incarnation); err != nil || !slices.Equal(got, want) {
			t.Fatalf("stops for %s: %v, %v; want %v", incarnation, got, err, want)
		}
	}
	start(1, "cancelled")
	seq := mustWrite(t, l, sid, epoch,
		mustEvent(t, event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{Turn: 1, Code: event.CodeCancelled}),
		mayHaveRun("cancelled"),
		mustEvent(t, event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 1, Code: event.CodeCancelled}))[1]
	checkStops(first, ExecutorStop{Session: sid, Call: "cancelled", Epoch: epoch})

	start(2, "not-cancelled")
	mustWrite(t, l, sid, epoch, mayHaveRun("not-cancelled"),
		mustEvent(t, event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 2, Code: event.CodeDone}))
	if err := l.Release(ctx, sid, epoch); err != nil {
		t.Fatal(err)
	}
	epoch = acquire(t, l, sid, "next-driver")
	current, err := l.RegisterExecutor(ctx, endpoint)
	if err != nil || current == first {
		t.Fatalf("replacement incarnation: %s, %v", current, err)
	}
	registered.ExecutorIncarnation = current.String()
	stop := ExecutorStop{Session: sid, Call: "cancelled", Epoch: epoch}
	checkStops(first)
	if err := l.FinishExecutorStop(ctx, endpoint.ID, first, stop); !errors.Is(err, ErrNoExecutor) {
		t.Fatalf("stale executor acknowledged a stop: %v", err)
	}
	checkStops(current, stop)
	if err := l.FinishExecutorStop(ctx, endpoint.ID, current, stop); err != nil {
		t.Fatal(err)
	}
	checkStops(current)

	if dup := mustWrite(t, l, sid, epoch, mayHaveRun("cancelled"))[0]; dup != seq {
		t.Fatalf("repeat result returned seq %d, want original seq %d", dup, seq)
	}
	checkStops(current)
	evs, err := l.Range(ctx, sid, seq, seq)
	if err != nil || len(evs) != 1 {
		t.Fatalf("range the original result: %v, %v", evs, err)
	}
	result, err := event.Decode[event.ToolResult](evs[0].Body)
	if err != nil || result.CallID != "cancelled" || result.Status != event.StatusMayHaveRun {
		t.Fatalf("original result after stop: %+v, %v", result, err)
	}

	start(3, "late-cancel", "late-cancel-extra")
	mustAppend(t, l, sid, mustEvent(t, event.KindCancelRequested, event.AuthorGateway,
		event.CancelRequested{DeliveryID: "cancel-turn-3"}), AppendOpts{})
	mustWrite(t, l, sid, epoch, mayHaveRun("late-cancel"), mayHaveRun("late-cancel-extra"))
	checkStops(current)
	cancel := mustEvent(t, event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{
		Turn: 3, Code: event.CodeCancelled, Killed: []string{"late-cancel", "not-cancelled"},
	})
	mustWrite(t, l, sid, epoch, cancel)
	late := ExecutorStop{Session: sid, Call: "late-cancel", Epoch: epoch}
	checkStops(current, late)
	if err := l.FinishExecutorStop(ctx, endpoint.ID, current, late); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, l, sid, epoch, cancel)
	checkStops(current)
}

// An ended session takes no gateway input of any kind, under the row's lock, while a repeat of a
// delivery committed before the end is still answered with its first entry.
func TestAnEndedSessionTakesNoInput(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	before, _ := mustAppend(t, l, sid, input(t, "before", true, "x"), AppendOpts{})
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindSessionEnded, event.AuthorDriver, event.SessionEnded{Code: event.CodeDone}))
	for _, in := range []event.Event{
		input(t, "after", true, "x"),
		mustEvent(t, event.KindCloseRequested, event.AuthorGateway, event.CloseRequested{DeliveryID: "close-after"}),
		mustEvent(t, event.KindCancelRequested, event.AuthorGateway, event.CancelRequested{DeliveryID: "cancel-after"}),
	} {
		if _, _, err := l.AppendInput(ctx, sid, testOwner, in, AppendOpts{}); !errors.Is(err, ErrEnded) {
			t.Fatalf("a %s after the end: %v, want ErrEnded", in.Kind, err)
		}
	}
	if seq, dup := mustAppend(t, l, sid, input(t, "before", true, "x"), AppendOpts{IfIdle: true}); !dup || seq != before {
		t.Fatalf("a repeat of a delivery from before the end answered %d, %v; want %d, true", seq, dup, before)
	}
}

// Every turn code clears the open turn. The log refuses a session's close code and an empty code.
func TestATurnEndsWithATurnCode(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	codes := event.TurnCodes()
	codes[0] = "changed by a caller"
	if event.TurnCodes()[0] != event.CodeDone || event.TurnCode("changed by a caller").Valid() {
		t.Fatal("a caller's change to its copy reached the turn codes")
	}
	for i, code := range event.TurnCodes() {
		turn := i + 1
		mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: turn}))
		if snap, err := l.Load(ctx, sid); err != nil || snap.Head.OpenTurn != turn {
			t.Fatalf("after starting turn %d: open turn %d, error %v", turn, snap.Head.OpenTurn, err)
		}
		mustWrite(t, l, sid, epoch, mustEvent(t, event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: turn, Code: code}))
		if snap, err := l.Load(ctx, sid); err != nil || snap.Head.OpenTurn != 0 {
			t.Fatalf("after ending turn %d with %q: open turn %d, error %v; want no open turn", turn, code, snap.Head.OpenTurn, err)
		}
	}
	for _, code := range []event.TurnCode{event.CodeClosed, ""} {
		if _, err := l.Write(ctx, sid, epoch, mustEvent(t, event.KindTurnEnded, event.AuthorDriver,
			event.TurnEnded{Turn: 99, Code: code})); !errors.Is(err, ErrWriter) {
			t.Fatalf("a turn ended with %q: %v, want ErrWriter", code, err)
		}
	}
}

func TestChunksRequireAPlanInTheirSession(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid, other := newSession(t, l), newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	otherEpoch := acquire(t, l, other, "driver")
	plan := func(call string) event.Event {
		return mustEvent(t, event.KindToolPlanned, event.AuthorDriver,
			event.ToolPlanned{Turn: 1, CallID: call, Name: "bash", Placement: event.PlacementExecutor})
	}
	const planned, foreign = "planned-here", "planned-elsewhere"
	mustWrite(t, l, sid, epoch, plan(planned))
	mustWrite(t, l, other, otherEpoch, plan(foreign))

	t.Run("WriteChunks", func(t *testing.T) {
		if err := l.WriteChunks(ctx, sid, epoch, foreign, 0, [][]byte{[]byte("stray")}); !errors.Is(err, ErrNotPlanned) {
			t.Errorf("WriteChunks for a call planned only in another session: %v, want ErrNotPlanned", err)
		}
		if out, err := l.Chunks(ctx, sid, foreign, 0, 1); err != nil || len(out) != 0 {
			t.Errorf("refused chunks stored %q, error %v; want no output", out, err)
		}
	})
	t.Run("AppendResult", func(t *testing.T) {
		chunk := func(call string) event.Event {
			ev := mustEvent(t, event.KindOutputChunk, event.AuthorExecutor, event.OutputChunk{CallID: call, N: 1})
			ev.Raw = []byte("output")
			return ev
		}
		if _, err := l.AppendResult(ctx, sid, chunk(planned), chunk(foreign)); !errors.Is(err, ErrNotPlanned) {
			t.Errorf("AppendResult with a chunk planned only in another session: %v, want ErrNotPlanned", err)
		}
		for _, call := range []string{planned, foreign} {
			if out, err := l.Chunks(ctx, sid, call, 1, 2); err != nil || len(out) != 0 {
				t.Errorf("refused batch stored %q for %s, error %v; want no output", out, call, err)
			}
		}
	})
}

// The executor reports a call that never ran as not_started, and that is the call's one result: it
// reads back as not_started, closes the call, answers a later result as a dup and refuses a later
// start. The driver cannot write it.
func TestNotStartedIsTheCallsOneResult(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid := newSession(t, l)
	epoch := acquire(t, l, sid, "driver")
	mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolPlanned, event.AuthorDriver,
		event.ToolPlanned{Turn: 1, CallID: "c1", Name: "bash", Placement: event.PlacementExecutor}))
	notStarted := func(author event.Author) event.Event {
		return mustEvent(t, event.KindToolResult, author, event.ToolResult{
			CallID: "c1", Status: event.StatusNotStarted, Result: event.TextResult("the executor ended before the tool ran", true),
		})
	}
	if _, err := l.Write(ctx, sid, epoch, notStarted(event.AuthorDriver)); !errors.Is(err, ErrWriter) {
		t.Fatalf("a driver's not_started: %v, want ErrWriter", err)
	}
	seqs, err := l.AppendResult(ctx, sid, notStarted(event.AuthorExecutor))
	if err != nil || len(seqs) != 1 {
		t.Fatalf("the executor's not_started: %v, %v", seqs, err)
	}
	evs, err := l.Range(ctx, sid, seqs[0], seqs[0])
	if err != nil || len(evs) != 1 {
		t.Fatalf("range the result: %v, %v", evs, err)
	}
	if back, err := event.Decode[event.ToolResult](evs[0].Body); err != nil || back.Status != event.StatusNotStarted || !back.Result.IsError {
		t.Fatalf("the result read back %+v, %v; want status not_started", back, err)
	}
	ok := mustEvent(t, event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: "c1", Status: event.StatusOK})
	if again, err := l.AppendResult(ctx, sid, ok); err != nil || !slices.Equal(again, seqs) {
		t.Fatalf("a later result: %v, %v; want the not_started seq %v", again, err, seqs)
	}
	start := mustEvent(t, event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{CallID: "c1"})
	if _, err := l.Write(ctx, sid, epoch, start); !errors.Is(err, ErrResultExists) {
		t.Fatalf("a start after not_started: %v, want ErrResultExists", err)
	}
	snap, err := l.Load(ctx, sid)
	if err != nil || len(snap.Head.OpenCalls) != 0 {
		t.Fatalf("open calls after not_started: %v, %v; want none", snap.Head.OpenCalls, err)
	}
}

func TestLostRunResultRefusesLateExecutorStart(t *testing.T) {
	t.Parallel()
	l := openLog(t, time.Minute)
	ctx := testwait.Context(t)
	sid, start := registeredToolWorkspace(t, l, "late-start")
	epoch := acquire(t, l, sid, "driver")
	plan := func(id string) event.Event {
		return mustEvent(t, event.KindToolPlanned, event.AuthorDriver,
			event.ToolPlanned{Turn: 1, CallID: id, Name: "bash", Placement: event.PlacementExecutor})
	}
	startEvent := func(id string) event.Event {
		b := start
		b.CallID = id
		return mustEvent(t, event.KindToolStarted, event.AuthorExecutor, b)
	}
	mustWrite(t, l, sid, epoch, plan("control"), startEvent("control"))
	mustWrite(t, l, sid, epoch, plan("late"))
	seqs := mustWrite(t, l, sid, epoch, mustEvent(t, event.KindToolResult, event.AuthorDriver,
		event.ToolResult{CallID: "late", Status: event.StatusMayHaveRun, Result: event.TextResult("Run outcome unknown", true)}))
	if got, err := l.Write(ctx, sid, epoch, startEvent("late")); !errors.Is(err, ErrResultExists) || len(got) != 0 {
		t.Fatalf("late start under the live lease: %v, %v; want no event and ErrResultExists", got, err)
	}
	if h := actorHead(t, l, sid); h.HeadSeq != seqs[0] || slices.Contains(h.OpenCalls, "late") {
		t.Fatalf("late start moved the head or reopened the call: %+v", h)
	}
}
