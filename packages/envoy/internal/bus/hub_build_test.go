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
	gate := func(conn *nats.Conn) func(context.Context) error {
		rule := natsversion.HubRule{Minimum: "2.15.5", Patched: []natsversion.HubBuild{listed}}
		return NewHubGateForTest(t, func() *nats.Conn { return conn }, rule).Serving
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

// passesOnly is a refusal that serves the builds passes passes, as a rule's Refusal does with its
// own Passes: it reads nothing for an unset rule, and refuses with natsversion.ErrHubNotFixed.
func passesOnly(rule natsversion.HubRule, passes func(natsversion.HubRule, natsversion.HubBuild) bool) func(context.Context, func(context.Context) (natsversion.HubBuild, error)) error {
	return func(ctx context.Context, read func(context.Context) (natsversion.HubBuild, error)) error {
		if !rule.Set() {
			return nil
		}
		build, err := read(ctx)
		if err != nil {
			return err
		}
		if !passes(rule, build) {
			return natsversion.ErrHubNotFixed
		}
		return nil
	}
}

// A gate serves on a fixture server whose INFO names a build the rule passes, and refuses the rest
// with natsversion.ErrHubNotFixed: a release at or above the minimum by semver that the rule does
// not refuse, or a patched build listed by version and commit both; the release hold alone refuses
// every build, and a minimum lifts it. Five planted checks a looser reading would write each take
// the row named beside it the wrong way, so the rows fail each one.
func TestAGateServesOnlyTheBuildsTheRulePasses(t *testing.T) {
	const commitA, commitB = "abc1234", "def5678"
	patched := natsversion.HubBuild{Version: "2.15.4-envoy.1", GitCommit: commitA}
	rule := natsversion.HubRule{Minimum: "2.15.5", Patched: []natsversion.HubBuild{patched}, Refused: []string{"2.15.7"}}
	rows := []struct {
		name   string
		rule   natsversion.HubRule
		build  natsversion.HubBuild
		serves bool
	}{
		{"no minimum and no list: every hub", natsversion.HubRule{}, natsversion.HubBuild{Version: "2.15.4", GitCommit: commitB}, true},
		{"no minimum and a listed build: a build not listed", natsversion.HubRule{Patched: rule.Patched}, natsversion.HubBuild{Version: "2.15.5", GitCommit: commitB}, false},
		{"2.15.4, below the minimum", rule, natsversion.HubBuild{Version: "2.15.4", GitCommit: commitB}, false},
		{"2.15.5, the minimum", rule, natsversion.HubBuild{Version: "2.15.5", GitCommit: commitB}, true},
		{"2.15.10, with no list change", rule, natsversion.HubBuild{Version: "2.15.10", GitCommit: commitB}, true},
		{"2.15.7, on the refused list", rule, natsversion.HubBuild{Version: "2.15.7", GitCommit: commitB}, false},
		{"2.15.4-envoy.1 at commit A, listed", rule, patched, true},
		{"2.15.4-envoy.1 at commit B", rule, natsversion.HubBuild{Version: "2.15.4-envoy.1", GitCommit: commitB}, false},
		{"2.15.4-envoy.10 at commit A, not listed", rule, natsversion.HubBuild{Version: "2.15.4-envoy.10", GitCommit: commitA}, false},
		{"the hold alone: a release past any minimum", natsversion.HubRule{Hold: true}, natsversion.HubBuild{Version: "2.16.0", GitCommit: commitB}, false},
		{"the hold with a minimum: the minimum", natsversion.HubRule{Hold: true, Minimum: "2.15.5"}, natsversion.HubBuild{Version: "2.15.5", GitCommit: commitB}, true},
	}
	planted := []struct {
		name, wrongOn string
		passes        func(natsversion.HubRule, natsversion.HubBuild) bool
	}{
		{"an allowlist", "2.15.10, with no list change", func(r natsversion.HubRule, b natsversion.HubBuild) bool {
			return slices.Contains(r.Patched, b)
		}},
		{"a string compare of versions", "2.15.10, with no list change", func(r natsversion.HubRule, b natsversion.HubBuild) bool {
			return slices.Contains(r.Patched, b) || r.Minimum != "" && b.Version >= r.Minimum && !slices.Contains(r.Refused, b.Version)
		}},
		{"a check that ignores git_commit", "2.15.4-envoy.1 at commit B", func(r natsversion.HubRule, b natsversion.HubBuild) bool {
			return r.Passes(b) || slices.ContainsFunc(r.Patched, func(p natsversion.HubBuild) bool { return p.Version == b.Version })
		}},
		{"a check that matches a version prefix", "2.15.4-envoy.10 at commit A, not listed", func(r natsversion.HubRule, b natsversion.HubBuild) bool {
			return r.Passes(b) || slices.ContainsFunc(r.Patched, func(p natsversion.HubBuild) bool {
				return p.GitCommit == b.GitCommit && strings.HasPrefix(b.Version, p.Version)
			})
		}},
		{"a check that ignores the refused list", "2.15.7, on the refused list", func(r natsversion.HubRule, b natsversion.HubBuild) bool {
			return natsversion.HubRule{Minimum: r.Minimum, Patched: r.Patched}.Passes(b)
		}},
	}
	wrong := map[string][]string{}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			address, _, _ := fakeHub(t, row.build)
			conn, err := Dial(t.Name(), []string{"nats://" + address}, lookupOf(nil))
			require.NoError(t, err)
			t.Cleanup(conn.Close)
			servingUnder := func(refusal func(context.Context, func(context.Context) (natsversion.HubBuild, error)) error) error {
				g := NewHubGate(func() *nats.Conn { return conn })
				g.refusal = refusal
				return g.Serving(testwait.Context(t))
			}
			err = NewHubGateForTest(t, func() *nats.Conn { return conn }, row.rule).Serving(testwait.Context(t))
			if row.serves {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, natsversion.ErrHubNotFixed)
			}
			for _, check := range planted {
				if (servingUnder(passesOnly(row.rule, check.passes)) == nil) != row.serves {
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
