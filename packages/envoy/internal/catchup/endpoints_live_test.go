//go:build natslive

package catchup_test

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nats.go/micro"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

// responseThreshold is the response threshold of each test's cluster: the export list's default R.
const responseThreshold = time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond

// Two replicas each hold, as the members list their subscriptions (subsz), a subscription on every
// subject a catch-up endpoint takes requests on (catchuptest.EndpointSubjects: each verb of
// listenerwire.AllCatchupVerbs under the session import, the daemon's trusted read, the operator's
// replay and Dispatch's removal), held by the two replicas' answering connections, every one in the
// one queue group both replicas share. The replicas are started without catchuptest.Start's wait
// for each endpoint's interest, so a missing endpoint fails here by its subject.
func TestEveryCatchupEndpointIsSubscribedByEachReplica(t *testing.T) {
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	catchuptest.CreateStores(t, cluster)
	for range 2 {
		if err := catchuptest.New(t, cluster).Start(testnats.Context(t)); err != nil {
			t.Fatalf("start a replica: %v", err)
		}
	}
	type holder struct {
		member int
		cid    uint64
	}
	endpoints := catchuptest.EndpointSubjects()
	listed := testwait.Until(t, "both replicas to subscribe every endpoint", func() (map[string]map[holder]string, bool) {
		listed := map[string]map[holder]string{}
		for _, subject := range endpoints {
			listed[subject] = map[holder]string{}
		}
		for member := range cluster.Servers {
			for _, sub := range listedSubscriptions(t, cluster, member) {
				if held, ok := listed[sub.Subject]; ok {
					held[holder{member, sub.Cid}] = sub.Queue
				}
			}
		}
		for _, held := range listed {
			if len(held) < 2 {
				return listed, false
			}
		}
		return listed, true
	})
	groups, holders := map[string]bool{}, map[holder]bool{}
	for _, subject := range endpoints {
		if len(listed[subject]) != 2 {
			t.Errorf("the members list %d subscriptions on %s, want one of each replica", len(listed[subject]), subject)
		}
		for h, queue := range listed[subject] {
			groups[queue], holders[h] = true, true
		}
	}
	if len(holders) != 2 {
		t.Errorf("%d connections hold the endpoints' subscriptions, want the two replicas' answering connections", len(holders))
	}
	if len(groups) != 1 || groups[""] {
		t.Errorf("the replicas' endpoints are in the queue groups %v, want one named group both replicas share", groups)
	}
}

// Each endpoint, and each stored-read subscription of a replica that covers its rate slots, refuses
// a body that is not its own request type, a JetStream acknowledgement body that a session aims at
// its subject among them: it answers the bad_request refusal and stores nothing, writes no record
// and publishes no frame. A body that names no request id is refused with NATS Services' error
// answer, code 400 and description bad_request; one that names a request id the answer can carry,
// and is still not of the subject's type, is refused with that answer naming the request id.
func TestEveryCatchupEndpointRefusesABodyOfAnotherType(t *testing.T) {
	const sid = "ses_catchup_bodies"
	const token = "infra"
	const identity = "catchup-bodies"
	ctx, err := native.ContextID(sid, native.NewContextAuthority("project", false, []string{"INFRA"}, "", 0))
	if err != nil {
		t.Fatalf("the context id of %s: %v", sid, err)
	}
	cluster := catchuptest.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold:  responseThreshold,
		DaemonTokens:       []string{token},
		SessionIDs:         []string{sid},
		DispatchIdentities: []string{dispatchIdentity},
	})
	catchuptest.CreateStores(t, cluster)
	run := catchuptest.NewRunClock()
	service := catchuptest.StartWith(t, cluster, func(c *catchup.Config) { catchup.SetSlotHooks(c, catchup.SlotHooks{Clock: run.Clock(1)}) })
	catchuptest.Cover(t, cluster, service, run)

	// A JetStream acknowledgement body, as the store account's stream answers a stored publish.
	writer := cluster.Connect(t, 0, cluster.Writer)
	ack, err := writer.RequestWithContext(testnats.Context(t), contracts.AgentSubject("INFRA", sid), []byte(`{"stored":"by the writer"}`))
	if err != nil {
		t.Fatalf("store a message in %s as the writer: %v", bus.Stream, err)
	}
	var acknowledged struct {
		Stream string `json:"stream"`
		Seq    uint64 `json:"seq"`
	}
	if err := json.Unmarshal(ack.Data, &acknowledged); err != nil || acknowledged.Stream != bus.Stream || acknowledged.Seq == 0 {
		t.Fatalf("the writer's publish was answered %q (%v), want a JetStream acknowledgement of %s", ack.Data, err, bus.Stream)
	}
	ackBody := ack.Data
	js, err := jetstream.New(cluster.Connect(t, 0, cluster.Operator), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	stored := map[string]jetstream.StreamState{}
	for _, store := range catchuptest.Stores() {
		stream, err := js.Stream(testnats.Context(t), store.Name())
		if err != nil {
			t.Fatalf("read %s: %v", store.Name(), err)
		}
		stored[store.Name()] = stream.CachedInfo().State
	}
	requestID := hex.EncodeToString([]byte("catch-up request"))
	var named map[string]any
	if err := json.Unmarshal(ackBody, &named); err != nil {
		t.Fatalf("read the acknowledgement body as an object: %v", err)
	}
	// An inherited read names its request id in the native form's field, request.
	named["request_id"], named["request"] = requestID, requestID
	namedBody, err := json.Marshal(named)
	if err != nil {
		t.Fatalf("encode the acknowledgement body with a request id: %v", err)
	}

	session := cluster.Connect(t, 1, cluster.Session(t, sid, ctx))
	live, err := native.SessionLiveSubject(sid, ctx)
	if err != nil {
		t.Fatalf("the session's live subject: %v", err)
	}
	frames, err := session.SubscribeSync(live)
	if err != nil {
		t.Fatalf("subscribe the session to its live subject: %v", err)
	}
	type endpointCase struct {
		subject         string
		conn            *natsgo.Conn
		request, answer string
	}
	var cases []endpointCase
	for _, verb := range listenerwire.AllCatchupVerbs {
		subject, err := native.SessionServiceSubject(string(verb), sid, ctx)
		if err != nil {
			t.Fatalf("the session's %s subject: %v", verb, err)
		}
		types := listenerwire.CatchupVerbTypes[verb]
		answer := ""
		switch verb {
		case listenerwire.CatchupVerbRegister, listenerwire.CatchupVerbFollow, listenerwire.CatchupVerbUnfollow, listenerwire.CatchupVerbRetire:
		default:
			answer = types[1]
		}
		cases = append(cases, endpointCase{subject, session, types[0], answer})
	}
	read, err := native.DaemonReadSubject(token)
	if err != nil {
		t.Fatalf("the daemon's read subject: %v", err)
	}
	cases = append(cases, endpointCase{read, cluster.Connect(t, 2, cluster.Daemon(t, token)), "CatchupDaemonReadRequest", "CatchupDaemonReadAnswer"})
	replay, err := listenerwire.CatchupReplaySubject(identity)
	if err != nil {
		t.Fatalf("the operator's replay subject: %v", err)
	}
	operator := cluster.Connect(t, 2, cluster.Operator, natsgo.CustomInboxPrefix(natsgrant.OperatorInbox))
	cases = append(cases, endpointCase{replay, operator, "CatchupReplayRequest", "CatchupReplayAnswer"})
	cases = append(cases, endpointCase{dispatchEndpoint(t), cluster.Connect(t, 2, cluster.Dispatch(t, dispatchIdentity)), "CatchupDispatchUnfollowRequest", "CatchupDispatchUnfollowAnswer"})

	for _, c := range cases {
		t.Run(c.subject, func(t *testing.T) {
			decodeRequest, ok := decoders[c.request]
			if !ok {
				t.Fatalf("no decoder of %s, the request type of %s", c.request, c.subject)
			}
			decodeAnswer, ok := decoders[c.answer]
			if c.answer != "" && !ok {
				t.Fatalf("no decoder of %s, the answer type of %s", c.answer, c.subject)
			}
			if decodeRequest(ackBody) == nil {
				t.Fatalf("the acknowledgement body %q decodes as %s", ackBody, c.request)
			}
			msg, err := c.conn.RequestWithContext(testnats.Context(t), c.subject, ackBody)
			if err != nil {
				t.Fatalf("send the acknowledgement body to %s: %v", c.subject, err)
			}
			if code, description := msg.Header.Get(micro.ErrorCodeHeader), msg.Header.Get(micro.ErrorHeader); code != "400" || description != string(listenerwire.CatchupRefusalBadRequest) || len(msg.Data) != 0 {
				t.Errorf("%s answered the acknowledgement body with error code %q, description %q and body %q, want NATS Services' error answer 400 %s with no body",
					c.subject, code, description, msg.Data, listenerwire.CatchupRefusalBadRequest)
			}

			if decodeRequest(namedBody) == nil {
				// The body with its request id is a request of this endpoint's type (a request id
				// is all its type holds), so it is no body of another type.
				return
			}
			msg, err = c.conn.RequestWithContext(testnats.Context(t), c.subject, namedBody)
			if err != nil {
				t.Fatalf("send the acknowledgement body with a request id to %s: %v", c.subject, err)
			}
			if c.answer == "" {
				if code, description := msg.Header.Get(micro.ErrorCodeHeader), msg.Header.Get(micro.ErrorHeader); code != "400" || description != string(listenerwire.CatchupRefusalBadRequest) || len(msg.Data) != 0 {
					t.Errorf("%s answered the malformed context request with error code %q, description %q and body %q, want NATS Services' error answer 400 %s with no body",
						c.subject, code, description, msg.Data, listenerwire.CatchupRefusalBadRequest)
				}
				return
			}
			if err := decodeAnswer(msg.Data); err != nil {
				t.Fatalf("%s answered the acknowledgement body with a request id %q, which does not decode as %s: %v", c.subject, msg.Data, c.answer, err)
			}
			var answer struct {
				RequestID string                       `json:"request_id"`
				Refusal   *listenerwire.CatchupRefusal `json:"refusal"`
			}
			if err := json.Unmarshal(msg.Data, &answer); err != nil {
				t.Fatalf("read %s's answer %q: %v", c.subject, msg.Data, err)
			}
			if answer.RequestID != requestID || answer.Refusal == nil || answer.Refusal.Code != listenerwire.CatchupRefusalBadRequest {
				t.Errorf("%s answered the acknowledgement body with a request id %q, want the bad_request refusal of request %s", c.subject, msg.Data, requestID)
			}
		})
	}

	if frame, err := frames.NextMsg(0); err == nil {
		t.Errorf("a refused body published a frame on %s: %q", live, frame.Data)
	}
	for _, store := range catchuptest.Stores() {
		stream, err := js.Stream(testnats.Context(t), store.Name())
		if err != nil {
			t.Fatalf("read %s: %v", store.Name(), err)
		}
		// A body the queue stored and the replica then pulled and dropped leaves no message there,
		// only the sequence it was stored at.
		before := stored[store.Name()]
		if state := stream.CachedInfo().State; state.Msgs != before.Msgs || state.LastSeq != before.LastSeq {
			t.Errorf("%s holds %d messages up to sequence %d after the refused bodies, want the %d up to %d it held before them", store.Name(), state.Msgs, state.LastSeq, before.Msgs, before.LastSeq)
		}
	}
}

// No endpoint takes a session's request on a verb outside listenerwire.AllCatchupVerbs: a native
// session whose charge is counted gets no responder on its context's reserve and settle subjects.
func TestTheReserveAndSettleSubjectsHaveNoResponder(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{configure: senderRate})
	c := r.contextOf(1, rigSession, 0)
	requireCounted(t, "the session's charge", chargeOnce(t, c))
	for _, verb := range []listenerwire.CatchupVerb{"reserve", "settle"} {
		body := encode(t, listenerwire.CatchupChargeRequest{RequestID: newRequestID(), Source: senderbudget.AgentSource})
		msg, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(verb), body)
		if !errors.Is(err, natsgo.ErrNoResponders) {
			var answer []byte
			if msg != nil {
				answer = msg.Data
			}
			t.Errorf("the session's request on %s was answered %q (%v), want no responder", c.subject(verb), answer, err)
		}
	}
}

// decoders decodes a body as each catch-up wire type, by name, as listenerwire.CatchupVerbTypes
// names the types.
var decoders = map[string]func([]byte) error{
	"CatchupTailRequest":             decodes[listenerwire.CatchupTailRequest],
	"CatchupTailAnswer":              decodes[listenerwire.CatchupTailAnswer],
	"CatchupCatchupRequest":          decodes[listenerwire.CatchupCatchupRequest],
	"CatchupCatchupAnswer":           decodes[listenerwire.CatchupCatchupAnswer],
	"CatchupInheritedRequest":        decodes[listenerwire.CatchupInheritedRequest],
	"CatchupInheritedAnswer":         decodes[listenerwire.CatchupInheritedAnswer],
	"CatchupRegisterRequest":         decodes[listenerwire.CatchupRegisterRequest],
	"CatchupFollowRequest":           decodes[listenerwire.CatchupFollowRequest],
	"CatchupUnfollowRequest":         decodes[listenerwire.CatchupUnfollowRequest],
	"CatchupRetireRequest":           decodes[listenerwire.CatchupRetireRequest],
	"CatchupDeadLetterRequest":       decodes[listenerwire.CatchupDeadLetterRequest],
	"CatchupDeadLetterAnswer":        decodes[listenerwire.CatchupDeadLetterAnswer],
	"CatchupChargeRequest":           decodes[listenerwire.CatchupChargeRequest],
	"CatchupChargeAnswer":            decodes[listenerwire.CatchupChargeAnswer],
	"CatchupStoredReadRequest":       decodes[listenerwire.CatchupStoredReadRequest],
	"CatchupStoredReadAnswer":        decodes[listenerwire.CatchupStoredReadAnswer],
	"CatchupTextsRequest":            decodes[listenerwire.CatchupTextsRequest],
	"CatchupTextsAnswer":             decodes[listenerwire.CatchupTextsAnswer],
	"CatchupDaemonReadRequest":       decodes[listenerwire.CatchupDaemonReadRequest],
	"CatchupDaemonReadAnswer":        decodes[listenerwire.CatchupDaemonReadAnswer],
	"CatchupReplayRequest":           decodes[listenerwire.CatchupReplayRequest],
	"CatchupReplayAnswer":            decodes[listenerwire.CatchupReplayAnswer],
	"CatchupDispatchUnfollowRequest": decodes[listenerwire.CatchupDispatchUnfollowRequest],
	"CatchupDispatchUnfollowAnswer":  decodes[listenerwire.CatchupDispatchUnfollowAnswer],
}

// decodes reports why raw does not decode as T, nil when it does.
func decodes[T listenerwire.CatchupWireType](raw []byte) error {
	_, err := listenerwire.DecodeCatchup[T](raw)
	return err
}
