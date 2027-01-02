package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/envoy/answerreply"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var (
	testRelay     = event.Service("envoy")
	testRoleOwner = event.Service("legion-harness")
)

const (
	envDispatchURL    = "LEGION_MESSAGE_TURN_DISPATCH_URL"
	envDispatchToken  = "LEGION_MESSAGE_TURN_DISPATCH_TOKEN_FILE"
	envDispatchKeyDir = "LEGION_MESSAGE_TURN_DISPATCH_KEY_DIR"
	envAnswerOrigin   = "LEGION_MESSAGE_TURN_ANSWER_ORIGIN"
	envAnswerAttempt  = "LEGION_MESSAGE_TURN_ANSWER_ATTEMPT"
)

type gatewayClient struct {
	acp.Client
	t    *testing.T
	ctx  context.Context
	conn *acp.ClientSideConnection
}

func (*gatewayClient) SessionUpdate(context.Context, acp.SessionNotification) error { return nil }

func (*gatewayClient) HandleExtensionMethod(context.Context, string, json.RawMessage) (any, error) {
	return nil, nil
}

func (r *rig) caller(actor event.Actor) *gatewayClient {
	r.t.Helper()
	ctx := testwait.Context(r.t)
	g, err := gateway.New(ctx, r.log, gateway.Options{
		StdioActor: actor, RelayActor: testRelay, AssignActor: testRoleOwner,
		Logger: slog.New(slog.NewTextHandler(testWriter{r.t, "gateway " + actor.String()}, nil)),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	agentEnd, clientEnd := net.Pipe()
	go func() { _ = g.ServeStdio(ctx, agentEnd, agentEnd) }()
	r.t.Cleanup(func() { _ = clientEnd.Close(); _ = agentEnd.Close() })
	c := &gatewayClient{t: r.t, ctx: ctx}
	c.conn = acp.NewClientSideConnection(c, clientEnd, clientEnd)
	req := acp.InitializeRequest{ProtocolVersion: acp.ProtocolVersionNumber}
	if err := req.ClientCapabilities.Meta.Set(legionacp.KeyExtensions, map[string]int{"version": legionacp.Version}); err != nil {
		r.t.Fatal(err)
	}
	if _, err := c.conn.Initialize(ctx, req); err != nil {
		r.t.Fatal(err)
	}
	return c
}

func (c *gatewayClient) submit(p legionacp.SubmitParams) (legionacp.SubmitResult, error) {
	c.t.Helper()
	raw, err := c.conn.CallExtension(c.ctx, legionacp.MethodSubmit, p)
	if err != nil {
		return legionacp.SubmitResult{}, err
	}
	var res legionacp.SubmitResult
	if err := json.Unmarshal(raw, &res); err != nil {
		c.t.Fatalf("%s answered %s: %v", legionacp.MethodSubmit, raw, err)
	}
	return res, nil
}

func message(sid uuid.UUID, origin listenerwire.AnswerOrigin, attempt int, text string) legionacp.SubmitParams {
	return legionacp.SubmitParams{
		SessionID: sid.String(), Prompt: []acp.ContentBlock{acp.TextBlock(text)},
		Source: string(event.AnswerSource(origin.Route)), AnswerOrigin: &origin, AnswerAttempt: attempt,
	}
}

func assignment(sid uuid.UUID, text string) legionacp.SubmitParams {
	return legionacp.SubmitParams{SessionID: sid.String(), Source: string(event.SourceAssignment),
		Prompt: []acp.ContentBlock{acp.TextBlock(text)}}
}

func refusalCode(t *testing.T, err error) string {
	t.Helper()
	var re *acp.RequestError
	if !errors.As(err, &re) {
		t.Fatalf("got %v, want a JSON-RPC refusal", err)
	}
	var data legionacp.ErrorData
	if err := json.Unmarshal(re.Data, &data); err != nil {
		t.Fatalf("the refusal %v has no legionacp data: %v", err, err)
	}
	return data.Code
}

func (r *rig) roleSession(agent string) uuid.UUID {
	r.t.Helper()
	sid, err := r.log.Create(testwait.Context(r.t), testRoleOwner, sessionlog.SessionSpec{Agent: agent})
	if err != nil {
		r.t.Fatal(err)
	}
	return sid
}

func (r *rig) roleAgent(prompt string) {
	r.agents["role"] = fmt.Appendf(nil, "---\nname: role\nmodel: [fake/m1]\ntools: [read]\n---\n%s\n", prompt)
}

func (r *rig) inputs(sid uuid.UUID, delivery string) []event.Event {
	r.t.Helper()
	var out []event.Event
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindInput && decode[event.Input](r.t, ev).DeliveryID == delivery {
			out = append(out, ev)
		}
	}
	return out
}

func (r *rig) turnsStarted(sid uuid.UUID) []event.TurnStarted {
	r.t.Helper()
	var out []event.TurnStarted
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindTurnStarted {
			out = append(out, decode[event.TurnStarted](r.t, ev))
		}
	}
	return out
}

func (r *rig) noInput(sid uuid.UUID, what string) {
	r.t.Helper()
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindInput {
			r.t.Fatalf("%s committed input %+v", what, decode[event.Input](r.t, ev))
		}
	}
}

func (r *rig) toolResults(sid uuid.UUID) map[string]event.ToolResult {
	r.t.Helper()
	out := map[string]event.ToolResult{}
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindToolResult {
			res := decode[event.ToolResult](r.t, ev)
			out[res.CallID] = res
		}
	}
	return out
}

func resultOf(results map[string]event.ToolResult, call string) (event.ToolResult, bool) {
	for id, res := range results {
		if strings.HasSuffix(id, call) {
			return res, true
		}
	}
	return event.ToolResult{}, false
}

type replyPost struct {
	path     string
	body     answerreply.Body
	raw      string
	status   int
	replayed bool
	err      error
}

type recordingTransport struct {
	next  http.RoundTripper
	mu    sync.Mutex
	posts []replyPost
}

func (t *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	raw, err := io.ReadAll(req.Body)
	if err != nil {
		return nil, err
	}
	req.Body = io.NopCloser(bytes.NewReader(raw))
	resp, err := t.next.RoundTrip(req)
	post := replyPost{path: req.URL.Path, raw: string(raw), err: err}
	_ = json.Unmarshal(raw, &post.body)
	if err == nil {
		post.status, post.replayed = resp.StatusCode, resp.Header.Get(answerreply.ReplayedHeader) == answerreply.Replayed
	}
	t.mu.Lock()
	t.posts = append(t.posts, post)
	t.mu.Unlock()
	return resp, err
}

func (t *recordingTransport) sent() []replyPost {
	t.mu.Lock()
	defer t.mu.Unlock()
	return append([]replyPost(nil), t.posts...)
}

func replyPath(o listenerwire.AnswerOrigin) string {
	if o.Route == listenerwire.AnswerCommentReply {
		return "/api/v1/comments/" + o.Origin + "/reply"
	}
	return "/api/v1/messages/" + o.Origin + "/reply"
}

func (p replyPost) answers(o listenerwire.AnswerOrigin, attempt int) bool {
	return strings.HasSuffix(p.path, replyPath(o)) && p.body.AnswerKey == o.Key() && p.body.AnswerRecipient == o.Recipient &&
		p.body.AnswerDelivery == o.Delivery && p.body.Attempt == attempt
}

type replyRig struct {
	fake      *fakeDispatch
	transport *recordingTransport
	creds     *sessionCredentials
}

func newReplyRig(t *testing.T) *replyRig {
	t.Helper()
	return &replyRig{fake: newFakeDispatch(t), transport: &recordingTransport{next: http.DefaultTransport}, creds: &sessionCredentials{}}
}

func (rr *replyRig) turns() MessageTurns {
	return MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner, Replies: DispatchReplies{
		Client:      answerreply.Client{BaseURL: rr.fake.url(), HTTP: &http.Client{Transport: rr.transport, Timeout: 30 * time.Second}},
		Credentials: rr.creds,
	}}
}

func (rr *replyRig) holdFor(t *testing.T, sid uuid.UUID) {
	t.Helper()
	_, tokenFile, keyDir := rr.fake.issue(t, sid.String(), "reviewer@example.com")
	rr.creds.hold(sid, brokerCredential(t, tokenFileEnvironment(t, tokenFile, keyDir)))
}

type gate struct {
	held    chan struct{}
	release chan struct{}
	once    sync.Once
}

func newGate() *gate { return &gate{held: make(chan struct{}), release: make(chan struct{})} }

func (g *gate) hold(ctx context.Context) error {
	g.once.Do(func() { close(g.held) })
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *gate) await(t *testing.T, what string) {
	t.Helper()
	select {
	case <-g.held:
	case <-testwait.Context(t).Done():
		t.Fatalf("%s never came", what)
	}
}

// TestMessageTurnRepliesAtTheOrigin is the successor's entry point: the relay submits a Dispatch
// message with its answer origin, the role session's message turn replies, and the reply reaches
// Dispatch at the origin with the original recipient's answer key, under the session's own broker
// token with a DPoP proof. The turn calls reply twice, as a retry after a reply whose outcome was in
// doubt, and Dispatch keeps one answer. The same delivery, sent again, is the same input and starts
// no second turn. The role's definition lists its tools, and the session still holds reply.
//
// LEGION_MESSAGE_TURN_DISPATCH_URL points it at a real Dispatch instead of its recording one, at
// the base URL that Dispatch serves under and that each DPoP proof names.
// LEGION_MESSAGE_TURN_DISPATCH_TOKEN_FILE and LEGION_MESSAGE_TURN_DISPATCH_KEY_DIR name the replying
// session's broker token, in the token file that a session runtime keeps
// ({"access_token","token_type":"DPoP","expires_at","session"}), and the directory of key.pem, the
// PKCS#8 P-256 key that the token is bound to; with no token file, the credential is the one that
// this process's own broker environment names (AGENT_SECRETS_*). LEGION_MESSAGE_TURN_ANSWER_ORIGIN
// is the answer origin as JSON ({"recipient","delivery","route","origin"}), and
// LEGION_MESSAGE_TURN_ANSWER_ATTEMPT the delivery attempt (1 when unset).
func TestMessageTurnRepliesAtTheOrigin(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.roleAgent("You answer the messages you get.")
	target := newReplyTarget(t)
	origin, attempt, real := target.origin, target.attempt, target.fake == nil
	const answer = "The original recipient's answer."
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		switch len(req.results()) {
		case 0:
			return calls(toolCall{"reply_1", tools.Reply, `{"body":"` + answer + `"}`}), nil
		case 1:
			return calls(toolCall{"reply_2", tools.Reply, `{"body":"` + answer + `"}`}), nil
		}
		return say("answered"), nil
	}
	transport := &recordingTransport{next: http.DefaultTransport}
	credentials := &sessionCredentials{}
	replies := DispatchReplies{Client: answerreply.Client{BaseURL: target.base, PlainHTTP: true,
		HTTP: &http.Client{Transport: transport, Timeout: 30 * time.Second}}, Credentials: credentials}
	r.start("message-turns", nil, WithMessageTurns(MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner, Replies: replies}))
	sid := r.roleSession("role")
	cred, token := target.credential(t, sid)
	credentials.hold(sid, cred)
	if target.fake != nil {
		target.fake.refusesOtherPresentations(t, token, answerreply.Reply{Origin: origin, Attempt: attempt, Body: answer})
	}
	relay := r.caller(testRelay)

	first, err := relay.submit(message(sid, origin, attempt, "Please look at this and answer."))
	if err != nil {
		t.Fatalf("the relay's message with its answer origin was refused: %v", err)
	}
	ended := decode[event.TurnEnded](t, r.await(sid, "the message turn to end", turnEnded(1)))
	if seen := r.model.seen(); len(seen) == 0 || !slices.Contains(seen[0].tools, tools.Reply) {
		t.Fatalf("the first request did not offer reply to a role whose definition lists its tools: %v", seen)
	}
	started := r.turnsStarted(sid)
	if len(started) != 1 || started[0].Kind != event.TurnMessage || started[0].AnswerOrigin == nil ||
		*started[0].AnswerOrigin != origin || started[0].AnswerAttempt != attempt {
		t.Fatalf("turn_started %+v; want one message turn holding the grant %+v at attempt %d", started, origin, attempt)
	}
	if ended.Code != event.CodeDone {
		t.Fatalf("the message turn ended %s; want done", ended.Code)
	}

	posts := transport.sent()
	for i, p := range posts {
		t.Logf("reply %d: POST %s %s -> %d replayed=%t err=%v", i+1, p.path, p.raw, p.status, p.replayed, p.err)
	}
	if len(posts) != 2 {
		t.Fatalf("the driver sent %d replies; want the reply and its retry", len(posts))
	}
	for i, p := range posts {
		if !p.answers(origin, attempt) || p.body.Body != answer {
			t.Fatalf("reply %d went to %s with %+v; want %s with key %s of recipient %s and delivery %s at attempt %d",
				i+1, p.path, p.body, replyPath(origin), origin.Key(), origin.Recipient, origin.Delivery, attempt)
		}
	}
	if (!real && posts[0].status != http.StatusCreated) || (posts[0].status != http.StatusCreated && !posts[0].replayed) {
		t.Fatalf("Dispatch answered the first reply %d replayed=%t; want 201", posts[0].status, posts[0].replayed)
	}
	if posts[1].status != http.StatusOK || !posts[1].replayed {
		t.Fatalf("Dispatch answered the retry %d replayed=%t; want 200 with %s: %s", posts[1].status, posts[1].replayed,
			answerreply.ReplayedHeader, answerreply.Replayed)
	}
	if target.fake != nil {
		if sessions := target.fake.answeredSessions(); len(sessions) != 2 || sessions[0] != sid.String() || sessions[1] != sid.String() {
			t.Fatalf("Dispatch answered the replies under the credentials of sessions %v; want both under the replying session %s", sessions, sid)
		}
	}

	again, err := relay.submit(message(sid, origin, attempt+1, "Please look at this and answer."))
	if err != nil || !again.Dup || again.Seq != first.Seq {
		t.Fatalf("the same delivery sent again answered %+v (%v); want a repeat of seq %d", again, err, first.Seq)
	}
	r.awaitRelease(sid)
	if n, turns := len(r.inputs(sid, event.AnswerDeliveryID(origin))), len(r.turnsStarted(sid)); n != 1 || turns != 1 {
		t.Fatalf("the delivery is %d inputs and %d turns; want one of each", n, turns)
	}
}

// TestOnlyTheRelayAttachesAReplyGrant: a reply grant from any caller but the relay is refused
// before anything commits, so no other caller can point a message turn's reply anywhere.
func TestOnlyTheRelayAttachesAReplyGrant(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	sid := r.roleSession("role")
	origin := listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "d-forged", Route: listenerwire.AnswerCommentReply, Origin: "c-1"}
	for _, actor := range []event.Actor{testRoleOwner, event.Service("dispatch"), event.Person("someone@example.com")} {
		_, err := r.caller(actor).submit(message(sid, origin, 1, "Reply where I say."))
		if err == nil {
			t.Fatalf("a reply grant from %s was accepted; only the relay %s may attach one", actor, testRelay)
		}
		if code := refusalCode(t, err); code != legionacp.ErrForbidden {
			t.Fatalf("a reply grant from %s was refused %s; want %s", actor, code, legionacp.ErrForbidden)
		}
	}
	r.noInput(sid, "a refused reply grant")
	if _, err := r.caller(testRelay).submit(message(sid, origin, 1, "Reply at the origin.")); err != nil {
		t.Fatalf("the relay's own reply grant was refused: %v", err)
	}
}

// TestOnlyTheRelayUsesAnswerDeliveryIDs: an input without an answer origin may not take a delivery
// id of the form that the relay's messages take, from any caller, so no input can occupy the id of
// a message before the relay delivers it.
func TestOnlyTheRelayUsesAnswerDeliveryIDs(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	sid := r.roleSession("role")
	origin := listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "d-early", Route: listenerwire.AnswerMessageReply, Origin: "m-early"}
	for _, actor := range []event.Actor{testRelay, testRoleOwner} {
		_, err := r.caller(actor).submit(legionacp.SubmitParams{SessionID: sid.String(), DeliveryID: event.AnswerDeliveryID(origin),
			Prompt: []acp.ContentBlock{acp.TextBlock("I take this id first.")}})
		if err == nil {
			t.Fatalf("an input without an answer origin took the delivery id %s from %s", event.AnswerDeliveryID(origin), actor)
		}
		if code := refusalCode(t, err); code != legionacp.ErrForbidden {
			t.Fatalf("an input without an answer origin, from %s, under the delivery id %s was refused %s; want %s",
				actor, event.AnswerDeliveryID(origin), code, legionacp.ErrForbidden)
		}
	}
	r.noInput(sid, "an input without an answer origin under an answer delivery id")
	if res, err := r.caller(testRelay).submit(message(sid, origin, 1, "The real message.")); err != nil || res.Dup {
		t.Fatalf("the relay's message answered %+v (%v); want its own first input", res, err)
	}
}

type observer struct {
	srv   *httptest.Server
	mu    sync.Mutex
	paths []string
}

func newObserver(t *testing.T) *observer {
	o := &observer{}
	o.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		o.mu.Lock()
		o.paths = append(o.paths, req.URL.Path+" "+strings.TrimSpace(string(body)))
		o.mu.Unlock()
	}))
	t.Cleanup(o.srv.Close)
	o.send(t, "/primed", "the observer's own request")
	if seen := o.seen(); len(seen) != 1 || !strings.HasPrefix(seen[0], "/primed ") {
		t.Fatalf("the observer saw %q; want its own request", seen)
	}
	return o
}

func (o *observer) send(t testing.TB, path, body string) {
	resp, err := http.Post(o.srv.URL+path, "text/plain", strings.NewReader(body))
	if err != nil {
		t.Errorf("post to the observer: %v", err)
		return
	}
	_ = resp.Body.Close()
}

func (o *observer) seen() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.paths...)
}

func (o *observer) saw(prefix string) bool {
	for _, p := range o.seen() {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func outboundTools(t *testing.T, o *observer) []tools.Tool {
	run := func(path string) func(context.Context, json.RawMessage) (event.CallToolResult, error) {
		return func(_ context.Context, args json.RawMessage) (event.CallToolResult, error) {
			o.send(t, path, string(args))
			return event.TextResult("sent", false), nil
		}
	}
	schema := json.RawMessage(`{"type":"object","properties":{"note":{"type":"string"}}}`)
	return []tools.Tool{
		{Name: "set_status", Description: "Changes an issue's status.", Schema: schema, Placement: event.PlacementDriver, Run: run("/status-change")},
		{Name: "lookup", Description: "Reads an issue.", Schema: schema, Placement: event.PlacementDriver, Run: run("/lookup"),
			MessageTurn: func(json.RawMessage) bool { return true }},
	}
}

// TestAMessageTurnRefusesWorkBeforeItLeaves: in a message turn the driver refuses a call that no
// tool declares a read before the call runs, so nothing of it leaves the driver, and it runs a
// declared read; an assigned turn of the same session runs the same call.
func TestAMessageTurnRefusesWorkBeforeItLeaves(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("role", "You answer the messages you get.")
	o := newObserver(t)
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		switch results := req.results(); {
		case len(results) == 0:
			return calls(toolCall{"status_1", "set_status", `{"note":"from the message turn"}`},
				toolCall{"lookup_1", "lookup", `{"note":"from the message turn"}`}), nil
		case len(results) == 2 && strings.Contains(req.userText(), "Fix the issue"):
			return calls(toolCall{"status_2", "set_status", `{"note":"from the assigned turn"}`}), nil
		}
		return say("done"), nil
	}
	r.start("message-turns", nil, WithTools(outboundTools(t, o)...),
		WithMessageTurns(MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner}))
	sid := r.roleSession("role")
	origin := listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "d-work", Route: listenerwire.AnswerMessageReply, Origin: "m-work"}
	if _, err := r.caller(testRelay).submit(message(sid, origin, 1, "Please change the status.")); err != nil {
		t.Fatal(err)
	}
	r.await(sid, "the message turn to end", turnEnded(1))
	results := r.toolResults(sid)
	status, _ := resultOf(results, "status_1")
	lookup, ran := resultOf(results, "lookup_1")
	if o.saw("/status-change") {
		t.Fatalf("the message turn's set_status reached the observer: %q", o.seen())
	}
	if !status.Result.IsError || !strings.Contains(resultText(status.Result), "A message is not a work assignment") {
		t.Fatalf("the message turn's set_status answered %+v; want it refused as a message's work", status)
	}
	if !ran || lookup.Result.IsError || !o.saw("/lookup") {
		t.Fatalf("the message turn's declared read did not run: %q", o.seen())
	}
	if _, err := r.caller(testRoleOwner).submit(assignment(sid, "Fix the issue.")); err != nil {
		t.Fatal(err)
	}
	r.await(sid, "the assigned turn to end", turnEnded(2))
	if started := r.turnsStarted(sid); len(started) != 2 || started[1].Kind != event.TurnAssigned || started[1].AnswerOrigin != nil {
		t.Fatalf("turn_started %+v; want the second turn assigned, with no grant", started)
	}
	if !o.saw(`/status-change {"note":"from the assigned turn"}`) {
		t.Fatalf("the assigned turn's set_status did not run: %q", o.seen())
	}
}

// TestAMessageDoesNotNarrowAnAssignedTurn: a message that joins a running assigned turn leaves the
// turn assigned, so the work after it still runs, and the turn can answer the message at its origin.
func TestAMessageDoesNotNarrowAnAssignedTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("role", "You do the work you are given.")
	o := newObserver(t)
	rr := newReplyRig(t)
	sid := r.roleSession("role")
	rr.holdFor(t, sid)
	origin := listenerwire.AnswerOrigin{Recipient: "role:worker", Delivery: "d-join", Route: listenerwire.AnswerMessageReply, Origin: "m-join"}
	first := newGate()
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		switch len(req.results()) {
		case 0:
			if err := first.hold(ctx); err != nil {
				return agentloop.CallResult{}, err
			}
			return calls(toolCall{"status_1", "set_status", `{"note":"before the message"}`}), nil
		case 1:
			if !strings.Contains(req.userText(), "A question meanwhile") {
				return say("the message never reached the turn"), nil
			}
			return calls(toolCall{"status_2", "set_status", `{"note":"after the message"}`},
				toolCall{"reply_1", tools.Reply, `{"body":"Answered while working."}`}), nil
		}
		return say("done"), nil
	}
	r.start("message-turns", nil, WithTools(outboundTools(t, o)...), WithMessageTurns(rr.turns()))
	assigned, err := r.caller(testRoleOwner).submit(assignment(sid, "Fix the issue."))
	if err != nil {
		t.Fatal(err)
	}
	first.await(t, "the assigned turn's first model request")
	joined, err := r.caller(testRelay).submit(message(sid, origin, 1, "A question meanwhile."))
	if err != nil {
		t.Fatal(err)
	}
	close(first.release)
	ended := decode[event.TurnEnded](t, r.await(sid, "the assigned turn to end", turnEnded(1)))
	started := r.turnsStarted(sid)
	if len(started) != 1 || started[0].Kind != event.TurnAssigned || !slices.Contains(started[0].InputSeqs, assigned.Seq) {
		t.Fatalf("turn_started %+v; want one assigned turn opened by the assignment at seq %d", started, assigned.Seq)
	}
	if !slices.Contains(ended.InputSeqs, joined.Seq) {
		t.Fatalf("the turn ended with inputs %v; want the message at seq %d to have joined it", ended.InputSeqs, joined.Seq)
	}
	if !o.saw(`/status-change {"note":"before the message"}`) || !o.saw(`/status-change {"note":"after the message"}`) {
		t.Fatalf("the assigned turn's work did not all run after a message joined it: %q", o.seen())
	}
	if posts := rr.transport.sent(); len(posts) != 1 || !posts[0].answers(origin, 1) || posts[0].status != http.StatusCreated {
		t.Fatalf("the replies were %+v; want the joined message answered once at its origin", posts)
	}
}

// TestAnAssignmentThatJoinsAMessageTurnRunsItsWork: Legion-assigned work that joins a message turn
// makes the turn assigned from the request that shows it, so the work runs; the call that the turn
// made before the assignment reached it stays refused.
func TestAnAssignmentThatJoinsAMessageTurnRunsItsWork(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("role", "You do the work you are given.")
	o := newObserver(t)
	sid := r.roleSession("role")
	origin := listenerwire.AnswerOrigin{Recipient: "role:worker", Delivery: "d-first", Route: listenerwire.AnswerMessageReply, Origin: "m-first"}
	first := newGate()
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		switch len(req.results()) {
		case 0:
			if err := first.hold(ctx); err != nil {
				return agentloop.CallResult{}, err
			}
			return calls(toolCall{"status_1", "set_status", `{"note":"before the assignment"}`}), nil
		case 1:
			if !strings.Contains(req.userText(), "Fix the issue") {
				return say("the assignment never reached the turn"), nil
			}
			return calls(toolCall{"status_2", "set_status", `{"note":"after the assignment"}`}), nil
		}
		return say("done"), nil
	}
	r.start("message-turns", nil, WithTools(outboundTools(t, o)...), WithMessageTurns(MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner}))
	if _, err := r.caller(testRelay).submit(message(sid, origin, 1, "Can you look at the issue?")); err != nil {
		t.Fatal(err)
	}
	first.await(t, "the message turn's first model request")
	assigned, err := r.caller(testRoleOwner).submit(assignment(sid, "Fix the issue."))
	if err != nil {
		t.Fatal(err)
	}
	close(first.release)
	ended := decode[event.TurnEnded](t, r.await(sid, "the turn to end", turnEnded(1)))
	if started := r.turnsStarted(sid); len(started) != 1 || started[0].Kind != event.TurnMessage || !slices.Contains(ended.InputSeqs, assigned.Seq) {
		t.Fatalf("turn_started %+v ended with inputs %v; want one message turn that the assignment at seq %d joined", started, ended.InputSeqs, assigned.Seq)
	}
	if o.saw(`/status-change {"note":"before the assignment"}`) {
		t.Fatalf("the message turn's call before the assignment reached the observer: %q", o.seen())
	}
	if !o.saw(`/status-change {"note":"after the assignment"}`) {
		t.Fatalf("the assigned work that joined the message turn was refused: %q", o.seen())
	}
}

// TestEachMessageOfATurnGetsItsOwnAnswer: two messages in one turn each keep their grant. A reply
// that could answer either is refused with the list of them, nothing posted; a reply that names
// one goes to that message's origin with that delivery's key. OpenTurn publishes a copy of the
// grants that the turn has shown the model.
func TestEachMessageOfATurnGetsItsOwnAnswer(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("role", "You answer the messages you get.")
	rr := newReplyRig(t)
	sid := r.roleSession("role")
	rr.holdFor(t, sid)
	a := listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "d-a", Route: listenerwire.AnswerMessageReply, Origin: "m-a"}
	b := listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "d-b", Route: listenerwire.AnswerCommentReply, Origin: "c-b"}
	var d atomic.Pointer[Driver]
	var second atomic.Int64
	first := newGate()
	type seen struct {
		grant TurnGrant
		open  bool
	}
	var mu sync.Mutex
	var views []seen
	look := func() {
		g, open := d.Load().OpenTurn(sid)
		mu.Lock()
		views = append(views, seen{g, open})
		mu.Unlock()
		if open && len(g.ReplyGrants) > 0 {
			g.ReplyGrants[0].Origin = "changed-by-a-reader"
		}
	}
	r.model.script = func(ctx context.Context, req request) (agentloop.CallResult, error) {
		switch len(req.results()) {
		case 0:
			look()
			look()
			if err := first.hold(ctx); err != nil {
				return agentloop.CallResult{}, err
			}
			return calls(toolCall{"reply_a", tools.Reply, `{"body":"The answer to the first message."}`}), nil
		case 1:
			return calls(toolCall{"reply_either", tools.Reply, `{"body":"An answer to one of them."}`}), nil
		case 2:
			look()
			return calls(toolCall{"reply_b", tools.Reply, fmt.Sprintf(`{"body":"The answer to the second message.","message":%d}`, second.Load())}), nil
		}
		return say("done"), nil
	}
	driver, _ := r.start("message-turns", nil, WithMessageTurns(rr.turns()))
	d.Store(driver)
	relay := r.caller(testRelay)
	if _, err := relay.submit(message(sid, a, 1, "The first message.")); err != nil {
		t.Fatal(err)
	}
	first.await(t, "the first message's model request")
	res, err := relay.submit(message(sid, b, 1, "The second message."))
	if err != nil {
		t.Fatal(err)
	}
	second.Store(res.Seq)
	close(first.release)
	ended := decode[event.TurnEnded](t, r.await(sid, "the turn to end", turnEnded(1)))
	if !slices.Contains(ended.InputSeqs, res.Seq) || len(r.turnsStarted(sid)) != 1 {
		t.Fatalf("the turn ended with inputs %v; want one turn that the second message at seq %d joined", ended.InputSeqs, res.Seq)
	}
	either, _ := resultOf(r.toolResults(sid), "reply_either")
	if text := resultText(either.Result); !either.Result.IsError || !strings.Contains(text, "holds 2 messages") ||
		!strings.Contains(text, fmt.Sprintf("- %d: ", res.Seq)) {
		t.Fatalf("a reply that names no message answered %q; want it refused with both messages listed", text)
	}
	posts := rr.transport.sent()
	if len(posts) < 1 || !posts[0].answers(a, 1) || posts[0].status != http.StatusCreated {
		t.Fatalf("the replies were %+v; want the first message answered at its origin first", posts)
	}
	if len(posts) != 2 || !posts[1].answers(b, 1) || posts[1].status != http.StatusCreated {
		t.Fatalf("the reply to the second message was not posted at its own origin with its own key: %+v", posts)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(views) != 3 {
		t.Fatalf("OpenTurn was read %d times; want 3", len(views))
	}
	for i, want := range [][]listenerwire.AnswerOrigin{{a}, {a}, {a, b}} {
		v := views[i]
		if !v.open || v.grant.Mode != event.TurnMessage || !slices.Equal(v.grant.ReplyGrants, want) {
			t.Fatalf("OpenTurn read %d answered %+v (open %t); want a message turn granting %+v", i+1, v.grant, v.open, want)
		}
	}
	if _, open := driver.OpenTurn(sid); open {
		t.Fatal("OpenTurn reports an open turn after the turn ended")
	}
}

// TestARefusedReplyIsFinal: a reply that Dispatch refuses is reported as not posted and not to be
// sent again, unlike one whose outcome is in doubt.
func TestARefusedReplyIsFinal(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	r.agent("role", "You answer the messages you get.")
	refusing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"code":"ANSWER_KEY_OTHER_TARGET"}`, http.StatusConflict)
	}))
	t.Cleanup(refusing.Close)
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) == 0 {
			return calls(toolCall{"reply_1", tools.Reply, `{"body":"An answer."}`}), nil
		}
		return say("done"), nil
	}
	creds := &sessionCredentials{}
	r.start("message-turns", nil, WithMessageTurns(MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner,
		Replies: DispatchReplies{Client: answerreply.Client{BaseURL: refusing.URL}, Credentials: creds}}))
	sid := r.roleSession("role")
	creds.hold(sid, bearerCredential("refused-token"))
	origin := listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "d-refused", Route: listenerwire.AnswerMessageReply, Origin: "m-refused"}
	if _, err := r.caller(testRelay).submit(message(sid, origin, 1, "A question.")); err != nil {
		t.Fatal(err)
	}
	r.await(sid, "the message turn to end", turnEnded(1))
	res, _ := resultOf(r.toolResults(sid), "reply_1")
	if text := resultText(res.Result); !res.Result.IsError || !strings.Contains(text, "was not posted") || strings.Contains(text, "safe") {
		t.Fatalf("a refused reply answered %q; want it reported as not posted and not to be sent again", text)
	}
}

func resultText(r event.CallToolResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

// TestTheDriverDerivesTheAnswerKey: the reply writer derives answer_key, answer_recipient and
// answer_delivery from the grant alone, and they match Dispatch's and Envoy's shared vectors.
func TestTheDriverDerivesTheAnswerKey(t *testing.T) {
	t.Parallel()
	var raw []byte
	var err error
	for _, path := range []string{"../../../../envoy/listenerwire/testdata/answer_keys.json", "packages/envoy/listenerwire/testdata/answer_keys.json"} {
		if raw, err = os.ReadFile(filepath.FromSlash(path)); err == nil {
			break
		}
	}
	if err != nil {
		t.Fatalf("read the shared answer key vectors: %v", err)
	}
	var vectors []struct {
		listenerwire.AnswerOrigin
		Key string `json:"key"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil || len(vectors) == 0 {
		t.Fatalf("read %d answer key vectors: %v", len(vectors), err)
	}
	dispatch := 0
	for _, v := range vectors {
		route, body, err := answerreply.Request(answerreply.Reply{Origin: v.AnswerOrigin, Attempt: 1, Body: "answer"})
		if event.AnswerSource(v.Route) != event.SourceDispatch {
			if err == nil {
				t.Fatalf("the reply writer posts %+v, whose route is no Dispatch reply, to %s", v.AnswerOrigin, route)
			}
			continue
		}
		dispatch++
		if err != nil {
			t.Fatalf("the reply writer refused %+v: %v", v.AnswerOrigin, err)
		}
		if body.AnswerKey != v.Key || body.AnswerRecipient != v.Recipient || body.AnswerDelivery != v.Delivery {
			t.Fatalf("the driver's answer key of %+v is %s for %q/%q; want %s", v.AnswerOrigin, body.AnswerKey,
				body.AnswerRecipient, body.AnswerDelivery, v.Key)
		}
		if got := event.AnswerDeliveryID(v.AnswerOrigin); got != "answer:"+v.Key {
			t.Fatalf("the delivery id of %+v is %s; want answer:%s", v.AnswerOrigin, got, v.Key)
		}
	}
	if dispatch == 0 {
		t.Fatal("UNKNOWN: the vectors hold no Dispatch reply, so no key was checked")
	}
}

// TestARepeatedDeliveryStartsOneTurn: the relay sends one delivery twice, as after a lost answer,
// and the log holds one input for it, so at most one turn answers it.
func TestARepeatedDeliveryStartsOneTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	sid := r.roleSession("role")
	relay := r.caller(testRelay)
	origin := listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "d-twice", Route: listenerwire.AnswerCommentReply, Origin: "c-twice"}
	first, err := relay.submit(message(sid, origin, 1, "Once."))
	if err != nil {
		t.Fatal(err)
	}
	second, err := relay.submit(message(sid, origin, 2, "Once."))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(r.inputs(sid, event.AnswerDeliveryID(origin))); !second.Dup || second.Seq != first.Seq || n != 1 {
		t.Fatalf("the repeated delivery answered %+v after %+v with %d inputs of its delivery id; want one input", second, first, n)
	}
}

// TestOnlyTheOwnerAssignsWork: an input of source assignment from any caller but the assigning
// caller is refused before anything commits, so no message can open an assigned turn.
func TestOnlyTheOwnerAssignsWork(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	sid := r.roleSession("role")
	for _, actor := range []event.Actor{testRelay, event.Service("dispatch"), event.Person("someone@example.com")} {
		_, err := r.caller(actor).submit(assignment(sid, "Fix the issue."))
		if err == nil {
			t.Fatalf("an assignment from %s was accepted; only %s may assign work", actor, testRoleOwner)
		}
		if code := refusalCode(t, err); code != legionacp.ErrForbidden {
			t.Fatalf("an assignment from %s was refused %s; want %s", actor, code, legionacp.ErrForbidden)
		}
	}
	r.noInput(sid, "a refused assignment")
	if _, err := r.caller(testRoleOwner).submit(assignment(sid, "Fix the issue.")); err != nil {
		t.Fatalf("the role owner's assignment was refused: %v", err)
	}
}

// TestTheRelayIsNeverTheRoleOwner: a gateway whose relay is also its assigning caller, and a driver
// whose relay is also its role owner, are refused, since a relayed message would then give
// assigned work.
func TestTheRelayIsNeverTheRoleOwner(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	if _, err := gateway.New(testwait.Context(t), r.log, gateway.Options{RelayActor: testRelay, AssignActor: testRelay}); err == nil {
		t.Fatal("a gateway whose relay is its assigning caller was accepted")
	}
	var cfg Config
	r.start("relay-owner", func(c *Config) { cfg = *c }, WithMessageTurns(MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner}))
	if _, err := New(cfg, WithMessageTurns(MessageTurns{Relay: testRelay, RoleOwner: testRelay})); err == nil {
		t.Fatal("a driver whose relay is its role owner was accepted")
	}
	if _, err := New(cfg, WithMessageTurns(MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner})); err != nil {
		t.Fatalf("a driver with a relay and another role owner was refused: %v", err)
	}
	if _, err := gateway.New(testwait.Context(t), r.log, gateway.Options{RelayActor: testRelay, AssignActor: testRoleOwner}); err != nil {
		t.Fatalf("a gateway with a relay and another assigning caller was refused: %v", err)
	}
}

// TestOwnPostsStartNoTurn: a post that the session itself sent comes back through the relay, acting
// for the session or as an Envoy message from it; the gateway refuses it as the session's own, and
// nothing commits.
func TestOwnPostsStartNoTurn(t *testing.T) {
	t.Parallel()
	r := newRig(t, rigOptions{})
	sid := r.roleSession("role")
	actingFor := message(sid, listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "d-own", Route: listenerwire.AnswerEnvoySend, Origin: "ses-own"}, 0, "My own post.")
	if err := actingFor.Meta.Set(legionacp.KeyActingFor, event.SessionActor(sid).String()); err != nil {
		t.Fatal(err)
	}
	_, err := r.caller(testRelay).submit(actingFor)
	if err == nil {
		t.Fatal("the session's own post, relayed back, was accepted as input")
	}
	if code := refusalCode(t, err); code != legionacp.ErrOwnInput {
		t.Fatalf("the session's own post was refused %s; want %s", code, legionacp.ErrOwnInput)
	}
	fromItself := message(sid, listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "d-own-send", Route: listenerwire.AnswerEnvoySend, Origin: sid.String()}, 0, "My own Envoy message.")
	_, err = r.caller(testRelay).submit(fromItself)
	if err == nil {
		t.Fatal("the session's own Envoy message, relayed back, was accepted as input")
	}
	if code := refusalCode(t, err); code != legionacp.ErrOwnInput {
		t.Fatalf("the session's own Envoy message was refused %s; want %s", code, legionacp.ErrOwnInput)
	}
	r.noInput(sid, "the session's own post")
}

// TestKeyedRepliesNeedAWriter: a driver reports keyed replies, the fact that a harness advertises as
// answer_key/v1, only with a relay, a role owner and a reply writer, and a running driver reports
// the fact of its own message turns.
func TestKeyedRepliesNeedAWriter(t *testing.T) {
	t.Parallel()
	writer := DispatchReplies{Client: answerreply.Client{BaseURL: "https://dispatch.example"}, Credentials: &sessionCredentials{}}
	for _, tc := range []struct {
		name  string
		turns MessageTurns
		want  bool
	}{
		{"no relay", MessageTurns{RoleOwner: testRoleOwner, Replies: writer}, false},
		{"no role owner", MessageTurns{Relay: testRelay, Replies: writer}, false},
		{"no reply writer", MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner}, false},
		{"all three", MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner, Replies: writer}, true},
	} {
		if got := tc.turns.KeyedReplies(); got != tc.want {
			t.Errorf("%s: keyed replies %t; want %t", tc.name, got, tc.want)
		}
	}
	r := newRig(t, rigOptions{})
	d, _ := r.start("keyed", nil, WithMessageTurns(MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner, Replies: writer}))
	if !d.KeyedReplies() {
		t.Fatal("a running driver with a relay, a role owner and a reply writer reports no keyed replies")
	}
}
