package bus

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

// fakeHub is the address of a server that sends the i-th client it admits the INFO of builds[i]
// (the last build to each after them) as the server hub-<i+1>, and answers each PING it reads.
// served receives i once the server answered the i-th client's first PING, and drop ends the
// connection of the latest client. The server ends when t ends.
func fakeHub(t *testing.T, builds ...natsversion.HubBuild) (address string, served <-chan int, drop func()) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	var mu sync.Mutex
	var conns []net.Conn
	t.Cleanup(func() {
		_ = listener.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
	})
	answered := make(chan int, 16)
	serve := func(i int, conn net.Conn) {
		defer conn.Close()
		build := builds[min(i, len(builds)-1)]
		_, _ = fmt.Fprintf(conn, `INFO {"server_id":"hub-%d","version":%q,"git_commit":%q,"proto":1,"headers":true,"max_payload":1048576}`+"\r\n", i+1, build.Version, build.GitCommit)
		lines := bufio.NewReader(conn)
		first := true
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			if strings.HasPrefix(line, "PING") {
				_, _ = io.WriteString(conn, "PONG\r\n")
				if first {
					first = false
					answered <- i
				}
			}
		}
	}
	go func() {
		for i := 0; ; i++ {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, conn)
			mu.Unlock()
			go serve(i, conn)
		}
	}()
	return listener.Addr().String(), answered, func() {
		mu.Lock()
		defer mu.Unlock()
		_ = conns[len(conns)-1].Close()
	}
}

// listed is the patched build the rule of a gate in these tests lists: the hub's own rule is unset
// until a fixed build ships, so a test sets its own.
var listed = natsversion.HubBuild{Version: "2.15.4-envoy.1", GitCommit: "abc1234"}

// servingAcrossAReconnect is what serving answers on a connection to a fake hub whose first server
// runs a listed build and whose second, which the connection reconnects to, runs another: at
// start, and once the connection is on the second server.
func servingAcrossAReconnect(t *testing.T, serving func(*nats.Conn) func(context.Context) error) (atStart, afterReconnect error) {
	t.Helper()
	unlisted := natsversion.HubBuild{Version: "2.15.4-envoy.1", GitCommit: "def5678"}
	address, served, drop := fakeHub(t, listed, unlisted)
	conn, err := Dial(t.Name(), []string{"nats://" + address}, lookupOf(nil), WithReconnectWait(10*time.Millisecond))
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	gate := serving(conn)
	atStart = gate(testwait.Context(t))
	drop()
	for {
		i, ok := testwait.Received(t, served)
		require.True(t, ok, "the client did not reconnect")
		if i == 1 {
			break
		}
	}
	return atStart, gate(testwait.Context(t))
}

// A service on the hub stops serving once its connection reconnects from a server whose build is
// listed to one whose build is not: the gate reads the INFO of the server the connection is on,
// which the bus kept when it dialled it. The control is a gate that checks only at start, which
// keeps serving after that reconnect, so the test's assertion fails it.
func TestAServiceStopsServingAfterAReconnectToAnUnlistedBuild(t *testing.T) {
	t.Parallel()
	gate := func(conn *nats.Conn) func(context.Context) error {
		rule := natsversion.HubRule{Minimum: "2.15.5", Patched: []natsversion.HubBuild{listed}}
		return NewHubGateForTest(t, natsversion.ServiceFanOut, rule, &Client{Conn: conn}).Serving
	}
	atStart, afterReconnect := servingAcrossAReconnect(t, gate)
	require.NoError(t, atStart, "the service on the listed server")
	require.ErrorIs(t, afterReconnect, natsversion.ErrHubNotFixed, "the service after the reconnect to the unlisted server")
	require.ErrorContains(t, afterReconnect, "def5678")

	t.Run("control: a gate that checks only at start", func(t *testing.T) {
		startOnly := func(conn *nats.Conn) func(context.Context) error {
			serving := gate(conn)
			var once sync.Once
			var err error
			return func(ctx context.Context) error {
				once.Do(func() { err = serving(ctx) })
				return err
			}
		}
		_, afterReconnect := servingAcrossAReconnect(t, startOnly)
		require.NoError(t, afterReconnect, "a gate that checks only at start serves after the reconnect, which the test above refuses")
	})

	t.Run("a connection the bus did not dial is refused", func(t *testing.T) {
		address, _, _ := fakeHub(t, listed)
		direct, err := nats.Connect("nats://" + address)
		require.NoError(t, err)
		t.Cleanup(direct.Close)
		err = gate(direct)(testwait.Context(t))
		require.ErrorIs(t, err, natsversion.ErrHubUnread)
		require.ErrorContains(t, err, "not dialled by the bus")
	})
}

// A gate of a service with two connections to the hub refuses while the server either one is on
// does not pass, though the first is on a listed build. The control is a gate that reads only the
// first connection, which serves, so the assertion fails it. A gate with no connection refuses.
func TestAGateRefusesWhereAnyOfItsConnectionsIsOnAServerThatDoesNotPass(t *testing.T) {
	t.Parallel()
	rule := natsversion.HubRule{Minimum: "2.15.5", Patched: []natsversion.HubBuild{listed}}
	dial := func(build natsversion.HubBuild) *Client {
		address, _, _ := fakeHub(t, build)
		conn, err := Dial(t.Name(), []string{"nats://" + address}, lookupOf(nil))
		require.NoError(t, err)
		t.Cleanup(conn.Close)
		return &Client{Conn: conn}
	}
	first, second := dial(listed), dial(natsversion.HubBuild{Version: "2.15.4", GitCommit: "def5678"})

	err := NewHubGateForTest(t, natsversion.ServiceFanOut, rule, first, second).Serving(testwait.Context(t))
	require.ErrorIs(t, err, natsversion.ErrHubNotFixed, "the gate of both connections")
	require.ErrorContains(t, err, "def5678")

	require.NoError(t, NewHubGateForTest(t, natsversion.ServiceFanOut, rule, first).Serving(testwait.Context(t)),
		"control: a gate that reads only the first connection serves, which the gate of both refuses")

	require.ErrorIs(t, NewHubGateForTest(t, natsversion.ServiceFanOut, rule).Serving(testwait.Context(t)), natsversion.ErrHubUnread,
		"a gate with no connection")
}

func TestAHubVerdictRefusesASocketReplacedDuringItsCheck(t *testing.T) {
	t.Parallel()
	for _, laterLink := range []bool{false, true} {
		name := "during its own judgment"
		if laterLink {
			name = "during another connection's judgment"
		}
		t.Run(name, func(t *testing.T) {
			unlisted := natsversion.HubBuild{Version: listed.Version, GitCommit: "def5678"}
			address, served, drop := fakeHub(t, listed, unlisted)
			conn, err := Dial(t.Name(), []string{"nats://" + address}, lookupOf(nil), WithReconnectWait(10*time.Millisecond))
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			clients := []*Client{{Conn: conn}}
			if laterLink {
				other, _, _ := fakeHub(t, listed)
				second, err := Dial(t.Name()+"-other", []string{"nats://" + other}, lookupOf(nil))
				require.NoError(t, err)
				t.Cleanup(second.Close)
				clients = append(clients, &Client{Conn: second})
			}
			rule := natsversion.HubRule{Minimum: "2.15.5", Patched: []natsversion.HubBuild{listed}}
			gate := NewHubGateForTest(t, natsversion.ServiceCatchUp, rule, clients...)
			judge := gate.refusal
			judgments := 0
			gate.refusal = func(ctx context.Context, read func(context.Context) (natsversion.HubBuild, error)) error {
				err := judge(ctx, read)
				judgments++
				if judgments == len(clients) {
					drop()
					for testwait.Receive(t, "the replacement socket's handshake", served) != 1 {
					}
					_, err := connectedHubSocket(testwait.Context(t), conn)
					require.NoError(t, err)
				}
				return err
			}
			require.ErrorIs(t, gate.Serving(testwait.Context(t)), natsversion.ErrHubUnread,
				"a pass of the old socket must not admit its unjudged replacement")
			require.ErrorIs(t, gate.Serving(testwait.Context(t)), natsversion.ErrHubNotFixed,
				"the next check must judge the replacement's unlisted build")
		})
	}
}

// passesOnly is a refusal of service that serves the builds passes passes, as a rule's Refusal does
// with its own Passes: it reads nothing while the rule does not check service, by setFor or, where
// setFor is nil, the rule's own SetFor, and refuses with natsversion.ErrHubNotFixed.
func passesOnly(rule natsversion.HubRule, service natsversion.Service, passes func(natsversion.HubRule, natsversion.Service, natsversion.HubBuild) bool, setFor func(natsversion.HubRule, natsversion.Service) bool) func(context.Context, func(context.Context) (natsversion.HubBuild, error)) error {
	if setFor == nil {
		setFor = natsversion.HubRule.SetFor
	}
	return func(ctx context.Context, read func(context.Context) (natsversion.HubBuild, error)) error {
		if !setFor(rule, service) {
			return nil
		}
		build, err := read(ctx)
		if err != nil {
			return err
		}
		if !passes(rule, service, build) {
			return natsversion.ErrHubNotFixed
		}
		return nil
	}
}

// A gate serves on a fixture server whose INFO names a build the rule passes, and refuses the rest
// with natsversion.ErrHubNotFixed: a release at or above the minimum by semver that the rule does
// not refuse, or a patched build listed by version and commit both. A cut of a release line
// announces the version of the release it patches, so only its commit tells it from stock. A
// listed patched build checks no service by itself: its general value has it check every service,
// and a hold the services it names, ahead of the minimum, so a gate of a service neither names is
// not checked until a minimum is set. Eleven planted checks a looser reading would write each take
// the row named beside it the wrong way, so the rows fail each one.
func TestAGateServesOnlyTheBuildsTheRulePasses(t *testing.T) {
	t.Parallel()
	const commitA, commitB = "abc1234", "def5678"
	fanOut, catchUp, roleService := natsversion.ServiceFanOut, natsversion.ServiceCatchUp, natsversion.ServiceRoleService
	patched, stock := natsversion.HubBuild{Version: "2.15.4", GitCommit: commitA}, natsversion.HubBuild{Version: "2.15.4", GitCommit: commitB}
	rule := natsversion.HubRule{Minimum: "2.15.5", Patched: []natsversion.HubBuild{patched}, Refused: []string{"2.15.7"}}
	listAlone := natsversion.HubRule{Patched: rule.Patched}
	general := natsversion.HubRule{General: true, Patched: rule.Patched}
	held := natsversion.HubRule{Hold: []natsversion.Service{catchUp, fanOut}, Patched: rule.Patched}
	heldWithMinimum := natsversion.HubRule{Hold: held.Hold, Patched: rule.Patched, Minimum: "2.15.5"}
	allThree := natsversion.HubRule{General: true, Hold: held.Hold, Patched: rule.Patched, Minimum: "2.15.5"}
	cut := natsversion.HubBuild{Version: "2.15.4", GitCommit: "c0ffee1"}
	cutHeld := natsversion.HubRule{Hold: held.Hold, Patched: []natsversion.HubBuild{cut}}
	unlisted := natsversion.HubBuild{Version: "2.15.5", GitCommit: commitB}
	rows := []struct {
		name    string
		rule    natsversion.HubRule
		service natsversion.Service
		build   natsversion.HubBuild
		serves  bool
	}{
		{"no minimum and no list: every hub", natsversion.HubRule{}, fanOut, stock, true},
		{"a refused list alone: every hub", natsversion.HubRule{Refused: []string{"2.15.4"}}, fanOut, stock, true},
		{"a listed build alone, with no general value and no hold: the role service on stock 2.15.4", listAlone, roleService, stock, true},
		{"a listed build alone, with no general value and no hold: catch-up on stock 2.15.4", listAlone, catchUp, stock, true},
		{"a listed build alone, with no general value and no hold: fan-out on stock 2.15.4", listAlone, fanOut, stock, true},
		{"the general list: a build not listed, for the role service", general, roleService, unlisted, false},
		{"the general list: a build not listed, for catch-up", general, catchUp, unlisted, false},
		{"the general list: a build not listed, for fan-out", general, fanOut, unlisted, false},
		{"the general list: the listed build, for the role service", general, roleService, patched, true},
		{"2.15.4, below the minimum", rule, fanOut, stock, false},
		{"2.15.5, the minimum", rule, fanOut, natsversion.HubBuild{Version: "2.15.5", GitCommit: commitB}, true},
		{"2.15.10, with no list change", rule, fanOut, natsversion.HubBuild{Version: "2.15.10", GitCommit: commitB}, true},
		{"2.15.7, on the refused list", rule, fanOut, natsversion.HubBuild{Version: "2.15.7", GitCommit: commitB}, false},
		{"2.15.4 at commit A, listed", held, fanOut, patched, true},
		{"2.15.4 at commit B, while 2.15.4 at commit A is listed", held, fanOut, stock, false},
		{"2.15.40 at commit A, not listed, while 2.15.4 at commit A is listed", held, fanOut, natsversion.HubBuild{Version: "2.15.40", GitCommit: commitA}, false},
		{"the hold of catch-up and fan-out: fan-out, on the listed patched build", held, fanOut, patched, true},
		{"the hold of catch-up and fan-out: catch-up, on the listed patched build", held, catchUp, patched, true},
		{"the hold of catch-up and fan-out: fan-out, on stock 2.15.4", held, fanOut, stock, false},
		{"the hold of catch-up and fan-out: catch-up, on stock 2.15.4", held, catchUp, stock, false},
		{"the hold of catch-up and fan-out: the role service, which it does not name, on stock 2.15.4", held, roleService, stock, true},
		{"the hold with a minimum: fan-out, on the minimum", heldWithMinimum, fanOut, natsversion.HubBuild{Version: "2.15.5", GitCommit: commitB}, true},
		{"the hold with a minimum: fan-out, on stock 2.15.4", heldWithMinimum, fanOut, stock, false},
		{"catch-up's hold alone: fan-out, which it does not name, on stock 2.15.4", natsversion.HubRule{Hold: []natsversion.Service{catchUp}, Patched: rule.Patched}, fanOut, stock, true},
		{"General, a hold and a minimum: catch-up, on 2.15.10, not listed", allThree, catchUp, natsversion.HubBuild{Version: "2.15.10", GitCommit: commitB}, true},
		{"General, a hold and a minimum: catch-up, on the listed 2.15.4 at commit A", allThree, catchUp, patched, true},
		{"General, a hold and a minimum: catch-up, on stock 2.15.4", allThree, catchUp, stock, false},
		{"a listed cut of 2.15.4, held: fan-out, on the cut's commit", cutHeld, fanOut, cut, true},
		{"a listed cut of 2.15.4, held: fan-out, on stock 2.15.4's commit 0045630", cutHeld, fanOut, natsversion.HubBuild{Version: "2.15.4", GitCommit: "0045630"}, false},
		{"a listed cut of 2.15.4, held: fan-out, on 2.15.4 with no commit", cutHeld, fanOut, natsversion.HubBuild{Version: "2.15.4"}, false},
		{"a listed cut of 2.15.4, held: fan-out, on 2.15.4 at another commit", cutHeld, fanOut, natsversion.HubBuild{Version: "2.15.4", GitCommit: "1234abc"}, false},
	}
	// Each planted check is a passes function and, where the check reads the hold its own way,
	// which services it checks (nil for the rule's own SetFor).
	planted := []struct {
		name, wrongOn string
		passes        func(natsversion.HubRule, natsversion.Service, natsversion.HubBuild) bool
		setFor        func(natsversion.HubRule, natsversion.Service) bool
	}{
		{"an allowlist", "2.15.10, with no list change", func(r natsversion.HubRule, _ natsversion.Service, b natsversion.HubBuild) bool {
			return slices.Contains(r.Patched, b)
		}, nil},
		{"a string compare of versions", "2.15.10, with no list change", func(r natsversion.HubRule, _ natsversion.Service, b natsversion.HubBuild) bool {
			return slices.Contains(r.Patched, b) || r.Minimum != "" && b.Version >= r.Minimum && !slices.Contains(r.Refused, b.Version)
		}, nil},
		{"a check that ignores git_commit", "2.15.4 at commit B, while 2.15.4 at commit A is listed", func(r natsversion.HubRule, _ natsversion.Service, b natsversion.HubBuild) bool {
			return r.Passes(b) || slices.ContainsFunc(r.Patched, func(p natsversion.HubBuild) bool { return p.Version == b.Version })
		}, nil},
		{"a check that compares the version alone", "a listed cut of 2.15.4, held: fan-out, on stock 2.15.4's commit 0045630", func(r natsversion.HubRule, _ natsversion.Service, b natsversion.HubBuild) bool {
			return r.Passes(b) || slices.ContainsFunc(r.Patched, func(p natsversion.HubBuild) bool { return p.Version == b.Version })
		}, nil},
		{"a check that matches a version prefix", "2.15.40 at commit A, not listed, while 2.15.4 at commit A is listed", func(r natsversion.HubRule, _ natsversion.Service, b natsversion.HubBuild) bool {
			return r.Passes(b) || slices.ContainsFunc(r.Patched, func(p natsversion.HubBuild) bool {
				return p.GitCommit == b.GitCommit && strings.HasPrefix(b.Version, p.Version)
			})
		}, nil},
		{"a check that ignores the refused list", "2.15.7, on the refused list", func(r natsversion.HubRule, _ natsversion.Service, b natsversion.HubBuild) bool {
			return natsversion.HubRule{Minimum: r.Minimum, Patched: r.Patched}.Passes(b)
		}, nil},
		{"a hold that refuses every hub", "the hold of catch-up and fan-out: fan-out, on the listed patched build", func(r natsversion.HubRule, s natsversion.Service, b natsversion.HubBuild) bool {
			return !slices.Contains(r.Hold, s) && r.Passes(b)
		}, nil},
		{"a hold that ignores the minimum", "the hold with a minimum: fan-out, on the minimum", func(r natsversion.HubRule, s natsversion.Service, b natsversion.HubBuild) bool {
			if slices.Contains(r.Hold, s) {
				return slices.Contains(r.Patched, b)
			}
			return r.Passes(b)
		}, nil},
		{"a list alone read as general", "a listed build alone, with no general value and no hold: fan-out on stock 2.15.4", func(r natsversion.HubRule, _ natsversion.Service, b natsversion.HubBuild) bool {
			return r.Passes(b)
		}, func(r natsversion.HubRule, _ natsversion.Service) bool {
			return r.Minimum != "" || len(r.Patched) > 0
		}},
		{"a check that ignores the general value", "the general list: a build not listed, for the role service", func(r natsversion.HubRule, _ natsversion.Service, b natsversion.HubBuild) bool {
			return r.Passes(b)
		}, func(r natsversion.HubRule, s natsversion.Service) bool {
			return natsversion.HubRule{Minimum: r.Minimum, Patched: r.Patched, Hold: r.Hold}.SetFor(s)
		}},
		{"a combined branch that passes only listed patched builds", "General, a hold and a minimum: catch-up, on 2.15.10, not listed", func(r natsversion.HubRule, s natsversion.Service, b natsversion.HubBuild) bool {
			if r.General && slices.Contains(r.Hold, s) {
				return slices.Contains(r.Patched, b)
			}
			return r.Passes(b)
		}, nil},
	}
	wrong := map[string][]string{}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			address, _, _ := fakeHub(t, row.build)
			conn, err := Dial(t.Name(), []string{"nats://" + address}, lookupOf(nil))
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			servingUnder := func(refusal func(context.Context, func(context.Context) (natsversion.HubBuild, error)) error) error {
				g := NewHubGate(row.service, &Client{Conn: conn})
				g.refusal = refusal
				return g.Serving(testwait.Context(t))
			}
			err = NewHubGateForTest(t, row.service, row.rule, &Client{Conn: conn}).Serving(testwait.Context(t))
			if row.serves {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, natsversion.ErrHubNotFixed)
			}
			for _, check := range planted {
				if (servingUnder(passesOnly(row.rule, row.service, check.passes, check.setFor)) == nil) != row.serves {
					wrong[check.name] = append(wrong[check.name], row.name)
				}
			}
		})
	}
	for _, check := range planted {
		require.Contains(t, wrong[check.name], check.wrongOn, "the planted check, %s, takes the row %q as the rule does", check.name, check.wrongOn)
	}
}

// The first line of a socket is kept as its INFO however the reads split it, and nothing is kept
// of a first line that is not an INFO, such as a TLS record, or that passes infoLineMax.
func TestTheFirstINFOOfASocketIsReadAcrossReads(t *testing.T) {
	t.Parallel()
	const line = `INFO {"server_id":"hub-1","version":"2.15.4-envoy.1","git_commit":"abc1234","proto":1}` + "\r\nPONG\r\n"
	for split := 1; split < len(line); split++ {
		var first firstLine
		info := first.add([]byte(line[:split]))
		if info == nil && !first.done {
			info = first.add([]byte(line[split:]))
		}
		require.Equal(t, &serverINFO{ID: "hub-1", Version: "2.15.4-envoy.1", GitCommit: "abc1234"}, info, "split at %d", split)
		require.True(t, first.done, "split at %d", split)
	}
	for name, read := range map[string]string{
		"a TLS record":             "\x16\x03\x01\x02\x00\x01\x00\x01\xfc\x03\x03",
		"another operation":        "PING\r\n",
		"a line past infoLineMax":  "INFO {" + strings.Repeat(" ", infoLineMax) + "}\r\n",
		"an INFO that is not JSON": "INFO {\r\n",
		"a line shorter than INFO": "INF\n",
	} {
		var first firstLine
		require.Nil(t, first.add([]byte(read)), name)
		require.True(t, first.done, name)
	}
}

// stampFlag is how a host go test stamps this test binary's nats-server with a commit, as
// bus_test's x_defs does under Bazel: an in-process server's INFO gives as git_commit what that
// variable holds, and a test binary has no VCS stamp that nats-server's init would read instead.
const stampFlag = "-ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1"

// A server whose INFO names no git_commit is refused while its version is listed at its commit:
// the server is a stamped one, served directly under the same rule, and its commit is removed only
// by testnats.StripCommitRelay, so the refusal is the missing commit's and never an unstamped
// build's.
func TestAGateRefusesAStampedServerReadWithoutItsCommit(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	direct, err := Dial(t.Name()+"-direct", []string{url}, lookupOf(nil))
	require.NoError(t, err)
	t.Cleanup(direct.Close)
	build, _, err := connectedHubBuild(testwait.Context(t), direct)
	require.NoError(t, err)
	if build.GitCommit == "" {
		t.Fatalf("the in-process nats-server %s names no git_commit, so it is not stamped: run the test with %s, as bus_test's x_defs does", build.Version, stampFlag)
	}
	rule := natsversion.HubRule{Hold: []natsversion.Service{natsversion.ServiceCatchUp, natsversion.ServiceFanOut}, Patched: []natsversion.HubBuild{build}}
	require.NoError(t, NewHubGateForTest(t, natsversion.ServiceFanOut, rule, &Client{Conn: direct}).Serving(testwait.Context(t)),
		"the stamped server %s at %s, listed, reached directly", build.Version, build.GitCommit)
	stripped, err := Dial(t.Name()+"-stripped", []string{testnats.StripCommitRelay(t, url)}, lookupOf(nil))
	require.NoError(t, err)
	t.Cleanup(stripped.Close)
	read, _, err := connectedHubBuild(testwait.Context(t), stripped)
	require.NoError(t, err)
	require.Equal(t, natsversion.HubBuild{Version: build.Version}, read, "the build read through the relay")
	require.ErrorIs(t, NewHubGateForTest(t, natsversion.ServiceFanOut, rule, &Client{Conn: stripped}).Serving(testwait.Context(t)), natsversion.ErrHubNotFixed)
}
