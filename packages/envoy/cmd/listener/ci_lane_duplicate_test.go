package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// plantSubject is the agent subject the edge's user publishes each message it plants on, which the
// notification stream captures, and plantDurable the durable of that stream it pulls them through.
const (
	plantSubject = contracts.AgentTopicPrefix + "ses_plant"
	plantDurable = "ses_plant"
)

// republishWarning is the message of the WARN line the bus logs for each copy a duplicate answer
// names that is not the publisher's own, before it publishes the envelope again.
const republishWarning = "bus: the stream answered a publish as a duplicate of a copy that is not the publisher's"

// directGetHeaders are the headers the server sets on a copy it stores from a direct get's answer
// or a stream's republish, written out here so these tests read the hub rather than the code under
// test. No publish of the webhook route carries one.
var directGetHeaders = []string{"Nats-Stream", "Nats-Subject", "Nats-Sequence", "Nats-Time-Stamp"}

// plantingHub is the webhook listener started with ENVOY_CI_LANE on, as a webhook-listener entry
// the auth service admits on a three-member hub (startCalloutCILaneHub), beside the edge listener's
// user that same service admits with natsgrant.Edge, which plants message ids. The hub's admin,
// which reads the CI events stream, subscribes gets to every stored-message read of that stream,
// so a test counts the reads the listener made.
type plantingHub struct {
	*ciLaneHub
	listener *listenerProcess
	edge     *natsgo.Conn
	edgeErrs chan error
	gets     *natsgo.Subscription
	durable  bool
}

func startPlantingHub(t *testing.T, machineID string) *plantingHub {
	t.Helper()
	hub, credential := startCalloutCILaneHub(t, machineID)
	gets, err := hub.conn.SubscribeSync("$JS.API.STREAM.MSG.GET." + ciLaneStreamName)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	listener := startCILaneListener(t, hub.url, machineID, false, append(credential, ciLaneListenerEnv("ENVOY_CI_LANE=on")...)...)
	edgeErrs := make(chan error, 16)
	edge, err := natsgo.Connect(hub.url, natsgo.UserInfo(natscred.ServiceUser, hub.edgeToken),
		natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix(ciLaneEdgeMachine)), natsgo.Timeout(10*time.Second),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			select {
			case edgeErrs <- err:
			default:
			}
		}))
	if err != nil {
		t.Fatalf("connect the edge listener's user through the auth service: %v", err)
	}
	t.Cleanup(edge.Close)
	return &plantingHub{ciLaneHub: hub, listener: listener, edge: edge, edgeErrs: edgeErrs, gets: gets}
}

// edgeSent flushes the edge's connection and fails t if the server refused something it sent.
func (h *plantingHub) edgeSent(t *testing.T, what string) {
	t.Helper()
	if err := h.edge.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("%s: flush the edge's connection: %v", what, err)
	}
	select {
	case err := <-h.edgeErrs:
		t.Fatalf("%s: the server refused the edge: %v", what, err)
	default:
	}
}

// plant has the edge's user put msgID in the CI events stream's duplicate window as a pull
// delivery does: it publishes body under msgID on its agent subject, which the notification stream
// stores, and pulls that message through a durable of its own with the pull's reply on subject, a
// subject of the CI lane. The CI events stream captures the delivery and stores it with the headers
// the edge wrote, its Nats-Msg-Id among them, under the pulled message's own subject
// (plantSubject), which nats-server v2.15.4 delivers it under. plant returns the copy's stream
// sequence.
func (h *plantingHub) plant(t *testing.T, msgID, subject string, body []byte) uint64 {
	t.Helper()
	msg := natsgo.NewMsg(plantSubject)
	msg.Header.Set(natsgo.MsgIdHdr, msgID)
	msg.Data = body
	if err := h.edge.PublishMsg(msg); err != nil {
		t.Fatalf("publish the planted message: %v", err)
	}
	h.edgeSent(t, "the planted message")
	testwait.Until(t, "the notification stream to store the planted message", func() (error, bool) {
		stored, err := h.js.GetLastMsg(bus.Stream, plantSubject, testnats.MaxWait(t))
		return err, err == nil && stored.Header.Get(natsgo.MsgIdHdr) == msgID
	})
	if !h.durable {
		request, err := json.Marshal(map[string]any{"stream_name": bus.Stream, "config": map[string]any{
			"durable_name": plantDurable, "ack_policy": "none", "deliver_policy": "all", "filter_subject": plantSubject,
		}})
		if err != nil {
			t.Fatal(err)
		}
		answer, err := h.edge.RequestWithContext(testwait.Context(t), "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+plantDurable, request)
		if err != nil || strings.Contains(string(answer.Data), `"error"`) {
			t.Fatalf("the edge's create of its durable: %v %s", err, answerBody(answer))
		}
		h.durable = true
	}
	if err := h.edge.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+plantDurable, subject, []byte(`{"batch":1}`)); err != nil {
		t.Fatalf("pull the planted message: %v", err)
	}
	h.edgeSent(t, "the pull")
	return testwait.Until(t, "the CI events stream to store the planted copy under "+msgID, func() (uint64, bool) {
		for _, stored := range streamMessages(t, h.js, ciLaneStreamName) {
			if string(stored.Data) == string(body) && stored.Header.Get(natsgo.MsgIdHdr) == msgID {
				return stored.Sequence, true
			}
		}
		return 0, false
	})
}

// answerBody is msg's body, or nothing for no message.
func answerBody(msg *natsgo.Msg) string {
	if msg == nil {
		return ""
	}
	return string(msg.Data)
}

// listenerGets is how many stored-message reads of the CI events stream reached the hub since the
// last call: the listener's alone, where the test read the stream itself only before that call.
func (h *plantingHub) listenerGets(t *testing.T) int {
	t.Helper()
	if err := h.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	n := 0
	for {
		if _, err := h.gets.NextMsg(0); err != nil {
			return n
		}
		n++
	}
}

// counted is the listener's envoy_webhook_ci_lane_total for a completed workflow_job and result,
// as its /metrics renders it.
func (h *plantingHub) counted(t *testing.T, result string) int {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(h.listener.port)+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	status, body := do(t, request)
	if status != http.StatusOK {
		t.Fatalf("the listener's /metrics answered %d", status)
	}
	series := webhookCILaneMetric + `{event="workflow_job",action="completed",result="` + result + `"} `
	for line := range strings.SplitSeq(body, "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			n, _ := strconv.Atoi(value)
			return n
		}
	}
	return 0
}

// jobDelivery is a completed workflow_job under a new delivery GUID, with the CI-lane topic the
// webhook route publishes it on.
func jobDelivery(t *testing.T) (delivery, topic string, body []byte) {
	t.Helper()
	body, delivery = recordedDelivery(t, "workflow_job-completed"), uuid.NewString()
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	return delivery, contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: contracts.GithubWorkflowJob, Delivery: delivery, Body: payload}, body).Topic, body
}

func carriesDirectGetHeader(header natsgo.Header) bool {
	for _, name := range directGetHeaders {
		if header.Get(name) != "" {
			return true
		}
	}
	return false
}

// genuineCopies are the messages of held that carry the webhook route's envelope of delivery, with
// GitHub's body whole as its payload, on topic, and no direct-get header.
func genuineCopies(held []*natsgo.RawStreamMsg, delivery, topic string, body []byte) []*natsgo.RawStreamMsg {
	var copies []*natsgo.RawStreamMsg
	for _, msg := range held {
		var item contracts.Envelope
		if json.Unmarshal(msg.Data, &item) == nil && item.SourceEventID == delivery && item.Payload == string(body) &&
			msg.Subject == topic && !carriesDirectGetHeader(msg.Header) {
			copies = append(copies, msg)
		}
	}
	return copies
}

// msgIDs are the Nats-Msg-Id headers of msgs, in order.
func msgIDs(msgs []*natsgo.RawStreamMsg) []string {
	ids := make([]string, len(msgs))
	for i, msg := range msgs {
		ids[i] = msg.Header.Get(natsgo.MsgIdHdr)
	}
	return ids
}

// ciLaneRead is what a reader of the CI lane makes of the messages the CI events stream holds, by the
// rules every reader applies to a message, in order: it is stored under notifications.ci.>; it
// carries no direct-get header; it decodes as a lane envelope; its Nats-Msg-Id names that envelope
// (contracts.CIMsgIDMatches); and its dedupe key was not applied before. applied maps each dedupe
// key applied to the sequence of the message it was applied from, and dropped every other
// message's sequence to the reason it was dropped for.
type ciLaneRead struct {
	applied map[string]uint64
	dropped map[uint64]string
}

func readCILane(held []*natsgo.RawStreamMsg) ciLaneRead {
	read := ciLaneRead{applied: map[string]uint64{}, dropped: map[uint64]string{}}
	for _, msg := range held {
		var item contracts.Envelope
		switch {
		case !strings.HasPrefix(msg.Subject, contracts.CITopicPrefix):
			read.dropped[msg.Sequence] = "not_on_the_lane"
		case carriesDirectGetHeader(msg.Header):
			read.dropped[msg.Sequence] = "direct_get_header"
		case json.Unmarshal(msg.Data, &item) != nil || !strings.HasPrefix(item.Topic, contracts.CITopicPrefix):
			read.dropped[msg.Sequence] = "not_an_envelope"
		case !contracts.CIMsgIDMatches(msg.Header.Get(natsgo.MsgIdHdr), item.SourceEventID):
			read.dropped[msg.Sequence] = "msg_id"
		default:
			if _, seen := read.applied[item.DedupeKey]; seen {
				read.dropped[msg.Sequence] = "duplicate"
				continue
			}
			read.applied[item.DedupeKey] = msg.Sequence
		}
	}
	return read
}

// A user that may not publish on the CI lane plants a delivery's GUID in the CI events stream's
// duplicate window before the webhook listener publishes the delivery, through a pull of a message
// of its own with the pull's reply on the lane (the red team's F2 route): the copy the server stores
// keeps the Nats-Msg-Id the user wrote, under the pulled message's own subject. The copy holds the
// listener's own envelope of the delivery (another event id), so only its subject tells it apart.
// The listener's publish under the GUID is then answered as a duplicate of that copy. The listener
// reads the copy, finds it is not its own, and publishes its envelope again under
// <GUID>.republish.<the copy's sequence>, which the stream stores; it answers GitHub 200, counts the
// delivery republished and logs a WARN line naming the delivery, the copy's sequence and why the copy
// is not its own. A reader applies the genuine envelope once and drops the planted copy, which is
// not stored under notifications.ci.>.
//
// The second row is the copy only the comparison of the payload tells from the listener's own: an
// envelope of the delivery with another payload, under the GUID, on the delivery's own lane
// subject, which Dispatch's user stores, since its grant keeps the lane open. The listener
// republishes the genuine envelope there too. What a reader makes of a forged envelope a lane
// publisher stores is the readers' rule's, not the listener's, so that row reads no reader.
func TestAPlantedMsgIDDoesNotLoseAGenuineDelivery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, machineID string
		plant           func(t *testing.T, hub *plantingHub, delivery, topic string, body []byte) uint64
		why, dropped    string
	}{
		{"a pull delivery of the listener's own envelope", "ci-lane-planted-pull", func(t *testing.T, hub *plantingHub, delivery, topic string, body []byte) uint64 {
			var payload map[string]any
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatal(err)
			}
			own, err := json.Marshal(contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{
				Event: contracts.GithubWorkflowJob, Delivery: delivery, Body: payload, EventID: "planted", TraceID: "planted"}, body))
			if err != nil {
				t.Fatal(err)
			}
			return hub.plant(t, delivery, topic, own)
		}, "it is stored on " + plantSubject, "not_on_the_lane"},
		{"an envelope of the delivery with another payload on its lane subject", "ci-lane-planted-envelope", func(t *testing.T, hub *plantingHub, delivery, topic string, _ []byte) uint64 {
			forged, err := json.Marshal(contracts.Envelope{
				EventID: "forged", Source: "github", SourceEventID: delivery, Topic: topic, DedupeKey: "github." + delivery,
				IssuedAt: 1, PayloadSummary: "forged", Payload: `{"action":"completed"}`, TraceID: "forged",
			})
			if err != nil {
				t.Fatal(err)
			}
			return hub.storeAsDispatch(t, delivery, topic, forged)
		}, "its envelope is not the delivery's", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startPlantingHub(t, row.machineID)
			delivery, topic, body := jobDelivery(t)
			planted := row.plant(t, hub, delivery, topic, body)
			hub.listenerGets(t)
			if status, answer := postSignedDelivery(t, hub.listener, contracts.GithubWorkflowJob, delivery, body); status != http.StatusOK {
				t.Fatalf("status = %d %q, want 200", status, answer)
			}
			if got := hub.listenerGets(t); got != 1 {
				t.Errorf("the listener read %d stored messages of %s, want 1: the copy its duplicate acknowledgement named", got, ciLaneStreamName)
			}
			held := streamMessages(t, hub.js, ciLaneStreamName)
			copies := genuineCopies(held, delivery, topic, body)
			want := fmt.Sprintf("%s.republish.%d", delivery, planted)
			if len(copies) != 1 || copies[0].Header.Get(natsgo.MsgIdHdr) != want {
				t.Fatalf("%s holds %d copies of the genuine envelope (%v), want one under %q", ciLaneStreamName, len(copies), msgIDs(copies), want)
			}
			if republished, duplicate := hub.counted(t, "republished"), hub.counted(t, "duplicate"); republished != 1 || duplicate != 0 {
				t.Errorf("counted %d republished and %d duplicate, want 1 and 0", republished, duplicate)
			}
			var warned []string
			for line := range strings.SplitSeq(hub.listener.Output.String(), "\n") {
				if strings.Contains(line, "WARN") && strings.Contains(line, republishWarning) {
					warned = append(warned, line)
				}
			}
			sequence := fmt.Sprintf("planted_sequence=%d", planted)
			if len(warned) == 1 && !strings.Contains(warned[0], sequence) {
				sequence = fmt.Sprintf(`"planted_sequence":%d`, planted)
			}
			if len(warned) != 1 || !strings.Contains(warned[0], delivery) || !strings.Contains(warned[0], sequence) || !strings.Contains(warned[0], row.why) {
				t.Errorf("the WARN lines %q do not name the delivery %s, the planted copy's sequence %d and %q once", warned, delivery, planted, row.why)
			}
			if row.dropped == "" {
				return
			}
			read := readCILane(held)
			if got := read.applied["github."+delivery]; got != copies[0].Sequence || len(read.applied) != 1 {
				t.Errorf("a reader applied %v, want github.%s alone, from the genuine copy at %d", read.applied, delivery, copies[0].Sequence)
			}
			if got := read.dropped[planted]; got != row.dropped {
				t.Errorf("a reader dropped the planted copy at %d as %q, want %q", planted, got, row.dropped)
			}
		})
	}
}

// storeAsDispatch publishes body under msgID on subject, a subject of the CI lane, as Dispatch's
// user admitted through the auth service, whose grant keeps the lane open, and returns the
// sequence the CI events stream stored it at.
func (h *plantingHub) storeAsDispatch(t *testing.T, msgID, subject string, body []byte) uint64 {
	t.Helper()
	errs := make(chan error, 8)
	conn, err := natsgo.Connect(h.url, natsgo.UserInfo(natscred.ServiceUser, h.dispatchToken), natsgo.Timeout(10*time.Second),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			select {
			case errs <- err:
			default:
			}
		}))
	if err != nil {
		t.Fatalf("connect as Dispatch's user through the auth service: %v", err)
	}
	t.Cleanup(conn.Close)
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(natsgo.MsgIdHdr, msgID)
	msg.Data = body
	if err := conn.PublishMsg(msg); err != nil {
		t.Fatalf("publish as Dispatch's user: %v", err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-errs:
		t.Fatalf("the server refused Dispatch's user: %v", err)
	default:
	}
	return testwait.Until(t, "the CI events stream to store Dispatch's copy under "+msgID, func() (uint64, bool) {
		for _, stored := range streamMessages(t, h.js, ciLaneStreamName) {
			if string(stored.Data) == string(body) && stored.Header.Get(natsgo.MsgIdHdr) == msgID && stored.Subject == subject {
				return stored.Sequence, true
			}
		}
		return 0, false
	})
}

// The control: GitHub sends a delivery again after the stream stored the first attempt, as it does
// when the first attempt's answer was lost. The retry builds an envelope of its own, with a new
// event id, and its publish is answered as a duplicate of the first attempt's copy. The listener
// reads that copy, finds it is its own (no direct-get header, the delivery's GUID as its
// Nats-Msg-Id and GitHub's body byte for byte as its payload), republishes nothing and counts the
// retry duplicate.
func TestTheListenersOwnRetryIsNotRepublished(t *testing.T) {
	t.Parallel()
	hub := startPlantingHub(t, "ci-lane-own-retry")
	delivery, topic, body := jobDelivery(t)
	for attempt := 1; attempt <= 2; attempt++ {
		if status, answer := postSignedDelivery(t, hub.listener, contracts.GithubWorkflowJob, delivery, body); status != http.StatusOK {
			t.Fatalf("attempt %d: status = %d %q, want 200", attempt, status, answer)
		}
	}
	if got := hub.listenerGets(t); got != 1 {
		t.Errorf("the listener read %d stored messages of %s, want 1: the copy the retry's duplicate acknowledgement named", got, ciLaneStreamName)
	}
	held := streamMessages(t, hub.js, ciLaneStreamName)
	if copies := genuineCopies(held, delivery, topic, body); len(held) != 1 || len(copies) != 1 || copies[0].Header.Get(natsgo.MsgIdHdr) != delivery {
		t.Fatalf("%s holds %d messages, %d of them the genuine envelope (%v), want the first attempt's copy alone under %s", ciLaneStreamName, len(held), len(copies), msgIDs(held), delivery)
	}
	if stored, duplicate, republished := hub.counted(t, "stored"), hub.counted(t, "duplicate"), hub.counted(t, "republished"); stored != 1 || duplicate != 1 || republished != 0 {
		t.Errorf("counted %d stored, %d duplicate and %d republished, want 1, 1 and 0", stored, duplicate, republished)
	}
}

// Each republish id is planted ahead too: the delivery's GUID, then <GUID>.republish.<the first
// copy's sequence>, then <GUID>.republish.<the second copy's sequence>. The listener reads the copy
// each duplicate acknowledgement names, three reads in all, finds none its own, and answers GitHub
// 503, so GitHub sends the delivery again; it counts the delivery maybe_stored, and the stream holds
// no copy of the genuine envelope.
func TestThreeDuplicateRepublishesAnswer503(t *testing.T) {
	t.Parallel()
	hub := startPlantingHub(t, "ci-lane-three-planted")
	delivery, topic, body := jobDelivery(t)
	planted := []uint64{hub.plant(t, delivery, topic, []byte("plant 1"))}
	for _, n := range []int{2, 3} {
		id := fmt.Sprintf("%s.republish.%d", delivery, planted[len(planted)-1])
		planted = append(planted, hub.plant(t, id, topic, fmt.Appendf(nil, "plant %d", n)))
	}
	hub.listenerGets(t)
	if status, answer := postSignedDelivery(t, hub.listener, contracts.GithubWorkflowJob, delivery, body); status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d %q, want 503", status, answer)
	}
	if got := hub.listenerGets(t); got != 3 {
		t.Errorf("the listener read %d stored messages of %s, want 3: one for each duplicate acknowledgement", got, ciLaneStreamName)
	}
	held := streamMessages(t, hub.js, ciLaneStreamName)
	if copies := genuineCopies(held, delivery, topic, body); len(copies) != 0 || len(held) != len(planted) {
		t.Fatalf("%s holds %d messages (%v), %d of them the genuine envelope, want the %d planted copies alone", ciLaneStreamName, len(held), msgIDs(held), len(copies), len(planted))
	}
	if got := hub.counted(t, "maybe_stored"); got != 1 {
		t.Errorf("counted %d maybe_stored, want 1", got)
	}
}

// The webhook listener's user, admitted through the auth service, may read a stored message of the
// CI events stream by its sequence, and of no other stream its grant read none of before: its read
// of the measurement stream's message is refused by name.
func TestTheWebhookListenerReadsAStoredMessageOfTheCIEventsStreamAlone(t *testing.T) {
	t.Parallel()
	hub, _ := startCalloutCILaneHub(t, "ci-lane-reads")
	for _, name := range []string{ciLaneStreamName, topology.MeasureStream} {
		config := ciEventsRow(t).Config()
		if name == topology.MeasureStream {
			config = measureRow(t).Config()
		}
		if _, err := hub.js.AddStream(&config, testnats.MaxWait(t)); err != nil {
			t.Fatalf("make %s: %v", name, err)
		}
	}
	ack, err := hub.js.Publish(contracts.CITopicPrefix+"octo-org.octo-repo.workflow_job", []byte("held"), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store a message on %s: %v", ciLaneStreamName, err)
	}
	refusals := make(chan error, 8)
	conn, err := natsgo.Connect(hub.url, natsgo.UserInfo(natscred.ServiceUser, hub.webhookToken), natsgo.Timeout(10*time.Second),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			select {
			case refusals <- err:
			default:
			}
		}))
	if err != nil {
		t.Fatalf("connect as the webhook listener through the auth service: %v", err)
	}
	t.Cleanup(conn.Close)
	answer, refused := askStored(t, conn, refusals, "$JS.API.STREAM.MSG.GET."+ciLaneStreamName, fmt.Appendf(nil, `{"seq":%d}`, ack.Sequence))
	if refused != nil || !strings.Contains(answerBody(answer), fmt.Sprintf(`"seq":%d`, ack.Sequence)) {
		t.Errorf("the webhook listener's read of %s's message %d = %v %s, want the message", ciLaneStreamName, ack.Sequence, refused, answerBody(answer))
	}
	other := "$JS.API.STREAM.MSG.GET." + topology.MeasureStream
	if answer, refused := askStored(t, conn, refusals, other, []byte(`{"seq":1}`)); refused == nil {
		t.Errorf("the webhook listener's read of %s's message 1 was answered %s, want it refused", topology.MeasureStream, answerBody(answer))
	}
}

// askStored sends body to subject as a request on conn, whose error handler hands refusals each
// asynchronous error, and returns the first of the request's reply and the server's refusal of a
// publish to subject: a refused request draws no reply, and a request the grant admits draws no
// refusal, so neither waits for the other to the test's end.
func askStored(t *testing.T, conn *natsgo.Conn, refusals <-chan error, subject string, body []byte) (*natsgo.Msg, error) {
	t.Helper()
	inbox := conn.NewInbox()
	replies := make(chan *natsgo.Msg, 1)
	sub, err := conn.ChanSubscribe(inbox, replies)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	if err := conn.PublishRequest(subject, inbox, body); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case reply := <-replies:
			return reply, nil
		case err := <-refusals:
			if strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
				return nil, err
			}
		case <-testwait.Context(t).Done():
			t.Fatalf("the request to %s drew neither a reply nor a refusal", subject)
		}
	}
}

// measureRow is the topology table's row of the measurement stream.
func measureRow(t *testing.T) topology.Store {
	t.Helper()
	for _, store := range topology.Declared() {
		if store.Name() == topology.MeasureStream {
			return store
		}
	}
	t.Fatalf("the topology table declares no %s", topology.MeasureStream)
	return topology.Store{}
}
