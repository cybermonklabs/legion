package launcher

import (
	"context"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func shortenResumeLookup(t *testing.T) {
	t.Helper()
	withLauncher(t, func(cfg *Config) { cfg.resumeLookup = shortResumeLookup })
}

var shortResumeLookup = resumeLookup{timeout: 3 * time.Second, backoff: []time.Duration{100 * time.Millisecond}}

func TestStartUnderSQLStorageResumesOnlyASessionTheTableHolds(t *testing.T) {
	t.Parallel()
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_test")
	g := newRig(t)
	marker := filepath.Join(t.TempDir(), "marker")
	sessionFile := filepath.Join(t.TempDir(), "sessions", "2026-10-08T12-00-00-000Z_0001.jsonl")
	start := func(generation uint64) (string, bool) {
		command := g.childStart(generation, marker, nil)
		command.Env = append(command.Env, ompsessions.StorageVariable+"="+ompsessions.SQLStorage, ompsessions.DSNFileVariable+"="+dsnFile)
		command.ResumeFile = sessionFile
		got := g.start(command)
		return got.Error, got.OK
	}

	refusal, ok := start(5)
	if ok || !strings.Contains(refusal, "resume session "+sessionFile+": the session table holds no such session") {
		t.Fatalf("start of a session the table does not hold = %q (ok %t), want the refusal naming it", refusal, ok)
	}
	if err := os.MkdirAll(filepath.Dir(sessionFile), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionFile, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if refusal, ok := start(6); ok || !strings.Contains(refusal, "the session table holds no such session") {
		t.Fatalf("start with the file on disk but not in the table = %q (ok %t), want the table's refusal", refusal, ok)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused resume started the child")
	}

	if err := os.Remove(sessionFile); err != nil {
		t.Fatal(err)
	}
	conn, err := ompsessions.Connect(context.Background(), dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := ompsessions.Import(context.Background(), conn, sessionFile, []byte("{}\n"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if refusal, ok := start(7); !ok {
		t.Fatalf("start of a session the table holds = %q, want generation 7 to run", refusal)
	}
	published(t, marker)
	g.stop(7)
}

func (g *rig) startByID(generation uint64, dsnFile, session, told string) shimwire.LauncherStartResult {
	g.t.Helper()
	return g.start(shimwire.LauncherStart{
		ID: "start-" + strconv.FormatUint(generation, 10), Generation: generation,
		Argv: []string{"/bin/sh", "-c", `printf '%s\n' "$@" > "$TOLD.tmp" && mv "$TOLD.tmp" "$TOLD"; exec sleep 600`,
			"omp", "--mode", "rpc", "--resume=" + session},
		Env: []string{"TOLD=" + told, "LEGION_WORKSPACE=" + filepath.Join(g.t.TempDir(), "workspace"),
			ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile},
		ResumeSession: session,
	})
}

func resumesTold(t *testing.T, told string) []string {
	t.Helper()
	var said string
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		body, err := os.ReadFile(told)
		if err != nil {
			return false
		}
		said = string(body)
		return true
	}) {
		t.Fatal("the child never said what it was started with")
	}
	var resumes []string
	for _, arg := range strings.Split(said, "\n") {
		if strings.HasPrefix(arg, "--resume") {
			resumes = append(resumes, arg)
		}
	}
	return resumes
}

func TestStartUnderSQLStorageResumesASessionNamedByItsIDAlone(t *testing.T) {
	t.Parallel()
	const (
		sessions = "/home/legion/.omp/profiles/legion/agent/sessions"
		folder   = sessions + "/--legion-workspaces-cybermonklabs-legion-infra-4108--"
		session  = "01a1f5de-4835-7667-b005-e99e3e17edd3"
	)
	older := folder + "/2026-11-19T22-12-27-829Z_" + session + ".jsonl"
	newest := sessions + "/--state-workspaces-cybermonklabs-legion-infra-4108--/2026-11-19T23-12-27-829Z_" + session + ".jsonl"
	written := time.Date(2026, 11, 19, 22, 12, 27, 829_000_000, time.UTC)
	nearMisses := map[string]time.Time{
		strings.TrimSuffix(older, ".jsonl") + "/0-scout.jsonl":                     written.Add(2 * time.Hour),
		folder + "/2026-11-20T00-12-27-829Z_" + session[:30] + "28aa01" + ".jsonl": written.Add(2 * time.Hour),
	}
	table := func(t *testing.T, rows map[string]time.Time) string {
		t.Helper()
		_, dsnFile := testdb.DSNFile(t, "legion_launcher_by_id_test")
		conn, err := ompsessions.Connect(context.Background(), dsnFile)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())
		for path, at := range rows {
			if _, err := ompsessions.Import(context.Background(), conn, path, []byte(`{"type":"session","version":3,"id":"`+session+`"}`+"\n"), at); err != nil {
				t.Fatal(err)
			}
		}
		return dsnFile
	}
	refused := func(t *testing.T, got shimwire.LauncherStartResult, g *rig, told string) {
		t.Helper()
		if got.OK {
			resumes := resumesTold(t, told)
			g.stop(1)
			t.Fatalf("the start of session %s ran generation 1 with %q, want it refused", session, resumes)
		}
		if _, err := os.Stat(told); !errors.Is(err, os.ErrNotExist) {
			t.Error("a refused start started the child")
		}
	}

	t.Run("the newest row of the session", func(t *testing.T) {
		rows := map[string]time.Time{older: written, newest: written.Add(time.Hour)}
		for path, at := range nearMisses {
			rows[path] = at
		}
		dsnFile := table(t, rows)
		g := newRig(t)
		told := filepath.Join(t.TempDir(), "told")
		if got := g.startByID(1, dsnFile, session, told); !got.OK {
			t.Fatalf("the start of session %s = %#v, want generation 1 to run", session, got)
		}
		if resumes := resumesTold(t, told); len(resumes) != 1 || resumes[0] != "--resume="+newest {
			t.Errorf("the child was started with %q, want --resume=%s alone", resumes, newest)
		}
		g.stop(1)
	})

	const idTable = "CREATE TABLE public.omp_session_files_ids (path TEXT PRIMARY KEY, session_id TEXT NOT NULL)"
	alter := func(t *testing.T, dsnFile, statement string, arguments ...any) {
		t.Helper()
		dsn, err := os.ReadFile(dsnFile)
		if err != nil {
			t.Fatal(err)
		}
		admin, err := pgx.Connect(context.Background(), strings.TrimSpace(string(dsn)))
		if err != nil {
			t.Fatal(err)
		}
		defer admin.Close(context.Background())
		if _, err := admin.Exec(context.Background(), statement, arguments...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	t.Run("a row that only its name leads to is resumed with a warning", func(t *testing.T) {
		dsnFile := table(t, map[string]time.Time{older: written})
		alter(t, dsnFile, idTable)
		g := newRig(t)
		told := filepath.Join(t.TempDir(), "told")
		if got := g.startByID(1, dsnFile, session, told); !got.OK {
			t.Fatalf("the start of session %s = %#v, want generation 1 to run", session, got)
		}
		if resumes := resumesTold(t, told); len(resumes) != 1 || resumes[0] != "--resume="+older {
			t.Errorf("the child was started with %q, want --resume=%s alone", resumes, older)
		}
		want := "warning: resume session " + strconv.Quote(session) + ": the id table leads to no file of the session, which was found by its name: " + strconv.Quote(older)
		if logged := g.stderr.String(); strings.Count(logged, want) != 1 {
			t.Errorf("the launcher logged %q, want one line with %q", logged, want)
		}
		g.stop(1)
	})

	t.Run("a line break in the file's name starts no second line of the warning", func(t *testing.T) {
		broken := sessions + "/--a\nlegion launcher: b--/2026-11-19T22-12-27-829Z_" + session + ".jsonl"
		dsnFile := table(t, map[string]time.Time{broken: written})
		alter(t, dsnFile, idTable)
		var log strings.Builder
		env := []string{ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile}
		if file, err := sessionByID(context.Background(), env, session, "", shortResumeLookup, &log); err != nil || file != broken {
			t.Fatalf("sessionByID = %q, %v; want %q", file, err, broken)
		}
		if logged := log.String(); strings.Count(logged, "\n") != 1 || !strings.Contains(logged, strconv.Quote(broken)) {
			t.Errorf("the lookup logged %q, want one line with the quoted file %q", logged, broken)
		}
	})

	t.Run("the shim is told the session's id whatever its file is named", func(t *testing.T) {
		dsnFile := table(t, map[string]time.Time{older: written})
		current := folder + "/current.jsonl"
		alter(t, dsnFile, "UPDATE public.omp_session_files SET path = $1", current)
		alter(t, dsnFile, idTable)
		alter(t, dsnFile, "INSERT INTO public.omp_session_files_ids (path, session_id) VALUES ($1, $2)", current, session)
		legion := filepath.Join(t.TempDir(), "legion")
		if err := testexec.WriteFile(legion, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$TOLD.tmp\" && mv \"$TOLD.tmp\" \"$TOLD\"\nexec sleep 600\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name  string
			start shimwire.LauncherStart
			told  []string
		}{
			{"by its id", shimwire.LauncherStart{ResumeSession: session, Argv: []string{"--resume=" + session}},
				[]string{"--resumed-session=" + session, "--resume=" + current}},
			{"by its recorded file, with the id beside it", shimwire.LauncherStart{ResumeFile: current, ResumeSessionID: session, Argv: []string{"--resume=" + current}},
				[]string{"--resumed-session=" + session, "--resume=" + current}},
			{"by its recorded file alone, as an older daemon names it", shimwire.LauncherStart{ResumeFile: current, Argv: []string{"--resume=" + current}},
				[]string{"--resume=" + current}},
		} {
			g := newRig(t)
			told := filepath.Join(t.TempDir(), "told")
			start := tc.start
			start.ID, start.Generation = "start-1", 1
			start.Argv = append([]string{legion, "worker-shim", "--connect", "tcp://daemon", "--", "omp", "--mode", "rpc"}, start.Argv...)
			start.Env = []string{"TOLD=" + told, "LEGION_WORKSPACE=" + filepath.Join(t.TempDir(), "workspace"),
				ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile}
			if got := g.start(start); !got.OK {
				t.Fatalf("%s: the start of session %s = %#v, want generation 1 to run", tc.name, session, got)
			}
			if resumes := resumesTold(t, told); !slices.Equal(resumes, tc.told) {
				t.Errorf("%s: the shim was started with %q, want %q", tc.name, resumes, tc.told)
			}
			g.stop(1)
		}
	})

	t.Run("no row of the session", func(t *testing.T) {
		dsnFile := table(t, nearMisses)
		g := newRig(t)
		told := filepath.Join(t.TempDir(), "told")
		got := g.startByID(1, dsnFile, session, told)
		refused(t, got, g, told)
		if got.Session != shimwire.SessionGone || !strings.Contains(got.Error, session) ||
			!strings.Contains(got.Error, "the session table holds no such session") {
			t.Errorf("the refusal = %#v, want SessionGone naming %s and saying the table holds no such session", got, session)
		}
	})

	t.Run("a session table that cannot be asked", func(t *testing.T) {
		shortenResumeLookup(t)
		dsnFile := filepath.Join(t.TempDir(), "session-database-url")
		if err := os.WriteFile(dsnFile, []byte("postgres://legion@127.0.0.1:1/none?sslmode=disable&connect_timeout=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		g := newRig(t)
		told := filepath.Join(t.TempDir(), "told")
		got := g.startByID(1, dsnFile, session, told)
		refused(t, got, g, told)
		if got.Session != shimwire.SessionStoreUnreachable {
			t.Errorf("the refusal = %#v, want SessionStoreUnreachable", got)
		}
	})
}

func TestStartRefusesAResumeWithNoURLFile(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	command := g.childStart(3, filepath.Join(t.TempDir(), "marker"), nil)
	command.ResumeFile = "/sessions/absent.jsonl"
	if got := g.start(command); got.OK || !strings.Contains(got.Error, "OMP_SESSION_SQL_DSN_FILE names no file") {
		t.Fatalf("start = %#v, want the refusal naming OMP_SESSION_SQL_DSN_FILE", got)
	}
}

func TestAResumeIsToldWhetherItsWorkspaceWasRecreatedSinceTheTableWroteItsSession(t *testing.T) {
	// Not parallel: it sets the whole process's WorkspaceRecreatedVariable environment variable
	t.Setenv(WorkspaceRecreatedVariable, "true")
	_, dsnFile := testdb.DSNFile(t, "legion_launcher_recreated_test")
	g := newRig(t)
	sessionFile := filepath.Join(t.TempDir(), "sessions", "2026-10-08T12-00-00-000Z_0002.jsonl")
	written := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	conn, err := ompsessions.Connect(context.Background(), dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := ompsessions.Import(context.Background(), conn, sessionFile, []byte("{}\n"), written); err != nil {
		t.Fatal(err)
	}
	dir := newWorkspace(t)
	table := []string{ompsessions.DSNFileVariable + "=" + dsnFile}
	env := append([]string{"LEGION_WORKSPACE=" + dir}, table...)
	if got := g.toldRecreated(1, env, sessionFile); got != "false" {
		t.Errorf("a resume in a workspace with no creation record was told %q, want false", got)
	}
	if err := workspace.RecordCreated(dir, written.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := g.toldRecreated(2, env, sessionFile); got != "false" {
		t.Errorf("a resume in a workspace older than the table's last write was told %q, want false", got)
	}
	if err := workspace.RecordCreated(dir, written.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := g.toldRecreated(3, env, sessionFile); got != "true" {
		t.Errorf("a resume in a workspace recreated after the table's last write was told %q, want true", got)
	}
	if got := g.toldRecreated(4, env, ""); got != "false" {
		t.Errorf("a fresh generation was told %q, want false", got)
	}
	if got := g.toldRecreated(5, table, sessionFile); got != "false" {
		t.Errorf("a resume with no workspace was told %q, want false", got)
	}
	for i, record := range []string{"soon\n", ""} {
		if err := os.WriteFile(filepath.Join(dir, ".jj", "legion-created"), []byte(record), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := g.toldRecreated(uint64(6+i), env, sessionFile); got != "false" {
			t.Errorf("a resume in a workspace whose creation record is %q was told %q, want false", record, got)
		}
	}
	if logged := g.stderr.String(); !strings.Contains(logged, filepath.Join(dir, ".jj", "legion-created")) ||
		!strings.Contains(logged, "the workspace is taken as not recreated") {
		t.Errorf("the launcher logged %q, want the unreadable creation record named", logged)
	}
}

func TestAResumeUnderSQLStorageWaitsOutAnUnreachableSessionDatabase(t *testing.T) {
	t.Parallel()
	dsn, dsnFile := testdb.DSNFile(t, "legion_launcher_retry_test")
	sessionFile := filepath.Join(t.TempDir(), "sessions", "2026-10-08T12-00-00-000Z_0003.jsonl")
	conn, err := ompsessions.Connect(context.Background(), dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := ompsessions.Import(context.Background(), conn, sessionFile, []byte("{}\n"), time.Now()); err != nil {
		t.Fatal(err)
	}
	writeURL := func(url string) {
		staged := dsnFile + ".staged"
		if err := os.WriteFile(staged, []byte(url+"\n"), 0o600); err != nil {
			t.Error(err)
			return
		}
		if err := os.Rename(staged, dsnFile); err != nil {
			t.Error(err)
		}
	}
	unreachable := "postgres://legion:unused@127.0.0.1:1/none?sslmode=disable&connect_timeout=1"
	writeURL(unreachable)
	env := []string{ompsessions.StorageVariable + "=" + ompsessions.SQLStorage, ompsessions.DSNFileVariable + "=" + dsnFile}
	sessions, err := newSessionDial(env, "", resumeLookup{})
	if err != nil {
		t.Fatal(err)
	}
	clock := clocktest.New(time.Now())
	sessions.clock = clock
	lookup := func() <-chan error {
		looked := make(chan error, 1)
		go func() {
			_, found, err := sessionWritten(context.Background(), sessions, sessionFile)
			closeSessions(found)
			looked <- err
		}()
		return looked
	}
	looked := lookup()
	armed := clock.AwaitArmed(t, "the lookup's deadline and its wait after the first attempt failed", 2)
	writeURL(dsn)
	clock.Set(armed[0])
	if err := <-looked; err != nil {
		t.Fatalf("a lookup whose database came back during the backoff = %v, want the session found", err)
	}

	writeURL(unreachable)
	deadline := clock.Now().Add(resumeLookupTimeout)
	looked = lookup()
	for clock.Now().Before(deadline) {
		armed := clock.AwaitArmed(t, "the lookup's deadline and its wait after a failed attempt", 2)
		select {
		case err := <-looked:
			t.Fatalf("the lookup gave up at %v with %v, want it to keep asking until %v", clock.Now(), err, deadline)
		default:
		}
		clock.Set(armed[0])
	}
	err = <-looked
	if err == nil || !strings.Contains(err.Error(), "resume session "+sessionFile) || !strings.Contains(err.Error(), "attempts in "+resumeLookupTimeout.String()) {
		t.Fatalf("a lookup whose database never came back = %v, want the refusal naming the session and the attempts", err)
	}
}

// roleOnlyDSNFile is a connection file as the role of an issue pod reads it: its socket is in a directory the
// launcher does not have.
func roleOnlyDSNFile(t *testing.T, database ompsessions.Database) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), ompsessions.DSNFileName)
	seen := ompsessions.Endpoint{SocketDir: "/var/run/legion/private/generation-never", Database: database.Name, User: database.User}
	if err := os.WriteFile(file, []byte(seen.URL()), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func sessionDatabaseAt(t *testing.T, dsn string) (ompsessions.Database, *sessionDialer) {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the test database's DSN does not parse")
	}
	password, _ := parsed.User.Password()
	t.Setenv("PGPASSWORD", password)
	address := parsed.Host
	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(address, "5432")
	}
	database := ompsessions.Database{Instance: testInstance, Name: strings.TrimPrefix(parsed.Path, "/"), User: parsed.User.Username()}
	return database, &sessionDialer{addr: address}
}

// Under a session database of the pod's own, the launcher's own resume lookup reaches the table
// through the generation's socket: a session the table holds resumes, and one it does not hold is
// refused with the same message as under any other SQL storage. The generation's environment points
// OMP_SESSION_SQL_DSN_FILE at a file that names the socket as the role of an issue pod sees it, in a
// directory the launcher does not have, so the launcher has only its own URL of the socket to use.
//
//nolint:paralleltest // it sets PGPASSWORD for the process (sessionDatabaseAt).
func TestAResumeUnderASessionDatabaseIsServedThroughTheProxy(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (sessionDatabaseAt).
	dsn := testdb.PlainDatabase(t, "legion_launcher_proxy_test")
	database, dialer := sessionDatabaseAt(t, dsn)
	shortenResumeLookup(t)
	g := newSessionRig(t, Config{SessionDatabase: database, SessionDialer: dialer.build})
	marker := filepath.Join(t.TempDir(), "marker")
	sessionFile := filepath.Join(t.TempDir(), "sessions", "2026-10-08T12-00-00-000Z_0004.jsonl")
	seenByTheRole := roleOnlyDSNFile(t, database)
	start := func(generation uint64) (string, bool) {
		command := g.childStart(generation, marker, nil)
		command.Env = append(command.Env, ompsessions.StorageVariable+"="+ompsessions.SQLStorage,
			ompsessions.DSNFileVariable+"="+seenByTheRole)
		command.ResumeFile = sessionFile
		got := g.start(command)
		return got.Error, got.OK
	}

	refusal, ok := start(3)
	if ok || !strings.Contains(refusal, "resume session "+sessionFile+": the session table holds no such session") {
		t.Fatalf("start of a session the table does not hold = %q (ok %t), want the refusal naming it", refusal, ok)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused resume started the child")
	}
	conn, err := ompsessions.ConnectURL(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err := ompsessions.Import(context.Background(), conn, sessionFile, []byte("{}\n"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if refusal, ok := start(4); !ok {
		t.Fatalf("start of a session the table holds = %q, want generation 4 to run", refusal)
	}
	if seen := publishedAll(t, marker); seen.socket != "bound" {
		t.Fatalf("the child found its session socket %s, want it already bound", seen.socket)
	}
	g.stop(4)
}

type identityStub struct {
	mu      sync.Mutex
	expires time.Time
}

func (s *identityStub) mint() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expires = time.Now().Add(time.Minute)
}

func (s *identityStub) expire() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expires = time.Now().Add(-time.Second)
}

func (s *identityStub) present() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !time.Now().Before(s.expires) {
		return errors.New("the session database refused an expired credential")
	}
	return nil
}

//nolint:paralleltest // it sets environment variables of the whole process (sessionDatabaseAt).
func TestAnAgentKeepsWritingPastItsCredentialsExpiry(t *testing.T) {
	database, dialer := sessionDatabaseAt(t, testdb.PlainDatabase(t, "legion_launcher_expiry_test"))
	identity := &identityStub{}
	identity.mint()
	dialer.check = identity.present
	g := newSessionRig(t, Config{SessionDatabase: database, SessionDialer: dialer.build})
	marker := filepath.Join(t.TempDir(), "marker")
	if got := g.start(g.childStart(2, marker, nil)); !got.OK {
		t.Fatalf("start result = %#v", got)
	}
	child := publishedAll(t, marker)
	endpoint := ompsessions.Endpoint{SocketDir: g.generationDir(2), Database: database.Name, User: database.User}
	ask := func() error {
		ctx, cancel := context.WithTimeout(context.Background(), waitBound(t))
		defer cancel()
		conn, err := ompsessions.ConnectURL(ctx, endpoint.URL())
		if err != nil {
			return err
		}
		defer closeSessions(conn)
		_, _, err = ompsessions.Written(ctx, conn, "sessions/one.jsonl")
		return err
	}

	if err := ask(); err != nil {
		t.Fatalf("the first connection through the proxy: %v", err)
	}
	identity.expire()
	if err := ask(); err == nil {
		t.Fatal("a connection reached the database on an expired credential")
	}
	identity.mint()
	if err := ask(); err != nil {
		t.Fatalf("a connection after the credential was minted afresh: %v", err)
	}
	if err := syscall.Kill(child.descendant, 0); err != nil {
		t.Fatalf("generation 2 did not survive the expiry: its descendant %d is gone (%v)", child.descendant, err)
	}
	g.stop(2)
}

func TestAnIssuePodsSessionURLNamesTheSocketAsTheRoleSeesIt(t *testing.T) {
	t.Parallel()
	fixed := t.TempDir()
	if FixedRoot != "/var/run/legion" {
		t.Fatalf("the role's fixed root is %q, so a deployed role's view is not /var/run/legion", FixedRoot)
	}
	rolesDir := shortTempDir(t)
	role := "tester"
	for _, name := range []string{RoleLauncherDir, RolePrivateDir} {
		if err := os.MkdirAll(filepath.Join(rolesDir, role, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(rolesDir, role, RoleLauncherDir, LauncherTokenFile), []byte("launcher-token\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	dialer := &sessionDialer{addr: idleUpstream(t)}
	managers, err := newManagers(Config{
		Connect: "tcp://127.0.0.1:1", Sandbox: "legion-legion-legion-208", RolesDir: rolesDir, Roles: []string{role},
		StopGrace: 2 * time.Second, SessionDatabase: testDatabase, SessionDialer: dialer.build, roleFixedRoot: fixed,
	}, &pidGuard{})
	if err != nil {
		t.Fatal(err)
	}
	m := managers[0]
	if !m.namespaced {
		t.Fatal("the multi-role form built a manager that is not namespaced")
	}
	const generation = 4
	bound := generationDir(filepath.Join(rolesDir, role, RolePrivateDir), generation)
	if err := os.MkdirAll(bound, 0o700); err != nil {
		t.Fatal(err)
	}
	proxy, clientURL, err := m.startSession(context.Background(), shimwire.LauncherStart{Generation: generation}, nil, bound)
	if err != nil {
		t.Fatalf("startSession: %v; the launcher's log: %s", err, m.stderr)
	}
	t.Cleanup(func() { _ = proxy.Close() })

	body, err := os.ReadFile(filepath.Join(bound, ompsessions.DSNFileName))
	if err != nil {
		t.Fatal(err)
	}
	seen := ompsessions.Endpoint{
		SocketDir: generationDir(filepath.Join(fixed, RolePrivateDir), generation),
		Database:  testDatabase.Name, User: testDatabase.User,
	}
	if string(body) != seen.URL() {
		t.Fatalf("the connection file holds %q, want the role's own view %q", body, seen.URL())
	}
	if strings.Contains(string(body), rolesDir) {
		t.Fatalf("the connection file names the launcher's own path under the roles directory: %q", body)
	}
	deployed := generationDir(FixedRoot+"/"+RolePrivateDir, generation)
	if deployed != "/var/run/legion/private/g4" {
		t.Fatalf("a deployed role reads its socket under %q, want /var/run/legion/private/g4", deployed)
	}

	socket := filepath.Join(bound, ompsessions.SocketName)
	info, err := os.Stat(socket)
	if err != nil {
		t.Fatalf("the generation's socket is not bound under the role's own directory: %v", err)
	}
	if info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("%s is %s, not a socket", socket, info.Mode())
	}
	conn, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatalf("dial the generation's socket: %v", err)
	}
	_ = conn.Close()
	want := ompsessions.Endpoint{SocketDir: bound, Database: testDatabase.Name, User: testDatabase.User}.URL()
	if clientURL != want {
		t.Fatalf("the launcher's own client URL is %q, want %q", clientURL, want)
	}
}
