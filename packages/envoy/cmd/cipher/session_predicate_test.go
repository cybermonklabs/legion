package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/agentsession"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
)

const (
	sessionA = agentsessiontest.SessionA
	sessionB = agentsessiontest.SessionB
	sessionC = agentsessiontest.SessionC
)

func numberedSession(i int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", i) }

var predicateVars = []string{
	"ENVOY_AGENT_SOCKET", "ENVOY_AGENT_SOCKET_KIND", "ENVOY_SESSION_ID", "OMP_SESSION_ID", "AGENT_SESSION_OMP_ID",
	"CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID", "DISPATCH_SESSION_ID", "OMPCODE", "CLAUDECODE",
}

// ompShell is /bin/sh run under the name omp, so the session predicate of a command it runs takes
// it for an Oh My Pi harness.
func ompShell(t testing.TB) string {
	t.Helper()
	shell := filepath.Join(t.TempDir(), "omp")
	if err := os.Symlink("/bin/sh", shell); err != nil {
		t.Fatal(err)
	}
	return shell
}

// underOhMyPi is the program and arguments that run binary with args as a child of a process
// named omp. The shell runs a command after the child, so it waits for the child rather than
// becoming it.
func underOhMyPi(t testing.TB, binary string, args ...string) (string, []string) {
	t.Helper()
	return ompShell(t), append([]string{"-c", `"$@"; exit $?`, "omp", binary}, args...)
}

func useSession(t *testing.T, env map[string]string, ancestry agentsession.Ancestry) {
	t.Helper()
	for _, name := range predicateVars {
		t.Setenv(name, env[name])
	}
	savedAncestry, savedSession := sessionAncestry, requestSession
	sessionAncestry, requestSession = ancestry, newRequestSession()
	t.Cleanup(func() { sessionAncestry, requestSession = savedAncestry, savedSession })
}

func TestRequestSessionIDIsThePredicatesSession(t *testing.T) {
	// Not parallel: t.Setenv sets the whole process's environment, and the session seams are package state.
	for _, c := range agentsessiontest.Cases() {
		t.Run(c.Name, func(t *testing.T) {
			useSession(t, c.Env, c.Ancestry())
			if got := requestSessionID(); got != c.WantSession {
				t.Fatalf("requestSessionID() = %q, want %q", got, c.WantSession)
			}
		})
	}
}

func TestASocketThatCannotBeReadNamesNoSession(t *testing.T) {
	// Not parallel: t.Setenv sets the whole process's environment, and the session seams are package state.
	env := map[string]string{"ENVOY_AGENT_SOCKET": agentsessiontest.Socket, "OMP_SESSION_ID": sessionA, "DISPATCH_SESSION_ID": sessionB}
	useSession(t, env, agentsessiontest.Case{Processes: agentsessiontest.UnderOhMyPi}.Ancestry())
	if got := requestSessionID(); got != "" {
		t.Fatalf("requestSessionID() = %q with a socket this program cannot read; want none, and no variable in its place", got)
	}
}

func TestTheSocketNamesTheSession(t *testing.T) {
	// Not parallel: t.Setenv sets the whole process's environment, and the session seams are package state.
	socket := agentsockettest.New(t)
	socket.Script("GET", "/session", agentsockettest.Session(sessionC, ""))
	env := map[string]string{"ENVOY_AGENT_SOCKET": socket.Path, "OMP_SESSION_ID": sessionA, "DISPATCH_SESSION_ID": sessionB}
	useSession(t, env, agentsessiontest.Case{Processes: agentsessiontest.UnderOhMyPi}.Ancestry())
	for range 2 {
		if got := requestSessionID(); got != sessionC {
			t.Fatalf("requestSessionID() = %q, want %q, the session the socket names", got, sessionC)
		}
	}
	if got := socket.Requests(); len(got) != 1 || got[0].Method != "GET" || got[0].Path != "/session" {
		t.Fatalf("socket requests = %+v, want one GET /session for the process", got)
	}
}

func TestASocketThatRefusesNamesNoSession(t *testing.T) {
	// Not parallel: t.Setenv sets the whole process's environment, and the session seams are package state.
	socket := agentsockettest.New(t)
	socket.Script("GET", "/session", agentsockettest.FirstBindingStarts()[0])
	env := map[string]string{"ENVOY_AGENT_SOCKET": socket.Path, "OMP_SESSION_ID": sessionA}
	useSession(t, env, agentsessiontest.Case{Processes: agentsessiontest.UnderOhMyPi}.Ancestry())
	if got := requestSessionID(); got != "" {
		t.Fatalf("requestSessionID() = %q with a socket that answered no_session; want none", got)
	}
}

type capturedCall struct {
	method, path string
	body         []byte
}

type capturingBroker struct {
	srv   *httptest.Server
	mu    sync.Mutex
	calls []capturedCall
}

func newCapturingBroker(t *testing.T) *capturingBroker {
	t.Helper()
	b := &capturingBroker{}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.calls = append(b.calls, capturedCall{r.Method, r.URL.Path, body})
		b.mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "POST /v1/requests":
			writeJSON(w, map[string]any{
				"request_id": "req-granted", "state": "granted", "secrets": []map[string]string{{"name": "GRANT_ME", "decision": "automatic"}},
				"grant_id": "grant-granted", "record_id": nil, "approver": nil,
			})
		case "POST /v1/requests/req-own/cancel":
			writeJSON(w, map[string]any{"state": "cancelled"})
		case "POST /v1/grants/grant-own/revoke":
			w.WriteHeader(http.StatusNoContent)
		case "GET /v1/requests/req-own":
			writeJSON(w, map[string]any{"state": "pending", "request_id": "req-own", "session_id": sessionA, "reason": "read the invoices"})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *capturingBroker) take() []capturedCall {
	b.mu.Lock()
	defer b.mu.Unlock()
	calls := b.calls
	b.calls = nil
	return calls
}

var signedRequest = regexp.MustCompile(`^\{"request":"[A-Za-z0-9_.-]+",`)

// wire is the bytes of each call, with the signed request object, which differs on every run,
// cut to its key.
func wire(calls []capturedCall) []string {
	var out []string
	for _, c := range calls {
		out = append(out, c.method+" "+c.path+" "+signedRequest.ReplaceAllString(string(c.body), `{"request":…,`))
	}
	return out
}

var sessionCommands = [][]string{
	{"request", "GRANT_ME"},
	{"cancel", "req-own"},
	{"revoke", "grant-own"},
}

var todaysNoSessionWire = []string{
	`POST /v1/requests {"request":…,"session_id":null}`,
	`GET /v1/settings `,
	`POST /v1/requests/req-own/cancel {"session_id":""}`,
	`POST /v1/grants/grant-own/revoke {"session_id":""}`,
}

func TestOutsideAHarnessTheSessionVariablesChangeNoByte(t *testing.T) {
	t.Parallel()
	if d := agentsession.Detect(func(string) (string, bool) { return "", false }, agentsession.ProcessAncestry); d.Harness != "" {
		t.Skipf("this test runs under %s (pid %d), so no child of it is outside every harness", d.Harness, d.HarnessPID)
	}
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	broker := newCapturingBroker(t)
	run := func(env []string, under bool) []string {
		t.Helper()
		for _, args := range sessionCommands {
			program, argv := binary, args
			if under {
				program, argv = underOhMyPi(t, binary, args...)
			}
			if stdout, stderr, exit := runAgentSecrets(t, program, broker.srv.URL, keyDir, env, argv...); exit != 0 {
				t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, exit, stdout, stderr)
			}
		}
		return wire(broker.take())
	}
	inherited := []string{"OMP_SESSION_ID=" + sessionA, "DISPATCH_SESSION_ID=" + sessionB, "CLAUDE_CODE_SESSION_ID=" + sessionC, "ENVOY_SESSION_ID=" + sessionA, "OMPCODE=1"}
	none := run(nil, false)
	if !slices.Equal(none, todaysNoSessionWire) {
		t.Fatalf("with no session variable the broker took %q, want today's %q", none, todaysNoSessionWire)
	}
	if outlived := run(inherited, false); !slices.Equal(outlived, none) {
		t.Fatalf("with inherited session variables and no harness the broker took %q, want the same bytes as with none: %q", outlived, none)
	}
	under := run(inherited, true)
	want := []string{
		`POST /v1/requests {"request":…,"session_id":"` + sessionA + `"}`,
		`GET /v1/settings `,
		`POST /v1/requests/req-own/cancel {"session_id":"` + sessionA + `"}`,
		`POST /v1/grants/grant-own/revoke {"session_id":"` + sessionA + `"}`,
	}
	if !slices.Equal(under, want) {
		t.Fatalf("the control under omp: the broker took %q, want %q", under, want)
	}
}

func TestRequestAndExecFormSendThePredicatesSession(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	broker, counters := fakeBroker(t)
	defer broker.Close()
	keyDir := newKeyDir(t)
	for _, c := range []struct {
		name string
		env  []string
		args []string
		want string
	}{
		{"the request form names OMP_SESSION_ID", []string{"OMP_SESSION_ID=" + sessionA}, []string{"request", "GRANT_ME"}, sessionA},
		{"the exec form names OMP_SESSION_ID", []string{"OMP_SESSION_ID=" + sessionB}, []string{"GRANT_ME", "--", "true"}, sessionB},
		{"ENVOY_SESSION_ID comes before OMP_SESSION_ID", []string{"OMP_SESSION_ID=" + sessionA, "ENVOY_SESSION_ID=" + sessionC}, []string{"request", "GRANT_ME"}, sessionC},
		{"DISPATCH_SESSION_ID alone", []string{"DISPATCH_SESSION_ID=" + sessionB}, []string{"request", "GRANT_ME"}, sessionB},
		{"Claude Code's variable is another harness's", []string{"CLAUDE_CODE_SESSION_ID=" + sessionC, "DISPATCH_SESSION_ID=" + sessionA}, []string{"request", "GRANT_ME"}, sessionA},
		{"a value that is not a session id names none", []string{"OMP_SESSION_ID=sess-request-123"}, []string{"request", "GRANT_ME"}, ""},
	} {
		counters.mu.Lock()
		counters.lastSessionID = ""
		counters.mu.Unlock()
		program, argv := underOhMyPi(t, binary, c.args...)
		if stdout, stderr, exit := runAgentSecrets(t, program, broker.URL, keyDir, c.env, argv...); exit != 0 {
			t.Fatalf("%s: exit %d, stdout %q, stderr %q", c.name, exit, stdout, stderr)
		}
		if got := counters.sessionID(); got != c.want {
			t.Errorf("%s: session_id %q, want %q", c.name, got, c.want)
		}
	}
}

// Spec R7: no case stops a cipher command. After each kind of socket failure the command goes on
// as a call that names no session: the broker gets the same requests, byte for byte, as from the
// same command with no socket and no session variable, and none names the socket's session or a
// variable's. A UUID OMP_SESSION_ID under a live Oh My Pi gives no session in place of the socket.
func TestASocketFailureNamesNoSessionAndGoesOn(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	keyDir := newKeyDir(t)
	broker := newCapturingBroker(t)
	commands := [][]string{
		{"request", "GRANT_ME"},
		{"status", "req-own"},
		{"cancel", "req-own"},
		{"revoke", "grant-own"},
		{"grant", "revoke", "grant-own"},
		{"GRANT_ME", "--", "sh", "-c", "echo the-child-ran"},
	}
	type outcome struct {
		exit int
		wire []string
	}
	run := func(env []string, args []string) outcome {
		t.Helper()
		program, argv := underOhMyPi(t, binary, args...)
		_, _, exit := runAgentSecrets(t, program, broker.srv.URL, keyDir, env, argv...)
		return outcome{exit, wire(broker.take())}
	}
	sessionless := map[string]outcome{}
	for _, args := range commands {
		o := run(nil, args)
		if len(o.wire) == 0 {
			t.Fatalf("%v with no socket and no session variable made no broker request; this case cannot show which session a request names", args)
		}
		sessionless[strings.Join(args, " ")] = o
	}
	answering := func(answer agentsockettest.Answer) string {
		s := agentsockettest.New(t)
		s.Script("GET", "/session", answer)
		return s.Path
	}
	refusals := agentsockettest.SessionRefusals()
	for _, c := range []struct {
		name, socket string
		commands     [][]string
	}{
		{"a session that is not a UUID", answering(agentsockettest.Session("bad-session", "")), commands},
		{"an empty session", answering(agentsockettest.Session("", "")), commands},
		{"an answer that is not JSON", answering(agentsockettest.Answer{Body: `{"session":`}), commands},
		{"no_session", answering(agentsockettest.FirstBindingStarts()[0]), commands},
		{refusals[0].Name, answering(refusals[0].Answer), commands},
		{refusals[1].Name, answering(refusals[1].Answer), commands},
		// One command: the client waits out its 10 s bound for a socket that does not answer.
		{"a socket path where nothing listens", agentsockettest.RefusedPath(t), commands[:1]},
	} {
		env := []string{"ENVOY_AGENT_SOCKET=" + c.socket, "OMP_SESSION_ID=" + sessionA, "DISPATCH_SESSION_ID=" + sessionB}
		for _, args := range c.commands {
			want := sessionless[strings.Join(args, " ")]
			got := run(env, args)
			if got.exit != want.exit || !slices.Equal(got.wire, want.wire) {
				t.Errorf("%v with %s: exit %d, broker calls %q; want exit %d and the calls of a call with no session %q",
					args, c.name, got.exit, got.wire, want.exit, want.wire)
			}
			for _, call := range got.wire {
				if strings.Contains(call, sessionA) || strings.Contains(call, sessionB) {
					t.Errorf("%v with %s: broker call %q names a session", args, c.name, call)
				}
			}
		}
	}
	naming := answering(agentsockettest.Session(sessionC, ""))
	got := run([]string{"ENVOY_AGENT_SOCKET=" + naming, "OMP_SESSION_ID=" + sessionA, "DISPATCH_SESSION_ID=" + sessionB}, commands[0])
	if got.exit != 0 || len(got.wire) == 0 || got.wire[0] != `POST /v1/requests {"request":…,"session_id":"`+sessionC+`"}` {
		t.Fatalf("the control, a socket that names session C: exit %d, broker calls %q; want the request in session C", got.exit, got.wire)
	}
	got = run([]string{"OMP_SESSION_ID=" + sessionA}, commands[0])
	if got.exit != 0 || len(got.wire) == 0 || got.wire[0] != `POST /v1/requests {"request":…,"session_id":"`+sessionA+`"}` {
		t.Fatalf("the control without a socket: exit %d, broker calls %q; want the request in session A", got.exit, got.wire)
	}
}
