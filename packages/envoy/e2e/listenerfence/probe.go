// This fixture drives real listener registrations with credentials minted by
// the disposable runner. It never inserts a delivery registration itself.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/listenerwire"
)

type credential struct {
	Session   string
	TokenFile string
	KeyFile   string // SEC1 EC PRIVATE KEY from the actual fixture exchange; empty for edge tokens.
}

type actor struct {
	session string
	token   string
	key     *ecdsa.PrivateKey
}

type fixture struct {
	Listener string
	Hub      string
	AuditSeedFile string
	Project  string
	OtherProject string
	BrokerDatabaseURLFile string
	ListenerLogFile string
	A, B, Writer credential
}

func must[T any](v T, err error) T {
	check(err)
	return v
}

func check(err error) {
	if err != nil { panic(err) }
}

func require(ok bool, who string, args ...any) {
	if !ok { panic(fmt.Sprintf(who, args...)) }
}

func load(c credential) actor {
	a := actor{session: c.Session, token: strings.TrimSpace(string(must(os.ReadFile(c.TokenFile))))}
	require(bus.SubjectToken(a.session) && a.token != "", "fixture actor is missing its session/token")
	if c.KeyFile != "" {
		block, _ := pem.Decode(must(os.ReadFile(c.KeyFile)))
		require(block != nil, "fixture key is not PEM")
		a.key = must(x509.ParseECPrivateKey(block.Bytes))
	}
	return a
}

func (a actor) post(origin, path string, body any, reply any) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	req := must(http.NewRequestWithContext(ctx, http.MethodPost, origin+path, bytes.NewReader(must(json.Marshal(body)))))
	req.Header.Set("Content-Type", "application/json")
	httpClient := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if a.key == nil {
		req.Header.Set("Authorization", "Bearer "+a.token)
	} else {
		req.Header.Set("Authorization", "DPoP "+a.token)
		httpClient.Transport = cipherclient.NewDPoPTransport(a.key, http.DefaultTransport)
	}
	response := must(httpClient.Do(req))
	defer response.Body.Close()
	require(response.StatusCode == http.StatusOK, "%s for %s got HTTP %d, want 200", path, a.session, response.StatusCode)
	check(json.NewDecoder(io.LimitReader(response.Body, 1<<20)).Decode(reply))
}

func (a actor) prepare(f fixture) oauthwire.DeliveryRegistration {
	var r oauthwire.DeliveryRegistration
	a.post(f.Listener, "/v1/delivery/prepare", map[string]string{"session_id": a.session}, &r)
	require(r.Session == a.session && r.BindingID != "" && r.ID != "" && !r.Active &&
		r.Subject == "notifications.envoy.deliver.registered."+r.ID, "prepare did not issue an inactive exact address for %s", a.session)
	return r
}

func (a actor) direct(hub, registration string, onError nats.ErrHandler) (*nats.Conn, error) {
	require(a.key != nil, "direct test requires the broker token's own key")
	return nats.Connect(hub, nats.Token(a.token), nats.NoReconnect(), nats.Timeout(8*time.Second),
		nats.UserJWT(func() (string, error) { return "-", nil }, func(nonce []byte) ([]byte, error) {
			proof, err := cipherclient.RegisteredConnectionProof(a.key, a.token, string(nonce), registration)
			return []byte(proof), err
		}), nats.ErrorHandler(onError))
}

func (a actor) socket(f fixture, registration string) (*websocket.Conn, *http.Response, error) {
	require(a.key == nil, "relay test requires a real Dispatch personal agent token, not a broker token")
	u := must(url.Parse(f.Listener))
	if u.Scheme == "https" { u.Scheme = "wss" } else { u.Scheme = "ws" }
	u.Path = "/v1/sessions/"+a.session+"/relay"
	u.RawQuery = url.Values{"registration_id": {registration}}.Encode()
	dialer := &websocket.Dialer{Subprotocols: []string{"envoy-relay.v1"}, HandshakeTimeout: 8*time.Second}
	return dialer.Dial(u.String(), http.Header{"Authorization": {"Bearer "+a.token}})
}

func (a actor) activate(f fixture, r oauthwire.DeliveryRegistration) {
	var reply listenerwire.SubscribeResponse
	a.post(f.Listener, "/v1/interests/subscribe", listenerwire.SubscribeRequest{
		SessionID: a.session, Dir: "/fixture", SelfSubscribed: true, Topics: []string{},
		Capabilities: []string{}, Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Epoch: uuid.NewString(), RegistrationID: r.ID},
	}, &reply)
	require(reply.Delivery != nil && reply.Delivery.Subject == r.Subject, "subscribe for %s did not activate %s", a.session, r.ID)
}

func eventID(data []byte) string {
	var body struct { ID string `json:"event_id"` }
	check(json.Unmarshal(data, &body))
	return body.ID
}

func (f fixture) publish(target string) (string, uint64) {
	writer := load(f.Writer)
	marker := uuid.NewString()
	subject := "notifications.agent."+f.Project+"."+target
	var answer json.RawMessage
	writer.post(f.Listener, "/v1/messages/publish", map[string]any{
		"topic":subject, "source":"agent", "source_session":writer.session,
		"message":marker, "idempotency_key":marker,
	}, &answer)
	id := eventID(answer)
	require(id != "", "publish did not return a committed envelope event ID")
	audit := must(nats.Connect(f.Hub, must(nats.NkeyOptionFromSeed(f.AuditSeedFile)), nats.NoReconnect(), nats.Timeout(5*time.Second)))
	defer audit.Close()
	js := must(audit.JetStream(nats.MaxWait(5*time.Second)))
	stored := must(js.GetLastMsg(bus.Stream, subject))
	require(eventID(stored.Data) == id && stored.Sequence > 0, "JetStream did not hold %s on %s", id, subject)
	return id, stored.Sequence
}

func (f fixture) awaitFloor(r oauthwire.DeliveryRegistration, seq uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	audit := must(nats.Connect(f.Hub, must(nats.NkeyOptionFromSeed(f.AuditSeedFile)), nats.NoReconnect()))
	defer audit.Close()
	stream := must(must(jetstream.New(audit)).Stream(ctx, bus.Stream))
	key := bus.RegistrationConsumerKey(r.ID)
	fixed, _ := bus.SessionConsumerName(key)
	for {
		var count int
		var floor uint64
		list := stream.ListConsumers(ctx)
		for info := range list.Info() {
			if info.Name == fixed || info.Config.Metadata[bus.SessionIDMetadataKey] == key {
				count++
				floor = max(floor, info.AckFloor.Stream)
			}
		}
		check(list.Err())
		require(count > 0, "durable census for %s enumerated no exact registration", r.ID)
		if floor >= seq { return }
		select {
		case <-ctx.Done():
			panic(fmt.Sprintf("durable %s floor %d never reached %d", r.ID, floor, seq))
		case <-time.After(50*time.Millisecond):
		}
	}
}

func nextDirect(c *nats.Conn, sub *nats.Subscription, event string) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for {
		m := must(sub.NextMsgWithContext(ctx))
		if m.Header.Get(bus.ConnectionProbeHeader) != "" {
			require(len(m.Data) == 0 && m.Reply != "", "activation probe carried content or no reply")
			check(c.Publish(m.Reply, []byte("done")))
			continue
		}
		require(eventID(m.Data) == event && m.Reply != "", "direct transport got %s, want %s and a receipt subject", eventID(m.Data), event)
		check(c.Publish(m.Reply, []byte("done")))
		check(c.FlushTimeout(5*time.Second))
		return
	}
}

func (f fixture) directAdmission() {
	a, b := load(f.A), load(f.B)
	ra, rb := a.prepare(f), b.prepare(f)
	require(ra.ID != rb.ID, "the broker returned one registration for both actors")
	denied := make(chan error, 4)
	conn := must(a.direct(f.Hub, ra.ID, func(_ *nats.Conn, _ *nats.Subscription, err error) { denied <- err }))
	defer conn.Close()
	sub := must(conn.SubscribeSync(ra.Subject))
	_ = must(conn.SubscribeSync(rb.Subject))
	check(conn.FlushTimeout(5*time.Second))
	select {
	case err := <-denied:
		require(strings.Contains(err.Error(), "Permissions Violation") && strings.Contains(err.Error(), rb.Subject), "wrong subscription refusal: %v", err)
	case <-time.After(5*time.Second):
		panic("normal A connection was not refused B's subject")
	}
	wrong, err := a.direct(f.Hub, rb.ID, nil)
	if wrong != nil { wrong.Close() }
	require(errors.Is(err, nats.ErrAuthorization), "valid A proof naming B's registration: want actual CONNECT refusal, got %v", err)
	f.activateDirect(a, ra, conn, sub)
	id, seq := f.publish(a.session)
	nextDirect(conn, sub, id)
	f.awaitFloor(ra, seq)
	fmt.Printf("registration=%s subject=%s event=%s stored_sequence=%d\n", ra.ID, ra.Subject, id, seq)
}

func (f fixture) activateDirect(a actor, r oauthwire.DeliveryRegistration, conn *nats.Conn, sub *nats.Subscription) {
	probe := make(chan error, 1)
	go func() {
		msg, err := sub.NextMsg(8*time.Second)
		if err == nil && (msg.Header.Get(bus.ConnectionProbeHeader) == "" || len(msg.Data) != 0 || msg.Reply == "") {
			err = errors.New("activation did not probe the exact channel without a body")
		}
		if err == nil { err = conn.Publish(msg.Reply, []byte("done")) }
		probe <- err
	}()
	a.activate(f, r)
	check(<-probe)
}

func (f fixture) scopedDelivery() {
	a, b := load(f.A), load(f.B)
	require(a.session == b.session && bus.SubjectToken(f.OtherProject) && f.Project != f.OtherProject,
		"scope fixture needs two authentic credentials of one session, private P and a distinct public Q")
	ra, rb := a.prepare(f), b.prepare(f)
	require(ra.ID != rb.ID && ra.BindingID == rb.BindingID, "scope fixture did not make two registrations of one generation")
	ca, cb := must(a.direct(f.Hub, ra.ID, nil)), must(b.direct(f.Hub, rb.ID, nil))
	defer ca.Close()
	defer cb.Close()
	sa, sb := must(ca.SubscribeSync(ra.Subject)), must(cb.SubscribeSync(rb.Subject))
	check(ca.FlushTimeout(5*time.Second))
	check(cb.FlushTimeout(5*time.Second))
	f.activateDirect(a, ra, ca, sa)
	f.activateDirect(b, rb, cb, sb)
	private, seq := f.publish(a.session)
	nextDirect(ca, sa, private)
	f.awaitFloor(ra, seq)
	q := f
	q.Project = f.OtherProject
	marker, markerSeq := q.publish(b.session)
	nextDirect(cb, sb, marker) // The wrong-scope control receives private instead.
	f.awaitFloor(rb, markerSeq)
	fmt.Printf("private=%s admitted=%s excluded=%s later_marker=%s\n", private, ra.ID, rb.ID, marker)
}

func (f fixture) retrySameAddress() {
	a := load(f.A)
	r := a.prepare(f)
	conn := must(a.direct(f.Hub, r.ID, nil))
	defer conn.Close()
	sub := must(conn.SubscribeSync(r.Subject))
	check(conn.FlushTimeout(5*time.Second))
	f.activateDirect(a, r, conn, sub)
	first, firstSeq := f.publish(a.session)
	nextDirect(conn, sub, first)
	f.awaitFloor(r, firstSeq)

	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	db := must(pgx.Connect(ctx, strings.TrimSpace(string(must(os.ReadFile(f.BrokerDatabaseURLFile))))))
	defer db.Close(context.Background())
	lock := must(db.Begin(ctx))
	defer lock.Rollback(context.Background())
	_, err := lock.Exec(ctx, `lock table oauth_delivery_addresses in access exclusive mode`)
	check(err)

	oldLog := len(must(os.ReadFile(f.ListenerLogFile)))
	event, seq := f.publish(a.session)
	audit := must(nats.Connect(f.Hub, must(nats.NkeyOptionFromSeed(f.AuditSeedFile)), nats.NoReconnect()))
	defer audit.Close()
	js := must(audit.JetStream(nats.MaxWait(5*time.Second)))
	before := must(js.GetMsg(bus.Stream, seq))
	proposal := before.Header.Get("Envoy-Delivery-Proposal")
	require(eventID(before.Data) == event && proposal != "" &&
		before.Header.Get("Envoy-Delivery-Generation") == r.BindingID, "missing original proposal for event %s", event)
	deadline := time.Now().Add(12*time.Second)
	for {
		log := must(os.ReadFile(f.ListenerLogFile))
		require(len(log) >= oldLog, "listener log rotated")
		found := false
		for _, line := range strings.Split(string(log[oldLog:]), "\n") {
			if strings.Contains(line, "broker replied HTTP 503 DATABASE_UNAVAILABLE to a registered delivery") &&
				strings.Contains(line, r.ID) && strings.Contains(line, proposal) {
				found = true
				break
			}
		}
		if found { break }
		require(time.Now().Before(deadline), "the listener never received the broker's typed HTTP 503 for registration=%s proposal=%s sequence=%d", r.ID, proposal, seq)
		time.Sleep(30*time.Millisecond)
	}
	msg, err := sub.NextMsg(250*time.Millisecond)
	require(errors.Is(err, nats.ErrTimeout) && msg == nil, "an event escaped while the exact address read was blocked: %v", err)
	check(lock.Rollback(ctx))
	nextDirect(conn, sub, event)
	f.awaitFloor(r, seq)
	after := must(js.GetMsg(bus.Stream, seq))
	require(bytes.Equal(after.Data, before.Data) && after.Header.Get("Envoy-Delivery-Proposal") == proposal &&
		after.Header.Get("Envoy-Delivery-Generation") == r.BindingID, "retry did not use the exact original record")
	marker, markerSeq := f.publish(a.session)
	nextDirect(conn, sub, marker) // A duplicate of the retried event fails before this control.
	f.awaitFloor(r, markerSeq)
	fmt.Printf("registration=%s proposal=%s event=%s original_sequence=%d later_marker=%s\n", r.ID, proposal, event, seq, marker)
}

func (f fixture) relayAdmission() {
	a, b := load(f.A), load(f.B)
	ra, rb := a.prepare(f), b.prepare(f)
	require(ra.ID != rb.ID, "the broker returned one registration for both actors")
	wrong, refusal, err := a.socket(f, rb.ID)
	if wrong != nil { wrong.Close() }
	if refusal != nil { defer refusal.Body.Close() }
	require(errors.Is(err, websocket.ErrBadHandshake) && refusal != nil && refusal.StatusCode == http.StatusForbidden,
		"actual authenticated edge upgrade using B's ID did not return HTTP 403")
	conn, response, err := a.socket(f, ra.ID)
	if err != nil {
		if response != nil { defer response.Body.Close() }
		panic(fmt.Errorf("opening A's actual relay: %w", err))
	}
	defer conn.Close()
	check(conn.SetReadDeadline(time.Now().Add(20*time.Second)))
	check(conn.WriteJSON(map[string]any{"op":"sub", "sid":1, "subject":ra.Subject}))
	// A refusal is a server-side ordering marker on this same socket: the preceding
	// good subscription has already been processed and flushed at this point.
	check(conn.WriteJSON(map[string]any{"op":"sub", "sid":2, "subject":rb.Subject}))
	var bad struct { Op string; Code string }
	check(conn.ReadJSON(&bad))
	require(bad.Op == "err" && bad.Code == "subject_not_granted", "wrong-subscription reply was %+v", bad)
	a.activate(f, ra)
	id, seq := f.publish(a.session)
	var msg struct { Op, Subject, Reply string; Data []byte }
	check(conn.ReadJSON(&msg))
	require(msg.Op == "msg" && msg.Subject == ra.Subject && msg.Reply != "" && eventID(msg.Data) == id,
		"socket did not deliver %s on %s", id, ra.Subject)
	check(conn.WriteJSON(map[string]any{"op":"pub", "subject":msg.Reply, "data":[]byte("done")}))
	f.awaitFloor(ra, seq)
	fmt.Printf("registration=%s subject=%s event=%s stored_sequence=%d\n", ra.ID, ra.Subject, id, seq)
}

func main() {
	require(len(os.Args) == 3, "usage: mounted-probe <named-case> <fixture.json>")
	var f fixture
	check(json.Unmarshal(must(os.ReadFile(os.Args[2])), &f))
	require(f.Listener != "" && f.Hub != "" && f.AuditSeedFile != "" && bus.SubjectToken(f.Project), "incomplete mounted fixture")
	began := time.Now()
	switch os.Args[1] {
	case "TestADirectNATSConnectionGrantsOnlyItsPreparedRegistration":
		f.directAdmission()
	case "TestARelaySocketGrantsOnlyItsPreparedRegistration":
		f.relayAdmission()
	case "TestAProjectFrameReachesOnlyTheAdmittedRegistrationOfItsGeneration":
		f.scopedDelivery()
	case "TestAnUnreadableDeliveryDecisionRetriesTheSameStamp":
		f.retrySameAddress()
	default:
		panic("unknown mounted case: " + os.Args[1])
	}
	fmt.Printf("%s PASS elapsed=%s\n", os.Args[1], time.Since(began))
}
