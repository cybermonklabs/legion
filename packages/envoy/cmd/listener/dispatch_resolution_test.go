package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	dispatchapi "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

var dispatchModes = []string{"aside", "btw", "steer"}

func sendText(t *testing.T, name string) string {
	t.Helper()
	var body struct {
		Message string `json:"message"`
	}
	if err := json.Unmarshal([]byte(loadDispatchFrames(t).Requests[name].Body), &body); err != nil || body.Message == "" {
		t.Fatalf("%s's %q names no message (%v)", dispatchFramesFile, name, err)
	}
	return body.Message
}

func requireFound(t *testing.T, s *rigSession, answer *httptest.ResponseRecorder) {
	t.Helper()
	requireFoundIn(t, s, answer, session.Live)
}

func requireFoundIn(t *testing.T, s *rigSession, answer *httptest.ResponseRecorder, state session.State) {
	t.Helper()
	var info listenerwire.SessionInfo
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &info) != nil || info.SessionID != s.id || info.Title != s.title ||
		info.State != state || !slices.Equal(info.Capabilities, dispatchModes) {
		t.Fatalf("the cold listener answered Dispatch's read of %s with %d %s, want 200 naming it %s, with its title %q and the modes %v",
			s.id, answer.Code, answer.Body.String(), state, s.title, dispatchModes)
	}
}

func requireSent(t *testing.T, s *rigSession, answer *httptest.ResponseRecorder) {
	t.Helper()
	var sent listenerwire.SendResponse
	if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &sent) != nil || sent.Recipient != s.id || sent.State != sessionStateConnected {
		t.Fatalf("the cold listener answered Dispatch's send to %s with %d %s, want 200 naming it as connected: Dispatch records any other send as queued", s.id, answer.Code, answer.Body.String())
	}
}

func TestDispatchMentionResolvesASessionTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newListenerRig(t, nil)
	planner := rig.registerSession(t, "ses_planner", "Planner")

	requireFound(t, planner, rig.dispatchRequest(t, "a delivery's read of a session by its id", planner.id, ""))
	requireSent(t, planner, rig.dispatchRequest(t, "a send", planner.id, ""))
	if text, frame := sendText(t, "a send"), planner.awaitFrame(t); !strings.Contains(frame, text) {
		t.Fatalf("the frame %s received = %q, want the send's message %q", planner.id, frame, text)
	}
}

func TestDispatchBroadcastResolvesSessionsTheCacheHasNotRefilled(t *testing.T) {
	t.Parallel()
	rig := newListenerRig(t, nil)
	planner := rig.registerSession(t, "ses_planner", "Planner")
	tester := rig.registerSession(t, "ses_tester", "Tester")

	text := sendText(t, "a send")
	for _, live := range []*rigSession{planner, tester} {
		requireFound(t, live, rig.dispatchRequest(t, "a delivery's read of a session by its id", live.id, ""))
		requireSent(t, live, rig.dispatchRequest(t, "a send", live.id, ""))
	}
	for _, live := range []*rigSession{planner, tester} {
		if frame := live.awaitFrame(t); !strings.Contains(frame, text) {
			t.Fatalf("the frame %s received = %q, want the send's message %q", live.id, frame, text)
		}
	}
}

const stalledReadAnswers = "testdata/stalled-session-read-answer.json"

type stalledAnswer struct {
	sentAnswer
	AnsweredAfter string `json:"answered_after"`
}

func TestDispatchRefusesABroadcastWhenASessionReadDoesNotAnswer(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	rig := newListenerRig(t, fake)
	planner := rig.registerSession(t, "ses_planner", "Planner")
	tester := rig.registerSession(t, "ses_tester", "Tester")
	stallSessionReads(t, rig.cold.consumers, rig.cold.sessions)

	var answer stalledAnswer
	for _, s := range []*rigSession{planner, tester} {
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- rig.dispatchRequest(t, "a delivery's read of a session by its id", s.id, "")
		}()
		began := fake.Now()
		bound := began.Add(roleHolderReadTimeout)
		fake.AwaitArmedAt(t, "the cold listener's bound on its read of "+s.id, bound)
		fake.Set(bound)
		recorder := testwait.Receive(t, "the cold listener's answer to Dispatch's read of "+s.id, answered)
		if recorder.Code == http.StatusOK || recorder.Code == http.StatusNotFound {
			t.Fatalf("the cold listener answered Dispatch's read of %s, whose record it could not read, %d %s: want neither a session nor its absence",
				s.id, recorder.Code, recorder.Body.String())
		}
		answer = stalledAnswer{
			sentAnswer:    sentAnswer{Status: recorder.Code, RetryAfter: recorder.Header().Get("Retry-After")},
			AnsweredAfter: fake.Now().Sub(began).String(),
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer.Body); err != nil {
			t.Fatalf("decode the cold listener's answer %s: %v", recorder.Body.String(), err)
		}
		if reason, ok := answer.Body["error"].(string); ok {
			answer.Body["error"] = strings.ReplaceAll(reason, s.id, dispatchRequestTarget)
		}
	}
	if *update {
		data, err := json.MarshalIndent(answer, "", "  ")
		if err != nil {
			t.Fatalf("encode %s: %v", stalledReadAnswers, err)
		}
		if err := os.WriteFile(stalledReadAnswers, append(data, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", stalledReadAnswers, err)
		}
	} else {
		var held stalledAnswer
		data, err := os.ReadFile(stalledReadAnswers)
		if err == nil {
			err = json.Unmarshal(data, &held)
		}
		if err != nil || !reflect.DeepEqual(held, answer) {
			t.Fatalf("the cold listener answered %+v, and %s holds %+v (%v): write it again with -update, and run Dispatch's test of this name",
				answer, stalledReadAnswers, held, err)
		}
	}
	rig.nothingStoredFor(t, planner)
	rig.nothingStoredFor(t, tester)
	rig.nothingRelayedTo(t, planner)
	rig.nothingRelayedTo(t, tester)
}

func TestDispatchRefusesAClaimTakeoverWhileTheCacheRefills(t *testing.T) {
	t.Parallel()
	rig := newListenerRig(t, nil)
	holder := rig.registerSession(t, "ses_holder", "Implementer")
	requireFound(t, holder, rig.dispatchRequest(t, "the read of a session by its id", holder.id, ""))

	ended := rig.registerSession(t, "ses_ended", "Agent that stopped")
	rig.endSession(t, ended.id)
	gone := rig.dispatchRequest(t, "the read of a session by its id", ended.id, "")
	var refusal listenerwire.NoLiveSessionRefusal
	if gone.Code != http.StatusNotFound || json.Unmarshal(gone.Body.Bytes(), &refusal) != nil {
		t.Fatalf("the cold listener answered Dispatch's read of %s, whose record the bucket has lost, %d %s: want 404, no live session",
			ended.id, gone.Code, gone.Body.String())
	}
}

func (rig *listenerRig) agentWakesStored(t *testing.T, sessionID string) []bus.StoredMessage {
	t.Helper()
	var reports []bus.StoredMessage
	for _, message := range rig.stored(t, bus.LegionWakeTopic) {
		if wakeNamed(wakeReportIn(t, &natsgo.Msg{Data: message.Data}), wakeKindAgent, sessionID) {
			reports = append(reports, message)
		}
	}
	return reports
}

func TestDispatchQueuesATargetedMessageForASessionNoStoreHolds(t *testing.T) {
	rig := newListenerRig(t, nil)
	const body, key = "Pick the release back up.", "5a660655-04ad-4ce0-8a9b-93dd03c412b7:steer"

	for _, tc := range []struct {
		session string
		row     bool
	}{
		{session: "ses_unknown", row: false},
		{session: "ses_released", row: true},
	} {
		subject := contracts.LegacyAgentSubject(tc.session)
		if tc.row {
			if _, err := rig.warm.registry.Upsert(store.Interest{SessionID: tc.session, MachineID: rigMachineID}, []string{subject}); err != nil {
				t.Fatalf("register %s's interest naming this listener: %v", tc.session, err)
			}
		}
		if read := rig.dispatchRequest(t, "a delivery's read of a session by its id", tc.session, ""); read.Code != http.StatusNotFound {
			t.Fatalf("the cold listener answered Dispatch's delivery read of %s, which no store holds, %d %s: want 404, no live session, which Dispatch queues the message for",
				tc.session, read.Code, read.Body.String())
		}

		payload := payloadOf(t, personsSend(t, tc.session, tc.session, "", body, "", key))
		item := contracts.AgentSendEnvelope(tc.session, key, contracts.Message{
			Source: "dispatch", Text: body, Payload: &payload, ExpectsReply: contracts.ExpectsReplyOptional,
		})
		if _, err := rig.warm.client.PublishReportingDuplicateWithin(testwait.Context(t), item); err != nil {
			t.Fatalf("publish Dispatch's queued copy for %s: %v", tc.session, err)
		}
		stored, err := rig.warm.client.JS().GetLastMsg(bus.Stream, subject)
		if err != nil {
			t.Fatalf("read the copy stored on %s: %v", subject, err)
		}
		var copied contracts.Envelope
		if err := json.Unmarshal(stored.Data, &copied); err != nil || copied.EventID != item.EventID {
			t.Fatalf("the stream holds %s on %s, want Dispatch's queued copy %s (%v)", stored.Data, subject, item.EventID, err)
		}

		testwait.Eventually(t, "the listener to report the wake of "+tc.session, func() bool {
			return len(recordsFor(deliveryRecords(t, rig.deliveryLog.String(), "listener agent wake reported"), tc.session)) > 0
		})
		ctx := testwait.Context(t)
		testwait.Until(t, "the listener's durable to acknowledge the copy queued for "+tc.session, func() (string, bool) {
			info, err := rig.warm.client.JS().ConsumerInfo(bus.Stream, rig.warm.receiver.consumer, natsgo.Context(ctx))
			if err != nil {
				return "consumer info: " + err.Error(), false
			}
			return fmt.Sprintf("ack floor %d, the copy at %d", info.AckFloor.Stream, stored.Sequence), info.AckFloor.Stream >= stored.Sequence
		})
		logs := rig.deliveryLog.String()
		if reports := recordsFor(deliveryRecords(t, logs, "listener agent wake reported"), tc.session); len(reports) != 1 ||
			reports[0].Level != "INFO" || reports[0].EventID != item.EventID || reports[0].Topic != subject {
			t.Fatalf("want one INFO wake line for the queued copy %s on %s, got %#v:\n%s", item.EventID, subject, reports, logs)
		}
		requireEventLines(t, "the listener's delivery log", logs, item.EventID, aloneEventLines...)
		wakes := rig.agentWakesStored(t, tc.session)
		if len(wakes) != 1 {
			t.Fatalf("%d agent wake reports for %s, want one:\n%s", len(wakes), tc.session, logs)
		}
		if waited := wakes[0].Time.Sub(stored.Time); waited < dispatchRigAgentWait {
			t.Errorf("the wake of %s was stored %s after the copy was, want at least the agent wait of %s: the copy waits once first",
				tc.session, waited, dispatchRigAgentWait)
		}

		returned := rig.registerSession(t, tc.session, "Released planner")
		var handed contracts.Envelope
		if frame := returned.awaitFrame(t); json.Unmarshal([]byte(frame), &handed) != nil || handed.EventID != item.EventID {
			t.Fatalf("the session %s that came back was handed %q, want the queued copy %s", tc.session, frame, item.EventID)
		}
	}
}

func TestSharedListenerProjectsAnUnprovenLegacyReply(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	limited := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	allowed := startSessionStandIn(t, rig.url, privOwner, answerDone)
	subject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "comment.created")
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "ALPHA"), privIntruder, subject), http.StatusOK, "one-project subscription")
	requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "ALPHA", "PRIV"), privOwner, subject), http.StatusOK, "subscription with both projects")
	const commentBody = "This reply stays visible."
	const oldQuote = "triage"
	if _, err := rig.harness.client.JS().Publish(subject, dispatchFrame(t, "a reply on ALPHA-1 quoting PRIV-2's move, naming no source project")); err != nil {
		t.Fatal(err)
	}
	check := func(frame relayedFrame, authorized bool) {
		t.Helper()
		var read struct {
			Payload struct {
				Body       string `json:"body"`
				ReplyBlock *struct {
					Text  string  `json:"text"`
					Quote *string `json:"quote"`
				} `json:"reply_block"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(frame.item.Payload), &read); err != nil {
			t.Fatal(err)
		}
		got := read.Payload
		if got.Body != commentBody || got.ReplyBlock == nil ||
			strings.Contains(got.ReplyBlock.Text, "PRIV-2") != authorized ||
			(got.ReplyBlock.Quote != nil && *got.ReplyBlock.Quote == oldQuote) != authorized {
			t.Errorf("both-projects reader %t: %s", authorized, frame.item.Payload)
		}
	}
	check(testwait.Receive(t, "legacy quote for the authorized session", allowed.frames), true)
	check(testwait.Receive(t, "legacy frame for the one-project session", limited.frames), false)
}

func TestASessionReceivesAReasonOnlyWithAccessToTheIssueItWasGivenOn(t *testing.T) {
	t.Parallel()
	const reason = "The words of this reason belong to one issue."
	rig := newPrivateRig(t)
	database := migratedDispatchDatabase(t)
	dispatch, broker, background := dispatchMux(t, database, "", nil, nil, nil)
	send := func(method, path string, body map[string]any, status int) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		dispatch.ServeHTTP(response, dispatchRequest(t, method, path, body, rigUserHeader, rigHuman))
		requireStatus(t, response, status, method+" "+path)
		return response
	}
	for _, project := range []string{"ALPHA", "PRIV"} {
		send(http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}, http.StatusCreated)
	}
	create := func(project, title, parent string) string {
		t.Helper()
		body := map[string]any{"project": project, "title": title, "parent": parent, "force": true}
		return decodeRigBody[struct{ Key string }](t, send(http.MethodPost, "/api/v1/issues", body, http.StatusCreated)).Key
	}
	parent := create("PRIV", "Private parent", "")
	child := create("ALPHA", "Public child", parent)
	if result, err := database.Pool.Exec(t.Context(), `update projects set owner = $1, visibility = 'private' where key = 'PRIV'`, rigHuman); err != nil || result.RowsAffected() != 1 {
		t.Fatalf("make the parent's project private in Dispatch: %v (%v)", result, err)
	}
	rig.makePrivate(t, "PRIV")
	limited := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	allowed := startSessionStandIn(t, rig.url, privOwner, answerDone)
	markerSubject := contracts.DispatchIssueSubject("ALPHA", child, "issue.marker")
	topics := []string{
		contracts.DispatchIssueSubject("ALPHA", child, "issue.closed"),
		contracts.DispatchIssueSubject("ALPHA", child, "issue.updated"),
		markerSubject,
	}
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "ALPHA"), privIntruder, topics...), http.StatusOK, "one-project subscription")
	requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "ALPHA", "PRIV"), privOwner, topics...), http.StatusOK, "subscription with both projects")
	runOutboxThrough(t, rig.harness, database, broker, rig.harness.client, background.RelayIntent)
	send(http.MethodPut, "/api/v2/issues/"+parent+"/state", map[string]any{"state": "done", "reason": reason, "include_children": true}, http.StatusOK)

	read := func(frame relayedFrame) (int64, string, model.IssueEventPayload) {
		t.Helper()
		event := struct {
			ID      int64
			Type    string
			Payload model.IssueEventPayload
		}{}
		if err := json.Unmarshal([]byte(frame.item.Payload), &event); err != nil {
			t.Fatalf("decode the child's event: %v", err)
		}
		return event.ID, event.Type, event.Payload
	}
	moves := map[string]int64{}
	for len(moves) < 2 {
		frame := testwait.Receive(t, "the child's move at the session that may read both issues", allowed.frames)
		id, kind, payload := read(frame)
		if payload.Reason == nil || *payload.Reason != reason || payload.Cause == nil ||
			*payload.Cause != (model.IssueEventCause{Kind: model.IssueEventCauseStatus, Issue: parent}) {
			t.Errorf("%s reached the session that may read both issues without the reason and its issue: %s", kind, frame.msg.Data)
		}
		moves[kind] = id
	}
	for kind, id := range moves {
		testwait.Until(t, "outbox publication of "+kind+" on all subjects", func() (bool, bool) {
			done := publishedEventAt(t, database, id) != nil
			return done, done
		})
	}
	marker, _ := rig.storeEvent(t, markerSubject)
	shown := map[string]int64{}
	for {
		frame := testwait.Receive(t, "one-project frames through the marker", limited.frames)
		if frame.item.EventID == marker.EventID {
			break
		}
		id, kind, payload := read(frame)
		shown[kind] = id
		if payload.Key != child || payload.Status != "done" {
			t.Errorf("%s reached the one-project session without the child's own move: %s", kind, frame.msg.Data)
		}
		if whole := fmt.Sprintf("%v %s", frame.msg.Header, frame.msg.Data); strings.Contains(whole, reason) || strings.Contains(whole, parent) {
			t.Errorf("%s gives the one-project session the reason or its private issue: %s", kind, whole)
		}
	}
	if !maps.Equal(shown, moves) {
		t.Errorf("the one-project session received the events %v, want the same as the other session: %v", shown, moves)
	}
}

const (
	rigUserHeader = identity.UserHeader
	rigAgentToken = "agent-token"
)

var rigClockSteps = []time.Duration{roleHolderReadTimeout}

type dispatchRig struct {
	warm     *listenerDeps
	dispatch http.Handler
	database *dispatchstore.Store
	clock    *clocktest.Fake
}

func relayIntentsBeside(t *testing.T, database *dispatchstore.Store, broker *events.Broker, background dispatchapi.Background) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: database, Broker: broker, Listen: database.Pool.Listener,
			Intents: background.RelayIntent,
		}).Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "Dispatch's relay of delivery intents to stop", stopped)
	})
}

type rigDelivery struct {
	Target    string  `json:"target"`
	Delivery  string  `json:"delivery"`
	SessionID *string `json:"session_id"`
	State     string  `json:"state"`
	Error     *string `json:"error"`
}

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

var messageTry = `
		select d.session_id, d.state, d.error, i.attempt_count, i.last_error, not ` + model.DeliveryClaimFreeRowSQL("d") + `
		from message_deliveries d
		join delivery_intents i on i.post_kind = 'message' and i.post_id = d.message_id and i.attempt = d.attempt
		where d.message_id = $1 and d.attempt = 1`

func settled(try relayTry) bool { return try.attempt.State != "pending" }

func (rig *dispatchRig) awaitTry(t *testing.T, what, query string, done func(relayTry) bool, args ...any) relayTry {
	t.Helper()
	var try relayTry
	testwait.Until(t, what, func() (string, bool) {
		try = relayTry{}
		if err := rig.database.Pool.QueryRow(t.Context(), query, args...).Scan(
			&try.attempt.SessionID, &try.attempt.State, &try.attempt.Error, &try.tries, &try.lastError, &try.claimed,
		); err != nil {
			t.Fatalf("read the first attempt of %v and its delivery intent: %v", args, err)
		}
		if done(try) {
			return try.String(), true
		}
		return try.String() + "; " + rig.step(), false
	})
	return try
}

func (rig *dispatchRig) step() string {
	if rig.clock == nil {
		return "the rig runs on the real clock"
	}
	armed, moved := rig.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		if len(armed) == 0 {
			return time.Time{}, false
		}
		return armed[0], slices.Contains(rigClockSteps, armed[0].Sub(now))
	})
	return fmt.Sprintf("the rig's clock armed %v, moved %t, now at %s", armed, moved, rig.clock.Now())
}

func (rig *dispatchRig) stored(t *testing.T, subject string) []bus.StoredMessage {
	t.Helper()
	stored, err := readStored(testwait.Context(t), rig.warm.client, subject)
	if err != nil {
		t.Fatalf("read what the stream holds on %s: %v", subject, err)
	}
	return stored
}

func (rig *dispatchRig) storedWith(t *testing.T, subject, text string) int {
	t.Helper()
	carrying := 0
	for _, message := range rig.stored(t, subject) {
		if bytes.Contains(message.Data, []byte(text)) {
			carrying++
		}
	}
	return carrying
}

func (rig *dispatchRig) relayedBeforeMarker(t *testing.T, s *rigSession, prefix string) []relayedFrame {
	t.Helper()
	marker := rig.storeMarker(t, s, prefix)
	var frames []relayedFrame
	for {
		frame := testwait.Receive(t, fmt.Sprintf("the marker stored on %s to reach %s's stand-in", marker.Topic, s.id), s.standIn.frames)
		if frame.item.EventID == marker.EventID {
			return frames
		}
		frames = append(frames, frame)
	}
}

func (rig *dispatchRig) storeMarker(t *testing.T, s *rigSession, prefix string) contracts.Envelope {
	t.Helper()
	subject := contracts.LegacyAgentSubject(s.id)
	marker := listenerTestEnvelope(subject, prefix+id.New())
	if _, err := rig.warm.client.JS().Publish(subject, marshalListenerEnvelope(t, marker), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the marker on %s: %v", subject, err)
	}
	return marker
}

func (rig *dispatchRig) asHuman(
	t *testing.T, method, target string, body any,
) *httptest.ResponseRecorder {
	t.Helper()
	return rig.request(t, method, target, body, rigUserHeader, rigHuman)
}

func (rig *dispatchRig) request(
	t *testing.T, method, target string, body any, header, value string,
) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	rig.dispatch.ServeHTTP(recorder, dispatchRequest(t, method, target, body, header, value))
	return recorder
}

func dispatchRequest(t *testing.T, method, target string, body any, header, value string) *http.Request {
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

func (rig *dispatchRig) issueKey(t *testing.T, title string) string {
	t.Helper()
	project := rig.asHuman(t, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	})
	if project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create the project: status=%d body=%s", project.Code, project.Body.String())
	}
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": title,
	})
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

type rigMessage struct {
	ID         string `json:"id"`
	Deliveries []struct {
		SessionID string  `json:"session_id"`
		State     string  `json:"state"`
		Error     *string `json:"error"`
	} `json:"deliveries"`
}

func presentAccountToken(input *dispatchapi.DepsInput, tokenFile string) {
	input.EnvoyAccountTokenFile = tokenFile
}

func dispatchsListener(t *testing.T, d *listenerDeps, routes http.Handler) (http.Handler, string) {
	t.Helper()
	listener, token := listenerForDispatch(t, d, routes)
	return listener, accountTokenFile(t, token)
}

func dispatchMux(
	t *testing.T, database *dispatchstore.Store, envoyURL string, publisher *bus.Client, clk clock.Clock, configure func(*dispatchapi.DepsInput),
) (http.Handler, *events.Broker, dispatchapi.Background) {
	t.Helper()
	tokens, err := auth.ParseSharedAgentTokens(rigAgentToken)
	if err != nil {
		t.Fatalf("parse the shared agent token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	broker := events.NewBroker()
	caller := identity.HeaderIdentity{People: people}
	documents := docs.New(docs.Deps{
		Store:    database,
		Events:   broker,
		Identity: caller,
		Origins:  text.NewOrigins("https://dispatch.example"),
		Settle:   20 * time.Millisecond,
	})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	input := dispatchapi.DepsInput{
		Store:       database,
		Identity:    caller,
		AgentTokens: tokens,
		ServerURL:   "https://dispatch.example",
		EnvoyURL:    envoyURL,
		Docs:        documents,
		Events:      broker,
		Clock:       clk,
	}
	if publisher != nil {
		input.AgentPublisher = publisher
	}
	if configure != nil {
		configure(&input)
	}
	deps, err := dispatchapi.NewDeps(input)
	if err != nil {
		t.Fatalf("new Dispatch API dependencies: %v", err)
	}
	mux := http.NewServeMux()
	background := dispatchapi.Register(mux, t.Context(), deps)
	t.Cleanup(background.Wait)
	return mux, broker, background
}

func TestPublicTaskWakeSubscriptionConcealsThePrivateActor(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	database := migratedDispatchDatabase(t)
	dispatch, broker, background := dispatchMux(t, database, "", nil, nil, nil)
	post := func(path, body string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header.Set(rigUserHeader, rigHuman)
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		dispatch.ServeHTTP(response, request)
		requireStatus(t, response, http.StatusCreated, path)
		return response
	}
	post("/api/v1/projects", `{"key":"ALPHA","name":"Visible source"}`)
	post("/api/v1/projects", `{"key":"PRIV","name":"Taking team"}`)
	opened := post("/api/v1/issues", `{"project":"ALPHA","title":"Public source for a private team","force":true}`)
	var source struct{ Key string }
	if err := json.NewDecoder(opened.Body).Decode(&source); err != nil || source.Key == "" {
		t.Fatalf("read key of the public source: %+v, %v", source, err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set owner = $1, visibility = 'private' where key = 'PRIV'`, rigHuman); err != nil {
		t.Fatal(err)
	}
	rig.makePrivate(t, "PRIV")
	limited := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	allowed := startSessionStandIn(t, rig.url, privOwner, answerDone)
	const kind = "workflow.task.changed"
	topic := contracts.DispatchIssueSubject("ALPHA", source.Key, kind)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "ALPHA"), privIntruder, topic), http.StatusOK, "subscribe to the public issue only")
	requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "ALPHA", "PRIV"), privOwner, topic), http.StatusOK, "subscribe with both projects")
	runOutboxThrough(t, rig.harness, database, broker, rig.harness.client, background.RelayIntent)

	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	private := "PRIV"
	actor := model.Actor{Kind: "session", ID: "legion-daemon:" + private, Project: &private, Proven: true,
		Act: &model.ActorAct{Session: "legion-daemon:" + private, SessionProven: true}}
	event, err := broker.Append(ctx, tx, model.Event{Type: kind, IssueKey: &source.Key, Actor: actor, Payload: report.TaskChanged{Task: "default/work"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, reader := range []struct {
		name    string
		allowed bool
		receive func() string
	}{
		{"approved", true, func() string {
			return testwait.Receive(t, "the approved subscriber receives the original task wake", allowed.frames).item.Payload
		}},
		{"limited", false, func() string {
			return testwait.Receive(t, "the limited subscriber receives the same public task wake", limited.frames).item.Payload
		}},
	} {
		raw := reader.receive()
		var seen struct {
			ID       int64             `json:"id"`
			Type     string            `json:"type"`
			IssueKey string            `json:"issue_key"`
			Project  string            `json:"project"`
			Actor    model.Actor       `json:"actor"`
			Payload  map[string]string `json:"payload"`
		}
		if err := json.Unmarshal([]byte(raw), &seen); err != nil || seen.ID != event.ID || seen.Type != kind || seen.IssueKey != source.Key || seen.Project != "ALPHA" || seen.Payload["task"] != "default/work" {
			t.Fatalf("%s lost the exact visible source wake: %s, %v", reader.name, raw, err)
		}
		if reader.allowed {
			if seen.Actor.ID != actor.ID || seen.Actor.Project == nil || *seen.Actor.Project != private || seen.Actor.Act == nil || seen.Actor.Act.Session != actor.Act.Session {
				t.Errorf("approved subscriber lost the original actor: %s", raw)
			}
		} else if strings.Contains(raw, private) || seen.Actor.Kind != "system" || seen.Actor.ID != "dispatch" {
			t.Errorf("the limited subscriber received the private actor: %s", raw)
		}
	}
}
