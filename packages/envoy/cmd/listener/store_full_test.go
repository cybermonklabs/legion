//go:build testhooks

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

func provisionedNotifications(t *testing.T, uri string, maxBytes int64) {
	t.Helper()
	var row topology.Store
	for _, store := range topology.Declared() {
		if store.Name() == bus.Stream {
			row = store
		}
	}
	if row.Stream == nil {
		t.Fatalf("the table holds no stream row %s", bus.Stream)
	}
	stream := *row.Stream
	stream.Replicas, stream.MaxBytes = 1, maxBytes
	row.Stream = &stream
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	if _, err := reconcile.Apply(testwait.Context(t), conn, []topology.Store{row}, reconcile.Options{Hold: true, MakeMissing: true}); err != nil {
		t.Fatalf("provision %s from its row: %v", bus.Stream, err)
	}
}

// ENVOY_NOTIFICATIONS as the provisioning step makes it from its row (internal/topology's Apply,
// the topology Job's first creation before its stack's cut), with a byte limit small enough to
// fill, refuses a publish once it is full, and the listener answers that refusal as full on both
// of its message routes. The stream is filled through the routes themselves, a send and a topic
// publish in turn, until each has been refused once; then one more message through each is refused
// too. Every refusal is the 503 with Retry-After: 1 whose error opens with streamFullPrefix and
// carries bus.ErrStreamFull's words, which name the stream, adds exactly one request record with
// the outcome stream_full, and raises the listener's envoy_store_full_refusals_total by one under
// the stream and the publish method, and no other of its series; the delivery counter beside them
// counts nothing. The stream keeps every message it took before it filled: its count,
// sequences and bytes, and each message, read back after the refusals. The breaks it catches are a
// row whose stream takes a message by dropping a stored one, which discard old does, and a full
// stream answered as anything but full.
func TestAStreamTheProvisioningStepMadeRefusesWhenFullAndTheListenerAnswersFull(t *testing.T) {
	t.Parallel()
	const limit = 16 << 10
	uri := testnats.URL(t)
	provisionedNotifications(t, uri, limit)
	met := metrics.New()
	client, err := bus.Connect([]string{uri}, append(heldClient(t), bus.WithStoreFullRefusals(bus.RegisterStoreFullRefusals(met)))...)
	if err != nil {
		t.Fatalf("connect the listener's bus to the provisioned server: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(func() { bustest.Close(t, client) })
	streamInfo := func(what string) nats.StreamState {
		t.Helper()
		info, err := client.JS().StreamInfo(bus.Stream)
		if err != nil {
			t.Fatalf("read %s %s: %v", bus.Stream, what, err)
		}
		return info.State
	}
	if info, err := client.JS().StreamInfo(bus.Stream); err != nil || info.Config.MaxBytes != limit {
		t.Fatalf("the provisioned stream %s = %+v, %v; want the row's byte limit %d", bus.Stream, info, err, limit)
	}

	const target = "ses_full_stream_target"
	deps := budgetRouteDeps(t, client, clocktest.New(time.Unix(0, 0)), target)
	fullSeries := fmt.Sprintf(`%s{store=%q,method="publish"}`, bus.StoreFullRefusalsMetric, bus.Stream)
	counted := func() (stream, all int) {
		t.Helper()
		for _, line := range strings.Split(string(met.Text(bus.StoreFullRefusalsMetric)), "\n") {
			series, value, found := strings.Cut(line, " ")
			if !found || !strings.HasPrefix(series, bus.StoreFullRefusalsMetric+"{") {
				continue
			}
			n, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("read %s: %v", line, err)
			}
			all += n
			if series == fullSeries {
				stream = n
			}
		}
		return stream, all
	}
	deps.delivery = &listenerDeliveryHandlerConfig{
		messagesDelivered: met.NewCounter(listenerDurableOutcomesMetric, "test"),
		logger:            logging.NewWithWriter("test", io.Discard),
	}
	delivered := func() string { return string(met.Text(listenerDurableOutcomesMetric)) }
	logs := &cmdtest.LockedBuffer{}
	logger := logging.NewWithWriter("test", logs)
	handlers := map[string]http.Handler{sendRoute: sendHandler(deps, logger), publishRoute: publishHandler(deps, logger)}

	sequence := 0
	request := func(route string) *http.Request {
		sequence++
		message := fmt.Sprintf("message %03d %s", sequence, strings.Repeat("x", 1<<10))
		if route == sendRoute {
			return postJSON(sendRoute, sendBody(map[string]any{"target_session": target, "source": "agent", "source_session": "ses_full_stream_sender", "message": message}))
		}
		return postJSON(publishRoute, sendBody(map[string]any{"topic": "notifications.team.full-stream", "source": "agent", "message": message}))
	}
	var records []map[string]any
	serve := func(route string) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		recorder := httptest.NewRecorder()
		handlers[route].ServeHTTP(recorder, request(route))
		lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
		if len(lines) != len(records)+1 {
			t.Fatalf("%s wrote %d record lines, want exactly one:\n%s", route, len(lines)-len(records), logs.String())
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(lines[len(lines)-1]), &record); err != nil {
			t.Fatalf("%s's record line is not JSON: %v\n%s", route, err, lines[len(lines)-1])
		}
		records = append(records, record)
		return recorder, record
	}
	recordedFull := func() int {
		return len(slices.DeleteFunc(slices.Clone(records), func(record map[string]any) bool { return record["outcome"] != string(outcomeStreamFull) }))
	}
	refused := func(route string, recorder *httptest.ResponseRecorder, record map[string]any, refusals int, deliveredBefore string) {
		t.Helper()
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s into the full stream: status %d, body %s; want 503", route, recorder.Code, recorder.Body.String())
		}
		if got := recorder.Header().Get("Retry-After"); got != "1" {
			t.Fatalf("%s into the full stream: Retry-After %q, want 1: the same message is taken once the stream has room", route, got)
		}
		var answer listenerwire.APIError
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || !strings.HasPrefix(answer.Error, streamFullPrefix) || !strings.Contains(answer.Error, bus.ErrStreamFull.Error()) {
			t.Fatalf("%s into the full stream answered %s, want an error that opens with %q and carries %q", route, recorder.Body.String(), streamFullPrefix, bus.ErrStreamFull)
		}
		if record["outcome"] != string(outcomeStreamFull) {
			t.Fatalf("%s into the full stream is recorded %v, want %s: %v", route, record["outcome"], outcomeStreamFull, record)
		}
		if got := recordedFull(); got != refusals {
			t.Fatalf("after %s into the full stream %d requests are recorded %s, want %d: one for each refusal", route, got, outcomeStreamFull, refusals)
		}
		if stream, all := counted(); stream != refusals || all != refusals {
			t.Fatalf("after %s into the full stream %s = %d and all of %s's series sum to %d, want %d for both: one count for each refusal, under the stream and the publish method alone",
				route, fullSeries, stream, bus.StoreFullRefusalsMetric, all, refusals)
		}
		if got := delivered(); got != deliveredBefore {
			t.Fatalf("%s into the full stream moved the delivery counter: %q, want %q", route, got, deliveredBefore)
		}
	}

	routes := []string{sendRoute, publishRoute}
	refusals := 0
	accepted := 0
	acceptedByRoute := map[string]int{}
	acceptedEvents := map[string]bool{}
	full := map[string]bool{}
	for turn := 0; turn < 64 && len(full) < len(routes); turn++ {
		route := routes[turn%len(routes)]
		if full[route] {
			continue
		}
		deliveredBefore := delivered()
		recorder, record := serve(route)
		switch recorder.Code {
		case http.StatusOK:
			accepted++
			acceptedByRoute[route]++
			eventID, _ := record["event_id"].(string)
			if eventID == "" || acceptedEvents[eventID] {
				t.Fatalf("%s accepted no new event ID: %v", route, record)
			}
			acceptedEvents[eventID] = true
			if state := streamInfo("after an accepted message"); state.Msgs != uint64(accepted) || state.LastSeq != uint64(accepted) {
				t.Fatalf("%s answered 200 for the routes' message %d, and %s holds %d messages, sequences %d to %d: it dropped a stored message to take the new one, where a full stream refuses it", route, accepted, bus.Stream, state.Msgs, state.FirstSeq, state.LastSeq)
			}
		case http.StatusServiceUnavailable:
			refusals++
			refused(route, recorder, record, refusals, deliveredBefore)
			full[route] = true
		default:
			t.Fatalf("%s while the stream filled: status %d, body %s", route, recorder.Code, recorder.Body.String())
		}
	}
	if len(full) < len(routes) {
		t.Fatalf("the routes took %d messages and were refused on %v, want the stream to fill and refuse both routes", accepted, full)
	}
	for _, route := range routes {
		if acceptedByRoute[route] == 0 {
			t.Fatalf("%s stored no message during the fill, so both routes did not fill the stream", route)
		}
	}
	before := streamInfo("once full")
	stored := make(map[uint64][]byte, accepted)
	for seq := before.FirstSeq; seq <= before.LastSeq; seq++ {
		message, err := client.JS().GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatalf("read stored message %d: %v", seq, err)
		}
		stored[seq] = message.Data
		var envelope contracts.Envelope
		if err := json.Unmarshal(message.Data, &envelope); err != nil || !acceptedEvents[envelope.EventID] {
			t.Fatalf("stored message %d is not an event a route accepted: %s (%v)", seq, message.Data, err)
		}
		delete(acceptedEvents, envelope.EventID)
	}
	if len(acceptedEvents) != 0 {
		t.Fatalf("the stream lost accepted events while it filled: %v", acceptedEvents)
	}

	for _, route := range routes {
		deliveredBefore := delivered()
		recorder, record := serve(route)
		refusals++
		refused(route, recorder, record, refusals, deliveredBefore)
	}
	if after := streamInfo("after the refusals"); after.Msgs != before.Msgs || after.FirstSeq != before.FirstSeq || after.LastSeq != before.LastSeq || after.Bytes != before.Bytes {
		t.Fatalf("the stream after the refusals = %+v, want the state before them, %+v", after, before)
	}
	for seq, data := range stored {
		message, err := client.JS().GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatalf("read stored message %d after the refusals: %v", seq, err)
		}
		if !slices.Equal(message.Data, data) {
			t.Fatalf("stored message %d changed under the refusals", seq)
		}
	}
}

// A legion agent write the full legion_agents bucket refuses is answered 503 with Retry-After: 1
// and the full-store text naming the bucket, and the listener's client counts it once in
// envoy_store_full_refusals_total under the bucket and in no other series. The fill writes through
// a handle of nats.go's own, which no client counts.
func TestALegionAgentWriteAFullBucketRefusesIsAnsweredFull(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	client := setupPublishTestClient(t, bus.WithStoreFullRefusals(bus.RegisterStoreFullRefusals(met)))
	l := newLegionListener(t, client)
	stream := fillBucket(t, client, bus.LegionAgentBucket)
	counts := func() (bucket, all int) {
		t.Helper()
		return storeFullCounts(t, met, stream)
	}
	if bucket, all := counts(); bucket != 0 || all != 0 {
		t.Fatalf("before the write %s counts %d under %s and %d in all, want none", bus.StoreFullRefusalsMetric, bucket, stream, all)
	}

	recorder := l.do(t, http.MethodPut, "/v1/legion/agents/sessions/ses-full", legionEntry("ses-full", "INFRA-448", "tester", "2026-10-26T03:15:00Z"))
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" {
		t.Fatalf("a write into the full bucket = %d (Retry-After %q) %s, want 503 with Retry-After: 1", recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	var answer listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || !strings.HasPrefix(answer.Error, streamFullPrefix) ||
		!strings.Contains(answer.Error, "bucket "+bus.LegionAgentBucket+" is full") || answer.Code != listenerwire.CodeStreamFull {
		t.Fatalf("a write into the full bucket answered %s, want the code %s and an error that opens with %q and names the full bucket", recorder.Body.String(), listenerwire.CodeStreamFull, streamFullPrefix)
	}
	if bucket, all := counts(); bucket != 1 || all != 1 {
		t.Fatalf("after the write %s counts %d under %s and %d in all, want 1 for both", bus.StoreFullRefusalsMetric, bucket, stream, all)
	}
}

// No other test drives a broker token's check into a full spent-proof store, so without this one a
// 503 with no code there would pass.
func TestABrokerTokenCheckAFullStoreRefusesIsAnsweredFull(t *testing.T) {
	t.Parallel()
	recorder := httptest.NewRecorder()
	refuseBrokerToken(recorder, logging.NewWithWriter("test", io.Discard), httptest.NewRequest(http.MethodGet, "/v1/sessions", nil), nil, nil,
		fmt.Errorf("record the spent proof: %w", bus.ErrStoreFull))
	var answer listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" ||
		answer.Code != listenerwire.CodeStreamFull || !strings.HasPrefix(answer.Error, streamFullPrefix+": ") {
		t.Fatalf("a token's check that met a full store answered %d (Retry-After %q) %s, want 503 with Retry-After: 1, the code %s and an error that opens with %q",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String(), listenerwire.CodeStreamFull, streamFullPrefix)
	}
}

func TestARoleClaimAFullBucketRefusesIsAnsweredFullAndNotWritten(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	client := setupPublishTestClient(t, bus.WithStoreFullRefusals(bus.RegisterStoreFullRefusals(met)))
	rig := newSessionConsumerRigOn(t, client, testnats.URL(t))
	const claimant, role = "ses_full_roles_claimant", "full-roles-claim"
	rig.subscribe(t, consumerRegistration(claimant, "epoch-1"))
	stream := fillBucket(t, client, bus.RoleClaimBucket)

	recorder := postRoleClaim(rig.mux, claimant, role, "", false)

	var answer listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the claim's answer %s: %v", recorder.Body.String(), err)
	}
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" || answer.Code != listenerwire.CodeRoleClaimNotWritten {
		t.Fatalf("the claim into the full role bucket = %d (Retry-After %q) %+v, want 503 with Retry-After: 1 and code %q",
			recorder.Code, recorder.Header().Get("Retry-After"), answer, listenerwire.CodeRoleClaimNotWritten)
	}
	if !strings.HasPrefix(answer.Error, streamFullPrefix) || !strings.Contains(answer.Error, "bucket "+bus.RoleClaimBucket+" is full") {
		t.Fatalf("the claim into the full role bucket says %q, want an error that opens with %q and names the full bucket", answer.Error, streamFullPrefix)
	}
	if bucket, all := storeFullCounts(t, met, stream); bucket != 1 || all != 1 {
		t.Fatalf("after the claim %s counts %d under %s and %d in all, want 1 for both", bus.StoreFullRefusalsMetric, bucket, stream, all)
	}
}

func TestARegistrationAFullSelectionBucketRefusesIsAnsweredFull(t *testing.T) {
	t.Parallel()
	met := metrics.New()
	uri := testnats.URL(t)
	client := setupPublishTestClientOn(t, uri, bus.WithConsumerNames(consumernames.ModeFresh))
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), client.Conn, bus.ConnRequester{Conn: client.Conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("make the selection bucket: %v", err)
	}
	fresh := bus.WithConsumerNames(consumernames.ModeFresh)
	rig := newSessionConsumerRigWithConnections(t, client, uri, uri, []bus.ConnectOption{fresh},
		[]bus.ConnectOption{fresh, bus.WithStoreFullRefusals(bus.RegisterStoreFullRefusals(met))})
	rig.subscribe(t, consumerRegistration("ses_selection_with_room", "epoch-1"))
	stream := fillBucket(t, client, consumernames.SessionBucket)

	recorder := httptest.NewRecorder()
	rig.mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration("ses_selection_full", "epoch-1"))))

	requireRegistrationRefusedFull(t, recorder, consumernames.SessionBucket)
	if bucket, all := storeFullCounts(t, met, stream); bucket != 1 || all != 1 {
		t.Fatalf("after the registration %s counts %d under %s and %d in all, want 1 for both", bus.StoreFullRefusalsMetric, bucket, stream, all)
	}
}

func TestARegistrationWhoseEntryAFullBucketRefusesIsAnsweredFullAndKeepsItsConsumer(t *testing.T) {
	t.Parallel()
	c := newCauseCase(t, causeRigConfig{})
	registered := newCauseSession(t, "full_entries", "notifications.team.full-entries")
	c.keep(t, registered)
	fillBucket(t, c.a.harness.client, bus.SessionBucket)
	// A full bucket takes a record in place of one that is as large.
	registered.body = registered.body.with("host", "a-host-that-makes-the-entry-larger")

	for _, row := range []struct {
		name            string
		session         *causeSession
		full, unchanged int64
	}{
		{"a heartbeat", registered, 0, 1},
		{"a first registration", newCauseSession(t, "full_entries_first", "notifications.team.full-entries"), 1, 0},
	} {
		fullBefore, unchangedBefore := c.a.registrations(t)
		recorder := c.a.send(http.MethodPost, "/v1/interests/subscribe", row.session.encoded(t, row.session.body), nil)
		if full, unchanged := c.a.registrations(t); full-fullBefore != row.full || unchanged-unchangedBefore != row.unchanged {
			t.Fatalf("%s took the full path %d times and the unchanged path %d times, want %d and %d", row.name, full-fullBefore, unchanged-unchangedBefore, row.full, row.unchanged)
		}
		requireRegistrationRefusedFull(t, recorder, bus.SessionBucket)
		c.a.requireConsumer(t, row.session.id)
	}
}

func requireRegistrationRefusedFull(t *testing.T, recorder *httptest.ResponseRecorder, bucket string) {
	t.Helper()
	var answer listenerwire.APIError
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the registration's answer %s: %v", recorder.Body.String(), err)
	}
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") != "1" || answer.Code != listenerwire.CodeStreamFull ||
		!strings.HasPrefix(answer.Error, busUnansweredPrefix+": ") || !strings.Contains(answer.Error, "bucket "+bucket+" is full") {
		t.Fatalf("a registration into the full bucket %s = %d (Retry-After %q) %+v, want 503 with Retry-After: 1, the code %s and an error that opens with %q and names the full bucket",
			bucket, recorder.Code, recorder.Header().Get("Retry-After"), answer, listenerwire.CodeStreamFull, busUnansweredPrefix)
	}
}

func TestALeaseWriteThatTheFullBucketRefusesIsCounted(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, met := setupPublishTestClientOn(t, url), metrics.New()
	l, _ := openDeliveryLease(t.Context(), []string{url}, 1, leaseTestMachine, "pod-a", logging.NewWithWriter(leaseTestMachine, io.Discard), newNATSStart(listenerCredentialWait), nil, bus.RegisterStoreFullRefusals(met))
	if l == nil {
		t.Fatal("the open ended without a lease")
	}
	t.Cleanup(func() { l.bucket().Conn().Close() })
	record := leaseRecord{leaseFields: leaseFields{Holder: "pod-a"}}
	held, err := l.write(testwait.Context(t), record, 0)
	if err != nil {
		t.Fatalf("write the lease record while the bucket has room: %v", err)
	}
	stream := fillBucket(t, client, bus.ListenerStateBucket)
	if bucket, all := storeFullCounts(t, met, stream); bucket != 0 || all != 0 {
		t.Fatalf("before a refused write %s counts %d under %s and %d in all, want 0 for both", bus.StoreFullRefusalsMetric, bucket, stream, all)
	}
	// A full bucket takes a record in place of one that is as large.
	record.DeliverSubject = "a.subject.that.makes.the.record.larger"
	for i, rev := range []uint64{held, 0} {
		if rev == 0 {
			l.key += ".another"
		}
		if _, err := l.write(testwait.Context(t), record, rev); !errors.Is(err, bus.ErrStoreFull) {
			t.Fatalf("the write at revision %d into the full bucket = %v, want %v", rev, err, bus.ErrStoreFull)
		}
		if bucket, all := storeFullCounts(t, met, stream); bucket != i+1 || all != i+1 {
			t.Fatalf("after the refused write at revision %d %s counts %d under %s and %d in all, want %d for both", rev, bus.StoreFullRefusalsMetric, bucket, stream, all, i+1)
		}
	}
}

func fillBucket(t *testing.T, client *bus.Client, bucket string) (stream string) {
	t.Helper()
	stream = "KV_" + bucket
	info, err := client.JS().StreamInfo(stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	config := info.Config
	config.MaxBytes, config.Discard = int64(info.State.Bytes)+4<<10, nats.DiscardNew
	if _, err := client.JS().UpdateStream(&config); err != nil {
		t.Fatalf("give %s a small byte limit: %v", stream, err)
	}
	raw, err := client.JS().KeyValue(bucket)
	if err != nil {
		t.Fatalf("open %s: %v", bucket, err)
	}
	for i := 0; ; i++ {
		if _, err := raw.Put(fmt.Sprintf("fill.%04d", i), []byte{1}); err != nil {
			break
		}
		if i == 1<<10 {
			t.Fatalf("%s took %d puts, want it full", bucket, i)
		}
	}
	return stream
}

func storeFullCounts(t *testing.T, met *metrics.Registry, stream string) (bucket, all int) {
	t.Helper()
	for _, line := range strings.Split(string(met.Text(bus.StoreFullRefusalsMetric)), "\n") {
		series, value, found := strings.Cut(line, " ")
		if !found || !strings.HasPrefix(series, bus.StoreFullRefusalsMetric+"{") {
			continue
		}
		n, err := strconv.Atoi(value)
		if err != nil {
			t.Fatalf("read %s: %v", line, err)
		}
		all += n
		if strings.Contains(series, fmt.Sprintf(`store=%q`, stream)) {
			bucket += n
		}
	}
	return bucket, all
}
