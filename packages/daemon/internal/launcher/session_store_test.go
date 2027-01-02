package launcher

import (
	"context"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func shortenResumeLookup(t *testing.T) {
	t.Helper()
	withLauncher(t, func(cfg *Config) { cfg.resumeLookup = shortResumeLookup })
}

var shortResumeLookup = resumeLookup{timeout: 3 * time.Second, backoff: []time.Duration{100 * time.Millisecond}}

func TestStartRefusesAResumeWithNoURLFile(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	command := resuming(g.childStart(3, filepath.Join(t.TempDir(), "marker"), nil), "")
	if got := g.start(command); got.OK || !strings.Contains(got.Error, "OMP_SESSION_SQL_DSN_FILE names no file") {
		t.Fatalf("start = %#v, want the refusal naming OMP_SESSION_SQL_DSN_FILE", got)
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
			conn, err := sessions.dial(context.Background(), func(ctx context.Context, conn *ompsessions.Conn) error {
				_, found, err := ompsessions.Written(ctx, conn, sessionFile)
				if err == nil && !found {
					err = errors.New("the table holds no row of the session")
				}
				return err
			})
			closeSessions(conn)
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
	if err == nil || !strings.Contains(err.Error(), "attempts in "+resumeLookupTimeout.String()) {
		t.Fatalf("a lookup whose database never came back = %v, want the refusal naming the attempts", err)
	}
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

// Under a session database of the pod's own, the launcher's own lookup of the conversation that a start resumes reaches
// the table through the generation's socket. The generation's environment points OMP_SESSION_SQL_DSN_FILE at the file
// the launcher wrote, as the pod manifest does, and that file holds the agent's spelling of the endpoint, which pgx does
// not read: a launcher that looked there would reach no database at all.
//
//nolint:paralleltest // it sets PGPASSWORD for the process (sessionDatabaseAt).
func TestAResumeUnderASessionDatabaseIsServedThroughTheProxy(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (sessionDatabaseAt).
	dsn := testdb.PlainDatabase(t, "legion_launcher_proxy_test")
	database, dialer := sessionDatabaseAt(t, dsn)
	shortenResumeLookup(t)
	g := newSessionRig(t, Config{SessionDatabase: database, SessionDialer: dialer.build})
	file := filepath.Join(t.TempDir(), "OMP_SESSION_SQL_DSN")
	if err := os.WriteFile(file, []byte(dsn), 0o600); err != nil {
		t.Fatal(err)
	}
	c := claudeRigOn(t, g, file)
	saved := "{\"type\":\"user\",\"n\":1}\n"
	c.seed(c.transcript, saved, time.Now())
	told := filepath.Join(t.TempDir(), "told")
	command := c.command(4, seeing(c.transcript, told), true)
	command.Env = append(command.Env, ompsessions.DSNFileVariable+"="+filepath.Join(g.generationDir(4), ompsessions.DSNFileName))
	if got := c.start(command); !got.OK {
		t.Fatalf("the start that resumes a conversation the table holds = %#v, want generation 4 to run", got)
	}
	if got := seen(t, told); semanticTranscript(got) != semanticTranscript(saved) {
		t.Fatalf("the child found the conversation %q at its start, want %q", got, saved)
	}
	c.stopSaving(4)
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
		conn, err := ompsessions.ConnectURL(ctx, endpoint.ClientURL())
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
	if string(body) != seen.AgentURL() {
		t.Fatalf("the connection file holds %q, want the role's own view %q", body, seen.AgentURL())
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
	want := ompsessions.Endpoint{SocketDir: bound, Database: testDatabase.Name, User: testDatabase.User}.ClientURL()
	if clientURL != want {
		t.Fatalf("the launcher's own client URL is %q, want %q", clientURL, want)
	}
}
