package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The credential_requests view's tests run a real server whose secrets broker is a fake
// (newFakeBrokerRig), on a fake clock standing still: the server's clock, which the list hub and
// the broker readers run on. So a broker read comes when the view starts, when the test moves the
// clock to the reader's next period, or when a decision asks for one, and at no other moment, and
// a marked view reads once the test moves the clock past the hub's quiet (passQuiet). The test
// changes the fake broker's answer only between two reads it has seen end. The server hears the
// decisions announced on CredentialsDecidedChannel through a listener hub on its database, as
// cmd/dispatch's shared one carries them, which has LISTENed before the rig answers.

const pendingRoute = "GET /v1/pending"

// credentialViewRig is that server, behind a real listener so a page's socket reaches it, with the
// notes its broker readers send: each read's end, and each decision's notification it heard; and
// the payload of each notification its listener hub handed on.
type credentialViewRig struct {
	*liveSocketRig
	broker *fakeBrokerRig
	clock  *clocktest.Fake
	// t0 is the clock's moment as the rig starts, where it stands until the test moves it.
	t0           time.Time
	reads, heard chan credentialReaderNote
	notified     chan string
}

// newCredentialViewRig starts the rig on options, its fake broker listing pending for anyone.
func newCredentialViewRig(t *testing.T, options testServerOptions, pending ...wire.PendingEntry) *credentialViewRig {
	t.Helper()
	broker := newFakeBrokerRig(t)
	broker.bodyByRoute[pendingRoute] = pendingBody(t, pending...)
	fake := clocktest.New(time.Now())
	options.store = storetest.Open(t)
	options.agentSecretsURL, options.clock = broker.server.URL, fake
	decisions, notified := listenForCredentialDecisions(t, options.store)
	options.credentialDecisions = decisions
	rig := &credentialViewRig{
		broker: broker, clock: fake, t0: fake.Now(), notified: notified,
		reads: make(chan credentialReaderNote, 1024), heard: make(chan credentialReaderNote, 64),
	}
	rig.liveSocketRig = newLiveSocketRig(t, options, nil)
	rig.served.brokerReaders.observe = rig.observe
	return rig
}

// credentialDecisionsListener is the application_name of the connection a rig's listener hub
// holds, which a test ends to make the hub LISTEN on a new one.
const credentialDecisionsListener = "credential decisions test"

// listenForCredentialDecisions is what a process on database hears on CredentialsDecidedChannel,
// through a listener hub of its own registered as cmd/dispatch registers it on the shared one, on
// a connection named credentialDecisionsListener, and the payload of each notification the hub
// handed it, once it holds that one: the hub calls a channel's handlers in the order they
// registered. It answers once the hub has LISTENed, and the hub stops at the test's end, before
// the database closes.
func listenForCredentialDecisions(t *testing.T, database *store.Store) (*CredentialDecisions, chan string) {
	t.Helper()
	decisions := NewCredentialDecisions()
	notified := make(chan string, 64)
	hub := &pglisten.Hub{Owner: "credential decisions test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, credentialDecisionsListener)
	}}
	hub.Handle(CredentialsDecidedChannel, decisions.Note)
	hub.Handle(CredentialsDecidedChannel, func(payload string) { offerNote(notified, payload) })
	hub.OnConnected(decisions.Connected)
	connected := make(chan struct{})
	hub.OnConnected(sync.OnceFunc(func() { close(connected) }))
	ctx, stop := context.WithCancel(context.Background())
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		hub.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		stop()
		testwait.Receive(t, "the listener hub to stop", ran)
	})
	testwait.Receive(t, "the listener hub's LISTEN", connected)
	return decisions, notified
}

func (rig *credentialViewRig) observe(note credentialReaderNote) {
	notes := map[string]chan credentialReaderNote{"read": rig.reads, "heard": rig.heard}[note.what]
	select {
	case notes <- note:
	default:
	}
}

// subscribe subscribes conn's sub to a credential_requests view for actor on the server's own hub,
// as the socket of a page that actor's credential opened does.
func (rig *credentialViewRig) subscribe(t *testing.T, conn *fakeLiveConn, actor model.Actor, sub string) {
	t.Helper()
	if !rig.served.listHub.Subscribe(t.Context(), conn, actor, liveSubscribe(sub, credentialRequestsView(), "")) {
		t.Fatalf("subscribe %s to a credential_requests view: refused", sub)
	}
}

// nextRead is the next broker read's end, once the marks it made are made.
func (rig *credentialViewRig) nextRead(t *testing.T, what string) credentialReaderNote {
	t.Helper()
	return testwait.Receive(t, what, rig.reads)
}

// noReadQueued fails when a broker read has ended that the test has not taken. It waits for
// nothing.
func (rig *credentialViewRig) noReadQueued(t *testing.T, after string) {
	t.Helper()
	select {
	case note := <-rig.reads:
		t.Fatalf("after %s, a broker read for %s ended", after, note.login)
	default:
	}
}

// pendingReads is how many times the fake broker was asked for a list.
func (rig *credentialViewRig) pendingReads() int {
	count := 0
	for _, relay := range rig.broker.relaysSince(0) {
		if relay.route == pendingRoute {
			count++
		}
	}
	return count
}

// setPending makes the fake broker list pending from its next read on. The test calls it only
// between two reads it has seen end.
func (rig *credentialViewRig) setPending(t *testing.T, pending ...wire.PendingEntry) {
	t.Helper()
	rig.broker.bodyByRoute[pendingRoute] = pendingBody(t, pending...)
}

// moveTo moves the clock to at once a timer is armed for it.
func (rig *credentialViewRig) moveTo(t *testing.T, what string, at time.Time) {
	t.Helper()
	rig.clock.AwaitArmedAt(t, what, at)
	rig.clock.Set(at)
}

// passQuiet moves the clock past the hub's quiet once a marked view has armed its read there, so
// the view reads the rows its broker reader holds.
func (rig *credentialViewRig) passQuiet(t *testing.T) {
	t.Helper()
	rig.moveTo(t, "the marked view's read", rig.clock.Now().Add(viewQuiet))
}

func credentialRequestsView() LiveView {
	return LiveView{DeliveryLiveView: DeliveryLiveView{Kind: credentialRequestsLiveView}}
}

// credentialNoon is the moment the rows of a test are asked at, or an hour or so from it.
var credentialNoon = time.Date(2026, time.October, 3, 12, 0, 0, 0, time.UTC)

// credentialRow is one row of the broker's list, as the broker writes a secret request's.
func credentialRow(id, state string, requested time.Time) wire.PendingEntry {
	enrollment := "6f1c2a4e-8b3d-4c5e-9f7a-1b2c3d4e5f60"
	return wire.PendingEntry{
		RecordID: id, Kind: "agent_secret", Identifiers: []string{"GITHUB_TOKEN"}, RequestedAt: requested,
		Session:    wire.RecordSessionResp{Enrollment: &enrollment},
		ApproveURL: "https://broker.internal.example/approve/" + id, State: state, ExpiresAt: requested.Add(2 * time.Hour),
		Reason: "push the fix branch",
	}
}

// pendingBody is the broker's GET /v1/pending answer listing rows in the order given.
func pendingBody(t *testing.T, rows ...wire.PendingEntry) string {
	t.Helper()
	if rows == nil {
		rows = []wire.PendingEntry{}
	}
	body, err := json.Marshal(wire.PendingResponse{Pending: rows})
	if err != nil {
		t.Fatalf("encode the broker's list: %v", err)
	}
	return string(body)
}

// credentialBodyOf decodes a snapshot's body as a credential_requests view's.
func credentialBodyOf(t *testing.T, raw json.RawMessage) credentialRequestsLiveBody {
	t.Helper()
	var body credentialRequestsLiveBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode a credential_requests body from %s: %v", raw, err)
	}
	return body
}

func recordIDs(rows []wire.PendingEntry) []string {
	ids := make([]string, len(rows))
	for i, row := range rows {
		ids[i] = row.RecordID
	}
	return ids
}

// listSnapshot is conn's next frame, which must be sub's snapshot.
func listSnapshot(t *testing.T, conn *fakeLiveConn, sub string) DeliveryLiveSnapshot {
	t.Helper()
	snapshot, ok := conn.listFrame(t, "the snapshot of "+sub).(DeliveryLiveSnapshot)
	if !ok || snapshot.Sub != sub || snapshot.Seq != "1" {
		t.Fatalf("the first frame of %s is %+v, want its snapshot with seq 1", sub, snapshot)
	}
	return snapshot
}

// listDelta is conn's next frame, which must be a delta of sub.
func listDelta(t *testing.T, conn *fakeLiveConn, sub string) DeliveryLiveDelta {
	t.Helper()
	frame := conn.listFrame(t, "a delta of "+sub)
	delta, ok := frame.(DeliveryLiveDelta)
	if !ok || delta.Sub != sub {
		t.Fatalf("frame = %+v, want a delta of %s", frame, sub)
	}
	return delta
}

// The view lists the reader's own requests, as the broker lists them for the reader's canonical
// login, and its body is the route's answer to the same reader, in the view's order: pending rows,
// a row with no state among them, before expired ones, each newest first, then by record id,
// whatever order the broker sent.
func TestACredentialViewListsTheReadersOwnRequestsInTheViewsOrder(t *testing.T) {
	t.Parallel()
	noon := credentialNoon
	// The broker's order, and none of the view's: an expired row first, two rows asked at one
	// moment, and a row from a broker from before states, which is pending.
	rig := newCredentialViewRig(t, testServerOptions{},
		credentialRow("rec-e", "expired", noon.Add(2*time.Hour)),
		credentialRow("rec-d", "expired", noon.Add(-time.Hour)),
		credentialRow("rec-b", "pending", noon),
		credentialRow("rec-c", "pending", noon.Add(time.Hour)),
		credentialRow("rec-a", "", noon),
	)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	client.send(t, liveSubscribe("c", credentialRequestsView(), ""))
	snapshot := client.snapshot(t, "c")
	rig.nextRead(t, "the view's broker read")
	if asked := rig.broker.lastQuery; !strings.Contains(asked, "approver=alice&") {
		t.Errorf("the view asked the broker for %q, want the reader's own login's list", asked)
	}

	route := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, "alice")
	if route.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/credential-requests?approver=me: status=%d body=%s", route.Code, route.Body.String())
	}
	answer := decodeBody[wire.PendingResponse](t, route)
	byID := map[string]wire.PendingEntry{}
	for _, row := range answer.Pending {
		byID[row.RecordID] = row
	}
	var want []wire.PendingEntry
	for _, id := range []string{"rec-c", "rec-a", "rec-b", "rec-e", "rec-d"} {
		want = append(want, byID[id])
	}
	wantPending, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var body struct {
		Pending json.RawMessage `json:"pending"`
		Total   int             `json:"total"`
		Broker  string          `json:"broker"`
	}
	if err := json.Unmarshal(snapshot.Body, &body); err != nil {
		t.Fatalf("decode the snapshot's body %s: %v", snapshot.Body, err)
	}
	if !bytes.Equal(body.Pending, wantPending) {
		t.Errorf("the view's pending = %s\nwant the route's rows in the view's order: %s", body.Pending, wantPending)
	}
	if body.Total != 5 || body.Broker != credentialBrokerAnswered {
		t.Errorf("the view's total and broker = %d, %q; want 5, answered", body.Total, body.Broker)
	}
}

// Three subscriptions of one reader, two tabs of a person's cookie and one of a narrower token of
// theirs, which hold two views, cost one broker read as the first starts and one each 15 s after:
// five reads while the clock moves 60 s.
func TestACredentialViewReadsTheBrokerOnceEachFifteenSecondsForEveryTabOfItsReader(t *testing.T) {
	t.Parallel()
	rig := newCredentialViewRig(t, testServerOptions{}, credentialRow("rec-1", "pending", credentialNoon))
	alice := "alice"
	narrow := model.Actor{Kind: "session", ID: "ses-narrow", Owner: &alice, Credential: &model.Credential{
		Scopes: []string{model.ScopePerson}, Session: "ses-narrow", Projects: []string{"PUB"},
	}}
	for index, actor := range []model.Actor{aliceCookie, aliceCookie, narrow} {
		conn, sub := newFakeLiveConn(), fmt.Sprintf("tab-%d", index+1)
		rig.subscribe(t, conn, actor, sub)
		listSnapshot(t, conn, sub)
	}
	if got := listViewCount(rig.served.listHub); got != 2 {
		t.Fatalf("the hub holds %d views, want 2: the cookie's tabs share one, and the narrower token holds its own", got)
	}
	rig.nextRead(t, "the broker read as the first view starts")
	for period := 1; period <= 4; period++ {
		rig.noReadQueued(t, fmt.Sprintf("%d s", 15*(period-1)))
		rig.moveTo(t, fmt.Sprintf("the broker reader's read %d s after the first", 15*period), rig.t0.Add(time.Duration(period)*credentialBrokerPeriod))
		rig.nextRead(t, fmt.Sprintf("the broker read at %d s", 15*period))
	}
	rig.noReadQueued(t, "60 s")
	if got := rig.pendingReads(); got != 5 {
		t.Errorf("the broker was read %d times in 60 s for three subscriptions of one reader, want 5", got)
	}
}

// A decision or a dismissal through Dispatch, by either version of the API, reads the deciding
// person's list again at once, with the clock standing still, and the view's next frame drops the
// request. The decision's own notification, which names this process and which this process hears
// too, reads nothing more.
func TestADecisionThroughDispatchReadsTheBrokerAtOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, method, path, brokerRoute string
		body                            any
		state                           string
	}{
		{"approve", http.MethodPost, "/api/v1/credential-requests/rec-1/approve", "POST /v1/credential-requests/rec-1/approve", map[string]any{}, "pending"},
		{"deny", http.MethodPost, "/api/v1/credential-requests/rec-1/deny", "POST /v1/credential-requests/rec-1/deny", map[string]any{}, "pending"},
		{"dismiss", http.MethodPost, "/api/v1/credential-requests/rec-1/dismiss", "POST /v1/credential-requests/rec-1/dismiss", nil, "expired"},
		{"v2 approved", http.MethodPut, "/api/v2/credential-requests/rec-1/state", "POST /v1/credential-requests/rec-1/approve", map[string]any{"state": "approved"}, "pending"},
		{"v2 denied", http.MethodPut, "/api/v2/credential-requests/rec-1/state", "POST /v1/credential-requests/rec-1/deny", map[string]any{"state": "denied"}, "pending"},
		{"v2 dismissed", http.MethodPut, "/api/v2/credential-requests/rec-1/state", "POST /v1/credential-requests/rec-1/dismiss", map[string]any{"state": "dismissed"}, "expired"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			decided, other := credentialRow("rec-1", row.state, credentialNoon), credentialRow("rec-2", "pending", credentialNoon.Add(-time.Hour))
			rig := newCredentialViewRig(t, testServerOptions{}, decided, other)
			conn := newFakeLiveConn()
			rig.subscribe(t, conn, aliceCookie, "c")
			listSnapshot(t, conn, "c")
			rig.nextRead(t, "the broker read as the view starts")

			rig.setPending(t, other)
			if response := dispatchRequest(t, rig.handler, row.method, row.path, row.body, "alice"); response.Code != http.StatusOK {
				t.Fatalf("%s %s: status=%d body=%s", row.method, row.path, response.Code, response.Body.String())
			}
			if read := rig.nextRead(t, "the broker read the decision asks for, the clock standing still"); read.login != "alice" || read.failed {
				t.Fatalf("the read after the decision = %+v, want an answered read of alice's list", read)
			}
			rig.passQuiet(t)
			delta := listDelta(t, conn, "c")
			if changes := delta.Items["pending"]; !slices.Equal(changes.Remove, []string{"rec-1"}) || len(changes.Upsert) != 0 {
				t.Errorf("the delta after the decision changes pending by %+v, want rec-1 removed alone", changes)
			}
			if heard := testwait.Receive(t, "the decision's own notification", rig.heard); heard.login != "alice" || heard.kicked {
				t.Errorf("the decision's own notification = %+v, want alice's, reading nothing more", heard)
			}
			own := credentialsDecided{Login: "alice", Process: rig.served.deps.CredentialDecisions.process}
			if decided := decidedOf(t, testwait.Receive(t, "the listener hub's own notification", rig.notified)); decided != own {
				t.Errorf("the decision's own notification = %+v, want %+v: alice's, naming this process", decided, own)
			}
			rig.noReadQueued(t, "the decision's own notification")
			if got := rig.pendingReads(); got != 2 {
				t.Errorf("the broker was read %d times, want 2: as the view started, and once for the decision", got)
			}
			if !slices.ContainsFunc(rig.broker.relaysSince(0), func(relay credentialRelay) bool { return relay.route == row.brokerRoute }) {
				t.Errorf("the broker was never sent %s", row.brokerRoute)
			}
		})
	}
}

// secondCredentialProcess is a second Dispatch process on database, relaying the credential pages
// to brokerURL, and answers its handler. It announces its decisions on CredentialsDecidedChannel
// under a process id of its own, and no listener hub hands it any.
func secondCredentialProcess(t *testing.T, database *store.Store, brokerURL string) http.Handler {
	t.Helper()
	handler, _, _ := newTestServer(t, testServerOptions{
		store: storetest.SecondProcess(t, database), agentSecretsURL: brokerURL, credentialDecisions: NewCredentialDecisions(),
	})
	return handler
}

// decidedPayload is the payload of a notification on CredentialsDecidedChannel of login's decision
// through process.
func decidedPayload(t *testing.T, login, process string) string {
	t.Helper()
	payload, err := json.Marshal(credentialsDecided{Login: login, Process: process})
	if err != nil {
		t.Fatalf("encode a notification's payload: %v", err)
	}
	return string(payload)
}

// decidedOf decodes payload, a notification the listener hub handed on.
func decidedOf(t *testing.T, payload string) credentialsDecided {
	t.Helper()
	var decided credentialsDecided
	if err := json.Unmarshal([]byte(payload), &decided); err != nil {
		t.Fatalf("decode the notification %s: %v", payload, err)
	}
	return decided
}

// A dismissal through the other process, which holds no view, reaches the process that holds the
// reader's view through Postgres, as a notification on CredentialsDecidedChannel its listener hub
// hears, and reads the list there at once, with its clock standing still.
func TestADecisionOnTheOtherProcessReadsTheBrokerAtOnce(t *testing.T) {
	t.Parallel()
	expired, other := credentialRow("rec-1", "expired", credentialNoon), credentialRow("rec-2", "pending", credentialNoon.Add(-time.Hour))
	rig := newCredentialViewRig(t, testServerOptions{}, expired, other)
	second := secondCredentialProcess(t, rig.database, rig.broker.server.URL)
	conn := newFakeLiveConn()
	rig.subscribe(t, conn, aliceCookie, "c")
	listSnapshot(t, conn, "c")
	rig.nextRead(t, "the broker read as the view starts")

	rig.setPending(t, other)
	if response := dispatchRequest(t, second, http.MethodPost, "/api/v1/credential-requests/rec-1/dismiss", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("dismiss on the second process: status=%d body=%s", response.Code, response.Body.String())
	}
	if heard := testwait.Receive(t, "the other process's notification", rig.heard); heard.login != "alice" || !heard.kicked {
		t.Fatalf("the notification = %+v, want alice's, reading her list again", heard)
	}
	rig.nextRead(t, "the broker read the notification asks for, the clock standing still")
	rig.passQuiet(t)
	if changes := listDelta(t, conn, "c").Items["pending"]; !slices.Equal(changes.Remove, []string{"rec-1"}) || len(changes.Upsert) != 0 {
		t.Errorf("the delta after the dismissal changes pending by %+v, want rec-1 removed alone", changes)
	}
	if got := rig.pendingReads(); got != 2 {
		t.Errorf("the broker was read %d times, want 2: as the view started, and once for the dismissal", got)
	}
}

// The other process's notification and then this process's own, of one login, which the listener
// hub hands on before the broker readers take either, are taken together and read the list again
// at once: the own one, heard last, takes nothing from the other's. The read this process's own
// dismissal made can have begun before the broker took the other process's dismissal, so that one
// reaches the view only through its notification, with the clock standing still, and the view's
// next frame drops its request. The intake of the decisions heard holds on its note of a decision
// of bob's, who holds no view here, while the two come.
func TestADecisionOnTheOtherProcessHeardWithAnOwnOneReadsTheBrokerAtOnce(t *testing.T) {
	t.Parallel()
	listed := []wire.PendingEntry{
		credentialRow("rec-1", "expired", credentialNoon),
		credentialRow("rec-2", "expired", credentialNoon.Add(-time.Hour)),
	}
	rig := newCredentialViewRig(t, testServerOptions{}, listed...)
	second := secondCredentialProcess(t, rig.database, rig.broker.server.URL)
	const elsewhere = "bob"
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	testcleanup.Add(t, release)
	observe := rig.served.brokerReaders.observe
	rig.served.brokerReaders.observe = func(note credentialReaderNote) {
		observe(note)
		if note.what == "heard" && note.login == elsewhere {
			<-held
		}
	}
	conn := newFakeLiveConn()
	rig.subscribe(t, conn, aliceCookie, "c")
	listSnapshot(t, conn, "c")
	rig.nextRead(t, "the broker read as the view starts")

	rig.served.deps.CredentialDecisions.Note(decidedPayload(t, elsewhere, "a third process"))
	if heard := testwait.Receive(t, "the intake's note of bob's decision, which it holds on", rig.heard); heard.login != elsewhere || heard.kicked {
		t.Fatalf("the intake's first note = %+v, want bob's, reading nothing", heard)
	}
	own := rig.served.deps.CredentialDecisions.process
	if response := dispatchRequest(t, second, http.MethodPost, "/api/v1/credential-requests/rec-2/dismiss", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("dismiss on the second process: status=%d body=%s", response.Code, response.Body.String())
	}
	if decided := decidedOf(t, testwait.Receive(t, "the listener hub's notification of the other process's dismissal", rig.notified)); decided.Login != "alice" || decided.Process == own {
		t.Fatalf("the listener hub handed on %+v, want alice's, naming the other process", decided)
	}
	rig.setPending(t, listed[1])
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/credential-requests/rec-1/dismiss", nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("dismiss on this process: status=%d body=%s", response.Code, response.Body.String())
	}
	rig.nextRead(t, "the broker read the dismissal through this process asks for")
	rig.passQuiet(t)
	if changes := listDelta(t, conn, "c").Items["pending"]; !slices.Equal(changes.Remove, []string{"rec-1"}) || len(changes.Upsert) != 0 {
		t.Errorf("the delta after the dismissal through this process changes pending by %+v, want rec-1 removed alone", changes)
	}
	if decided := decidedOf(t, testwait.Receive(t, "the listener hub's notification of this process's dismissal", rig.notified)); decided != (credentialsDecided{Login: "alice", Process: own}) {
		t.Fatalf("the listener hub handed on %+v, want alice's, naming this process", decided)
	}

	rig.setPending(t)
	release()
	if heard := testwait.Receive(t, "the intake's note of the two notifications, taken together", rig.heard); heard.login != "alice" || !heard.kicked {
		t.Fatalf("the two notifications = %+v, want alice's, reading her list again", heard)
	}
	rig.nextRead(t, "the broker read the other process's dismissal asks for, the clock standing still")
	rig.passQuiet(t)
	if changes := listDelta(t, conn, "c").Items["pending"]; !slices.Equal(changes.Remove, []string{"rec-2"}) || len(changes.Upsert) != 0 {
		t.Errorf("the delta after the other process's dismissal changes pending by %+v, want rec-2 removed alone", changes)
	}
	if got := rig.pendingReads(); got != 3 {
		t.Errorf("the broker was read %d times, want 3: as the view started, and once for each dismissal", got)
	}
}

// heldNotify is a tracer (storetest.Traced) that, once armed, holds its server's next notification
// on CredentialsDecidedChannel before it is sent, until the test lets it go or ends, and then runs
// it on a context already cancelled, so it never goes out, as one that ran out of its bound does
// not. reached closes once it holds one.
type heldNotify struct {
	armed   atomic.Bool
	reached chan struct{}
	release chan struct{}
	ended   <-chan struct{}
	once    sync.Once
}

func newHeldNotify(t *testing.T) *heldNotify {
	held := &heldNotify{reached: make(chan struct{}), release: make(chan struct{}), ended: t.Context().Done()}
	testcleanup.Add(t, held.let)
	return held
}

func (h *heldNotify) let() { h.once.Do(func() { close(h.release) }) }

func (h *heldNotify) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(data.Args) == 0 || data.Args[0] != CredentialsDecidedChannel || !h.armed.CompareAndSwap(true, false) {
		return ctx
	}
	close(h.reached)
	select {
	case <-h.release:
	case <-h.ended:
	}
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (*heldNotify) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A decision's answer waits for no notification to the other processes: with the notification
// held before it is sent, the dismissal answers, and this process's own view reads the list again
// at once, with the clock standing still, and its next frame drops the request.
func TestADecisionAnswersWhileItsNotificationIsHeld(t *testing.T) {
	t.Parallel()
	held := newHeldNotify(t)
	dismissed, kept := credentialRow("rec-1", "expired", credentialNoon), credentialRow("rec-2", "pending", credentialNoon.Add(-time.Hour))
	rig := newCredentialViewRig(t, testServerOptions{tracer: held}, dismissed, kept)
	conn := newFakeLiveConn()
	rig.subscribe(t, conn, aliceCookie, "c")
	listSnapshot(t, conn, "c")
	rig.nextRead(t, "the broker read as the view starts")

	rig.setPending(t, kept)
	held.armed.Store(true)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/credential-requests/rec-1/dismiss", nil, "alice")
	}()
	testwait.Receive(t, "the dismissal's notification, held before it is sent", held.reached)
	if response := testwait.Receive(t, "the dismissal's answer while its notification is held", answered); response.Code != http.StatusOK {
		t.Fatalf("dismiss: status=%d body=%s", response.Code, response.Body.String())
	}
	rig.nextRead(t, "the broker read the dismissal asks for, the clock standing still")
	rig.passQuiet(t)
	if changes := listDelta(t, conn, "c").Items["pending"]; !slices.Equal(changes.Remove, []string{"rec-1"}) || len(changes.Upsert) != 0 {
		t.Errorf("the delta after the dismissal changes pending by %+v, want rec-1 removed alone", changes)
	}
	held.let()
}

// A LISTEN of the listener hub on a new connection reads every login's list again at once, with
// the clock standing still, since a decision announced while the hub had no connection reached
// nobody: with the hub's connection ended, a dismissal the broker lists by its next LISTEN
// reaches the view with no notification of it, and the view's next frame drops its request.
func TestAListenOnANewConnectionReadsTheBrokerAtOnce(t *testing.T) {
	t.Parallel()
	dismissed, kept := credentialRow("rec-1", "expired", credentialNoon), credentialRow("rec-2", "pending", credentialNoon.Add(-time.Hour))
	rig := newCredentialViewRig(t, testServerOptions{}, dismissed, kept)
	conn := newFakeLiveConn()
	rig.subscribe(t, conn, aliceCookie, "c")
	listSnapshot(t, conn, "c")
	rig.nextRead(t, "the broker read as the view starts")

	rig.setPending(t, kept)
	var ended int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where pg_terminate_backend(pid)) from pg_stat_activity
		where datname = current_database() and application_name = $1
	`, credentialDecisionsListener).Scan(&ended); err != nil || ended != 1 {
		t.Fatalf("end the listener hub's connection: ended %d, error %v; want 1 ended", ended, err)
	}
	rig.nextRead(t, "the broker read the hub's LISTEN on a new connection asks for, the clock standing still")
	rig.passQuiet(t)
	if changes := listDelta(t, conn, "c").Items["pending"]; !slices.Equal(changes.Remove, []string{"rec-1"}) || len(changes.Upsert) != 0 {
		t.Errorf("the delta after the new LISTEN changes pending by %+v, want rec-1 removed alone", changes)
	}
	if got := rig.pendingReads(); got != 2 {
		t.Errorf("the broker was read %d times, want 2: as the view started, and once for the new LISTEN", got)
	}
}

// A Dispatch with no broker answers the view a body with no rows, as the route answers null, and
// makes no broker read: no read of the kind is counted, and no broker reader starts.
func TestCredentialViewWithNoBroker(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	rig := newLiveSocketRig(t, testServerOptions{metrics: registry, testHooks: true}, nil)
	client := rig.dialBuild(t, "dev", asUser("alice"))
	client.send(t, liveSubscribe("c", credentialRequestsView(), ""))
	snapshot := client.snapshot(t, "c")
	var body map[string]json.RawMessage
	if err := json.Unmarshal(snapshot.Body, &body); err != nil {
		t.Fatalf("decode the snapshot's body %s: %v", snapshot.Body, err)
	}
	if string(body["pending"]) != "null" || string(body["total"]) != "0" || string(body["broker"]) != `"none"` {
		t.Errorf("the view's body with no broker = %s, want pending null, total 0 and broker none", snapshot.Body)
	}
	if route := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, "alice"); strings.TrimSpace(route.Body.String()) != "null" {
		t.Errorf("the route with no broker = %d %s, want null", route.Code, route.Body.String())
	}
	scraped := scrape(t, registry)
	for _, counter := range []string{listViewReadsMetric, listViewReaderReadsMetric} {
		for line := range strings.SplitSeq(scraped, "\n") {
			if strings.HasPrefix(line, counter+"{") && strings.Contains(line, `kind="credential_requests"`) && !strings.HasSuffix(line, " 0") {
				t.Errorf("with no broker the metrics count a read of the view: %s", line)
			}
		}
	}
	rig.served.brokerReaders.mu.Lock()
	readers := len(rig.served.brokerReaders.readers)
	rig.served.brokerReaders.mu.Unlock()
	if readers != 0 {
		t.Errorf("with no broker %d broker readers run, want none", readers)
	}
}

// A broker read that fails keeps the rows the view holds and says the broker is unavailable; the
// next read that the broker answers says answered, with the rows it moved: a row whose state moved
// from pending to expired is sent whole.
func TestAFailedBrokerReadKeepsTheRowsAndSaysUnavailable(t *testing.T) {
	t.Parallel()
	first, second := credentialRow("rec-1", "pending", credentialNoon), credentialRow("rec-2", "pending", credentialNoon.Add(-time.Hour))
	rig := newCredentialViewRig(t, testServerOptions{}, first, second)
	conn := newFakeLiveConn()
	rig.subscribe(t, conn, aliceCookie, "c")
	if body := credentialBodyOf(t, listSnapshot(t, conn, "c").Body); body.Broker != credentialBrokerAnswered || len(body.Pending) != 2 {
		t.Fatalf("the snapshot = %+v, want both rows, answered", body)
	}
	rig.nextRead(t, "the broker read as the view starts")

	rig.broker.statusByRoute[pendingRoute] = http.StatusServiceUnavailable
	rig.broker.bodyByRoute[pendingRoute] = `{"code":"ISSUER_UNAVAILABLE","error":"the key set of the token's issuer could not be read"}`
	rig.moveTo(t, "the broker reader's second read", rig.t0.Add(credentialBrokerPeriod))
	if read := rig.nextRead(t, "the read the broker answers 503"); !read.failed {
		t.Fatalf("the read the broker answered 503 = %+v, want a failed read", read)
	}
	rig.passQuiet(t)
	delta := listDelta(t, conn, "c")
	if got := string(delta.Set["broker"]); got != `"unavailable"` {
		t.Errorf("after the failed read the delta sets broker %s, want unavailable", got)
	}
	if changes := delta.Items["pending"]; len(changes.Upsert) != 0 || len(changes.Remove) != 0 {
		t.Errorf("after the failed read the delta changes pending by %+v, want the rows kept", changes)
	}
	if _, sent := delta.Set["total"]; sent {
		t.Errorf("after the failed read the delta sets total %s, want it kept", delta.Set["total"])
	}

	delete(rig.broker.statusByRoute, pendingRoute)
	expired := second
	expired.State = "expired"
	rig.setPending(t, first, expired)
	rig.moveTo(t, "the broker reader's third read", rig.t0.Add(2*credentialBrokerPeriod))
	if read := rig.nextRead(t, "the read the broker answers 200"); read.failed {
		t.Fatalf("the read the broker answered 200 = %+v, want an answered read", read)
	}
	rig.passQuiet(t)
	delta = listDelta(t, conn, "c")
	if got := string(delta.Set["broker"]); got != `"answered"` {
		t.Errorf("after the answered read the delta sets broker %s, want answered", got)
	}
	changes := delta.Items["pending"]
	if len(changes.Upsert) != 1 || len(changes.Remove) != 0 {
		t.Fatalf("after the answered read the delta changes pending by %+v, want the expired row alone", changes)
	}
	var row wire.PendingEntry
	if err := json.Unmarshal(changes.Upsert[0], &row); err != nil || row.RecordID != "rec-2" || row.State != "expired" {
		t.Errorf("the delta upserts %s, want rec-2 whole, expired", changes.Upsert[0])
	}
}

// No frame of the view names the reader's login: not the snapshot, and not a delta.
func TestACredentialViewNamesNoLogin(t *testing.T) {
	t.Parallel()
	first, second := credentialRow("rec-1", "pending", credentialNoon), credentialRow("rec-2", "pending", credentialNoon.Add(-time.Hour))
	rig := newCredentialViewRig(t, testServerOptions{}, first, second)
	conn := newFakeLiveConn()
	rig.subscribe(t, conn, aliceCookie, "c")
	frames := [][]byte{rawListFrame(t, conn, "the snapshot")}
	rig.nextRead(t, "the broker read as the view starts")
	expired := second
	expired.State = "expired"
	rig.setPending(t, first, expired, credentialRow("rec-3", "pending", credentialNoon.Add(time.Hour)))
	rig.moveTo(t, "the broker reader's second read", rig.t0.Add(credentialBrokerPeriod))
	rig.nextRead(t, "the second broker read")
	rig.passQuiet(t)
	frames = append(frames, rawListFrame(t, conn, "the delta"))
	for _, frame := range frames {
		if bytes.Contains(bytes.ToLower(frame), []byte("alice")) {
			t.Errorf("a frame of the view names its reader's login: %s", frame)
		}
	}
}

// rawListFrame is the next frame the hub sent conn, as the bytes the socket writes.
func rawListFrame(t *testing.T, conn *fakeLiveConn, what string) []byte {
	t.Helper()
	sent := testwait.Receive(t, what, conn.frames)
	data, ok := sent.frame.(liveEncodedFrame)
	if !ok {
		t.Fatalf("the list hub sent a %T, want a frame it encoded (liveEncodedFrame)", sent.frame)
	}
	return data
}

// Past 200 rows the view holds the first 200 in its order, a revision for each of them alone, and
// the count of every row the broker listed.
func TestACredentialViewPastTwoHundredRowsHoldsTheFirstTwoHundredAndTheTotal(t *testing.T) {
	t.Parallel()
	const rows = 205
	var listed []wire.PendingEntry
	var pending, expired []string
	// Each row asked a minute after the one before, every fifth expired, listed oldest first: the
	// broker's order is none of the view's.
	for index := range rows {
		state := "pending"
		if index%5 == 0 {
			state = "expired"
		}
		id := fmt.Sprintf("rec-%03d", index)
		listed = append(listed, credentialRow(id, state, credentialNoon.Add(time.Duration(index)*time.Minute)))
		if state == "expired" {
			expired = append(expired, id)
		} else {
			pending = append(pending, id)
		}
	}
	slices.Reverse(pending)
	slices.Reverse(expired)
	want := append(pending, expired...)[:200]

	rig := newCredentialViewRig(t, testServerOptions{}, listed...)
	conn := newFakeLiveConn()
	rig.subscribe(t, conn, aliceCookie, "c")
	snapshot := listSnapshot(t, conn, "c")
	body := credentialBodyOf(t, snapshot.Body)
	if body.Total != rows {
		t.Errorf("the view's total = %d, want every row the broker listed, %d", body.Total, rows)
	}
	if got := recordIDs(body.Pending); !slices.Equal(got, want) {
		t.Errorf("the view holds %d rows %v\nwant the first 200 in its order %v", len(got), got, want)
	}
	if got := len(snapshot.Revs.Items["pending"]); got != 200 {
		t.Errorf("the snapshot revises %d rows, want the 200 it holds", got)
	}
}

// A credential that does not act as its person, the deployment's shared token and a personal
// token without the person scope, is refused a credential_requests view with the route's code,
// starts no view and no broker read, and its socket goes on.
func TestACredentialViewRefusesACredentialWithoutThePersonScope(t *testing.T) {
	t.Parallel()
	rig := newCredentialViewRig(t, testServerOptions{}, credentialRow("rec-1", "pending", credentialNoon))
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "no-person", "scopes": []string{}}, "alice")
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a token without the person scope: status=%d body=%s", minted.Code, minted.Body.String())
	}
	token := decodeBody[agentTokenResponse](t, minted)
	if slices.Contains(token.Scopes, model.ScopePerson) {
		t.Fatalf("the token minted with no scopes holds %v", token.Scopes)
	}
	for name, header := range map[string]http.Header{
		"the shared token":                          withBearer("agent-token"),
		"a personal token without the person scope": withBearer(token.Token),
	} {
		t.Run(name, func(t *testing.T) {
			client := rig.dial(t, header)
			client.send(t, liveSubscribe("c", credentialRequestsView(), ""))
			client.refusal(t, "c", "OAUTH_SCOPE_REQUIRED")
			client.send(t, deliverySubscribe("d", presetView(deliveryLiveTimeline, 7, "")))
			client.refusal(t, "d", "DELIVERY_NOT_CONFIGURED")
		})
	}
	if got := listViewCount(rig.served.listHub); got != 0 {
		t.Errorf("the hub holds %d views, want none: a refused view starts nothing", got)
	}
	if got := rig.pendingReads(); got != 0 {
		t.Errorf("the broker was read %d times, want never", got)
	}
}

// A token revoked while its socket holds a credential view closes the socket with 1008 at the next
// resolution of its caller, with no list frame before the close, and the view and its broker
// reader stop: no read of the broker is left armed. The resolutions run on the server's clock, a
// fake the row moves to the socket's next one, set apart from the broker reader's period.
func TestARevokedCredentialClosesTheSocketWithPolicyViolationAndNoListFrameFollows(t *testing.T) {
	t.Parallel()
	const heartbeat = 4 * time.Second
	rig := newCredentialViewRig(t, testServerOptions{liveSocketClock: clocktest.Held(), liveSocketPingClock: clocktest.Held(), streamHeartbeat: heartbeat},
		credentialRow("rec-1", "pending", credentialNoon))
	minted := mintAgentToken(t, rig.handler)
	client := rig.dial(t, withBearer(minted.Token))
	client.send(t, liveSubscribe("c", credentialRequestsView(), ""))
	client.snapshot(t, "c")
	rig.nextRead(t, "the broker read as the view starts")
	rig.clock.AwaitArmedAt(t, "the broker reader's next read", rig.t0.Add(credentialBrokerPeriod))

	if response := dispatchRequest(t, rig.handler, http.MethodDelete, "/api/v1/me/agent-tokens/"+minted.ID, nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the token: status=%d body=%s", response.Code, response.Body.String())
	}
	rig.moveTo(t, "the socket's next resolution of its caller", rig.t0.Add(heartbeat))
	if code := closeWithNoListFrame(t, client); code != gws.ClosePolicyViolation {
		t.Fatalf("the revoked token's socket closed with %d, want 1008", code)
	}
	awaitNoListView(t, rig.served.listHub)
	testwait.Until(t, "the broker reader to stop with its last view (readers, the broker read armed)", func() (string, bool) {
		rig.served.brokerReaders.mu.Lock()
		readers := len(rig.served.brokerReaders.readers)
		rig.served.brokerReaders.mu.Unlock()
		armed := slices.ContainsFunc(rig.clock.Armed(), rig.t0.Add(credentialBrokerPeriod).Equal)
		return fmt.Sprintf("%d, %t", readers, armed), readers == 0 && !armed
	})
	if got := rig.pendingReads(); got != 1 {
		t.Errorf("the broker was read %d times, want once, as the view started", got)
	}
}

// closeWithNoListFrame waits for the socket to end, failing on any frame but a heartbeat before
// the end, and answers its close code.
func closeWithNoListFrame(t *testing.T, client *socketClient) int {
	t.Helper()
	arrived := testwait.Receive(t, "the socket's end", client.arrivalOf(false))
	if !arrived.ended {
		t.Fatalf("before the socket's close it was sent %s", arrived.data)
	}
	var closed *gws.CloseError
	if !errors.As(arrived.err, &closed) {
		t.Fatalf("the socket ended with %v, which carries no close code", arrived.err)
	}
	return closed.Code
}
