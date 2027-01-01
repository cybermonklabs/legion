package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/listenerclient/listenerclienttest"
)

// scenarioKind is one way a scenario directory runs: on a socket kind, or with no socket
// (standalone) when socket is nil.
type scenarioKind struct {
	name   string
	socket *agentsockettest.SocketKind
}

type kindKey struct{}

type brokerKey struct{}

// socketKinds are the three socket kinds of c-socket; standaloneAndSocketKinds adds the
// standalone listener path of c-writes.
func socketKinds() []scenarioKind {
	var kinds []scenarioKind
	for _, kind := range agentsockettest.SocketKinds() {
		kinds = append(kinds, scenarioKind{kind.Name, &kind})
	}
	return kinds
}

func standaloneAndSocketKinds() []scenarioKind {
	return append([]scenarioKind{{name: "standalone"}}, socketKinds()...)
}

// TestSocketScripts runs the c-socket scenarios of testdata/socket on each socket kind.
func TestSocketScripts(t *testing.T) {
	t.Parallel()
	kindScripts(t, "socket", socketKinds())
}

// TestWritesScripts runs the c-writes scenarios of testdata/writes on the standalone listener
// path and on each socket kind.
func TestWritesScripts(t *testing.T) {
	t.Parallel()
	kindScripts(t, "writes", standaloneAndSocketKinds())
}

// TestReplyScripts runs the c-reply scenarios of testdata/reply on the terminal plugin's socket,
// whose GET /session names reply_address; each scenario gives that member itself.
func TestReplyScripts(t *testing.T) {
	t.Parallel()
	kindScripts(t, "reply", []scenarioKind{{agentsockettest.TerminalSocket.Name, &agentsockettest.TerminalSocket}})
}

// kindScripts runs the scenarios of testdata/DIR once for each kind. Each scenario sees KIND, the
// kind's name; ENVOY_AGENT_SOCKET_KIND for the Go harness; ALIAS, the reply address of the task
// subagent of session A; and SOURCE, the source_session that a direct send of session A names on
// the kind. The condition [kind:NAME] holds on the kind NAME, and [socket] on every socket kind.
// On a socket kind the broker variables name a fake broker of the scenario's own, since a write
// in a session trades the session's login. The commands are envoy-exit CODE ARGS, envoy-timed
// MINMS MAXMS CODE ARGS, kind-session [-extra MEMBERS] FILE SESSION..., socket-dead ENV, subst IN
// OUT, broker-trades none|only SESSION and problem-only.
func kindScripts(t *testing.T, dir string, kinds []scenarioKind) {
	scenarios, err := filepath.Glob(filepath.Join("testdata", dir, "*.txtar"))
	if err != nil || len(scenarios) == 0 || len(kinds) == 0 {
		t.Fatalf("testdata/%s holds %d scenarios (%v) for %d kinds: UNKNOWN", dir, len(scenarios), err, len(kinds))
	}
	bin := cmdtest.Build(t, "envoy", "testhooks")
	for _, kind := range kinds {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			clitest.Scripts(t, bin, testscript.Params{
				Dir: filepath.Join("testdata", dir),
				Setup: func(env *testscript.Env) error {
					env.Values[kindKey{}] = kind
					env.Setenv("KIND", kind.name)
					env.Setenv("ALIAS", agentsockettest.Alias(sessionA, "task"))
					env.Setenv("SOURCE", sessionA)
					broker := listenerclienttest.NewBroker(t)
					env.Values[brokerKey{}] = broker
					if kind.socket != nil {
						env.Setenv("SOURCE", kind.socket.Direct(sessionA))
						env.Setenv("ENVOY_AGENT_SOCKET_KIND", kind.socket.Env)
						for _, name := range envoyopstest.BrokerVariables {
							env.Setenv(name, broker.Lookup(name))
						}
					}
					return nil
				},
				Condition: func(cond string) (bool, error) {
					if cond == "socket" {
						return kind.socket != nil, nil
					}
					if name, ok := strings.CutPrefix(cond, "kind:"); ok {
						return name == kind.name, nil
					}
					return false, fmt.Errorf("unknown condition %q", cond)
				},
				Cmds: map[string]func(*testscript.TestScript, bool, []string){
					"envoy-exit":    envoyExit,
					"envoy-timed":   envoyTimed,
					"kind-session":  kindSession,
					"socket-dead":   socketDead,
					"subst":         subst,
					"broker-trades": brokerTrades,
					"problem-only":  problemOnly,
				},
			})
		})
	}
}

// envoyTimed is envoy-exit that also bounds the run's time: envoy-timed MINMS MAXMS CODE ARGS.
func envoyTimed(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 4 {
		ts.Fatalf("use envoy-timed MINMS MAXMS CODE ARGS...")
	}
	least, err := strconv.Atoi(args[0])
	ts.Check(err)
	most, err := strconv.Atoi(args[1])
	ts.Check(err)
	start := time.Now()
	envoyExit(ts, false, args[2:])
	took := time.Since(start)
	if took < time.Duration(least)*time.Millisecond || took > time.Duration(most)*time.Millisecond {
		ts.Fatalf("envoy took %v, want %d to %d ms", took, least, most)
	}
	ts.Logf("envoy took %v", took)
}

// kindSession writes FILE, a fake-route file whose answers are the kind's GET /session answer for
// each SESSION in turn, connected and with no topics, each with MEMBERS (",\"k\":v" form)
// appended after the kind's own members, so that a member of MEMBERS wins over the kind's.
func kindSession(ts *testscript.TestScript, neg bool, args []string) {
	extra := ""
	if len(args) >= 2 && args[0] == "-extra" {
		extra, args = args[1], args[2:]
	}
	if neg || len(args) < 2 {
		ts.Fatalf("use kind-session [-extra MEMBERS] FILE SESSION...")
	}
	kind := ts.Value(kindKey{}).(scenarioKind)
	if kind.socket == nil {
		ts.Fatalf("kind-session: the standalone kind has no socket")
	}
	var answers []string
	for i, session := range args[1:] {
		body := fmt.Sprintf("%s-%d.json", args[0], i+1)
		content := `{"session":"` + session + `","title":"Alpha","machine_id":"machine-1","dir":"/work/a","connected":true,"topics":[],"refused":[]` + kind.socket.Members(session) + extra + "}\n"
		ts.Check(os.WriteFile(ts.MkAbs(body), []byte(content), 0o600))
		answers = append(answers, `{"body_file":"`+body+`"}`)
	}
	ts.Check(os.WriteFile(ts.MkAbs(args[0]), []byte("["+strings.Join(answers, ",")+"]\n"), 0o600))
}

// socketDead makes a Unix socket file on which nothing listens and names it in ENV.
func socketDead(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("use socket-dead ENV")
	}
	dir, err := os.MkdirTemp("", "envoy-dead-socket-")
	ts.Check(err)
	ts.Defer(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "dead.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	ts.Check(err)
	listener.SetUnlinkOnClose(false)
	ts.Check(listener.Close())
	if _, err := os.Stat(path); err != nil {
		ts.Fatalf("socket-dead: the socket file is gone: %v", err)
	}
	ts.Setenv(args[0], path)
}

// brokerTrades checks the scenario's broker: broker-trades none says that no trade reached it,
// and broker-trades only SESSION that at least one did and each named SESSION.
func brokerTrades(ts *testscript.TestScript, neg bool, args []string) {
	if neg || !(len(args) == 1 && args[0] == "none" || len(args) == 2 && args[0] == "only") {
		ts.Fatalf("use broker-trades none or broker-trades only SESSION")
	}
	if ts.Getenv(cipherclient.BrokerURLVar) == "" {
		ts.Fatalf("broker-trades: the broker variables name no broker here, so no trade could reach it: UNKNOWN")
	}
	got := ts.Value(brokerKey{}).(*listenerclienttest.Broker).Sessions()
	if args[0] == "none" && len(got) != 0 || args[0] == "only" && (len(got) == 0 || slices.ContainsFunc(got, func(s string) bool { return s != args[1] })) {
		ts.Fatalf("broker-trades: the trades named %q, want %s", got, strings.Join(args, " "))
	}
	ts.Logf("broker-trades: %d trades named %q", len(got), got)
}

// problemOnly checks that the last envoy run printed nothing on stdout and one JSON object, with
// a code, on stderr: one RFC 9457 problem.
func problemOnly(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 0 {
		ts.Fatalf("use problem-only")
	}
	if out := ts.ReadFile("stdout"); out != "" {
		ts.Fatalf("problem-only: stdout holds %q, want nothing", out)
	}
	decoder := json.NewDecoder(strings.NewReader(ts.ReadFile("stderr")))
	var problem map[string]any
	if err := decoder.Decode(&problem); err != nil {
		ts.Fatalf("problem-only: stderr is no JSON object: %v", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		ts.Fatalf("problem-only: stderr holds more than one JSON value")
	}
	if code, _ := problem["code"].(string); code == "" {
		ts.Fatalf("problem-only: the problem %v names no code", problem)
	}
}

// subst writes OUT, IN with each $NAME or ${NAME} replaced by the scenario's variable.
func subst(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("use subst IN OUT")
	}
	data, err := os.ReadFile(ts.MkAbs(args[0]))
	ts.Check(err)
	ts.Check(os.WriteFile(ts.MkAbs(args[1]), []byte(os.Expand(string(data), ts.Getenv)), 0o600))
}
