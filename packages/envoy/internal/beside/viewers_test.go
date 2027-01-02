package beside

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/acprelay"
	"github.com/cybermonklabs/legion/packages/envoy/legionacp"
	"github.com/cybermonklabs/legion/packages/envoy/listenerservertest"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
)

// startViewedPod starts a pod whose program has the grant of its session, and a connection with Dispatch's grant.
func startViewedPod(t *testing.T) (*pod, *nats.Conn) {
	t.Helper()
	own, err := natsgrant.Session(hubSession)
	require.NoError(t, err)
	user := func(name string, grant natsgrant.Permissions) testnats.GrantedUser {
		return testnats.GrantedUser{User: name, Password: name, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}}
	}
	granted := testnats.StartGranted(t, user("session", own), user("dispatch", natsgrant.Dispatch("example-dispatch", natslayout.StoreAccountWords())))
	as := func(name string) string { return strings.Replace(granted.URL(), "://", "://"+name+":"+name+"@", 1) }
	server := listenerservertest.Start(t, listenerservertest.WithNATSURL(granted.AdminURL))
	p := &pod{
		hub: startHub(t), viewed: true, server: server, listener: server.URL, dispatch: httptest.NewServer(http.NotFoundHandler()),
		wire: testnats.StartProxy(t, as("session")), state: t.TempDir(),
	}
	t.Cleanup(p.dispatch.Close)
	p.socket = p.listen()
	p.startProgram(t)
	testwait.Eventually(t, "the agent to be registered with the ability acp", func() bool { return slices.Contains(p.registered(t).Capabilities, "acp") })
	return p, testnats.Connect(t, as("dispatch"))
}

type viewer struct {
	io.ReadWriteCloser
	lines *bufio.Reader
}

func view(t *testing.T, dispatch *nats.Conn) *viewer {
	t.Helper()
	conn, err := acprelay.Dial(testwait.Context(t), dispatch, hubSession)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	v := &viewer{conn, bufio.NewReader(conn)}
	require.Contains(t, v.ask(t, acp.AgentMethodInitialize, acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}), `"protocolVersion":1`)
	return v
}

func (v *viewer) ask(t *testing.T, method string, params any) string {
	t.Helper()
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	require.NoError(t, err)
	_, err = v.Write(append(line, '\n'))
	require.NoError(t, err)
	return v.next(t)
}

func (v *viewer) next(t *testing.T) string {
	t.Helper()
	line, err := v.lines.ReadString('\n')
	require.NoError(t, err)
	return line
}

func agentLine(n int) string {
	return fmt.Sprintf(`{"jsonrpc":"2.0","method":"said","params":{"n":%d,"text":"%s"}}`+"\n", n, strings.Repeat("x", 1<<10))
}

func (h *hub) conns(joined bool) []net.Conn {
	h.mu.Lock()
	defer h.mu.Unlock()
	var conns []net.Conn
	for c := range h.clients {
		if c.joined == joined {
			conns = append(conns, c.conn)
		}
	}
	return conns
}

func TestDispatchViewsTheAgentAlsoAfterTheProgramStartsAgain(t *testing.T) {
	t.Parallel()
	p, dispatch := startViewedPod(t)
	view(t, dispatch)
	p.killProgram(t)
	p.startProgram(t)
	testwait.Eventually(t, "the new program to serve viewers", func() bool {
		conn, err := acprelay.Dial(testwait.Context(t), dispatch, hubSession)
		return err == nil && conn.Close() == nil
	})
	view(t, dispatch)
}

func TestAnAgentThatIsNotViewedIsNotServed(t *testing.T) {
	t.Parallel()
	p := startPod(t, http.NotFoundHandler())
	require.NotContains(t, p.registered(t).Capabilities, "acp")
	_, err := acprelay.Dial(testwait.Context(t), testnats.Connect(t, p.server.NATSURL()), hubSession)
	require.ErrorIs(t, err, acprelay.ErrNobody)
}

func TestTwoViewersSeeTheSameLines(t *testing.T) {
	t.Parallel()
	p, dispatch := startViewedPod(t)
	viewers := []*viewer{view(t, dispatch), view(t, dispatch)}
	for _, v := range viewers {
		require.Contains(t, v.ask(t, legionacp.MethodAttach, legionacp.AttachParams{HistoryPolicy: legionacp.HistoryPendingOnly}), hubSession)
	}
	require.Len(t, p.conns(true), 3, "the program and each viewer have a connection of their own")
	p.begin()
	p.send(t, 2)
	p.awaitWaiting(t, 2)
	p.save()
	p.end(acp.StopReasonEndTurn)
	seen := make([]string, len(viewers))
	for at, v := range viewers {
		for !strings.Contains(seen[at], legionacp.UpdateTurnComplete) {
			seen[at] += v.next(t)
		}
	}
	require.Equal(t, seen[0], seen[1])
	for _, text := range p.sent {
		require.Contains(t, seen[0], text)
	}
}

// The program ends with the agent, and the agent's lines are still on their way then.
func TestAViewerGetsTheLastLinesOfTheAgentAndThenTheEnd(t *testing.T) {
	t.Parallel()
	p, dispatch := startViewedPod(t)
	v := view(t, dispatch)
	var last strings.Builder
	for n := range 600 {
		last.WriteString(agentLine(n))
	}
	viewers := p.conns(false)
	require.Len(t, viewers, 1)
	p.sayEnded()
	p.mu.Lock()
	p.away = true
	p.mu.Unlock()
	for _, conn := range p.conns(true) {
		require.NoError(t, conn.Close())
	}
	testwait.Eventually(t, "the program to hear of the agent's end", func() bool {
		asking, stop := context.WithTimeout(testwait.Context(t), 200*time.Millisecond)
		defer stop()
		_, err := acprelay.Dial(asking, dispatch, hubSession)
		return errors.Is(err, acprelay.ErrNobody)
	})
	go func() {
		_, _ = io.WriteString(viewers[0], last.String())
		_ = viewers[0].Close()
	}()
	got, err := io.ReadAll(v.lines)
	require.ErrorIs(t, err, io.EOF)
	require.True(t, string(got) == last.String(), "%d of %d bytes came", len(got), last.Len())
	p.program.WaitExit(t, "the agent's end")
}

func TestAViewerThatReadsNothingHoldsUpNoMessage(t *testing.T) {
	t.Parallel()
	p, dispatch := startViewedPod(t)
	v := view(t, dispatch)
	const all = 2000
	var wrote atomic.Int32
	viewers := p.conns(false)
	require.Len(t, viewers, 1)
	go func() {
		for n := range all {
			if _, err := io.WriteString(viewers[0], agentLine(n)); err != nil {
				return
			}
			wrote.Add(1)
		}
	}()
	testwait.Eventually(t, "the agent to say more than the relay keeps for a viewer", func() bool { return wrote.Load() > 200 })
	p.begin()
	p.send(t, 3)
	p.awaitWaiting(t, 3)
	p.save()
	p.awaitConfirmed(t)
	require.Less(t, wrote.Load(), int32(all), "every line left the agent, so the viewer held nothing up")
	for n := range all {
		require.Equal(t, agentLine(n), v.next(t))
	}
}
