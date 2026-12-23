package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testcheckout"
)

// This file is Dispatch's half of the checks that span Dispatch and the listener: Dispatch's API
// resolves a session by its id, and sends for a route to a role, through the listener's own binary
// (listenerservertest), over one NATS and one Postgres. The listener's half of each is the test of
// the same name in cmd/listener (dispatch_resolution_test.go and dispatch_role_route_test.go),
// which makes of the listener the requests Dispatch's envoy client makes, for what only the
// listener's own process shows: a cache that has not refilled, a read that never answers, its
// relay's clock, its auth's other credentials and its wake reports.

const (
	// rigHuman is the person who writes the comments and sends the broadcasts here: a Dispatch
	// write carries a human's login, and this one is recorded as having signed in.
	rigHuman = "alice"
	// rigAgentToken is the shared bearer a session's own write carries (DISPATCH_AGENT_TOKEN).
	rigAgentToken = "agent-token"
	// rigDeliveryMode is the targeted delivery mode every mention and broadcast here asks for, and
	// one every session here advertises: resolution, not capability, is under test.
	rigDeliveryMode = "steer"
)

// rigCapabilities are the delivery modes every session here advertises.
var rigCapabilities = []string{"aside", "btw", "steer"}

// sendWatch stands in front of the listener and records the answer of every POST
// /v1/messages/send and the credential it carried, and runs, once, the step a row sets to happen
// after Dispatch resolved a send's target and before the send arrives.
type sendWatch struct {
	mu      sync.Mutex
	before  func()
	answers []watchedSend
}

type watchedSend struct {
	status    int
	body      string
	authorize string
}

// wrap serves next, the listener at its URL, behind the watch.
func (s *sendWatch) wrap(t *testing.T, next string) http.Handler {
	target, err := url.Parse(next)
	if err != nil {
		t.Fatalf("parse the listener's URL %s: %v", next, err)
	}
	transport := &http.Transport{}
	testcleanup.Add(t, transport.CloseIdleConnections)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages/send" {
			proxy.ServeHTTP(w, r)
			return
		}
		s.mu.Lock()
		before := s.before
		s.before = nil
		s.mu.Unlock()
		if before != nil {
			before()
		}
		recorder := httptest.NewRecorder()
		proxy.ServeHTTP(recorder, r)
		s.mu.Lock()
		s.answers = append(s.answers, watchedSend{status: recorder.Code, body: recorder.Body.String(), authorize: r.Header.Get("Authorization")})
		s.mu.Unlock()
		for key, values := range recorder.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(recorder.Code)
		_, _ = w.Write(recorder.Body.Bytes())
	})
}

// beforeNextSend sets the step the next send runs before it reaches the listener.
func (s *sendWatch) beforeNextSend(step func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.before = step
}

// answered is every send answer recorded so far.
func (s *sendWatch) answered() []watchedSend {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]watchedSend(nil), s.answers...)
}

// dispatchSendRig is the listener's binary (listenerservertest) behind a sendWatch, as Dispatch
// reaches it, and a migrated Postgres with the person who writes.
type dispatchSendRig struct {
	server   *listenerservertest.Server
	sends    *sendWatch
	url      string
	database *store.Store
	// dispatch is the real Dispatch API calling the listener on its own identity, with the
	// outbox's relay of its delivery intents beside it (dispatchMux).
	dispatch http.Handler
}

// newDispatchSendRig starts the listener's binary behind a sendWatch, migrates a database, and
// builds Dispatch's API over them on its own identity, its bounds on clk (nil for the real clock),
// and configure's changes where it is set.
func newDispatchSendRig(t *testing.T, clk *clocktest.Fake, configure func(*DepsInput)) *dispatchSendRig {
	t.Helper()
	server := listenerservertest.Start(t)
	sends := &sendWatch{}
	front := httptest.NewServer(sends.wrap(t, server.URL))
	testcleanup.Add(t, front.Close)
	rig := &dispatchSendRig{server: server, sends: sends, url: front.URL, database: migratedDispatchDatabase(t)}
	tokenFile := server.AccountTokenFile(t)
	rig.dispatch = rig.dispatchMux(t, clk, func(input *DepsInput) {
		input.EnvoyAccountTokenFile = tokenFile
		if configure != nil {
			configure(input)
		}
	})
	return rig
}

// migratedDispatchDatabase is a Dispatch store on an empty database of this test's own carrying
// every migration (storetest.Open), with the person whose writes the tests make recorded.
func migratedDispatchDatabase(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	if err := people.Record(context.Background(), rigHuman); err != nil {
		t.Fatalf("record %s as having signed in: %v", rigHuman, err)
	}
	return database
}

// dispatchMux is the real Dispatch API over the rig's database, built as cmd/dispatch builds it,
// calling the listener at the rig's url with the credential configure gives it, its bounds on clk
// (the real clock where it is nil). Where the rig runs the listener's binary, it queues a person's
// targeted message for a session no store of the listener's holds through a NATS client of its own
// on the listener's NATS; a rig with no listener process queues through no NATS.
//
// No write of the API sends anything itself: it commits a delivery intent, and the outbox's relay
// beside it (relayIntentsBeside) sends it after the commit, as cmd/dispatch runs it beside its API.
// The API has no settle-notice hub (DepsInput.Notices), so a create answers the attempt its write
// committed, pending, and a row reads the attempt the relay settles from the store (awaitTry). A
// try the relay backs off is due when the database's clock passes the next_attempt_at the try
// wrote, which no fake moves, so its pause is one of production's (retry.Delay). Each try runs the
// API's own send, its bounds on clk, and judges on clk whether another try fits (relayNow): on a
// fake, which stands still and so never reaches the end of production's twelve-second take-over
// window, the window is testTakeoverWindow, so the relay's first "no live session" answer settles
// the attempt.
func (rig *dispatchSendRig) dispatchMux(t *testing.T, clk *clocktest.Fake, configure func(*DepsInput)) http.Handler {
	t.Helper()
	tokens, err := auth.ParseSharedAgentTokens(rigAgentToken)
	if err != nil {
		t.Fatalf("parse the shared agent token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(rig.database.Pool, auth.SingleSigningKey("signing-key"), nil)
	broker := events.NewBroker()
	caller := identity.HeaderIdentity{People: people}
	// The test shuts the document service NewDeps requires down: an issue's spec schedules a
	// settlement, and a service nobody ended would still be warming that document after the
	// database pool had closed.
	documents := docs.New(docs.Deps{Store: rig.database, Events: broker, Identity: caller, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	input := DepsInput{
		Store: rig.database, Identity: caller, AgentTokens: tokens, ServerURL: "https://dispatch.example",
		EnvoyURL: rig.url, Docs: documents, Events: broker,
	}
	if rig.server != nil {
		input.AgentPublisher = bustest.Client(t, rig.server.NATSURL())
	}
	if clk != nil {
		input.Clock = clk
		input.ListenerTakeoverWindow = testTakeoverWindow
	}
	configure(&input)
	deps, err := NewDeps(input)
	if err != nil {
		t.Fatalf("new Dispatch API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	// The wait returns once the server's lifetime, t.Context(), is cancelled, which it is just
	// before the cleanups run, and it must finish before the database pool closes. The relay
	// beside the API stops before it.
	background := Register(mux, t.Context(), deps)
	testcleanup.Add(t, background.Wait)
	relayIntentsBeside(t, deps, background)
	return mux
}

// relayIntentsBeside runs the outbox's relay of the delivery intents the API on deps commits
// beside it, through that API's own relay (background.RelayIntent), until the test ends. It has
// no publisher, so it publishes no event and resolves no role holder: it is the relay-only loop a
// deployment with NATS off runs. relayUntilStopped's relay is a server built beside the API
// (relayOf), whose exit cutoff register never set, so its queue of a message through NATS
// (publishQueuedMessage) would read that cutoff's nil context.
func relayIntentsBeside(t *testing.T, deps Deps, background Background) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Broker: deps.Events, Listen: deps.Store.Pool.Listener,
			Intents: background.RelayIntent,
		}).Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "Dispatch's relay of delivery intents to stop", stopped)
	})
}

// ownDispatch is a Dispatch of the row's own on the real clock, built by dispatchMux with
// configure and calling the rig's listener through its sendWatch, over a database of its own with
// an issue titled title on it, whose key it answers. A database's delivery intents are relayed by
// the one outbox that holds its publisher hold, so a second Dispatch over the rig's database would
// see what it commits sent by the rig's relay, with the rig's Dispatch's settings; on a database of
// its own, its own relay sends them.
func (rig *dispatchSendRig) ownDispatch(t *testing.T, title string, configure func(*DepsInput)) (*dispatchSendRig, string) {
	t.Helper()
	own := &dispatchSendRig{server: rig.server, sends: rig.sends, url: rig.url, database: migratedDispatchDatabase(t)}
	own.dispatch = own.dispatchMux(t, nil, configure)
	return own, own.issueKey(t, title)
}

// rigRequest is one Dispatch request carrying body as JSON, none when body is nil, and header.
func rigRequest(t *testing.T, method, target string, body any, header, value string) *http.Request {
	t.Helper()
	var data []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the %s %s body: %v", method, target, err)
		}
		data = encoded
	}
	request := httptest.NewRequest(method, target, bytes.NewReader(data))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(header, value)
	return request
}

func (rig *dispatchSendRig) request(t *testing.T, method, target string, body any, header, value string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(recorder, rigRequest(t, method, target, body, header, value))
	return recorder
}

// asHuman makes one Dispatch request as the person who signed in.
func (rig *dispatchSendRig) asHuman(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.request(t, method, target, body, identity.UserHeader, rigHuman)
}

// asSession makes one Dispatch request as an agent bearer, the identity `dispatch claim` carries;
// the session it acts as is named in the body's actor.
func (rig *dispatchSendRig) asSession(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.request(t, method, target, body, "Authorization", "Bearer "+rigAgentToken)
}

// issueKey creates the project, once, and an issue to hang a comment or a claim on.
func (rig *dispatchSendRig) issueKey(t *testing.T, title string) string {
	t.Helper()
	project := rig.asHuman(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": "TEST", "name": "Test project"})
	if project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create the project: status=%d body=%s", project.Code, project.Body.String())
	}
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": "TEST", "title": title})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue: status=%d body=%s", created.Code, created.Body.String())
	}
	return decodeRigBody[struct {
		Key string `json:"key"`
	}](t, created).Key
}

func decodeRigBody[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	return value
}

// rigDelivery is one mention's attempt row, as the comment's read answers it.
type rigDelivery struct {
	Target    string  `json:"target"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
	State     string  `json:"state"`
	Error     *string `json:"error"`
}

type rigComment struct {
	ID         string        `json:"id"`
	Deliveries []rigDelivery `json:"deliveries"`
}

type rigBroadcast struct {
	ID         string `json:"id"`
	Recipients []struct {
		SessionID string `json:"session_id"`
		Message   struct {
			Deliveries []rigDelivery `json:"deliveries"`
		} `json:"message"`
	} `json:"recipients"`
	Excluded []struct {
		SessionID string `json:"session_id"`
		Reason    string `json:"reason"`
	} `json:"excluded"`
}

type rigFailure struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

// mention posts one comment mentioning sessionID and returns its mention's first attempt once
// done holds of it (awaitTry: tried or settled). The create answers the attempt pending: the relay
// beside the rig's Dispatch sends it after the commit and settles it, or backs it off
// (dispatchMux).
func (rig *dispatchSendRig) mention(t *testing.T, issueKey, sessionID, body string, done func(relayTry) bool) relayTry {
	t.Helper()
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{
		"body": body, "delivery": rigDeliveryMode, "mentions": []map[string]any{{"target": "session:" + sessionID}},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("comment mentioning %s: status=%d body=%s", sessionID, created.Code, created.Body.String())
	}
	comment := decodeRigBody[rigComment](t, created)
	return rig.awaitTry(t, "the relay's try of the mention of "+sessionID, mentionTry, done, comment.ID, "session:"+sessionID)
}

// relayTry is a post's first attempt as Dispatch's store holds it, with what the relay has
// recorded of its tries on the attempt's delivery intent: how many it backed off, and the last
// one's failure; and whether the attempt holds a live claim, which no older build's sender takes.
type relayTry struct {
	attempt   rigDelivery
	tries     int
	lastError *string
	claimed   bool
}

func (try relayTry) String() string {
	session, failure, last := "", "", ""
	if try.attempt.SessionID != nil {
		session = *try.attempt.SessionID
	}
	if try.attempt.Error != nil {
		failure = *try.attempt.Error
	}
	if try.lastError != nil {
		last = *try.lastError
	}
	return fmt.Sprintf("attempt %s to %q (error %q, claimed %t), %d tries backed off, the last failing %q",
		try.attempt.State, session, failure, try.claimed, try.tries, last)
}

// messageTry and mentionTry read the first attempt of a message, or of a comment's mention of
// target, beside its delivery intent. The claim is judged as an older build's sender judges it
// (model.DeliveryClaimFreeRowSQL).
var (
	messageTry = `
		select d.session_id, d.state, d.error, i.attempt_count, i.last_error, not ` + model.DeliveryClaimFreeRowSQL("d") + `
		from message_deliveries d
		join delivery_intents i on i.post_kind = 'message' and i.post_id = d.message_id and i.attempt = d.attempt
		where d.message_id = $1 and d.attempt = 1`
	mentionTry = `
		select d.session_id, d.state, d.error, i.attempt_count, i.last_error, not ` + model.DeliveryClaimFreeRowSQL("d") + `
		from comment_deliveries d
		join delivery_intents i on i.post_kind = 'comment' and i.post_id = d.comment_id and i.target = d.target and i.attempt = d.attempt
		where d.comment_id = $1 and d.target = $2 and d.attempt = 1`
)

// tried holds of an attempt the relay has tried: settled, or pending with a try backed off.
func tried(try relayTry) bool { return try.attempt.State != "pending" || try.tries > 0 }

// settled holds of an attempt the relay has settled.
func settled(try relayTry) bool { return try.attempt.State != "pending" }

// awaitTry reads the first attempt of the post args name (query, messageTry or mentionTry) from
// the rig's store until done holds of it, and answers it as it then stands.
func (rig *dispatchSendRig) awaitTry(t *testing.T, what, query string, done func(relayTry) bool, args ...any) relayTry {
	t.Helper()
	var try relayTry
	testwait.Until(t, what, func() (string, bool) {
		try = relayTry{}
		if err := rig.database.Pool.QueryRow(t.Context(), query, args...).Scan(
			&try.attempt.SessionID, &try.attempt.State, &try.attempt.Error, &try.tries, &try.lastError, &try.claimed,
		); err != nil {
			t.Fatalf("read the first attempt of %v and its delivery intent: %v", args, err)
		}
		return try.String(), done(try)
	})
	return try
}

// claim posts the claim `dispatch claim` posts: the session acting, with the title it runs under.
func (rig *dispatchSendRig) claim(t *testing.T, key, sessionID, title string) *httptest.ResponseRecorder {
	t.Helper()
	return rig.asSession(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", map[string]any{
		"actor": map[string]any{"kind": "session", "id": sessionID, "origin": map[string]any{"session_title": title}},
	})
}

// awaitBroadcastDeliveries reads the broadcast back until every recipient's attempt has settled:
// the relay beside Dispatch sends each recipient's copy behind the request, so a test that returned
// with a delivery still in flight would have that work cancelled.
func (rig *dispatchSendRig) awaitBroadcastDeliveries(t *testing.T, broadcastID string) {
	t.Helper()
	testwait.Until(t, "every recipient of broadcast "+broadcastID+" to have a settled attempt", func() (string, bool) {
		read := rig.asHuman(t, http.MethodGet, "/api/v1/broadcasts/"+broadcastID, nil)
		if read.Code != http.StatusOK {
			t.Fatalf("read the broadcast: status=%d body=%s", read.Code, read.Body.String())
		}
		stored := decodeRigBody[rigBroadcast](t, read)
		settled := len(stored.Recipients) > 0
		for _, recipient := range stored.Recipients {
			if len(recipient.Message.Deliveries) == 0 || recipient.Message.Deliveries[0].State == "pending" {
				settled = false
			}
		}
		return fmt.Sprintf("recipients %#v", stored.Recipients), settled
	})
}

// A person mentions a session through Dispatch, which asks the listener about the one session by
// id (GET /v1/registry/<session_id>), a route that reads the session store: the attempt is sent to
// the session with no failure, and the frame arrives at the agent's own endpoint. The listener's
// half of this test is the one whose cache has not refilled, the session registered through
// another listener.
func TestDispatchMentionResolvesASessionTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newDispatchSendRig(t, nil, nil)
	planner := rig.server.Register(t, "ses_planner", "Planner", rigCapabilities...)
	key := rig.issueKey(t, "A mention while the cache refills")

	attempt := rig.mention(t, key, planner.ID, "Please take this one.", settled).attempt
	if attempt.State != "sent" || attempt.Error != nil || attempt.SessionID == nil || *attempt.SessionID != planner.ID {
		t.Fatalf("the mention's attempt = %#v, want it sent to %s with no failure", attempt, planner.ID)
	}
	if frames := planner.Heard(t, []string{"Please take this one."})["Please take this one."]; len(frames) == 0 {
		t.Fatalf("no frame %s received carries the comment's body", planner.ID)
	}
}

// A human broadcasts to two sessions through Dispatch, which reads each selected session by id
// against the listener's session store: both are recipients, nothing is excluded, and both frames
// arrive. The listener's half of this test is the one whose cache has not refilled.
func TestDispatchBroadcastResolvesSessionsTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newDispatchSendRig(t, nil, nil)
	planner := rig.server.Register(t, "ses_planner", "Planner", rigCapabilities...)
	tester := rig.server.Register(t, "ses_tester", "Tester", rigCapabilities...)

	response := rig.asHuman(t, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": "Stand down and report status.", "delivery": rigDeliveryMode, "session_ids": []string{planner.ID, tester.ID},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("broadcast to two sessions: status=%d body=%s", response.Code, response.Body.String())
	}
	created := decodeRigBody[rigBroadcast](t, response)
	if len(created.Recipients) != 2 || len(created.Excluded) != 0 {
		t.Fatalf("the broadcast = %#v, want both sessions as recipients and nothing excluded", created)
	}
	recipients := map[string]bool{}
	for _, recipient := range created.Recipients {
		recipients[recipient.SessionID] = true
	}
	if !recipients[planner.ID] || !recipients[tester.ID] {
		t.Fatalf("recipients = %#v, want %s and %s", created.Recipients, planner.ID, tester.ID)
	}
	for _, live := range []*listenerservertest.Session{planner, tester} {
		if frames := live.Heard(t, []string{"Stand down and report status."})["Stand down and report status."]; len(frames) == 0 {
			t.Fatalf("no frame %s received carries the broadcast's body", live.ID)
		}
	}
	rig.awaitBroadcastDeliveries(t, created.ID)
}

// stalledReadAnswer holds the listener's answer to Dispatch's read of a session by its id while
// its session bucket cannot be read, as cmd/listener's
// TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer fixes it.
const stalledReadAnswer = "packages/envoy/cmd/listener/testdata/stalled-session-read-answer.json"

// A read of a session's record that never answers says nothing about whether that session is
// working, and Dispatch must say so rather than invent an absence: a broadcast written with both
// recipients excluded "no live session" would be frozen under its idempotency key, where no retry
// of the human's could ever reach them, and the mention's attempt would record that same wording.
// The listener's answer to each read is the one its half of this test fixes (stalledReadAnswer),
// served here as it wrote it. Dispatch runs on a fake clock that nothing moves, so no bound of its
// own (the broadcast's resolution budget, a listener call's window) ends a read before the
// stand-in answers. The broadcast is refused 503 ENVOY_UNAVAILABLE and writes no row. The mention's
// relay backs its attempt off on that answer, the listener's outage (a transport failure is tried
// again for a day), so its attempt stays pending, with its try's cause, which is no "no live
// session", recorded on its delivery intent.
func TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	var answer struct {
		Status     int             `json:"status"`
		RetryAfter string          `json:"retry_after"`
		Body       json.RawMessage `json:"body"`
	}
	data, err := os.ReadFile(filepath.Join(testcheckout.RepositoryRoot(t), stalledReadAnswer))
	if err == nil {
		err = json.Unmarshal(data, &answer)
	}
	if err != nil {
		t.Fatalf("read the listener's answer %s: %v", stalledReadAnswer, err)
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if answer.RetryAfter != "" {
			w.Header().Set("Retry-After", answer.RetryAfter)
		}
		w.WriteHeader(answer.Status)
		_, _ = w.Write(answer.Body)
	}))
	testcleanup.Add(t, listener.Close)
	fake := clocktest.New(time.Now())
	rig := &dispatchSendRig{url: listener.URL, database: migratedDispatchDatabase(t)}
	tokenFile := filepath.Join(t.TempDir(), "dispatch-account-token")
	if err := os.WriteFile(tokenFile, []byte("dispatch-account-token\n"), 0o600); err != nil {
		t.Fatalf("write Dispatch's account token: %v", err)
	}
	rig.dispatch = rig.dispatchMux(t, fake, func(input *DepsInput) { input.EnvoyAccountTokenFile = tokenFile })
	key := rig.issueKey(t, "A mention while the bucket cannot be read")

	response := rig.asHuman(t, http.MethodPost, "/api/v1/broadcasts", map[string]any{
		"body": "Stand down and report status.", "delivery": rigDeliveryMode, "session_ids": []string{"ses_planner", "ses_tester"},
	})
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("broadcast while the session bucket cannot be read: status=%d body=%s, want 503", response.Code, response.Body.String())
	}
	if failure := decodeRigBody[rigFailure](t, response); failure.Code != "ENVOY_UNAVAILABLE" {
		t.Fatalf("the refusal = %#v, want ENVOY_UNAVAILABLE", failure)
	}
	var rows int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from broadcasts`).Scan(&rows); err != nil {
		t.Fatalf("count the broadcasts: %v", err)
	}
	if rows != 0 {
		t.Fatalf("%d broadcasts were written, want none: a send whose reads did not answer commits nothing", rows)
	}

	try := rig.mention(t, key, "ses_planner", "Please take this one.", tried)
	if try.attempt.State != "pending" || try.attempt.Error != nil || try.tries < 1 || try.lastError == nil {
		t.Fatalf("the mention's first try: %s; want its attempt pending, no error on it, and the try backed off with a recorded cause", try)
	}
	// "no live session <id>" (contracts.NoLiveSession, then the id) and anything starting with it
	// alike: that prefix is the contract the relay retries a gone session on within its take-over
	// window and then settles the attempt with, and the dashboard prints verbatim.
	if strings.HasPrefix(*try.lastError, contracts.NoLiveSession+" ") {
		t.Fatalf("the mention's try recorded %q, which Dispatch and the dashboard read as a session that has ended", *try.lastError)
	}
}

// An issue's claim is the one thing that says two sessions never work the same issue. Dispatch
// judges its holder by reading it by id from the listener, so a working holder keeps its claim, by
// the title its record carries, and only a holder the listener has no record of is taken over.
// Both sides are here: the contender's takeover of a working holder is refused 409 ISSUE_CLAIMED
// naming the holder, and its takeover of a session that ended is granted. The listener's half of
// this test answers the holder's read from a cache that has not refilled.
func TestDispatchRefusesAClaimTakeoverWhileTheCacheRefills(t *testing.T) {
	t.Parallel()
	rig := newDispatchSendRig(t, nil, nil)
	holder := rig.server.Register(t, "ses_holder", "Implementer", rigCapabilities...)
	contender := rig.server.Register(t, "ses_contender", "Second agent", rigCapabilities...)
	working := rig.issueKey(t, "Work a refilling cache must not hand over")

	if claimed := rig.claim(t, working, holder.ID, "Implementer"); claimed.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status=%d body=%s", holder.ID, working, claimed.Code, claimed.Body.String())
	}
	contested := rig.claim(t, working, contender.ID, "Second agent")
	if contested.Code != http.StatusConflict {
		t.Fatalf("a takeover from a working holder: status=%d body=%s, want 409", contested.Code, contested.Body.String())
	}
	refusal := decodeRigBody[rigFailure](t, contested)
	if refusal.Code != "ISSUE_CLAIMED" || !strings.Contains(refusal.Error, holder.ID) || !strings.Contains(refusal.Error, "Implementer") {
		t.Fatalf("the refusal = %#v, want ISSUE_CLAIMED naming %s and the title its record carries", refusal, holder.ID)
	}

	ended := rig.server.Register(t, "ses_ended", "Agent that stopped", rigCapabilities...)
	abandoned := rig.issueKey(t, "Work a session that stopped leaves behind")
	if claimed := rig.claim(t, abandoned, ended.ID, "Agent that stopped"); claimed.Code != http.StatusOK {
		t.Fatalf("%s claims %s: status=%d body=%s", ended.ID, abandoned, claimed.Code, claimed.Body.String())
	}
	rig.server.EndSession(t, ended.ID)

	takeover := rig.claim(t, abandoned, contender.ID, "Second agent")
	if takeover.Code != http.StatusOK {
		t.Fatalf("a takeover from a holder the bucket has lost: status=%d body=%s, want it granted", takeover.Code, takeover.Body.String())
	}
	took := decodeRigBody[struct {
		Claim *struct {
			Actor struct {
				ID string `json:"id"`
			} `json:"actor"`
		} `json:"claim"`
	}](t, takeover)
	if took.Claim == nil || took.Claim.Actor.ID != contender.ID {
		t.Fatalf("%s now holds %s: %#v", contender.ID, abandoned, took.Claim)
	}
}

// A person's targeted message to a session that neither the listener's registry nor its
// known-session store holds is queued, not failed: Dispatch stores on the session's own subject the
// envelope the listener's send route would have stored, under its send's key, its frame as payload.
// The create answers the attempt pending: the relay beside Dispatch asks the listener, hears "no
// live session" and queues the message, and the row reads the attempt it settled (awaitTry). The
// relay's retries through a listener take-over are its own
// (TestAListenerTakeOverIsWaitedOutAndARefusalSettlesAtOnce); this rig's Dispatch runs on a fake,
// whose take-over window is testTakeoverWindow (dispatchMux), so the first answer queues. The
// listener's half of this test decides that copy: it reports the session's wake and hands the copy
// to the session that comes back.
func TestDispatchQueuesATargetedMessageForASessionNoStoreHolds(t *testing.T) {
	t.Parallel()
	rig := newDispatchSendRig(t, clocktest.New(time.Now()), nil)
	reader := bustest.Client(t, rig.server.NATSURL())
	for _, session := range []string{"ses_unknown", "ses_released"} {
		subject := contracts.LegacyAgentSubject(session)
		response := rig.asHuman(t, http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{
			"body": "Pick the release back up.", "delivery": rigDeliveryMode,
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("message %s: status=%d body=%s", session, response.Code, response.Body.String())
		}
		message := decodeRigBody[struct {
			ID string `json:"id"`
		}](t, response)
		attempt := rig.awaitTry(t, "the relay to settle the message to "+session, messageTry, settled, message.ID)
		if got := attempt.attempt; got.State != "queued" || got.Error != nil || got.SessionID == nil || *got.SessionID != session {
			t.Fatalf("the message's attempt: %s; want it queued for %s with no failure", attempt, session)
		}
		stored, err := reader.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatalf("read the copy stored on %s: %v", subject, err)
		}
		var queued contracts.Envelope
		if err := json.Unmarshal(stored.Data, &queued); err != nil {
			t.Fatalf("decode the stored copy %s: %v", stored.Data, err)
		}
		if queued.Topic != subject || queued.Source != "dispatch" ||
			queued.DedupeKey != contracts.AgentSendDedupeKey(session, message.ID+":"+rigDeliveryMode) ||
			queued.PayloadSummary != "Pick the release back up." || !strings.Contains(queued.Payload, message.ID) {
			t.Fatalf("the stored copy = %#v, want message %s from dispatch under its send's key, its frame as payload", queued, message.ID)
		}
	}
}

// rigMessage is a targeted message as Dispatch's create answers it, with its attempts.
type rigMessage struct {
	ID         string `json:"id"`
	Deliveries []struct {
		SessionID string  `json:"session_id"`
		State     string  `json:"state"`
		Error     *string `json:"error"`
	} `json:"deliveries"`
}

// roleMessageRequest is the person's send of body to role, as a message on issue key.
func roleMessageRequest(t *testing.T, key, role, body string) *http.Request {
	t.Helper()
	return rigRequest(t, http.MethodPost, "/api/v1/issues/"+key+"/messages",
		map[string]any{"body": body, "target": "role:" + role, "delivery": rigDeliveryMode}, identity.UserHeader, rigHuman)
}

// roleMessageCreated is the message to role Dispatch's create answered in created, with its one
// attempt.
func roleMessageCreated(t *testing.T, role string, created *httptest.ResponseRecorder) rigMessage {
	t.Helper()
	if created.Code != http.StatusCreated {
		t.Fatalf("the message to role:%s: status=%d body=%s", role, created.Code, created.Body.String())
	}
	message := decodeRigBody[rigMessage](t, created)
	if len(message.Deliveries) != 1 {
		t.Fatalf("the message to role:%s has attempts %+v, want one", role, message.Deliveries)
	}
	return message
}

// roleMessage has the person send body to role through the rig's Dispatch, as a message on issue
// key, and returns it, with its one attempt as the relay's first try of it left it (awaitTry,
// tried): settled, or, for an attempt the relay sends again later - one the listener refused
// because no session holds the role, one whose send Dispatch could not make yet - pending. The
// create sends nothing itself: it answers the attempt pending.
func (rig *dispatchSendRig) roleMessage(t *testing.T, key, role, body string) rigMessage {
	t.Helper()
	created := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(created, roleMessageRequest(t, key, role, body))
	message := roleMessageCreated(t, role, created)
	rig.readRoleMessage(t, &message, "the relay's first try of the message to role:"+role, tried)
	return message
}

// readRoleMessage reads message's attempt from the rig's store until done holds of it (awaitTry)
// and puts it in message as it then stands.
func (rig *dispatchSendRig) readRoleMessage(t *testing.T, message *rigMessage, what string, done func(relayTry) bool) {
	t.Helper()
	try := rig.awaitTry(t, what, messageTry, done, message.ID)
	delivery := &message.Deliveries[0]
	delivery.SessionID, delivery.State, delivery.Error = "", try.attempt.State, try.attempt.Error
	if try.attempt.SessionID != nil {
		delivery.SessionID = *try.attempt.SessionID
	}
}

// roleMention has the person post body on issue key mentioning role, and returns the comment and
// its mention's first attempt once that attempt has settled.
func (rig *dispatchSendRig) roleMention(t *testing.T, key, role, body string) (string, rigDelivery) {
	t.Helper()
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
		"body": body, "delivery": rigDeliveryMode, "mentions": []map[string]any{{"target": "role:" + role}},
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("the comment mentioning role:%s: status=%d body=%s", role, created.Code, created.Body.String())
	}
	comment := decodeRigBody[rigComment](t, created)
	settled := testwait.Until(t, fmt.Sprintf("the first attempt of the mention of role:%s to settle", role), func() ([]rigDelivery, bool) {
		read := rig.asHuman(t, http.MethodGet, "/api/v1/comments/"+comment.ID, nil)
		stored := decodeRigBody[struct {
			Comment rigComment `json:"comment"`
		}](t, read).Comment
		return stored.Deliveries, len(stored.Deliveries) == 1 && stored.Deliveries[0].State != "pending"
	})
	return comment.ID, settled[0]
}

// reply posts sessionID's reply callback, a body or an error, on attempt 1 of a message or a
// comment ("messages" or "comments", id), through Dispatch.
func (rig *dispatchSendRig) reply(t *testing.T, kind, id, sessionID string, reply map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	reply["actor"] = map[string]any{"kind": "session", "id": sessionID}
	reply["attempt"] = 1
	return rig.asSession(t, http.MethodPost, "/api/v1/"+kind+"/"+id+"/reply", reply)
}

// register registers sessionID through the listener on consumer delivery with a stand-in of its
// own, advertising the rig's capabilities.
func (rig *dispatchSendRig) register(t *testing.T, sessionID, title string) *listenerservertest.Session {
	t.Helper()
	return rig.server.Register(t, sessionID, title, rigCapabilities...)
}

// receivedOnce reports, with Errorf so the row's replies still run, each of texts that did not
// reach s exactly once, and each copy that does not carry role as its mark when role is set.
func receivedOnce(t *testing.T, s *listenerservertest.Session, role string, frames map[string][]listenerservertest.Frame, texts ...string) {
	t.Helper()
	for _, text := range texts {
		got := frames[text]
		if len(got) != 1 {
			t.Errorf("%s received %d copies of %q, want it once", s.ID, len(got), text)
			continue
		}
		if role != "" && got[0].Envelope.Role != role {
			t.Errorf("%s received %q marked with role %q, want %q", s.ID, text, got[0].Envelope.Role, role)
		}
	}
}

// roleOf is the role mark of the first of frames, "" when there is none.
func roleOf(frames []listenerservertest.Frame) string {
	if len(frames) == 0 {
		return ""
	}
	return frames[0].Envelope.Role
}

// requireNotKept fails the test unless answers is the listener's one answer to a send marked with
// role that kept nothing: 404, code role_not_kept, reason unclaimed, its error saying why.
func requireNotKept(t *testing.T, answers []watchedSend, role string) {
	t.Helper()
	var refusal struct {
		listenerwire.RoleRefusal
		Code string `json:"code"`
	}
	if len(answers) != 1 || json.Unmarshal([]byte(answers[0].body), &refusal) != nil ||
		answers[0].status != http.StatusNotFound || refusal.Code != "role_not_kept" || refusal.Reason != "unclaimed" ||
		!strings.Contains(refusal.Error, "nothing was kept, because the send names no source_session") {
		t.Fatalf("the listener answered %+v, want one 404 for role %s with code role_not_kept, reason unclaimed, saying nothing was kept because the send names no source_session",
			answers, role)
	}
}

// rotateAccountToken replaces the token in path at once, as the kubelet rewrites a projected
// token before it expires.
func rotateAccountToken(t *testing.T, path, token string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the account token: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("replace the account token: %v", err)
	}
}

// Dispatch sends a mention and a message for a route to role R whose holder is past the live
// window; each goes to the holder's own session, marked with R. The rows are c-dispatch-role-route's
// (1), (2), (5) and (6) and more, (7) to (10), each Dispatch's sends through the listener's own
// binary; the listener's half of this test holds the rows that need the listener's own hand ((2)'s
// relay pause, (5)'s other credentials and the verifier's clock, (8)'s wake report and (9)), and
// (3) and (4) are the reply routes' alone (TestAReplyToARoleRouteAttemptComesFromTheRolesHolder).
// Dispatch on its Google identity is
// TestADispatchSendForARoleOnItsGoogleIdentityIsTriedAgainUntilTheMetadataServerAnswers.
func TestADispatchMessageForARoleReachesTheSessionThatTakesTheRole(t *testing.T) {
	t.Parallel()
	// The rows sharing this rig run one after another: its sendWatch runs the step a row sets on
	// whichever send reaches the listener next.
	rig := newDispatchSendRig(t, nil, nil)
	key := rig.issueKey(t, "Role-route sends")

	t.Run("(1) a different session takes R: it receives each once, and its reply and its error callback are accepted", func(t *testing.T) {
		const role = "route-takeover"
		holder := rig.register(t, "ses_route_takeover_a", "Holder A")
		rig.server.Claim(t, holder.ID, role)
		rig.server.Crash(t, holder)
		message := rig.roleMessage(t, key, role, "Takeover message one")
		failing := rig.roleMessage(t, key, role, "Takeover message two")
		comment, attempt := rig.roleMention(t, key, role, "Takeover mention one")
		failingComment, _ := rig.roleMention(t, key, role, "Takeover mention two")
		for _, delivery := range append(message.Deliveries, failing.Deliveries...) {
			if delivery.SessionID != holder.ID || delivery.Error != nil {
				t.Fatalf("a message to role:%s went %+v, want to %s", role, delivery, holder.ID)
			}
		}
		if attempt.SessionID == nil || *attempt.SessionID != holder.ID || attempt.Error != nil {
			t.Fatalf("the mention of role:%s went %+v, want to %s", role, attempt, holder.ID)
		}

		next := rig.register(t, "ses_route_takeover_b", "Holder B")
		rig.server.Claim(t, next.ID, role)
		texts := []string{"Takeover message one", "Takeover message two", "Takeover mention one", "Takeover mention two"}
		receivedOnce(t, next, role, next.Heard(t, texts), texts...)

		if answered := rig.reply(t, "messages", message.ID, next.ID, map[string]any{"body": "B answers message one."}); answered.Code != http.StatusCreated {
			t.Errorf("B's reply to the message: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
		if failed := rig.reply(t, "messages", failing.ID, next.ID, map[string]any{"error": "B cannot run message two"}); failed.Code != http.StatusOK {
			t.Errorf("B's error callback on the message: status=%d body=%s, want 200", failed.Code, failed.Body.String())
		}
		if answered := rig.reply(t, "comments", comment, next.ID, map[string]any{"body": "B answers mention one."}); answered.Code != http.StatusCreated {
			t.Errorf("B's reply to the mention: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
		if failed := rig.reply(t, "comments", failingComment, next.ID, map[string]any{"error": "B cannot run mention two"}); failed.Code != http.StatusOK {
			t.Errorf("B's error callback on the mention: status=%d body=%s, want 200", failed.Code, failed.Body.String())
		}
	})

	t.Run("(2) no takeover, the holder continues: it receives each once, and its reply is accepted", func(t *testing.T) {
		rig := newDispatchSendRig(t, nil, nil)
		key := rig.issueKey(t, "Role-route sends to the returning holder")
		const role = "route-continues"
		holder := rig.register(t, "ses_route_continues", "Holder")
		rig.server.Claim(t, holder.ID, role)
		rig.server.Crash(t, holder)
		message := rig.roleMessage(t, key, role, "Continues message")
		comment, _ := rig.roleMention(t, key, role, "Continues mention")

		resumed := rig.register(t, holder.ID, "Holder")
		texts := []string{"Continues message", "Continues mention"}
		receivedOnce(t, resumed, "", resumed.Heard(t, texts), texts...)
		if answered := rig.reply(t, "messages", message.ID, holder.ID, map[string]any{"body": "Back, and answering."}); answered.Code != http.StatusCreated {
			t.Errorf("the holder's reply to the message: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
		if answered := rig.reply(t, "comments", comment, holder.ID, map[string]any{"body": "Back, and answering the mention."}); answered.Code != http.StatusCreated {
			t.Errorf("the holder's reply to the mention: status=%d body=%s, want 201", answered.Code, answered.Body.String())
		}
	})

	t.Run("(5) Dispatch presents its refreshed token: the send after the token file is rewritten is made on the new token", func(t *testing.T) {
		// Dispatch's own client and token source: the first send presents the token the file
		// holds. The file is then rewritten with a new token, as the kubelet rewrites a projected
		// token before it expires, and the next send is made on the rotated token: a Dispatch that
		// kept the token it read first would present the old one, which a listener past its exp
		// refuses (the listener's half of this row), and a send for a role is made on no other
		// credential (dispatchenvoy.Client.do).
		const role = "route-principal"
		holder := rig.register(t, "ses_route_principal", "Holder")
		rig.server.Claim(t, holder.ID, role)
		firstToken := rig.server.Token(t, listenerservertest.DispatchPrincipal)
		tokenFile := filepath.Join(t.TempDir(), "dispatch-account-token")
		rotateAccountToken(t, tokenFile, firstToken)
		refreshing, refreshingKey := rig.ownDispatch(t, "Role-route sends on a refreshed token", func(input *DepsInput) { input.EnvoyAccountTokenFile = tokenFile })
		before := len(rig.sends.answered())
		first := refreshing.roleMessage(t, refreshingKey, role, "Principal message before the rotation")
		if got := first.Deliveries[0]; got.State != "sent" || got.SessionID != holder.ID || got.Error != nil {
			t.Fatalf("the send on the first token = %+v, want sent to %s", got, holder.ID)
		}
		rotatedToken := rig.server.TokenUntil(t, listenerservertest.DispatchPrincipal, time.Now().Add(2*time.Hour))
		if rotatedToken == firstToken {
			t.Fatal("premise: the issuer minted the same token twice")
		}
		rotateAccountToken(t, tokenFile, rotatedToken)
		second := refreshing.roleMessage(t, refreshingKey, role, "Principal message after the rotation")
		if got := second.Deliveries[0]; got.State != "sent" || got.SessionID != holder.ID || got.Error != nil {
			t.Fatalf("the send after the rotation = %+v, want sent to %s on the rotated token", got, holder.ID)
		}
		sent := rig.sends.answered()[before:]
		if len(sent) != 2 || sent[0].authorize != "Bearer "+firstToken || sent[1].authorize != "Bearer "+rotatedToken {
			t.Fatalf("Dispatch made %d sends, the first on the first token %t and the second on the rotated token %t: want one on each",
				len(sent), len(sent) > 0 && sent[0].authorize == "Bearer "+firstToken, len(sent) > 1 && sent[1].authorize == "Bearer "+rotatedToken)
		}
		texts := []string{"Principal message before the rotation", "Principal message after the rotation"}
		receivedOnce(t, holder, role, holder.Heard(t, texts), texts...)
	})

	t.Run("(6) Dispatch resolved holder A and B takes R before the send arrives: it is kept for R, answered 202 kept, and B receives it once", func(t *testing.T) {
		const role = "route-moved"
		holder := rig.register(t, "ses_route_moved_a", "Holder A")
		rig.server.Claim(t, holder.ID, role)
		next := rig.register(t, "ses_route_moved_b", "Holder B")
		claimed := make(chan error, 1)
		rig.sends.beforeNextSend(func() { claimed <- rig.server.ClaimFor(next.ID, role) })
		before := len(rig.sends.answered())

		message := rig.roleMessage(t, key, role, "Moved message")
		if err := testwait.Receive(t, "B's claim of "+role+", made after Dispatch resolved A and before the send reached the listener", claimed); err != nil {
			t.Fatal(err)
		}
		answers := rig.sends.answered()[before:]
		var answer struct {
			Recipient string `json:"recipient"`
			Kept      bool   `json:"kept"`
			KeptUntil int64  `json:"kept_until"`
		}
		if len(answers) != 1 || json.Unmarshal([]byte(answers[0].body), &answer) != nil ||
			answers[0].status != http.StatusAccepted || !answer.Kept || answer.KeptUntil == 0 || answer.Recipient != holder.ID {
			t.Errorf("the listener answered the send %+v, want one 202 kept for role %s naming %s and kept_until", answers, role, holder.ID)
		}
		if got := message.Deliveries[0]; got.State != "sent" || got.SessionID != holder.ID || got.Error != nil {
			t.Errorf("the attempt = %+v, want sent, naming %s, the holder Dispatch resolved", got, holder.ID)
		}
		receivedOnce(t, next, role, next.Heard(t, []string{"Moved message"}), "Moved message")
		// A's stand-in takes what the stream holds on A's agent subject alone, and the listener kept
		// the send on the role's kept lane, whose handover forwards it to the role's holder, B. So
		// once B's copy has arrived, A's subject holds no copy, and a marker stored there reaches A
		// with no copy before it.
		if stored := rig.server.StoredForSession(t, holder.ID, "Moved message"); stored != 0 {
			t.Errorf("A's agent subject holds %d copies of the message kept for %s, want none", stored, role)
		}
		if got := holder.Heard(t, nil, "Moved message")["Moved message"]; len(got) != 0 {
			t.Errorf("A, which no longer holds %s, received the message %d times, want none", role, len(got))
		}
	})

	t.Run("(7) Dispatch with no identity refuses a send for R, naming the setting, and sends nothing unmarked; with its identity the same send is made", func(t *testing.T) {
		const role = "route-no-identity"
		holder := rig.register(t, "ses_route_no_identity", "Holder")
		rig.server.Claim(t, holder.ID, role)
		shared, sharedKey := rig.ownDispatch(t, "Role-route sends with no identity", func(input *DepsInput) { input.EnvoyToken = listenerservertest.SharedToken })
		before := len(rig.sends.answered())
		refused := shared.roleMessage(t, sharedKey, role, "No-identity message")
		got := refused.Deliveries[0]
		if got.State != "failed" || got.Error == nil || !strings.Contains(*got.Error, "ENVOY_ACCOUNT_TOKEN_FILE") ||
			!strings.Contains(*got.Error, "Dispatch's identity at the Envoy listener") {
			t.Fatalf("the send for %s from a Dispatch with no identity = %+v, want failed, its reason naming ENVOY_ACCOUNT_TOKEN_FILE and the README section", role, got)
		}
		// Dispatch refuses a send for a role it presents no identity for before it calls the
		// listener (dispatchenvoy.ErrNoListenerIdentity), and every send that reaches the listener
		// passes the rig's sendWatch: none reached it.
		if sent := rig.sends.answered()[before:]; len(sent) != 0 {
			t.Fatalf("a Dispatch with no identity made %d sends to the listener for the send for %s it refused (%+v), want none", len(sent), role, sent)
		}
		sent := rig.roleMessage(t, key, role, "Identity message")
		if got := sent.Deliveries[0]; got.State != "sent" || got.SessionID != holder.ID || got.Error != nil {
			t.Fatalf("control: the send for %s from a Dispatch with its identity = %+v, want sent to %s", role, got, holder.ID)
		}
		// The send with Dispatch's identity is the later action: its copy, and the marker after it,
		// reach the holder after any copy of the refused send.
		frames := holder.Heard(t, []string{"Identity message"}, "No-identity message")
		if unmarked := frames["No-identity message"]; len(unmarked) != 0 {
			t.Fatalf("the holder received %d copies of a send Dispatch refused, the first marked %q; want none", len(unmarked), roleOf(unmarked))
		}
		receivedOnce(t, holder, role, frames, "Identity message")
	})

	// sendAfterRelease has the role's claim deleted, as the reaper deletes a released pod's,
	// between Dispatch's lookup of role and its send of body, and has the person send body to role.
	// It returns the message as the relay's first try of it left it (roleMessage), and the
	// listener's answer to that try.
	sendAfterRelease := func(t *testing.T, role, body string) (rigMessage, []watchedSend) {
		t.Helper()
		released := make(chan error, 1)
		rig.sends.beforeNextSend(func() { released <- rig.server.ReleaseRole(role) })
		before := len(rig.sends.answered())
		message := rig.roleMessage(t, key, role, body)
		if err := testwait.Receive(t, "the delete of "+role+"'s claim, made after Dispatch's lookup and before the send reached the listener", released); err != nil {
			t.Fatalf("delete role %s's claim: %v", role, err)
		}
		// The first answer after before is the relay's first try's, the one the delete went
		// before: a later one is a try the relay's back-off brought round since.
		return message, rig.sends.answered()[before : before+1]
	}
	// releasedBeforeSend is sendAfterRelease, and it fails the test unless the listener refused the
	// send 404 with code role_not_kept and kept nothing, and Dispatch kept the attempt pending.
	releasedBeforeSend := func(t *testing.T, role, body string) rigMessage {
		t.Helper()
		message, answers := sendAfterRelease(t, role, body)
		requireNotKept(t, answers, role)
		if got := rig.server.StoredForRole(t, role, ""); got != 0 {
			t.Fatalf("role %s's kept lane holds %d copies after the refused send; want none", role, got)
		}
		if got := message.Deliveries[0]; got.State != "pending" || got.Error != nil {
			t.Fatalf("the attempt = %+v, want pending with no error: Dispatch sends it again until a session holds %s", got, role)
		}
		return message
	}
	// settleForTest ends the message's attempt 1 if it is still pending, so the relay's next try of
	// it, on its back-off, sends nothing in a later row.
	settleForTest := func(t *testing.T, message rigMessage) {
		if _, err := rig.database.Pool.Exec(context.Background(), `
			update message_deliveries set state = 'failed', error = 'ended by the test'
			where message_id = $1 and attempt = 1 and state = 'pending'`, message.ID); err != nil {
			t.Errorf("end message %s's pending attempt: %v", message.ID, err)
		}
	}
	// resumeAfter moves the message's attempt back by age, as if it had opened that long ago, and
	// returns the listener's answers to the sends from then until the relay's next try of it after
	// the move, or, with untilSettled, until the relay settles it. The relay tries a backed-off
	// attempt again on its own back-off (retry.Delay) and judges the role's hour by the attempt's
	// age.
	resumeAfter := func(t *testing.T, message rigMessage, age time.Duration, untilSettled bool) []watchedSend {
		t.Helper()
		if _, err := rig.database.Pool.Exec(t.Context(), `
			update message_deliveries set created_at = now() - make_interval(secs => $2)
			where message_id = $1 and attempt = 1`, message.ID, age.Seconds()); err != nil {
			t.Fatalf("move message %s's attempt back by %s: %v", message.ID, age, err)
		}
		before := len(rig.sends.answered())
		moved := rig.awaitTry(t, "message "+message.ID+"'s attempt as the move left it", messageTry, func(relayTry) bool { return true }, message.ID)
		rig.awaitTry(t, "the relay's next try of message "+message.ID, messageTry, func(try relayTry) bool {
			return settled(try) || (!untilSettled && try.tries > moved.tries)
		}, message.ID)
		return rig.sends.answered()[before:]
	}
	// requireEachNotKept fails the test unless answers holds a send's answer and each is the
	// listener's refusal that kept nothing (requireNotKept): the relay may have tried the attempt
	// more than once in the window answers covers, on its own back-off.
	requireEachNotKept := func(t *testing.T, answers []watchedSend, role string) {
		t.Helper()
		if len(answers) == 0 {
			t.Fatalf("the listener answered no send for role %s, want each refused 404 role_not_kept", role)
		}
		for _, answer := range answers {
			requireNotKept(t, []watchedSend{answer}, role)
		}
	}
	// attemptOf is the message's attempt 1 as Dispatch's store holds it now.
	attemptOf := func(t *testing.T, message rigMessage) (state string, failure *string) {
		t.Helper()
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select state, error from message_deliveries where message_id = $1 and attempt = 1`, message.ID,
		).Scan(&state, &failure); err != nil {
			t.Fatalf("read message %s's attempt: %v", message.ID, err)
		}
		return state, failure
	}

	t.Run("(8) Dispatch resolved holder A and R's claim is gone before the send arrives: the send is refused 404 with code role_not_kept and nothing kept, and the attempt stays pending", func(t *testing.T) {
		const role = "route-released"
		holder := rig.register(t, "ses_route_released_a", "Holder A")
		rig.server.Claim(t, holder.ID, role)
		message := releasedBeforeSend(t, role, "Released message")
		// The relay tries this pending attempt again on its back-off, which would send it in the
		// rows after this one; it is settled here so the sends of each of them are the attempt the
		// row is about.
		testcleanup.Add(t, func() { settleForTest(t, message) })
	})

	t.Run("(8a) R's claim is gone before Dispatch's send arrives and B takes R inside the hour: B receives the message once and the attempt is sent", func(t *testing.T) {
		const role = "route-released-taken"
		holder := rig.register(t, "ses_route_released_taken_a", "Holder A")
		rig.server.Claim(t, holder.ID, role)
		message, _ := sendAfterRelease(t, role, "Taken message")
		next := rig.register(t, "ses_route_released_taken_b", "Holder B")
		rig.server.Claim(t, next.ID, role)
		resumeAfter(t, message, 2*time.Minute, true)
		receivedOnce(t, next, role, next.Heard(t, []string{"Taken message"}), "Taken message")
		if state, failure := attemptOf(t, message); state != "sent" || failure != nil {
			t.Fatalf("the attempt is %s (error %v) once B holds %s, want sent", state, failure, role)
		}
	})

	t.Run("(8b) R's claim is gone before the send arrives and no session takes R: each try of the relay inside the hour sends again and keeps the attempt pending, and the first send past the hour settles it failed with the listener's reason", func(t *testing.T) {
		const role = "route-released-unclaimed"
		holder := rig.register(t, "ses_route_released_unclaimed_a", "Holder A")
		rig.server.Claim(t, holder.ID, role)
		message := releasedBeforeSend(t, role, "Unclaimed message")

		requireEachNotKept(t, resumeAfter(t, message, 2*time.Minute, false), role)
		if state, failure := attemptOf(t, message); state != "pending" || failure != nil {
			t.Fatalf("the attempt is %s (error %v) after a try inside the hour, want pending", state, failure)
		}
		requireEachNotKept(t, resumeAfter(t, message, 61*time.Minute, true), role)
		state, failure := attemptOf(t, message)
		if state != "failed" || failure == nil || !strings.Contains(*failure, "nothing was kept, because the send names no source_session") {
			t.Fatalf("the attempt is %s (error %v) after a try past the hour, want failed naming why nothing was kept", state, failure)
		}
	})

	t.Run("(8c) an off-route comment mention survives a holder gap or fails at its bound", func(t *testing.T) {
		for _, recoverHolder := range []bool{true, false} {
			name := "the holder returns inside the hour"
			if !recoverHolder {
				name = "no holder returns inside the hour"
			}
			t.Run(name, func(t *testing.T) {
				role := fmt.Sprintf("route-gap-mention-%t", recoverHolder)
				body := "Off-route mention " + role
				holder := rig.register(t, "ses_"+role+"_a", "Holder A")
				rig.server.Claim(t, holder.ID, role)
				released := make(chan error, 1)
				rig.sends.beforeNextSend(func() { released <- rig.server.ReleaseRole(role) })
				before := len(rig.sends.answered())
				response := rig.asHuman(t, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
					"body": body, "delivery": rigDeliveryMode, "mentions": []map[string]any{{"target": "role:" + role}},
				})
				if response.Code != http.StatusCreated {
					t.Fatalf("create comment: status %d, body %s", response.Code, response.Body.String())
				}
				comment := decodeRigBody[rigComment](t, response)
				testwait.Eventually(t, "the listener answers the comment's first send", func() bool {
					return len(rig.sends.answered()) > before
				})
				if err := testwait.Receive(t, "the delete of "+role+"'s claim, made before the mention's send reached the listener", released); err != nil {
					t.Fatalf("delete role claim before send: %v", err)
				}
				requireNotKept(t, rig.sends.answered()[before:before+1], role)
				// The relay backs the refused try off: the attempt stays pending under the claim
				// the relay keeps while its delivery intent is pending, so no older build's sender,
				// which takes only a claim-free attempt, sends it again, and it is tried again on the
				// relay's back-off.
				backedOff := rig.awaitTry(t, "the relay to back the refused mention off", mentionTry, tried, comment.ID, "role:"+role)
				if got := backedOff.attempt; got.State != "pending" || got.Error != nil || backedOff.tries < 1 || !backedOff.claimed {
					t.Fatalf("after the refusal: %s; want the original attempt pending under the relay's claim, its try backed off", backedOff)
				}
				age := 61 * time.Minute
				if recoverHolder {
					age = 2 * time.Minute
				}
				if _, err := rig.database.Pool.Exec(t.Context(), `
					update comment_deliveries set created_at = now() - make_interval(secs => $3)
					where comment_id = $1 and target = $2 and attempt = 1`, comment.ID, "role:"+role, age.Seconds()); err != nil {
					t.Fatalf("set the mention attempt's age: %v", err)
				}
				if recoverHolder {
					next := rig.register(t, "ses_"+role+"_b", "Holder B")
					rig.server.Claim(t, next.ID, role)
					receivedOnce(t, next, role, next.Heard(t, []string{body}), body)
					sent := rig.awaitTry(t, "the relay to settle the mention once B holds "+role, mentionTry, settled, comment.ID, "role:"+role)
					if got := sent.attempt; got.State != "sent" || got.Error != nil {
						t.Fatalf("after B claims the role: %s; want sent", sent)
					}
					return
				}
				failed := rig.awaitTry(t, "the relay to settle the mention past the hour", mentionTry, settled, comment.ID, "role:"+role)
				if got := failed.attempt; got.State != "failed" || got.Error == nil || !strings.Contains(*got.Error, "nothing was kept, because the send names no source_session") {
					t.Fatalf("after the hour: %s; want failed with the listener's reason", failed)
				}
			})
		}
	})

	t.Run("(10) Dispatch's token file holds no token when a send for R starts and a live one moments later: the attempt is tried again and sent, marked", func(t *testing.T) {
		const role, text = "route-token-late", "Message sent once the token is there"
		holder := rig.register(t, "ses_route_token_late", "Holder")
		rig.server.Claim(t, holder.ID, role)
		path := filepath.Join(t.TempDir(), "dispatch-account-token")
		late, lateKey := rig.ownDispatch(t, "Role-route sends before the token is there", func(input *DepsInput) { input.EnvoyAccountTokenFile = path })
		// The relay's first try finds the file empty and backs the attempt off (an account token
		// Dispatch could not present is tried again); the kubelet's first write of the projected
		// token comes then, the file written whole and renamed into place, and the relay's next
		// try, on its back-off, presents it.
		message := late.roleMessage(t, lateKey, role, text)
		if got := message.Deliveries[0]; got.State != "pending" || got.Error != nil {
			t.Fatalf("premise: the first try with no token in the file left the attempt %+v, want pending, backed off", got)
		}
		rotateAccountToken(t, path, rig.server.Token(t, listenerservertest.DispatchPrincipal))
		late.readRoleMessage(t, &message, "the relay to settle the message once the token file holds a token", settled)
		if got := message.Deliveries[0]; got.State != "sent" || got.SessionID != holder.ID || got.Error != nil {
			t.Fatalf("the attempt begun before the token file held a token = %+v, want sent to %s once the file held one", got, holder.ID)
		}
		frames := holder.Heard(t, []string{text})[text]
		if len(frames) != 1 || frames[0].Envelope.Role != role {
			t.Fatalf("the holder received %d copies, the first marked %q; want one copy marked %s", len(frames), roleOf(frames), role)
		}
	})
}

// Dispatch on its Google identity (ENVOY_ACCOUNT_GOOGLE_AUDIENCE) whose metadata server does not
// answer for a moment, as one that restarts does: the attempt of a send for a role is tried again
// and sent, marked, through the listener's own binary, which verifies the identity token the
// metadata server then mints as Dispatch's principal.
func TestADispatchSendForARoleOnItsGoogleIdentityIsTriedAgainUntilTheMetadataServerAnswers(t *testing.T) {
	// Not parallel: t.Setenv sets GCE_METADATA_HOST for the whole process, since googleidentity
	// reads the metadata server's host from the process's environment alone, and t.Setenv refuses
	// a test that runs in parallel.
	rig := newDispatchSendRig(t, nil, nil)
	const role, text = "route-metadata-outage", "Message sent once the metadata server answers"
	holder := rig.register(t, "ses_route_metadata_outage", "Holder")
	rig.server.Claim(t, holder.ID, role)
	// The metadata server drops its first four connections, as one that restarts does, and then
	// mints the identity token the listener verifies as Dispatch's principal.
	token := rig.server.Token(t, listenerservertest.DispatchPrincipal)
	var asked atomic.Int32
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) <= 4 {
			if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Metadata-Flavor", "Google")
		switch r.URL.Path {
		case "/computeMetadata/v1/instance/service-accounts/default/identity":
			_, _ = w.Write([]byte(token))
		case "/computeMetadata/v1/instance/service-accounts/default/email":
			_, _ = w.Write([]byte("dispatch@example-project.iam.gserviceaccount.com"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer metadata.Close()
	t.Setenv(googleidentity.MetadataHostVar, strings.TrimPrefix(metadata.URL, "http://"))
	google, key := rig.ownDispatch(t, "Role-route sends on Google identity", func(input *DepsInput) {
		input.EnvoyAccountTokenFile = ""
		input.EnvoyGoogleAudience = "envoy-listener"
	})
	// The relay backs the attempt off on each try the metadata server drops and tries it again on
	// its back-off until one presents the token.
	message := google.roleMessage(t, key, role, text)
	google.readRoleMessage(t, &message, "the relay to settle the message once the metadata server answers", settled)
	if got := message.Deliveries[0]; got.State != "sent" || got.SessionID != holder.ID || got.Error != nil {
		t.Fatalf("the attempt begun while the metadata server did not answer = %+v, want sent to %s once it answered", got, holder.ID)
	}
	if n := asked.Load(); n <= 4 {
		t.Fatalf("the metadata server was asked %d times, want more than the 4 it dropped", n)
	}
	frames := holder.Heard(t, []string{text})[text]
	if len(frames) != 1 || frames[0].Envelope.Role != role {
		t.Fatalf("the holder received %d copies, the first marked %q; want one copy marked %s", len(frames), roleOf(frames), role)
	}
}
