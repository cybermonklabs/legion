package driver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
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

// The relay and the role owner that a harness of migrated Legion roles names: Envoy's program
// beside the harness, and the Legion binding that owns the role sessions.
var (
	testRelay     = event.Service("envoy")
	testRoleOwner = event.Service("legion-harness")
)

// The variables that point TestMessageTurnRepliesAtTheOrigin at a real Dispatch instead of its
// recording one: the base URL, a file that holds the recipient's bearer, the answer origin as JSON
// ({"recipient","delivery","route","origin"}), and the delivery attempt (1 when unset).
const (
	envDispatchURL   = "LEGION_MESSAGE_TURN_DISPATCH_URL"
	envDispatchToken = "LEGION_MESSAGE_TURN_DISPATCH_TOKEN_FILE"
	envAnswerOrigin  = "LEGION_MESSAGE_TURN_ANSWER_ORIGIN"
	envAnswerAttempt = "LEGION_MESSAGE_TURN_ANSWER_ATTEMPT"
)

// gatewayClient calls an in-process gateway over its stdio transport, as Envoy's relay or the
// Legion binding calls the gateway beside the harness.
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

// caller serves a gateway on r's log whose caller is actor, with the relay and the role owner of
// a harness of migrated roles.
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

// submit sends p through legionacp.MethodSubmit and answers the gateway's result or refusal.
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

// message is the submit of text from origin's delivery at attempt, as the relay sends it.
func message(sid uuid.UUID, origin listenerwire.AnswerOrigin, attempt int, text string) legionacp.SubmitParams {
	return legionacp.SubmitParams{
		SessionID: sid.String(), Prompt: []acp.ContentBlock{acp.TextBlock(text)},
		Source: string(event.AnswerSource(origin.Route)), AnswerOrigin: &origin, AnswerAttempt: attempt,
	}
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

// roleSession is a session that the role owner created, as the Legion binding creates a migrated
// role's session.
func (r *rig) roleSession(agent string) uuid.UUID {
	r.t.Helper()
	sid, err := r.log.Create(testwait.Context(r.t), testRoleOwner, sessionlog.SessionSpec{Agent: agent})
	if err != nil {
		r.t.Fatal(err)
	}
	return sid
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

// replyPost is one reply the driver sent to Dispatch, with Dispatch's answer.
type replyPost struct {
	path     string
	body     answerreply.Body
	raw      string
	status   int
	replayed bool
	err      error
}

// recordingTransport keeps every request the reply writer sends, and Dispatch's answer to it.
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
		post.status, post.replayed = resp.StatusCode, resp.Header.Get(answerreply.ReplayedHeader) != ""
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

// fakeDispatch answers keyed replies as Dispatch's reply routes do: it recomputes the key from
// answer_recipient, answer_delivery and the route and origin that the path names, refuses a
// mismatch, and answers a repeated key with the first post and Dispatch-Answer-Replayed.
func fakeDispatch(t *testing.T, token string) *httptest.Server {
	var mu sync.Mutex
	posted := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost || req.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, `{"code":"REPLY_FORBIDDEN"}`, http.StatusForbidden)
			return
		}
		rest, ok := strings.CutPrefix(req.URL.Path, "/api/v1/")
		kind, rest, _ := strings.Cut(rest, "/")
		origin, tail, _ := strings.Cut(rest, "/")
		route := map[string]string{"messages": listenerwire.AnswerMessageReply, "comments": listenerwire.AnswerCommentReply}[kind]
		var body answerreply.Body
		if !ok || tail != "reply" || route == "" || json.NewDecoder(req.Body).Decode(&body) != nil || body.Attempt < 1 {
			http.Error(w, `{"code":"INVALID"}`, http.StatusBadRequest)
			return
		}
		if body.AnswerKey != listenerwire.AnswerKey(body.AnswerRecipient, body.AnswerDelivery, route, origin) {
			http.Error(w, `{"code":"ANSWER_KEY_MISMATCH"}`, http.StatusUnprocessableEntity)
			return
		}
		mu.Lock()
		id, replay := posted[body.AnswerKey]
		if !replay {
			id = "post-" + strconv.Itoa(len(posted)+1)
			posted[body.AnswerKey] = id
		}
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if replay {
			w.Header().Set(answerreply.ReplayedHeader, "?1")
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusCreated)
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"id": id})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// bearerCredential presents a bearer token. It is the recording fake's credential until the
// fake checks a DPoP presentation.
type bearerCredential string

func (b bearerCredential) Transport(base http.RoundTripper) http.RoundTripper {
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		req = req.Clone(req.Context())
		req.Header.Set("Authorization", "Bearer "+string(b))
		return base.RoundTrip(req)
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// sessionCredential gives every session the same credential.
type sessionCredential struct{ cred answerreply.Credential }

func (s sessionCredential) DispatchCredential(context.Context, uuid.UUID) (answerreply.Credential, error) {
	return s.cred, nil
}

// replyTarget is the Dispatch that the entry-point test replies to: a real one when the
// LEGION_MESSAGE_TURN_* variables name it, else a recording fake.
func replyTarget(t *testing.T) (base string, cred answerreply.Credential, origin listenerwire.AnswerOrigin, attempt int, real bool) {
	t.Helper()
	attempt = 1
	if url := os.Getenv(envDispatchURL); url != "" {
		if err := json.Unmarshal([]byte(os.Getenv(envAnswerOrigin)), &origin); err != nil || !origin.Valid() {
			t.Fatalf("%s=%q is not a valid answer origin: %v", envAnswerOrigin, os.Getenv(envAnswerOrigin), err)
		}
		if text := os.Getenv(envAnswerAttempt); text != "" {
			n, err := strconv.Atoi(text)
			if err != nil || n < 1 {
				t.Fatalf("%s=%q is not a delivery attempt", envAnswerAttempt, text)
			}
			attempt = n
		}
		file := os.Getenv(envDispatchToken)
		if file == "" {
			t.Fatalf("%s needs %s", envDispatchURL, envDispatchToken)
		}
		token, err := os.ReadFile(file)
		if err != nil || strings.TrimSpace(string(token)) == "" {
			t.Fatalf("read the Dispatch token file %s: %v", file, err)
		}
		return url, bearerCredential(strings.TrimSpace(string(token))), origin, attempt, true
	}
	const token = "recipient-token"
	origin = listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "delivery-1", Route: listenerwire.AnswerMessageReply, Origin: "msg-1"}
	return fakeDispatch(t, token).URL, bearerCredential(token), origin, attempt, false
}

// TestMessageTurnRepliesAtTheOrigin is the successor's entry point: the relay submits a Dispatch
// message with its answer origin, the role session's message turn replies, and the reply reaches
// Dispatch at the origin with the original recipient's answer key. The turn calls reply twice,
// as a retry after a reply whose outcome was in doubt, and Dispatch keeps one answer. The same
// delivery, sent again, is the same input and starts no second turn.
func TestMessageTurnRepliesAtTheOrigin(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("role", "You answer the messages you get.")
	base, cred, origin, attempt, real := replyTarget(t)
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
	replies := DispatchReplies{Client: answerreply.Client{BaseURL: base, HTTP: &http.Client{Transport: transport, Timeout: 30 * time.Second}},
		Credentials: sessionCredential{cred}}
	d, _ := r.start("message-turns", nil, WithMessageTurns(MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner, Replies: replies}))
	sid := r.roleSession("role")
	relay := r.caller(testRelay)

	first, err := relay.submit(message(sid, origin, attempt, "Please look at this and answer."))
	if err != nil {
		t.Fatalf("the relay's message with its answer origin was refused: %v", err)
	}
	ended := decode[event.TurnEnded](t, r.await(sid, "the message turn to end", turnEnded(1)))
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
	wantPath := "/api/v1/messages/" + origin.Origin + "/reply"
	if origin.Route == listenerwire.AnswerCommentReply {
		wantPath = "/api/v1/comments/" + origin.Origin + "/reply"
	}
	if len(posts) != 2 {
		t.Fatalf("the driver sent %d replies; want the reply and its retry", len(posts))
	}
	for i, p := range posts {
		if !strings.HasSuffix(p.path, wantPath) || p.body.AnswerKey != origin.Key() || p.body.AnswerRecipient != origin.Recipient ||
			p.body.AnswerDelivery != origin.Delivery || p.body.Attempt != attempt || p.body.Body != answer {
			t.Fatalf("reply %d went to %s with %+v; want %s with key %s of recipient %s and delivery %s at attempt %d",
				i+1, p.path, p.body, wantPath, origin.Key(), origin.Recipient, origin.Delivery, attempt)
		}
	}
	if (!real && posts[0].status != http.StatusCreated) || (posts[0].status != http.StatusCreated && !posts[0].replayed) {
		t.Fatalf("Dispatch answered the first reply %d replayed=%t; want 201", posts[0].status, posts[0].replayed)
	}
	if posts[1].status != http.StatusOK || !posts[1].replayed {
		t.Fatalf("Dispatch answered the retry %d replayed=%t; want 200 with %s", posts[1].status, posts[1].replayed, answerreply.ReplayedHeader)
	}

	again, err := relay.submit(message(sid, origin, attempt+1, "Please look at this and answer."))
	if err != nil || !again.Dup || again.Seq != first.Seq {
		t.Fatalf("the same delivery sent again answered %+v (%v); want a repeat of seq %d", again, err, first.Seq)
	}
	r.awaitRelease(sid)
	if n, turns := len(r.inputs(sid, event.AnswerDeliveryID(origin))), len(r.turnsStarted(sid)); n != 1 || turns != 1 {
		t.Fatalf("the delivery is %d inputs and %d turns; want one of each", n, turns)
	}
	if _, open := d.OpenTurn(sid); open {
		t.Fatal("OpenTurn reports an open turn after the message turn ended")
	}
}

// TestOnlyTheRelayAttachesAReplyGrant: a reply grant from any caller but the relay is refused
// before anything commits, so no other caller can point a message turn's reply anywhere.
func TestOnlyTheRelayAttachesAReplyGrant(t *testing.T) {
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
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindInput {
			t.Fatalf("a refused reply grant committed input %+v", decode[event.Input](t, ev))
		}
	}
	if _, err := r.caller(testRelay).submit(message(sid, origin, 1, "Reply at the origin.")); err != nil {
		t.Fatalf("the relay's own reply grant was refused: %v", err)
	}
}

// observer records every request that reaches it: what a call would send outside the driver.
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

// outboundTools are two compiled-in tools that each reach the observer: set_status changes
// something and declares no read, lookup declares its calls reads.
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
	var refused, ran bool
	for _, ev := range r.events(sid) {
		if ev.Kind != event.KindToolResult {
			continue
		}
		res := decode[event.ToolResult](t, ev)
		text := resultText(res.Result)
		switch {
		case strings.HasSuffix(res.CallID, "status_1"):
			refused = res.Result.IsError && strings.Contains(text, "A message is not a work assignment")
		case strings.HasSuffix(res.CallID, "lookup_1"):
			ran = !res.Result.IsError
		}
	}
	if o.saw("/status-change") {
		t.Fatalf("the message turn's set_status reached the observer: %q", o.seen())
	}
	if !refused {
		t.Fatal("the message turn's set_status was not refused as a message's work")
	}
	if !ran || !o.saw("/lookup") {
		t.Fatalf("the message turn's declared read did not run: %q", o.seen())
	}
	assign := r.caller(testRoleOwner)
	if _, err := assign.submit(legionacp.SubmitParams{SessionID: sid.String(), Source: string(event.SourceAssignment),
		Prompt: []acp.ContentBlock{acp.TextBlock("Fix the issue.")}}); err != nil {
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

// TestAMessageDoesNotNarrowAnAssignedTurn: a message that joins the inputs of an assigned turn
// leaves the turn assigned, with no grant, so its work runs.
func TestAMessageDoesNotNarrowAnAssignedTurn(t *testing.T) {
	r := newRig(t, rigOptions{})
	r.agent("role", "You do the work you are given.")
	o := newObserver(t)
	r.model.script = func(_ context.Context, req request) (agentloop.CallResult, error) {
		if len(req.results()) == 0 {
			return calls(toolCall{"status_1", "set_status", `{"note":"assigned work"}`}), nil
		}
		return say("done"), nil
	}
	sid := r.roleSession("role")
	assigned, err := r.caller(testRoleOwner).submit(legionacp.SubmitParams{SessionID: sid.String(), Source: string(event.SourceAssignment),
		Prompt: []acp.ContentBlock{acp.TextBlock("Fix the issue.")}})
	if err != nil {
		t.Fatal(err)
	}
	origin := listenerwire.AnswerOrigin{Recipient: "role:worker", Delivery: "d-join", Route: listenerwire.AnswerMessageReply, Origin: "m-join"}
	joined, err := r.caller(testRelay).submit(message(sid, origin, 1, "A question meanwhile."))
	if err != nil {
		t.Fatal(err)
	}
	r.start("message-turns", nil, WithTools(outboundTools(t, o)...),
		WithMessageTurns(MessageTurns{Relay: testRelay, RoleOwner: testRoleOwner}))
	r.await(sid, "the assigned turn to end", turnEnded(1))
	started := r.turnsStarted(sid)
	if len(started) == 0 || !containsSeq(started[0].InputSeqs, assigned.Seq) || !containsSeq(started[0].InputSeqs, joined.Seq) {
		t.Fatalf("turn_started %+v; want the first turn to hold the assignment at %d and the message at %d", started, assigned.Seq, joined.Seq)
	}
	if started[0].Kind != event.TurnAssigned || started[0].AnswerOrigin != nil {
		t.Fatalf("the turn that a message joined is %s with grant %+v; want assigned with none", started[0].Kind, started[0].AnswerOrigin)
	}
	if !o.saw("/status-change") {
		t.Fatalf("the assigned turn's work did not run after a message joined it: %q", o.seen())
	}
}

func containsSeq(seqs []int64, seq int64) bool {
	for _, s := range seqs {
		if s == seq {
			return true
		}
	}
	return false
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
	// go test runs in this package's directory; Bazel runs in the runfiles tree's root.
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
	r := newRig(t, rigOptions{})
	sid := r.roleSession("role")
	assignment := legionacp.SubmitParams{SessionID: sid.String(), Source: string(event.SourceAssignment),
		Prompt: []acp.ContentBlock{acp.TextBlock("Fix the issue.")}}
	for _, actor := range []event.Actor{testRelay, event.Service("dispatch"), event.Person("someone@example.com")} {
		_, err := r.caller(actor).submit(assignment)
		if err == nil {
			t.Fatalf("an assignment from %s was accepted; only %s may assign work", actor, testRoleOwner)
		}
		if code := refusalCode(t, err); code != legionacp.ErrForbidden {
			t.Fatalf("an assignment from %s was refused %s; want %s", actor, code, legionacp.ErrForbidden)
		}
	}
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindInput {
			t.Fatalf("a refused assignment committed input %+v", decode[event.Input](t, ev))
		}
	}
	if _, err := r.caller(testRoleOwner).submit(assignment); err != nil {
		t.Fatalf("the role owner's assignment was refused: %v", err)
	}
}

// TestOwnPostsStartNoTurn: an Envoy post that the session itself sent comes back through the
// relay acting for that session; the gateway refuses it as the session's own, and nothing commits.
func TestOwnPostsStartNoTurn(t *testing.T) {
	r := newRig(t, rigOptions{})
	sid := r.roleSession("role")
	origin := listenerwire.AnswerOrigin{Recipient: "role:reviewer", Delivery: "d-own", Route: listenerwire.AnswerEnvoySend, Origin: "ses-own"}
	p := message(sid, origin, 0, "My own post.")
	if err := p.Meta.Set(legionacp.KeyActingFor, event.SessionActor(sid).String()); err != nil {
		t.Fatal(err)
	}
	_, err := r.caller(testRelay).submit(p)
	if err == nil {
		t.Fatal("the session's own post, relayed back, was accepted as input")
	}
	if code := refusalCode(t, err); code != legionacp.ErrOwnInput {
		t.Fatalf("the session's own post was refused %s; want %s", code, legionacp.ErrOwnInput)
	}
	for _, ev := range r.events(sid) {
		if ev.Kind == event.KindInput {
			t.Fatalf("the session's own post committed input %+v", decode[event.Input](t, ev))
		}
	}
}
