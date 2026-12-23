package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/access"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// clientToken is the token of the gateway listener TestHarnessClient serves.
const clientToken = "harness-client-token"

// `legion harness client` against a gateway served on a loopback listener over a database of the
// test's own. Each --connect run goes through a proxy that keeps what the client sent, so a case
// reads both sides of the connection.
func TestHarnessClient(t *testing.T) {
	t.Parallel()
	dsn := testdb.Database(t, "legion_harness_client")
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	log, err := sessionlog.Open(ctx, dsn, sessionlog.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	if _, err := log.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	g, err := gateway.New(ctx, log, gateway.Options{Agent: "default", Version: "test", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	served := make(chan error, 1)
	callers := []access.Caller{{Actor: event.Person("client@example.com"), Token: []byte(clientToken)}}
	go func() { served <- g.Serve(ctx, ln, callers) }()
	t.Cleanup(func() { cancel(); <-served })
	gatewayAddr := ln.Addr().String()
	token := writeFile(t, "token", clientToken+"\n")
	connect := func(p *clientProxy, args ...string) []string {
		return append([]string{"harness", "client", "--connect", p.addr, "--token-file", token}, args...)
	}
	const newSession = `session/new {"cwd":"/w","mcpServers":[]}`

	t.Run("each request in turn, its references read from earlier results", func(t *testing.T) {
		p := newClientProxy(t, gatewayAddr)
		code, stdout, stderr := legionRun(t, connect(p,
			newSession,
			`session/load {"sessionId":"$1.sessionId","cwd":"/w","mcpServers":[]}`,
			`_dev.theorem.legion/submit {"sessionId":"$1.sessionId","prompt":[{"type":"text","text":"hello"}],"wake":false,"deliveryId":"after-$2._meta.dev.theorem.legion/load.headSeq"}`,
			`_dev.theorem.legion/history {"sessionId":"$1.sessionId","from":$3.seq,"to":$3.seq}`)...)
		if code != 0 || stderr != "" {
			t.Fatalf("legion harness client = %d, stderr %q; want 0 and nothing on stderr", code, stderr)
		}
		got, sent := clientMessages(t, stdout), p.messages(t)

		var created struct {
			SessionID string `json:"sessionId"`
		}
		decodeInto(t, answerTo(t, sent, got, "session/new").Result, &created)
		sid, err := uuid.Parse(created.SessionID)
		if err != nil {
			t.Fatalf("session/new answered session id %q: %v", created.SessionID, err)
		}
		var load struct {
			SessionID string `json:"sessionId"`
		}
		decodeInto(t, sentRequest(t, sent, "session/load").Params, &load)
		if load.SessionID != sid.String() {
			t.Fatalf("session/load named session %q, want the one session/new answered, %s", load.SessionID, sid)
		}
		var loaded struct {
			Meta map[string]legionacp.LoadResult `json:"_meta"`
		}
		decodeInto(t, answerTo(t, sent, got, "session/load").Result, &loaded)
		head, ok := loaded.Meta[legionacp.KeyLoad]
		if !ok {
			t.Fatalf("session/load's answer holds no %s: the load failed or named another session", legionacp.KeyLoad)
		}

		wantDelivery := fmt.Sprintf("after-%d", head.HeadSeq)
		var submit legionacp.SubmitParams
		decodeInto(t, sentRequest(t, sent, legionacp.MethodSubmit).Params, &submit)
		if submit.SessionID != sid.String() || submit.DeliveryID != wantDelivery {
			t.Fatalf("the submit sent session %q and delivery id %q, want %s and %q", submit.SessionID, submit.DeliveryID, sid, wantDelivery)
		}
		var committed legionacp.SubmitResult
		decodeInto(t, answerTo(t, sent, got, legionacp.MethodSubmit).Result, &committed)
		var history legionacp.HistoryParams
		decodeInto(t, sentRequest(t, sent, legionacp.MethodHistory).Params, &history)
		if history.From != committed.Seq || history.To != committed.Seq {
			t.Fatalf("the history request asked for seqs %d to %d, want the submit's seq %d for both", history.From, history.To, committed.Seq)
		}
		var events legionacp.HistoryResult
		decodeInto(t, answerTo(t, sent, got, legionacp.MethodHistory).Result, &events)
		if len(events.Events) != 1 || events.Events[0].Kind != "input" || !strings.Contains(string(events.Events[0].Body), `"delivery_id":"`+wantDelivery+`"`) {
			t.Fatalf("the history answered %+v, want the one input of delivery id %q", events.Events, wantDelivery)
		}

		var init struct {
			Capabilities struct {
				Meta map[string]json.RawMessage `json:"_meta"`
			} `json:"clientCapabilities"`
		}
		decodeInto(t, sentRequest(t, sent, "initialize").Params, &init)
		if _, ok := init.Capabilities.Meta[legionacp.KeyExtensions]; ok {
			t.Fatalf("a run without --legion sent %s at initialize", legionacp.KeyExtensions)
		}
		if _, ok := init.Capabilities.Meta["jetbrains"]; ok {
			t.Fatal("a run without --legion sent the JetBrains AIR capability")
		}
	})

	t.Run("--legion opts in to the extensions at initialize", func(t *testing.T) {
		p := newClientProxy(t, gatewayAddr)
		code, _, stderr := legionRun(t, connect(p, "--legion", newSession)...)
		if code != 0 {
			t.Fatalf("legion harness client --legion = %d, stderr %q; want 0", code, stderr)
		}
		var init struct {
			Capabilities struct {
				Meta map[string]json.RawMessage `json:"_meta"`
			} `json:"clientCapabilities"`
		}
		decodeInto(t, sentRequest(t, p.messages(t), "initialize").Params, &init)
		if _, ok := init.Capabilities.Meta[legionacp.KeyExtensions]; !ok {
			t.Fatalf("initialize's clientCapabilities._meta is %v, want it to hold %s", init.Capabilities.Meta, legionacp.KeyExtensions)
		}
		var air struct {
			Air struct {
				Version      int
				Capabilities []string
			}
		}
		decodeInto(t, init.Capabilities.Meta["jetbrains"], &air)
		if air.Air.Version != 1 || len(air.Air.Capabilities) != 1 || air.Air.Capabilities[0] != "sessionRewind" {
			t.Fatalf("--legion AIR capabilities: %+v", air)
		}
	})

	t.Run("an unknown method ends the run at its error", func(t *testing.T) {
		p := newClientProxy(t, gatewayAddr)
		code, stdout, stderr := legionRun(t, connect(p, newSession, `session/frobnicate {}`, `session/new {"cwd":"/x","mcpServers":[]}`)...)
		if code != 1 || !strings.Contains(stderr, "request 2 (session/frobnicate)") {
			t.Fatalf("legion harness client = %d, stderr %q; want 1 naming request 2", code, stderr)
		}
		got, sent := clientMessages(t, stdout), p.messages(t)
		last, unknown := got[len(got)-1], sentRequest(t, sent, "session/frobnicate")
		if last.Error == nil || last.Error.Code != -32601 || string(last.ID) != string(unknown.ID) {
			t.Fatalf("the last line on stdout is %+v, want the method-not-found answer to request id %s", last, unknown.ID)
		}
		if n := sentCount(sent, "session/new"); n != 1 {
			t.Fatalf("the client sent session/new %d times, want once: no request follows the first error", n)
		}
	})

	t.Run("a wrong token ends the run at authenticate", func(t *testing.T) {
		p := newClientProxy(t, gatewayAddr)
		wrong := writeFile(t, "wrong-token", "not-the-token\n")
		code, stdout, stderr := legionRun(t, "harness", "client", "--connect", p.addr, "--token-file", wrong, newSession)
		if code != 1 || !strings.Contains(stderr, "authenticate") {
			t.Fatalf("legion harness client with a wrong token = %d, stderr %q; want 1 naming authentication", code, stderr)
		}
		got := clientMessages(t, stdout)
		var data legionacp.ErrorData
		if last := got[len(got)-1]; last.Error == nil || json.Unmarshal(last.Error.Data, &data) != nil || data.Code != legionacp.ErrAuthRequired {
			t.Fatalf("the last line on stdout is %+v, want the gateway's %s refusal", last, legionacp.ErrAuthRequired)
		}
		if n := sentCount(p.messages(t), "session/new"); n != 0 {
			t.Fatalf("the client sent session/new %d times after its authentication failed, want none", n)
		}
	})

	t.Run("bad arguments exit 2 and connect to nothing", func(t *testing.T) {
		p := newClientProxy(t, gatewayAddr)
		for _, tc := range []struct {
			what string
			args []string
			says string
		}{
			{"no request", connect(p), "no REQUEST"},
			{"no agent", []string{"harness", "client", newSession}, "name the agent"},
			{"two agents", connect(p, "--agent", "true", newSession), "name one"},
			{"--connect without a token file", []string{"harness", "client", "--connect", p.addr, newSession}, "--connect needs --token-file"},
			{"a token file for --agent", []string{"harness", "client", "--agent", "true", "--token-file", token, newSession}, "--token-file is for --connect"},
			{"--connect naming no port", []string{"harness", "client", "--connect", "127.0.0.1", "--token-file", token, newSession}, "HOST:PORT"},
			{"a request without JSON", connect(p, "session/new"), "METHOD JSON"},
			{"JSON that does not parse", connect(p, `session/new {"cwd":`), "does not parse"},
			{"a reference to the request itself", connect(p, `session/load {"sessionId":"$1.sessionId"}`), "$1.sessionId"},
			{"a reference to a later request", connect(p, newSession, `session/load {"sessionId":"$3.sessionId"}`, newSession), "$3.sessionId"},
			{"a reference to request 0", connect(p, newSession, `session/load {"sessionId":"$0.sessionId"}`), "$0.sessionId"},
		} {
			code, stdout, stderr := legionRun(t, tc.args...)
			if code != 2 || stdout != "" || !strings.Contains(stderr, tc.says) {
				t.Errorf("%s: legion %s = %d, stdout %q, stderr %q; want 2 and stderr holding %q", tc.what, strings.Join(tc.args, " "), code, stdout, stderr, tc.says)
			}
		}
		if n := p.connections(); n != 0 {
			t.Fatalf("the client connected %d times on bad arguments, want none", n)
		}
	})

	t.Run("--agent drives the agent it starts on its stdin and stdout", func(t *testing.T) {
		legion := buildLegion(t)
		dsnFile := writeFile(t, "dsn", dsn+"\n")
		models := writeFile(t, "models.yaml", "providers: {}\nroles: {}\n")
		agent := shellprefix.Literal(legion) + " harness gateway --stdio --stdio-actor person:client@example.com --postgres-dsn-file " +
			shellprefix.Literal(dsnFile) + " --models-file " + shellprefix.Literal(models) + " --agents-dir " + shellprefix.Literal(t.TempDir())
		code, stdout, stderr := legionRun(t, "harness", "client", "--agent", agent, newSession, `_dev.theorem.legion/state {"sessionId":"$1.sessionId"}`)
		if code != 0 || strings.Contains(stderr, "legion harness client:") {
			t.Fatalf("legion harness client --agent = %d, stderr %q; want 0 and no complaint of the client's", code, stderr)
		}
		var answers []clientMessage
		for _, m := range clientMessages(t, stdout) {
			if m.Method == "" {
				answers = append(answers, m)
			}
		}
		if len(answers) != 3 {
			t.Fatalf("stdout holds %d answers, want 3 (initialize, session/new, the state):\n%s", len(answers), stdout)
		}
		var created, state struct {
			SessionID string `json:"sessionId"`
		}
		decodeInto(t, answers[1].Result, &created)
		decodeInto(t, answers[2].Result, &state)
		if created.SessionID == "" || state.SessionID != created.SessionID {
			t.Fatalf("the state answered session %q, want the one session/new answered, %q", state.SessionID, created.SessionID)
		}
	})
}

// An agent the client started is stopped once peerEndBound has passed since its stdin closed, one
// bound and no more, and the client says so. The agent is a shell that sends the client a request
// of its own before it answers initialize, answers the client by the ids it reads, then sleeps with
// its stdout open, as an agent that does not see its input end does.
func TestHarnessClientStopsAnAgentThatOutlivesItsInput(t *testing.T) {
	t.Parallel()
	const agent = `read -r l; init=$(printf %s "$l" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
printf '%s\n' '{"jsonrpc":"2.0","id":"agent-1","method":"fs/read_text_file","params":{"sessionId":"s","path":"/x"}}'
read -r got; printf 'the client answered: %s\n' "$got" >&2
printf '{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":1}}\n' "$init"
read -r l; id=$(printf %s "$l" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
printf '{"jsonrpc":"2.0","id":%s,"result":{}}\n' "$id"
exec sleep 600`
	start := time.Now()
	code, stdout, stderr := legionRun(t, "harness", "client", "--agent", agent, "x/y {}")
	took := time.Since(start)
	if code != 0 || !strings.Contains(stderr, "so the client stopped it") {
		t.Fatalf("legion harness client --agent <a shell that sleeps> = %d, stderr %q; want 0 and the stop said", code, stderr)
	}
	if took < peerEndBound || took > peerEndBound+5*time.Second {
		t.Fatalf("the run took %s, want one bound of %s from the close of the agent's stdin, and a few seconds of its own", took, peerEndBound)
	}
	_, answered, ok := strings.Cut(stderr, "the client answered: ")
	if !ok {
		t.Fatalf("the agent wrote no answer of the client's to stderr: %q", stderr)
	}
	answered, _, _ = strings.Cut(answered, "\n")
	var answer clientMessage
	decodeInto(t, []byte(answered), &answer)
	if string(answer.ID) != `"agent-1"` || answer.Error == nil || answer.Error.Code != -32601 {
		t.Fatalf("the client answered the agent's request with %s, want method not found for id agent-1", answered)
	}
	asked := false
	for _, m := range clientMessages(t, stdout) {
		asked = asked || (m.Method == "fs/read_text_file" && string(m.ID) == `"agent-1"`)
	}
	if !asked {
		t.Fatalf("stdout does not show the agent's request:\n%s", stdout)
	}
}

// clientMessage is one JSON-RPC message, a request, a notification or an answer.
type clientMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	} `json:"error"`
}

// clientMessages reads text as one JSON object a line, failing the test on any other line.
func clientMessages(t *testing.T, text string) []clientMessage {
	t.Helper()
	var messages []clientMessage
	for line := range strings.Lines(text) {
		var object map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &object); err != nil || object == nil {
			t.Fatalf("the line %q is no JSON object (%v), in:\n%s", line, err, text)
		}
		var m clientMessage
		decodeInto(t, []byte(line), &m)
		messages = append(messages, m)
	}
	if len(messages) == 0 {
		t.Fatal("no message was read")
	}
	return messages
}

// sentRequest is the request of method among sent, which holds one.
func sentRequest(t *testing.T, sent []clientMessage, method string) clientMessage {
	t.Helper()
	for _, m := range sent {
		if m.Method == method && len(m.ID) > 0 {
			return m
		}
	}
	t.Fatalf("the client sent no %s request", method)
	return clientMessage{}
}

// answerTo is the answer among got to sent's request of method.
func answerTo(t *testing.T, sent, got []clientMessage, method string) clientMessage {
	t.Helper()
	id := string(sentRequest(t, sent, method).ID)
	for _, m := range got {
		if m.Method == "" && string(m.ID) == id {
			if m.Error != nil {
				t.Fatalf("%s was answered with an error: %+v", method, m.Error)
			}
			return m
		}
	}
	t.Fatalf("no answer to %s (id %s) reached stdout", method, id)
	return clientMessage{}
}

func sentCount(sent []clientMessage, method string) int {
	n := 0
	for _, m := range sent {
		if m.Method == method {
			n++
		}
	}
	return n
}

func decodeInto(t *testing.T, raw []byte, v any) {
	t.Helper()
	if err := json.Unmarshal(raw, v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
}

// clientProxy passes each connection it accepts on a loopback port to the gateway's listener, and
// keeps what the client sent.
type clientProxy struct {
	addr string

	mu       sync.Mutex
	sent     bytes.Buffer
	accepted int
}

func newClientProxy(t *testing.T, target string) *clientProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &clientProxy{addr: ln.Addr().String()}
	var wg sync.WaitGroup
	t.Cleanup(func() { _ = ln.Close(); wg.Wait() })
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.accepted++
			p.mu.Unlock()
			upstream, err := net.Dial("tcp", target)
			if err != nil {
				_ = client.Close()
				continue
			}
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = io.Copy(io.MultiWriter(upstream, p), client)
				_ = upstream.(*net.TCPConn).CloseWrite()
			}()
			go func() {
				defer wg.Done()
				_, _ = io.Copy(client, upstream)
				_ = client.Close()
				_ = upstream.Close()
			}()
		}
	}()
	return p
}

func (p *clientProxy) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.sent.Write(b)
}

func (p *clientProxy) messages(t *testing.T) []clientMessage {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	return clientMessages(t, p.sent.String())
}

func (p *clientProxy) connections() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.accepted
}
