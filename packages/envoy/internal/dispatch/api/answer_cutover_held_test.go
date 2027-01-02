package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/internal/dispatch/legionsession"
	"github.com/sjawhar/envoy/listenerwire"
)

const cutoverLimit = 12 * time.Second
const cutoverTraceHeader = "X-Fixture-C18-Request"

var errCutoverFixtureRelease = errors.New("fixture release evidence is unreadable")

type cutoverRequestContext struct{}

type cutoverWire struct {
	Attempt   int    `json:"attempt"`
	Body      string `json:"body"`
	Recipient string `json:"answer_recipient,omitempty"`
	Delivery  string `json:"answer_delivery,omitempty"`
	Key       string `json:"answer_key,omitempty"`
}

type cutoverObservation struct {
	wire cutoverWire
	path string
}

type cutoverGate struct {
	arrived chan struct{}
	release chan struct{}
	once    sync.Once
}

func newCutoverGate(t *testing.T) *cutoverGate {
	t.Helper()
	g := &cutoverGate{arrived: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(g.open)
	return g
}

func (g *cutoverGate) open() { g.once.Do(func() { close(g.release) }) }

func (g *cutoverGate) hold(ctx context.Context) {
	close(g.arrived)
	select {
	case <-g.release:
	case <-ctx.Done():
	}
}

type cutoverCall struct {
	ingress  chan cutoverObservation
	verified chan answerstore.Binding
	result   chan cutoverResult
	before   *cutoverGate
	grant    *cutoverGate
}

type cutoverResult struct {
	status int
	replay string
	data   []byte
	err    error
}

type cutoverTracer struct {
	calls sync.Map
}

func (tr *cutoverTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	call, _ := ctx.Value(cutoverRequestContext{}).(*cutoverCall)
	if call == nil {
		return ctx
	}
	if call.grant != nil && strings.HasPrefix(data.SQL, "select route,origin from answer_grants") {
		call.grant.hold(ctx)
	}
	if strings.HasPrefix(data.SQL, "select session from answer_runtime_bindings") && len(data.Args) == 4 && ctx.Err() == nil {
		select {
		case call.verified <- answerstore.Binding{Session: fmt.Sprint(data.Args[2]), Principal: fmt.Sprint(data.Args[3])}:
		default:
		}
	}
	return ctx
}

func (*cutoverTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr *cutoverTracer) handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tracked, ok := tr.calls.Load(r.Header.Get(cutoverTraceHeader))
		if !ok {
			next.ServeHTTP(w, r)
			return
		}
		call := tracked.(*cutoverCall)
		data, err := io.ReadAll(r.Body)
		var wire cutoverWire
		if err != nil || json.Unmarshal(data, &wire) != nil {
			http.Error(w, "fixture could not read callback", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(data))
		call.ingress <- cutoverObservation{wire: wire, path: r.URL.Path}
		if call.before != nil {
			call.before.hold(r.Context())
		}
		if r.Header.Get("X-Fixture-C18-Lose-Response") == "1" {
			next.ServeHTTP(httptest.NewRecorder(), r)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), cutoverRequestContext{}, call)))
	})
}

type cutoverWriter struct {
	caller  *brokerCaller
	binding answerstore.Binding
	secret  string
}

type cutoverRig struct {
	answerHTTPRig
	trace          *cutoverTracer
	issue          string
	previous, next cutoverWriter
	stopped        *sync.Map
	sent           <-chan listenerwire.SendRequest
}

func newHeldAnswerCutoverRig(t *testing.T) cutoverRig {
	t.Helper()
	host := httptest.NewUnstartedServer(nil)
	tracer := &cutoverTracer{}
	registrations := &sync.Map{}
	stopped := &sync.Map{}
	sent := make(chan listenerwire.SendRequest, 8)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Query().Get("view") == listenerwire.StoppedAnswerRegistrationView {
			if registered, ok := stopped.Load(r.URL.Path); ok {
				_ = json.NewEncoder(w).Encode(registered)
				return
			}
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			var req listenerwire.SendRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sent <- req
			_ = json.NewEncoder(w).Encode(map[string]any{"event_id": uuid.NewString(), "recipient": req.TargetSession, "state": "stopped"})
			return
		}
		if r.Method == http.MethodGet && r.URL.Query().Get("view") == listenerwire.LiveMoveRegistrationView {
			session, registry := strings.CutPrefix(r.URL.Path, "/v1/registry/")
			if principal, ok := registrations.Load(session); registry && ok {
				_ = json.NewEncoder(w).Encode(listenerwire.LiveMoveRegistration{SessionID: session, RegistrationPrincipal: principal.(string)})
				return
			}
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(listener.Close)
	broker := newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL, tracer: tracer}, func(options *ciphertoken.Options) {
		options.Origins = []string{"http://" + host.Listener.Addr().String()}
	})
	host.Config.Handler = tracer.handler(broker.handler)
	host.Start()
	t.Cleanup(host.Close)
	rig := cutoverRig{answerHTTPRig: answerHTTPRig{broker, host}, trace: tracer, stopped: stopped, sent: sent}
	rig.issue = createInteractionIssue(t, rig.handler, "MCP", "Held answer transfer", "A private Dispatch answer fixture.").Key
	rig.previous.secret = "cutover-engine-fixture"
	rig.next.secret = "cutover-harness-fixture"
	rig.previous.caller, rig.previous.binding = rig.brokerage(t, uuid.NewString(), "alice", rig.previous.secret)
	rig.next.caller, rig.next.binding = rig.brokerage(t, uuid.NewString(), "bob", rig.next.secret)
	if rig.previous.binding.Session == rig.next.binding.Session || rig.previous.binding.Principal == rig.next.binding.Principal {
		t.Fatal("fixture writers share a session or login")
	}
	registrations.Store(rig.next.binding.Session, rig.next.binding.Principal)
	return rig
}

func cutoverExpectedKey(g answerstore.Grant) string {
	encoded, _ := json.Marshal([]string{"answer/v1", g.Recipient, g.Delivery, g.Route, g.Origin})
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:16])
}

func (rig cutoverRig) origin(t *testing.T, keyed, successor bool) answerstore.Grant {
	t.Helper()
	message := createIssueMessage(t, rig.handler, rig.issue, map[string]any{
		"body": "Which runtime answers this message?", "target": "role:contract8-fixture", "delivery": "steer",
	}, "alice")
	g := answerstore.Grant{Route: listenerwire.AnswerMessageReply, Origin: message.ID}
	rig.transaction(t, func(ctx context.Context, tx pgx.Tx) {
		if err := tx.QueryRow(ctx, `select target,dedupe_id from delivery_intents
			where post_kind='message' and post_id=$1 and attempt=1`, message.ID).Scan(&g.Recipient, &g.Delivery); err != nil {
			t.Fatal(err)
		}
		if g.Recipient != "role:contract8-fixture" || g.Delivery == "" {
			t.Fatalf("original recipient/delivery absent: %+v", g)
		}
		mcpSQL(t, tx, `update message_deliveries set session_id=$2,state='sent'
			where message_id=$1 and attempt=1`, g.Origin, rig.previous.binding.Session)
		mcpSQL(t, tx, `update delivery_intents set state='sent', attempt_count=1, answer_eligible=false
			where post_kind='message' and post_id=$1 and attempt=1`, g.Origin)
		if keyed {
			if err := answerstore.Issue(ctx, tx, g, rig.previous.binding); err != nil {
				t.Fatal(err)
			}
			if err := answerstore.RecordOriginal(ctx, tx, g, rig.previous.binding); err != nil {
				t.Fatal(err)
			}
			if err := answerstore.RecordAttempt(ctx, tx, g, g.Recipient, 1); err != nil {
				t.Fatal(err)
			}
		}
		if successor {
			mcpSQL(t, tx, `insert into message_deliveries(message_id,attempt,delivery,session_id,state)
				values($1,2,'steer',$2,'pending')`, g.Origin, rig.next.binding.Session)
			mcpSQL(t, tx, `insert into delivery_intents(post_kind,post_id,target,attempt,addressee,reason,delivery,dedupe_id,answer_eligible,next_attempt_at)
				values('message',$1,$2,2,$3,'direct','steer',$4,true,'infinity')`, g.Origin, g.Recipient, rig.next.binding.Session, g.Delivery)
		}
	})
	return g
}

func (rig cutoverRig) start(t *testing.T, ctx context.Context, g answerstore.Grant, writer cutoverWriter, attempt int, keyed bool, body string, before, grant *cutoverGate, loseResponse ...bool) *cutoverCall {
	t.Helper()
	path := "/api/v1/messages/" + g.Origin + "/reply"
	if writer.binding == rig.next.binding {
		path = "/api/v2/messages/" + g.Origin + "/replies"
	}
	wire := cutoverWire{Attempt: attempt, Body: body}
	if keyed {
		wire.Recipient, wire.Delivery, wire.Key = g.Recipient, g.Delivery, listenerwire.AnswerKey(g.Recipient, g.Delivery, g.Route, g.Origin)
	}
	encoded, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	if writer.binding == rig.next.binding && keyed {
		target, authorizedAttempt, err := answerstore.LatestAttempt(ctx, rig.database.Pool, g, writer.binding)
		if err != nil || authorizedAttempt != attempt || target != g.Recipient {
			t.Fatalf("harness reply attempt = %d for %q, want %d for %q (%v)", authorizedAttempt, target, attempt, g.Recipient, err)
		}
		args, err := json.Marshal(mcpAnswerArgs{
			Body: body, AnswerKey: wire.Key, Recipient: g.Recipient, Delivery: g.Delivery, Route: g.Route, Origin: g.Origin,
		})
		if err != nil {
			t.Fatal(err)
		}
		call, err := rig.served.mcpReplyCall(mcpCaller{answerAttempt: authorizedAttempt, answerTarget: target}, args)
		if err != nil || call.method != http.MethodPost || !call.writes || call.path != path {
			t.Fatalf("Dispatch reply tool did not produce the v2 callback: %v", err)
		}
		encoded = call.body
	}
	u := rig.host.URL + path
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = writer.caller.caller.Signed(t, http.MethodPost, u, writer.secret).Header
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if len(loseResponse) != 0 && loseResponse[0] {
		req.Header.Set("X-Fixture-C18-Lose-Response", "1")
	}
	id := uuid.NewString()
	req.Header.Set(cutoverTraceHeader, id)
	call := &cutoverCall{ingress: make(chan cutoverObservation, 1), verified: make(chan answerstore.Binding, 1), result: make(chan cutoverResult, 1), before: before, grant: grant}
	rig.trace.calls.Store(id, call)
	t.Cleanup(func() { rig.trace.calls.Delete(id) })
	go func() {
		response, err := rig.host.Client().Do(req)
		if err != nil {
			call.result <- cutoverResult{err: err}
			return
		}
		defer response.Body.Close()
		data, err := io.ReadAll(response.Body)
		call.result <- cutoverResult{status: response.StatusCode, replay: response.Header.Get(answerReplayedHeader), data: data, err: err}
	}()
	return call
}

func awaitCutover[T any](t *testing.T, ctx context.Context, event <-chan T, label string) T {
	t.Helper()
	select {
	case value := <-event:
		return value
	case <-ctx.Done():
		t.Fatalf("%s: %v", label, ctx.Err())
		var zero T
		return zero
	}
}

func cutoverPost(t *testing.T, result cutoverResult, want int, body string, who cutoverWriter) string {
	t.Helper()
	if result.err != nil || result.status != want {
		t.Fatalf("reply status = %d, want %d: %s (%v)", result.status, want, result.data, result.err)
	}
	var post struct {
		ID     string `json:"id"`
		Body   string `json:"body"`
		Author struct {
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Proven bool   `json:"proven"`
		} `json:"author"`
	}
	if err := json.Unmarshal(result.data, &post); err != nil || post.ID == "" || post.Body != body ||
		post.Author.ID != who.binding.Session || post.Author.Kind != "session" || !post.Author.Proven {
		t.Fatalf("reply does not name the committed writer and body: %s (%v)", result.data, err)
	}
	if (want == http.StatusOK) != (result.replay == "?1") {
		t.Fatalf("%s = %q for HTTP %d", answerReplayedHeader, result.replay, want)
	}
	return post.ID
}

func (rig cutoverRig) posts(t *testing.T, g answerstore.Grant) int {
	t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from messages where in_reply_to=$1`, g.Origin).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func (rig cutoverRig) reservation(t *testing.T, g answerstore.Grant, post string) {
	t.Helper()
	var key, id, route, origin string
	err := rig.database.Pool.QueryRow(t.Context(), `select key,post_id::text,route,origin from answer_post_keys
		where recipient=$1 and delivery=$2`, g.Recipient, g.Delivery).Scan(&key, &id, &route, &origin)
	if err != nil || key != cutoverExpectedKey(g) || id != post || route != g.Route || origin != g.Origin {
		t.Fatalf("reservation does not bind the exact stored reply: %s %s %s %s (%v)", key, id, route, origin, err)
	}
}

func (rig cutoverRig) transferred(t *testing.T, g answerstore.Grant, want bool) {
	t.Helper()
	var bound, attempt bool
	err := rig.database.Pool.QueryRow(t.Context(), `select exists(select 1 from answer_runtime_bindings
		where recipient=$1 and delivery=$2 and session=$3 and principal=$4 and revoked_at is null),
		exists(select 1 from answer_delivery_attempts where recipient=$1 and delivery=$2 and route=$5 and origin=$6 and target=$1 and attempt=2)`,
		g.Recipient, g.Delivery, rig.next.binding.Session, rig.next.binding.Principal, g.Route, g.Origin).Scan(&bound, &attempt)
	if err != nil || bound != want || attempt != want {
		t.Fatalf("transfer record: binding=%v attempt=%v want both %v (%v)", bound, attempt, want, err)
	}
}

type cutoverFixtureEvidence struct {
	previous, next answerstore.Binding
	target         string
	probe          answerReservationProbe
	engineErr      error
	probeErr       error
	drain          func(context.Context, string, int) (unkeyedAnswerSettlement, error)
}

func (e cutoverFixtureEvidence) VerifyOhMyPiKeyedRelease(_ context.Context, _ answerstore.Grant, who answerstore.Binding) error {
	if who != e.previous {
		return answerstore.ErrForbidden
	}
	return e.engineErr
}

func (e cutoverFixtureEvidence) VerifyHarnessKeyedRelease(_ context.Context, _ answerstore.Grant, who answerstore.Binding) error {
	if who != e.next {
		return answerstore.ErrForbidden
	}
	return nil
}

func (e cutoverFixtureEvidence) DispatchTargets(context.Context, answerstore.Grant) ([]string, error) {
	return []string{e.target}, nil
}

func (e cutoverFixtureEvidence) ProbeAnswerReservation(_ context.Context, target string) (answerReservationProbe, error) {
	if target != e.target {
		return answerReservationProbe{}, errors.New("fixture target differs")
	}
	return e.probe, e.probeErr
}

func (e cutoverFixtureEvidence) DrainUnkeyedAnswer(ctx context.Context, _ answerstore.Grant, session string, attempt int) (unkeyedAnswerSettlement, error) {
	return e.drain(ctx, session, attempt)
}

func (rig cutoverRig) evidence(t *testing.T, ctx context.Context) cutoverFixtureEvidence {
	t.Helper()
	probe := rig.origin(t, true, false)
	first := awaitCutover(t, ctx, rig.start(t, ctx, probe, rig.previous, 1, true, "probe original", nil, nil).result, "probe first reply")
	second := awaitCutover(t, ctx, rig.start(t, ctx, probe, rig.previous, 1, true, "probe replay", nil, nil).result, "probe replayed reply")
	id := cutoverPost(t, first, http.StatusCreated, "probe original", rig.previous)
	replayed := cutoverPost(t, second, http.StatusOK, "probe original", rig.previous)
	rig.reservation(t, probe, id)
	return cutoverFixtureEvidence{
		previous: rig.previous.binding, next: rig.next.binding, target: rig.host.URL,
		probe: answerReservationProbe{CreatedStatus: first.status, ReplayStatus: second.status, CreatedPost: id, ReplayedPost: replayed, ReplayHeader: second.replay, StoredReplies: rig.posts(t, probe)},
	}
}

func (rig cutoverRig) move(ctx context.Context, g answerstore.Grant, evidence cutoverFixtureEvidence) <-chan error {
	done := make(chan error, 1)
	go func() { done <- rig.served.transferAnswerDelivery(ctx, g, rig.previous.binding, rig.next.binding, 2, evidence) }()
	return done
}

func (rig cutoverRig) lateWrite(t *testing.T, engineHeld bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), cutoverLimit)
	defer cancel()
	evidence := rig.evidence(t, ctx)
	g := rig.origin(t, true, true)
	draining := make(chan struct{})
	evidence.drain = func(ctx context.Context, _ string, _ int) (unkeyedAnswerSettlement, error) {
		close(draining)
		<-ctx.Done()
		return unkeyedAnswerSettlement{}, ctx.Err()
	}
	commitTransfer := func() {
		t.Helper()
		select {
		case err := <-rig.move(ctx, g, evidence):
			if err != nil {
				t.Fatalf("transfer refused: %v", err)
			}
		case <-draining:
			rig.transferred(t, g, false)
			t.Fatal("transfer did not commit while the keyed engine request was held: a keyed attempt entered the drain")
		case <-ctx.Done():
			t.Fatalf("transfer did not commit while the keyed request was held: %v", ctx.Err())
		}
		rig.transferred(t, g, true)
	}
	winner, loser := rig.previous, rig.next
	winnerAttempt, loserAttempt := 1, 2
	if engineHeld {
		winner, loser = loser, winner
		winnerAttempt, loserAttempt = loserAttempt, winnerAttempt
	} else {
		commitTransfer()
	}
	gate := newCutoverGate(t)
	defer gate.open()
	held := rig.start(t, ctx, g, loser, loserAttempt, true, "held writer must replay", nil, gate)
	awaitCutover(t, ctx, gate.arrived, "authenticated reply did not reach its pre-lock grant read")
	if engineHeld {
		rig.transferred(t, g, false)
		commitTransfer()
	}
	contender := rig.start(t, ctx, g, winner, winnerAttempt, true, "first committed answer", nil, nil)
	first := awaitCutover(t, ctx, contender.result, "other writer did not finish while held post waited")
	rig.transferred(t, g, true)
	select {
	case result := <-held.result:
		t.Fatalf("held reply returned before release: %d %s (%v)", result.status, result.data, result.err)
	default:
	}
	if first.status == http.StatusCreated && rig.posts(t, g) != 1 {
		t.Fatal("other writer's reply was not committed while the keyed reply was held")
	}
	gate.open()
	second := awaitCutover(t, ctx, held.result, "held writer never returned after release")
	if first.status == http.StatusForbidden && bytes.Contains(first.data, []byte("REPLY_FORBIDDEN")) {
		if got := rig.posts(t, g); got != 1 {
			t.Fatalf("keyless refusal changed stored posts: %d", got)
		}
	}
	for _, checked := range []struct {
		call    *cutoverCall
		who     cutoverWriter
		attempt int
	}{{contender, winner, winnerAttempt}, {held, loser, loserAttempt}} {
		obs := awaitCutover(t, ctx, checked.call.ingress, "fewer than two ingress requests")
		path := "/api/v1/messages/" + g.Origin + "/reply"
		if checked.who.binding == rig.next.binding {
			path = "/api/v2/messages/" + g.Origin + "/replies"
		}
		if obs.path != path {
			t.Fatalf("reply route = %s, want %s", obs.path, path)
		}
		if obs.wire.Key != cutoverExpectedKey(g) || obs.wire.Recipient != g.Recipient || obs.wire.Delivery != g.Delivery || obs.wire.Attempt != checked.attempt {
			t.Fatalf("both requests must carry the recorded recipient-derived key: path=%s request=%+v statuses=%d/%d", obs.path, obs.wire, first.status, second.status)
		}
		select {
		case actual := <-checked.call.verified:
			if actual != checked.who.binding {
				t.Fatalf("reply used a different authenticated binding: %+v", actual)
			}
		default:
			t.Fatal("fewer than two authenticated reply requests reached the binding check")
		}
	}
	if got := rig.posts(t, g); got != 1 {
		t.Fatalf("stored %d origin replies, want one", got)
	}
	id := cutoverPost(t, first, http.StatusCreated, "first committed answer", winner)
	if replay := cutoverPost(t, second, http.StatusOK, "first committed answer", winner); replay != id {
		t.Fatalf("held writer replayed %s, want %s", replay, id)
	}
	rig.reservation(t, g, id)
}

func (rig cutoverRig) legacyReply(t *testing.T, pending bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), cutoverLimit)
	defer cancel()
	evidence := rig.evidence(t, ctx)
	g := rig.origin(t, false, true)
	var gate *cutoverGate
	if pending {
		gate = newCutoverGate(t)
		defer gate.open()
	}
	legacy := rig.start(t, ctx, g, rig.previous, 1, false, "unkeyed prior answer", gate, nil)
	if gate != nil {
		awaitCutover(t, ctx, gate.arrived, "prior unkeyed reply is not in flight")
	}
	settled := make(chan unkeyedAnswerSettlement, 1)
	draining := make(chan struct{})
	evidence.drain = func(ctx context.Context, session string, attempt int) (unkeyedAnswerSettlement, error) {
		if session != rig.previous.binding.Session || attempt != 1 {
			return unkeyedAnswerSettlement{}, answerstore.ErrForbidden
		}
		close(draining)
		select {
		case outcome := <-settled:
			return outcome, nil
		case <-ctx.Done():
			return unkeyedAnswerSettlement{}, ctx.Err()
		}
	}
	var move <-chan error
	if pending {
		move = rig.move(ctx, g, evidence)
		select {
		case <-draining:
			rig.transferred(t, g, false)
			if rig.posts(t, g) != 0 {
				t.Fatal("unkeyed reply was stored before release")
			}
		case err := <-move:
			t.Fatalf("transfer finished while the unkeyed reply was held: %v", err)
		case <-ctx.Done():
			t.Fatal("transfer never reached the unkeyed drain")
		}
		gate.open()
	}
	first := awaitCutover(t, ctx, legacy.result, "real unkeyed v1 reply did not finish")
	obs := awaitCutover(t, ctx, legacy.ingress, "unkeyed writer did not reach Dispatch")
	if obs.wire.Key != "" || obs.wire.Recipient != "" || obs.wire.Delivery != "" || obs.wire.Attempt != 1 {
		t.Fatalf("legacy request carried an answer key or the wrong attempt: %+v", obs.wire)
	}
	id := cutoverPost(t, first, http.StatusCreated, "unkeyed prior answer", rig.previous)
	settled <- unkeyedAnswerSettlement{Binding: rig.previous.binding, Post: id}
	if !pending {
		move = rig.move(ctx, g, evidence)
	}
	if err := awaitCutover(t, ctx, move, "transfer after unkeyed drain"); err != nil {
		t.Fatalf("transfer refused the settled unkeyed reply: %v", err)
	}
	rig.transferred(t, g, true)
	rig.reservation(t, g, id)
	replay := rig.start(t, ctx, g, rig.next, 2, true, "must not replace prior answer", nil, nil)
	if got := cutoverPost(t, awaitCutover(t, ctx, replay.result, "unkeyed replay"), http.StatusOK, "unkeyed prior answer", rig.previous); got != id || rig.posts(t, g) != 1 {
		t.Fatal("successor did not replay the sole committed unkeyed answer")
	}
}

func (rig cutoverRig) refuseTransfer(t *testing.T, reason string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), cutoverLimit)
	defer cancel()
	evidence := rig.evidence(t, ctx)
	keyed := reason == "unreadable_engine_release" || reason == "unreadable_dispatch_target"
	g := rig.origin(t, keyed, true)
	var prior string
	if reason == "unbindable_blocks_transfer" {
		legacy := rig.start(t, ctx, g, rig.previous, 1, false, "original answer remains", nil, nil)
		prior = cutoverPost(t, awaitCutover(t, ctx, legacy.result, "unkeyed post"), http.StatusCreated, "original answer remains", rig.previous)
		mcpSQL(t, rig.database.Pool, `update messages set author=jsonb_set(author,'{proven}','false'::jsonb) where id=$1`, prior)
	}
	evidence.drain = func(context.Context, string, int) (unkeyedAnswerSettlement, error) {
		if reason == "unbindable_blocks_transfer" {
			return unkeyedAnswerSettlement{Binding: rig.previous.binding, Post: prior}, nil
		}
		return unkeyedAnswerSettlement{}, nil
	}
	var want string
	switch reason {
	case "unknown_unkeyed_outcome":
		want = "outcome of unkeyed attempt"
	case "unbindable_blocks_transfer":
		want = "bind the prior reply"
	case "recipient_not_established":
		want = "original recipient or runtime attempts are not established"
		mcpSQL(t, rig.database.Pool, `update delivery_intents set target='role:unrelated-fixture'
			where post_kind='message' and post_id=$1 and attempt=2`, g.Origin)
	case "unreadable_engine_release":
		want = "verify the Oh My Pi keyed release"
		evidence.engineErr = errCutoverFixtureRelease
	case "unreadable_dispatch_target":
		want = "probe the answer reservation"
		evidence.probeErr = errors.New("fixture Dispatch target unavailable")
	default:
		t.Fatalf("unknown seeded refusal %q", reason)
	}
	if err := awaitCutover(t, ctx, rig.move(ctx, g, evidence), "transfer refusal"); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("transfer refusal wanted %q, got %v", want, err)
	}
	rig.transferred(t, g, false)
	var priorOwner, priorPost string
	if err := rig.database.Pool.QueryRow(t.Context(), `select session_id,coalesce(reply_id::text,'') from message_deliveries
		where message_id=$1 and attempt=1`, g.Origin).Scan(&priorOwner, &priorPost); err != nil ||
		priorOwner != rig.previous.binding.Session || priorPost != prior {
		t.Fatalf("refusal changed original delivery: %s %s (%v)", priorOwner, priorPost, err)
	}
}

func (rig cutoverRig) unkeyedWriterRefused(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), cutoverLimit)
	defer cancel()
	g := rig.origin(t, true, true)
	evidence := rig.evidence(t, ctx)
	if err := awaitCutover(t, ctx, rig.move(ctx, g, evidence), "transfer before rejecting an unkeyed writer"); err != nil {
		t.Fatal(err)
	}
	for i, writer := range []cutoverWriter{rig.previous, rig.next} {
		call := rig.start(t, ctx, g, writer, i+1, false, "unkeyed reply to a protected delivery", nil, nil)
		result := awaitCutover(t, ctx, call.result, "unkeyed writer refusal")
		if result.err != nil || result.status != http.StatusForbidden || !bytes.Contains(result.data, []byte("REPLY_FORBIDDEN")) ||
			result.replay != "" || rig.posts(t, g) != 0 {
			t.Fatalf("unkeyed attempt %d did not refuse without a write: %d %s (%v)", i+1, result.status, result.data, result.err)
		}
	}
}

func TestAnswerCutover(t *testing.T) {
	t.Run("prior_binding", testPriorReplyBinder)
	rig := newHeldAnswerCutoverRig(t)
	t.Run("late_engine_write", func(t *testing.T) {
		t.Run("engine_held", func(t *testing.T) { rig.lateWrite(t, true) })
		t.Run("harness_held", func(t *testing.T) { rig.lateWrite(t, false) })
	})
	t.Run("unkeyed_reply_bound", func(t *testing.T) { rig.legacyReply(t, false) })
	t.Run("keyless_inflight", func(t *testing.T) { rig.legacyReply(t, true) })
	t.Run("unkeyed_writer_refused", rig.unkeyedWriterRefused)
	for _, name := range []string{"unknown_unkeyed_outcome", "unbindable_blocks_transfer", "recipient_not_established", "unreadable_engine_release", "unreadable_dispatch_target"} {
		t.Run(name, func(t *testing.T) { rig.refuseTransfer(t, name) })
	}
}

type cutoverHarnessSubmission struct {
	HarnessSessions
	session uuid.UUID
	inputs  []legionsession.Input
}

func (capture *cutoverHarnessSubmission) Submit(_ context.Context, session uuid.UUID, input legionsession.Input) (int64, bool, error) {
	capture.session = session
	capture.inputs = append(capture.inputs, input)
	return 1, false, nil
}

func (rig cutoverRig) deliveryGrant(t *testing.T, post listenerwire.DispatchPost, target string) answerstore.Grant {
	t.Helper()
	g := deliveryAnswerGrant(resolvedDelivery{post: post, route: target})
	rig.transaction(t, func(ctx context.Context, tx pgx.Tx) {
		if err := tx.QueryRow(ctx, `update delivery_intents
			set state='pending', attempt_count=0, answer_eligible=true, next_attempt_at='infinity'
			where post_kind=$1 and post_id=$2 and target=$3 and attempt=1 returning dedupe_id`,
			post.Kind, post.ID, target).Scan(&g.Delivery); err != nil {
			t.Fatal(err)
		}
		if post.Kind == listenerwire.DispatchPostMessage {
			mcpSQL(t, tx, `update message_deliveries set session_id='',state='pending' where message_id=$1 and attempt=1`, post.ID)
		} else {
			mcpSQL(t, tx, `update comment_deliveries set session_id=null,state='pending'
				where comment_id=$1 and target=$2 and attempt=1`, post.ID, target)
		}
	})
	return g
}

func (rig cutoverRig) publishStopped(t *testing.T, ctx context.Context, post listenerwire.DispatchPost, g answerstore.Grant, writer cutoverWriter) listenerwire.AnswerOrigin {
	t.Helper()
	role := routeRole(g.Recipient)
	rig.stopped.Store("/v1/roles/"+role, listenerwire.StoppedAnswerRegistration{
		SessionID: writer.binding.Session, Principal: writer.binding.Principal,
	})
	delivery := map[string]any{"attempt": 1, "mode": "steer"}
	if post.Kind == listenerwire.DispatchPostComment {
		delivery["comment_id"], delivery["target"] = post.ID, g.Recipient
	}
	event := map[string]any{"type": post.Kind + ".created", "payload": map[string]any{"id": post.ID, "body": "question"}}
	frame, err := json.Marshal(map[string]any{"event": event, "delivery": delivery})
	if err != nil {
		t.Fatal(err)
	}
	outcome := rig.served.sendResolvedDelivery(ctx, resolvedDelivery{
		target: ResolvedMention{
			Target: g.Recipient, Delivery: "steer", stoppedAnswer: true,
			redirect: &handoffRedirect[ResolvedMention]{keepForRole: role},
		},
		route: g.Recipient, post: post, body: "question", idempotencyKey: g.Delivery, attempt: 1,
		frame: frame, wanted: contracts.ExpectsReplyOptional,
	})
	if outcome.failure != "" || outcome.envelopeID == nil || outcome.reached != writer.binding.Session {
		t.Fatalf("stopped publisher outcome = %+v", outcome)
	}
	sent := awaitCutover(t, ctx, rig.sent, "the stopped writer's delivery")
	if sent.Source != "dispatch" || sent.Payload == nil || sent.TargetSession != writer.binding.Session ||
		sent.Role != "" || sent.IdempotencyKey != g.Delivery {
		t.Fatalf("listener send does not name the bound writer and delivery: %+v", sent)
	}
	var received struct {
		Event    json.RawMessage            `json:"event"`
		Delivery json.RawMessage            `json:"delivery"`
		Origin   listenerwire.AnswerOrigin  `json:"answer_origin"`
	}
	if err := json.Unmarshal([]byte(*sent.Payload), &received); err != nil {
		t.Fatal(err)
	}
	wantEvent, _ := json.Marshal(event)
	wantDelivery, _ := json.Marshal(delivery)
	if !bytes.Equal(received.Event, wantEvent) || !bytes.Equal(received.Delivery, wantDelivery) ||
		received.Origin != (listenerwire.AnswerOrigin{Recipient: g.Recipient, Delivery: g.Delivery, Route: g.Route, Origin: post.ID}) {
		t.Fatalf("listener payload does not preserve the event, delivery and original tuple: %s", *sent.Payload)
	}
	return received.Origin
}

func (rig cutoverRig) publishedReply(t *testing.T, g answerstore.Grant, origin listenerwire.AnswerOrigin, writer cutoverWriter, want int, text string) cutoverResult {
	t.Helper()
	kind := "messages"
	body := map[string]any{"attempt": 1, "body": text}
	if g.Route == listenerwire.AnswerCommentReply {
		kind = "comments"
		body["target"] = g.Recipient
	}
	if origin.Valid() {
		body["answer_recipient"], body["answer_delivery"], body["answer_key"] = origin.Recipient, origin.Delivery, origin.Key()
	}
	status, headers, data := rig.post(t, "/api/v1/"+kind+"/"+g.Origin+"/reply", body, writer.caller, writer.secret, false)
	if status != want || status == http.StatusForbidden && !bytes.Contains(data, []byte("REPLY_FORBIDDEN")) {
		t.Fatalf("writer %s sent %+v: HTTP %d %s, want %d", writer.binding, body, status, data, want)
	}
	return cutoverResult{status: status, replay: headers.Get(answerReplayedHeader), data: data}
}

func TestAnswerCutoverProductionDelivery(t *testing.T) {
	rig := newHeldAnswerCutoverRig(t)
	const first = "role:contract8-fixture"
	const second = "role:contract8-independent"
	t.Run("message", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), cutoverLimit)
		defer cancel()
		message := createIssueMessage(t, rig.handler, rig.issue, map[string]any{"body": "question", "target": first, "delivery": "steer"}, "alice")
		post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: message.ID}
		g := rig.deliveryGrant(t, post, first)
		origin := rig.publishStopped(t, ctx, post, g, rig.previous)
		t.Run("refusals", func(t *testing.T) {
			wrong := cutoverWriter{secret: "c18-same-session-wrong-login"}
			wrong.caller, wrong.binding = rig.brokerage(t, rig.previous.binding.Session, "bob", wrong.secret)
			rig.publishedReply(t, g, origin, wrong, http.StatusForbidden, "same session with another login")
			rig.publishedReply(t, g, origin, rig.next, http.StatusForbidden, "other session")
			rig.publishedReply(t, g, listenerwire.AnswerOrigin{}, rig.previous, http.StatusForbidden, "keyless writer")
			if rig.posts(t, g) != 0 {
				t.Fatal("a refused callback stored a reply")
			}
		})
		id := cutoverPost(t, rig.publishedReply(t, g, origin, rig.previous, http.StatusCreated, "answer"), http.StatusCreated, "answer", rig.previous)
		if replay := cutoverPost(t, rig.publishedReply(t, g, origin, rig.previous, http.StatusOK, "changed"), http.StatusOK, "answer", rig.previous); replay != id || rig.posts(t, g) != 1 {
			t.Fatal("reply did not replay the one stored message")
		}
	})
	t.Run("lost_callback", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), cutoverLimit)
		defer cancel()
		message := createIssueMessage(t, rig.handler, rig.issue, map[string]any{"body": "question", "target": first, "delivery": "steer"}, "alice")
		post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: message.ID}
		g := rig.deliveryGrant(t, post, first)
		rig.publishStopped(t, ctx, post, g, rig.previous)
		call := rig.start(t, ctx, g, rig.previous, 1, true, "committed answer with lost response", nil, nil, true)
		result := awaitCutover(t, ctx, call.result, "the first writer loses its response")
		if result.err == nil || result.status != 0 {
			t.Fatalf("response was not lost: %+v", result)
		}
		var id, session, login string
		if err := rig.database.Pool.QueryRow(ctx, `select r.post_id::text,b.session,b.principal
			from answer_callback_receipts r join answer_original_bindings b using(recipient,delivery)
			where r.route=$1 and r.origin=$2 and r.recipient=$3 and r.delivery=$4 and r.attempt=1
			  and r.session=b.session and r.principal=b.principal and r.keyed`, g.Route, g.Origin, g.Recipient, g.Delivery).Scan(&id, &session, &login); err != nil ||
			id == "" || session != rig.previous.binding.Session || login != rig.previous.binding.Principal {
			t.Fatalf("committed callback and original binding = %q %q %q (%v)", id, session, login, err)
		}
		if attempt := awaitCutover(t, ctx, rig.start(t, ctx, g, rig.previous, 1, true, "retry", nil, nil).result, "retry after unknown response"); cutoverPost(t, attempt, http.StatusOK, "committed answer with lost response", rig.previous) != id || rig.posts(t, g) != 1 {
			t.Fatal("retry did not preserve the single committed callback")
		}
	})
	t.Run("comment_recipients", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), cutoverLimit)
		defer cancel()
		comment := decodeMentionedComment(t, postMentionedComment(t, rig.handler, rig.issue, map[string]any{
			"body": "question", "delivery": "steer", "mentions": []map[string]any{{"target": first}, {"target": second}},
		}))
		post := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: comment.ID}
		one, two := rig.deliveryGrant(t, post, first), rig.deliveryGrant(t, post, second)
		fromOne := rig.publishStopped(t, ctx, post, one, rig.previous)
		fromTwo := rig.publishStopped(t, ctx, post, two, rig.next)
		rig.publishedReply(t, two, fromOne, rig.previous, http.StatusForbidden, "another comment recipient")
		rig.publishedReply(t, one, listenerwire.AnswerOrigin{}, rig.previous, http.StatusForbidden, "keyless comment writer")
		idOne := cutoverPost(t, rig.publishedReply(t, one, fromOne, rig.previous, http.StatusCreated, "first answer"), http.StatusCreated, "first answer", rig.previous)
		idTwo := cutoverPost(t, rig.publishedReply(t, two, fromTwo, rig.next, http.StatusCreated, "second answer"), http.StatusCreated, "second answer", rig.next)
		if idOne == idTwo {
			t.Fatal("distinct comment recipients shared a reply")
		}
		if replay := cutoverPost(t, rig.publishedReply(t, one, fromOne, rig.previous, http.StatusOK, "changed"), http.StatusOK, "first answer", rig.previous); replay != idOne {
			t.Fatal("first recipient did not replay its own reply")
		}
		if replay := cutoverPost(t, rig.publishedReply(t, two, fromTwo, rig.next, http.StatusOK, "changed"), http.StatusOK, "second answer", rig.next); replay != idTwo {
			t.Fatal("second recipient did not replay its own reply")
		}
		var count int
		if err := rig.database.Pool.QueryRow(ctx, `select count(*) from comments where answers=$1`, post.ID).Scan(&count); err != nil || count != 2 {
			t.Fatalf("two independently stored answers wanted, got %d (%v)", count, err)
		}
	})
	t.Run("harness_route", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), cutoverLimit)
		defer cancel()
		g := rig.origin(t, true, true)
		capture := &cutoverHarnessSubmission{}
		deps := rig.served.deps
		deps.HarnessSessions = capture
		production := &server{deps: deps}
		session := rig.next.binding.Session
		d := resolvedDelivery{
			target: ResolvedMention{SessionID: &session, Delivery: "steer", harness: true, forkSession: uuid.MustParse(session)},
			route: g.Recipient, post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: g.Origin},
			idempotencyKey: g.Delivery, attempt: 2, body: "question",
		}
		if outcome := production.sendResolvedDelivery(ctx, d); !strings.Contains(outcome.failure, "transfer evidence is unavailable") || len(capture.inputs) != 0 {
			t.Fatalf("missing evidence did not refuse before submit: %+v", outcome)
		}
		rig.transferred(t, g, false)
		evidence := rig.evidence(t, ctx)
		evidence.drain = func(context.Context, string, int) (unkeyedAnswerSettlement, error) {
			return unkeyedAnswerSettlement{}, errors.New("a keyed writer must not enter the drain")
		}
		production.deps.AnswerTransfer = evidence
		if outcome := production.sendResolvedDelivery(ctx, d); outcome.failure != "" || outcome.reached != session {
			t.Fatalf("harness route did not transfer: %+v", outcome)
		}
		if len(capture.inputs) != 1 || capture.session.String() != session || capture.inputs[0].DeliveryID != g.Delivery ||
			capture.inputs[0].AnswerOrigin == nil || *capture.inputs[0].AnswerOrigin != answerOriginOf(g) {
			t.Fatalf("successor submit did not carry the original delivery: %+v", capture)
		}
		rig.transferred(t, g, true)
	})
	t.Run("historical_binding_missing", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), cutoverLimit)
		defer cancel()
		g := rig.origin(t, false, true)
		post := awaitCutover(t, ctx, rig.start(t, ctx, g, rig.previous, 1, false, "earlier callback", nil, nil).result, "the earlier keyless post")
		id := cutoverPost(t, post, http.StatusCreated, "earlier callback", rig.previous)
		rig.transaction(t, func(ctx context.Context, tx pgx.Tx) {
			if err := answerstore.RecordCallback(ctx, tx, g, 1, rig.previous.binding, id, false); err != nil {
				t.Fatal(err)
			}
		})
		capture := &cutoverHarnessSubmission{}
		deps := rig.served.deps
		deps.HarnessSessions = capture
		deps.AnswerTransfer = rig.evidence(t, ctx)
		production := &server{deps: deps}
		session := rig.next.binding.Session
		d := resolvedDelivery{
			target: ResolvedMention{SessionID: &session, Delivery: "steer", harness: true, forkSession: uuid.MustParse(session)},
			route: g.Recipient, post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostMessage, ID: g.Origin},
			idempotencyKey: g.Delivery, attempt: 2,
		}
		outcome := production.sendResolvedDelivery(ctx, d)
		if !strings.Contains(outcome.failure, "historical evidence") || len(capture.inputs) != 0 {
			t.Fatalf("the old callback was incorrectly used to infer its original broker binding: %+v", outcome)
		}
		rig.transferred(t, g, false)
	})
}

func TestAnswerTerminalClientRejectsMismatchedAndStaleReceipts(t *testing.T) {
	g := answerstore.Grant{Recipient: "role:fixture-claim", Delivery: "fixture-source:steer", Route: listenerwire.AnswerMessageReply, Origin: "fixture-source"}
	previous := answerstore.Binding{Session: "fixture-original-session", Principal: "named:FIXTURE:previous"}
	subject := listenerwire.AnswerTerminalSubject{
		Assignment: "fixture-cutover", Revision: "fixture-revision-1", Question: "fixture-question",
		Claim: "fixture-claim", Session: previous.Session, Principal: previous.Principal, Attempt: 1,
		Origin: listenerwire.AnswerOrigin{Recipient: g.Recipient, Delivery: g.Delivery, Route: g.Route, Origin: g.Origin},
	}
	var replayed listenerwire.AnswerTerminalRequest
	for _, tc := range []struct {
		name    string
		change  func(*listenerwire.AnswerTerminalResponse)
		current bool
		want    bool
	}{
		{"matching", nil, true, true},
		{"replayed response", func(r *listenerwire.AnswerTerminalResponse) { r.Request = replayed }, true, false},
		{"other revision", func(r *listenerwire.AnswerTerminalResponse) { r.Request.Subject.Revision += "-old" }, true, false},
		{"other principal", func(r *listenerwire.AnswerTerminalResponse) { r.Request.Subject.Principal += "-other" }, true, false},
		{"other question", func(r *listenerwire.AnswerTerminalResponse) { r.Request.Subject.Question += "-other" }, true, false},
		{"other attempt", func(r *listenerwire.AnswerTerminalResponse) { r.Request.Subject.Attempt++ }, true, false},
		{"other operation", func(r *listenerwire.AnswerTerminalResponse) { r.Request.Operation = listenerwire.AnswerTerminalSeal }, true, false},
		{"no terminal proof", func(r *listenerwire.AnswerTerminalResponse) { r.ExitedWithoutRequest = false }, true, false},
		{"revision now stale", nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observed listenerwire.AnswerTerminalRequest
			peer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if err := json.NewDecoder(req.Body).Decode(&observed); err != nil || req.Method != http.MethodPost ||
					observed.Operation != listenerwire.AnswerTerminalRead || observed.Subject != subject || !observed.Valid() {
					http.Error(w, "invalid terminal evidence probe", http.StatusBadRequest)
					return
				}
				result := listenerwire.AnswerTerminalResponse{Request: observed, ExitedWithoutRequest: true}
				if tc.change != nil {
					tc.change(&result)
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(result)
			}))
			t.Cleanup(peer.Close)
			probe := terminalAnswerHTTPClient{
				endpoint: peer.URL + "/terminal-fixture", client: peer.Client(),
				current: func(_ context.Context, requested listenerwire.AnswerTerminalSubject) error {
					if !tc.current || requested != subject {
						return answerstore.ErrForbidden
					}
					return nil
				},
			}
			settled, err := probe.read(t.Context(), g, previous, subject.Attempt, subject)
			if tc.want {
				if err != nil || settled != (UnkeyedAnswerSettlement{Binding: previous, ExitedWithoutRequest: true}) {
					t.Fatalf("fresh terminal receipt was not accepted: %+v (%v)", settled, err)
				}
				replayed = observed
			} else if err == nil || settled.ExitedWithoutRequest {
				t.Fatalf("mismatched terminal receipt was accepted: %+v (%v)", settled, err)
			}
		})
	}
}
