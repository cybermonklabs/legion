package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	handoffAgent     = "ses-impl"
	handoffRoleToken = "legion-infra-infra-204-architect"
	handoffArchitect = "ses-arch"
)

func TestTheHandOffGateTakesAWorkflowRolesTokenAndNoControllers(t *testing.T) {
	t.Parallel()
	h := &legionHandoff{}
	for token, want := range map[string]bool{
		handoffRoleToken:          true,
		"":                        true,
		"legion-infra-controller": false,
		"reviewer":                false,
	} {
		if got := h.mayHandOff(legionHandoffTarget{roleToken: token}); got != want {
			t.Errorf("mayHandOff of role token %q = %t, want %t", token, got, want)
		}
	}
}

type handoffRig struct {
	*legionListener
	client   *bus.Client
	sessions *session.SessionRegistry
	agents   *legionagents.Store
	handoff  *legionHandoff
	logs     *lockedBuffer
}

func newHandoffRig(t *testing.T, liveWindow time.Duration) *handoffRig {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	t.Cleanup(client.Close)
	return newHandoffRigWithClient(t, liveWindow, client)
}

func newHandoffRigWithClient(t *testing.T, liveWindow time.Duration, client *bus.Client) *handoffRig {
	t.Helper()
	bustest.Fixture(client.Conn)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	options := []session.SessionRegistryOption{session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t))}
	if liveWindow > 0 {
		options = append(options, session.WithSessionLiveWindow(liveWindow), session.WithSessionGoneHorizon(time.Hour))
	}
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, options...)
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	if err := sessions.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("warm the session cache: %v", err)
	}
	agents, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1), legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	logs := &lockedBuffer{}
	logger := logging.NewWithWriter("handoff-test", logs)
	wrapped := newLegionAgentRegistry(agents)
	handoff := &legionHandoff{client: client, registry: registry, sessions: sessions, agents: wrapped, logger: logger}
	deps := holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions, legionAgents: wrapped, handoff: handoff})
	mux := http.NewServeMux()
	registerV1Routes(mux, deps, "handoff-test", logger)
	return &handoffRig{
		legionListener: &legionListener{deps: deps, mux: mux},
		client:         client, sessions: sessions, agents: agents, handoff: handoff, logs: logs,
	}
}

func (r *handoffRig) register(t *testing.T, sessionID, issue, role, started string) {
	t.Helper()
	r.want(t, http.StatusOK, http.MethodPut, "/v1/legion/agents/sessions/"+sessionID, legionEntry(sessionID, issue, role, started))
}

func (r *handoffRig) beat(t *testing.T, answering bool, at time.Time) {
	t.Helper()
	r.want(t, http.StatusOK, http.MethodPut, "/v1/legion/projects/infra",
		fmt.Sprintf(`{"answering":%t,"updated_at":%q}`, answering, at.UTC().Format("2006-01-02T15:04:05.000Z07:00")))
}

func envelopeFor(topic, dedupeKey, source string) contracts.Envelope {
	return contracts.Envelope{
		EventID: dedupeKey, Source: source, SourceEventID: dedupeKey, Topic: topic,
		DedupeKey: dedupeKey, IssuedAt: time.Now().UnixMilli(),
		PayloadSummary: "can you answer this?", TraceID: dedupeKey,
	}
}

func handoffs(t *testing.T, client *bus.Client, sessionID string) (uint64, []byte) {
	t.Helper()
	return handoffsOf(t, client, "infra", sessionID)
}

func handoffsOf(t *testing.T, client *bus.Client, project, sessionID string) (uint64, []byte) {
	t.Helper()
	subject := listenerwire.LegionHandoffSubject(project, sessionID)
	info, err := client.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("stream info: %v", err)
	}
	count := info.State.Subjects[subject]
	if count == 0 {
		return 0, nil
	}
	last, err := client.JS().GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("read the last hand-off on %s: %v", subject, err)
	}
	return count, last.Data
}

type wireHandoff struct {
	OriginalTopic string          `json:"original_topic"`
	TargetSession string          `json:"target_session"`
	RoleToken     string          `json:"role_token"`
	Project       string          `json:"project"`
	Envelope      json.RawMessage `json:"envelope"`
}

func decodeHandoff(t *testing.T, data []byte) wireHandoff {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var handoff wireHandoff
	if err := decoder.Decode(&handoff); err != nil {
		t.Fatalf("decode hand-off %s: %v", data, err)
	}
	if err := contracts.ValidateWire(handoff.Envelope); err != nil {
		t.Fatalf("the hand-off's envelope is not a wire envelope: %v\n%s", err, handoff.Envelope)
	}
	return handoff
}

// If this test fails because it is brittle, delete it.
func TestLegionProjectRouteStoresTheAnsweringRecord(t *testing.T) {
	t.Parallel()
	rig := newHandoffRig(t, 0)
	body := rig.want(t, http.StatusOK, http.MethodPut, "/v1/legion/projects/infra",
		`{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`)
	if strings.TrimSpace(body) != `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}` {
		t.Fatalf("the route answered %s, want the record as stored", body)
	}
	record, found, err := rig.agents.Project(context.Background(), "infra")
	if err != nil || !found || !record.Answering || record.UpdatedAt != "2026-10-26T04:00:00Z" {
		t.Fatalf("the bucket holds %#v, %t, %v; want the record the route stored", record, found, err)
	}
	for _, tc := range []struct {
		name, method, target, body string
		status                     int
	}{
		{"an upper-case project", http.MethodPut, "/v1/legion/projects/Infra", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`, http.StatusBadRequest},
		{"no project", http.MethodPut, "/v1/legion/projects/", `{"answering":true,"updated_at":"2026-10-26T04:00:00Z"}`, http.StatusBadRequest},
		{"no answering", http.MethodPut, "/v1/legion/projects/infra", `{"updated_at":"2026-10-26T04:00:00Z"}`, http.StatusBadRequest},
		{"a local time", http.MethodPut, "/v1/legion/projects/infra", `{"answering":true,"updated_at":"2026-10-26T04:00:00+01:00"}`, http.StatusBadRequest},
		{"no json", http.MethodPut, "/v1/legion/projects/infra", `nope`, http.StatusBadRequest},
		{"a GET", http.MethodGet, "/v1/legion/projects/infra", ``, http.StatusMethodNotAllowed},
	} {
		rig.want(t, tc.status, tc.method, tc.target, tc.body)
	}
	after, _, err := rig.agents.Project(context.Background(), "infra")
	if err != nil || after != record {
		t.Fatalf("the refusals left %#v, %v; want the first record untouched", after, err)
	}
}

func TestHandOffToLegionHandsAStoppedAgentToItsDaemon(t *testing.T) {
	t.Parallel()
	rig := newHandoffRig(t, 0)
	rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
	rig.register(t, handoffArchitect, "INFRA-204", "architect", "2026-10-26T03:00:00Z")
	rig.beat(t, true, time.Now())

	item := envelopeFor(contracts.LegacyAgentSubject(handoffAgent), "agent."+handoffAgent+".k1", "agent")
	handed, err := rig.handoff.handOffToLegion(context.Background(), legionHandoffTarget{envelope: item, session: handoffAgent})
	if err != nil || handed == nil {
		t.Fatalf("a send to a stopped registered agent = %v, %v; want it handed off", handed, err)
	}
	if handed.TargetSession != handoffAgent || handed.Project != "infra" || handed.RoleToken != "legion-infra-infra-204-implementer" {
		t.Fatalf("handed off %#v, want the agent's own session, project and role token", *handed)
	}
	count, data := handoffs(t, rig.client, handoffAgent)
	if count != 1 {
		t.Fatalf("the stream holds %d hand-offs for %s, want 1", count, handoffAgent)
	}
	wire := decodeHandoff(t, data)
	if wire.OriginalTopic != item.Topic || wire.TargetSession != handoffAgent || wire.Project != "infra" {
		t.Fatalf("the stored hand-off is %#v, want the message's topic and the agent's session", wire)
	}
	if handed.ack.Duplicate {
		t.Fatal("the first hand-off of an envelope answered duplicate; the stream held nothing")
	}
	again, err := rig.handoff.handOffToLegion(context.Background(), legionHandoffTarget{envelope: item, session: handoffAgent})
	if err != nil || again == nil {
		t.Fatalf("the second hand-off of one envelope = %v, %v; want it handed off", again, err)
	}
	if !again.ack.Duplicate {
		t.Fatalf("the second hand-off of one envelope answered %+v, want duplicate: the stream already held it", *again)
	}
	if count, _ := handoffs(t, rig.client, handoffAgent); count != 1 {
		t.Fatalf("the stream holds %d copies of one hand-off, want 1", count)
	}

	role := envelopeFor(contracts.RoleTopicPrefix+handoffRoleToken, "publish.k2", "agent")
	handedRole, err := rig.handoff.handOffToLegion(context.Background(), legionHandoffTarget{envelope: role, roleToken: handoffRoleToken})
	if err != nil || handedRole == nil || handedRole.TargetSession != handoffArchitect || handedRole.ack.Duplicate {
		t.Fatalf("a role publish with no live holder = %v, %v; want it handed to %s, not a duplicate", handedRole, err, handoffArchitect)
	}
	if count, _ := handoffs(t, rig.client, handoffArchitect); count != 1 {
		t.Fatalf("the stream holds %d hand-offs for the architect, want 1", count)
	}
}

func TestARepeatedHandOffIsAnsweredDuplicate(t *testing.T) {
	t.Parallel()
	rig := newHandoffRig(t, 0)
	useDispatchPrincipal(rig.deps, rigDispatchPrincipal)
	rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
	rig.beat(t, true, time.Now())
	send := func(key string) listenerwire.SendResponse {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/v1/messages/send",
			strings.NewReader(fmt.Sprintf(`{"target_session":%q,"source":"dispatch","message":"can you answer this?","idempotency_key":%q}`, handoffAgent, key)))
		recorder := httptest.NewRecorder()
		rig.mux.ServeHTTP(recorder, request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal)))
		var answer listenerwire.SendResponse
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil || answer.Recipient != handoffAgent {
			t.Fatalf("a send to the stopped agent %s under %s = %d %s, want 200 handed off to it", handoffAgent, key, recorder.Code, recorder.Body.String())
		}
		return answer
	}
	if first := send("message-1:steer"); first.Duplicate {
		t.Fatalf("the first send under its key answered %+v, want no duplicate: the stream held nothing", first)
	}
	repeat := send("message-1:steer")
	if !repeat.Duplicate || repeat.EventID == "" {
		t.Fatalf("the repeat under one idempotency key answered %+v, want duplicate, naming the envelope it minted", repeat)
	}
	if count, _ := handoffs(t, rig.client, handoffAgent); count != 1 {
		t.Fatalf("the stream holds %d hand-offs for %s after a send and its repeat, want 1", count, handoffAgent)
	}
	if other := send("message-2:steer"); other.Duplicate {
		t.Fatalf("a send under another key answered %+v, want no duplicate", other)
	}

	d, client := answeredKeptRoleDeps(t)
	withFinishedHandoff(t, d)
	publish := func() listenerwire.PublishResponse {
		t.Helper()
		recorder, _ := publishThrough(d, `{"topic":"`+contracts.RoleTopicPrefix+finishedLegionRole+
			`","source":"agent","source_session":"ses-architect","message":"what did the review find?","idempotency_key":"ask-1"}`)
		var answer listenerwire.PublishResponse
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &answer) != nil || answer.Recipient != finishedRoleSession {
			t.Fatalf("a publish to the finished role %s = %d %s, want 200 handed off to %s",
				finishedLegionRole, recorder.Code, recorder.Body.String(), finishedRoleSession)
		}
		return answer
	}
	if first := publish(); first.Duplicate {
		t.Fatalf("the first publish under its key answered %+v, want no duplicate: the stream held nothing", first)
	}
	if again := publish(); !again.Duplicate || again.EventID == "" {
		t.Fatalf("the publish repeated under one key answered %+v, want duplicate, naming the first hand-off's envelope", again)
	}
	if count, _ := handoffs(t, client, finishedRoleSession); count != 1 {
		t.Fatalf("the stream holds %d hand-offs for %s after a publish and its repeat, want 1", count, finishedRoleSession)
	}
}

type handedRepeatAnswer struct {
	contracts.Envelope
	Recipient string `json:"recipient"`
	Duplicate bool   `json:"duplicate"`
	raw       string
}

func TestARepeatOfAHandOffIsAnsweredWithTheHandOffTheStreamHolds(t *testing.T) {
	t.Parallel()
	const asker, bystander = "ses-asker", "ses-bystander"
	const asked, otherAsked = "can you answer this?", "and what about mine?"
	answerOf := func(t *testing.T, what string, recorder *httptest.ResponseRecorder, recipient string) handedRepeatAnswer {
		t.Helper()
		read := handedRepeatAnswer{raw: strings.TrimSpace(recorder.Body.String())}
		if recorder.Code != http.StatusOK || json.Unmarshal(recorder.Body.Bytes(), &read) != nil || read.Recipient != recipient {
			t.Fatalf("%s = %d %s, want 200 handed off to %s", what, recorder.Code, read.raw, recipient)
		}
		return read
	}
	requireRepeatsAnswered := func(t *testing.T, ask func(sender, message string, keyTaken bool) handedRepeatAnswer, stored func() uint64) {
		t.Helper()
		first := ask(asker, asked, false)
		if first.Duplicate {
			t.Fatalf("control: the first hand-off answered %s, want no duplicate: the stream held nothing", first.raw)
		}
		whole, _ := json.Marshal(first.Envelope)
		own := ask(asker, asked, false)
		if repeated, _ := json.Marshal(own.Envelope); !own.Duplicate || !bytes.Equal(repeated, whole) {
			t.Errorf("case: the sender's own repeat answered %s, want its first hand-off whole, %s, with duplicate", own.raw, whole)
		}
		taken := ask(bystander, otherAsked, true)
		if !taken.Duplicate || taken.EventID != first.EventID || taken.IssuedAt != first.IssuedAt || taken.DedupeKey != first.DedupeKey ||
			taken.Source != "" || taken.SourceSession != "" || taken.SourceEventID != "" || taken.TraceID != "" ||
			taken.PayloadSummary != "" || taken.Sender != nil || strings.Contains(taken.raw, asker) || strings.Contains(taken.raw, asked) {
			t.Errorf("case: another session's repeat that reads the key-taken answer answered %s, want only that the key is taken: event %s, with duplicate, naming nothing of %s's",
				taken.raw, first.EventID, asker)
		}
		minted := ask(bystander, otherAsked, false)
		if !minted.Duplicate || minted.EventID == first.EventID || minted.SourceSession != bystander || minted.PayloadSummary != otherAsked {
			t.Errorf("control: another session's repeat that does not read the key-taken answer answered %s, want the envelope it minted, with duplicate", minted.raw)
		}
		if count := stored(); count != 1 {
			t.Errorf("control: the stream holds %d hand-offs after a hand-off and its three repeats, want 1", count)
		}
	}

	t.Run("send", func(t *testing.T) {
		rig := newHandoffRig(t, 0)
		rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
		rig.beat(t, true, time.Now())
		requireRepeatsAnswered(t, func(sender, message string, keyTaken bool) handedRepeatAnswer {
			t.Helper()
			request := httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(fmt.Sprintf(
				`{"target_session":%q,"source":"agent","source_session":%q,"message":%q,"idempotency_key":"ask-1:steer"}`, handoffAgent, sender, message)))
			if keyTaken {
				readingKeyTaken(request)
			}
			recorder := httptest.NewRecorder()
			rig.mux.ServeHTTP(recorder, request)
			return answerOf(t, "a send from "+sender+" to the stopped agent "+handoffAgent, recorder, handoffAgent)
		}, func() uint64 {
			count, _ := handoffs(t, rig.client, handoffAgent)
			return count
		})
	})
	t.Run("role publish", func(t *testing.T) {
		d, client := answeredKeptRoleDeps(t)
		withFinishedHandoff(t, d)
		requireRepeatsAnswered(t, func(sender, message string, keyTaken bool) handedRepeatAnswer {
			t.Helper()
			request := httptest.NewRequest(http.MethodPost, "/v1/messages/publish", strings.NewReader(fmt.Sprintf(
				`{"topic":%q,"source":"agent","source_session":%q,"message":%q,"idempotency_key":"ask-1"}`, contracts.RoleTopicPrefix+finishedLegionRole, sender, message)))
			request.Header.Set("Content-Type", "application/json")
			if keyTaken {
				readingKeyTaken(request)
			}
			recorder := httptest.NewRecorder()
			publishHandler(d, logging.New("test")).ServeHTTP(recorder, request)
			return answerOf(t, "a publish from "+sender+" to the finished role "+finishedLegionRole, recorder, finishedRoleSession)
		}, func() uint64 {
			count, _ := handoffs(t, client, finishedRoleSession)
			return count
		})
	})
}

func TestHandOffToLegionKeysOnTheLastStatedAnsweringFlag(t *testing.T) {
	t.Parallel()
	rig := newHandoffRig(t, 0)
	rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")

	hand := func(key string) *legionHandedOff {
		t.Helper()
		item := envelopeFor(contracts.LegacyAgentSubject(handoffAgent), "agent."+handoffAgent+"."+key, "agent")
		handed, err := rig.handoff.handOffToLegion(context.Background(), legionHandoffTarget{envelope: item, session: handoffAgent})
		if err != nil {
			t.Fatalf("hand off %s: %v", key, err)
		}
		return handed
	}

	if handed := hand("none"); handed != nil {
		t.Fatalf("a project that stated nothing handed off %#v, want the refusal it had before", *handed)
	}
	rig.beat(t, false, time.Now())
	if handed := hand("false"); handed != nil {
		t.Fatalf("a project that stated answering: false handed off %#v, want today's 404", *handed)
	}
	rig.beat(t, true, time.Now().Add(-24*time.Hour))
	if handed := hand("stale"); handed == nil {
		t.Fatal("a stopped daemon that last stated answering: true did not get the hand-off; 2.12 drops the freshness rule")
	}
	rig.beat(t, true, time.Now().Add(time.Hour))
	if handed := hand("ahead"); handed == nil {
		t.Fatal("a record dated ahead did not get the hand-off; only the flag counts")
	}
	rig.beat(t, false, time.Now())
	if handed := hand("falseagain"); handed != nil {
		t.Fatalf("a project that stated answering: false again handed off %#v", *handed)
	}
}

func (r *handoffRig) askDispatch(t *testing.T, answer func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error)) {
	t.Helper()
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), r.client, answer)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := r.client.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	r.handoff.sessionAccess = bus.NewDispatchSessionAccess(r.client)
	r.handoff.privacy = listenerPrivacyAnswer(t, r.client, bus.PrivacyAnswerRestricted)
	pollPrivacyAnswer(t, r.handoff.privacy)
}

func TestAHandOffHoldsWhatDispatchAnswersForItsAgent(t *testing.T) {
	t.Parallel()
	const another = "ses-another"
	const stored = `{"type":"message.created","payload":{"in_reply_to":"the-parent","reply_body":"what the parent says","body":"as it is stored"}}`
	const parentless = `{"type":"message.created","payload":{"in_reply_to":null,"body":"as it is stored"}}`
	const projected = `{"type":"message.created","payload":{"body":"as the agent may read it"}}`
	rig := newHandoffRig(t, 0)
	rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
	rig.beat(t, true, time.Now())
	answers := map[string]bus.DispatchSessionAccessAnswer{
		"sees-all":      {Allowed: true, SeesAll: true},
		"unchanged":     {Allowed: true},
		"projected":     {Allowed: true, Payload: projected},
		"hidden-parent": {Allowed: true, OmitInReplyTo: true},
		"refused":       {},
	}
	credential := listenerwire.SessionCredential{Projects: []string{"INFRA"}, Broker: true, HeldTo: "INFRA"}
	rig.askDispatch(t, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if request.Session != handoffAgent || request.Credential == nil || !request.Credential.Equal(credential) {
			t.Errorf("the listener asks for %s with %+v, want %s with %+v", request.Session, request.Credential, handoffAgent, credential)
		}
		return answers[request.Item.EventID], nil
	})
	for key, answer := range answers {
		item := envelopeFor(contracts.LegacyAgentSubject(handoffAgent), key, "dispatch")
		item.Payload, item.InReplyTo, item.DedupeKey = stored, "the-parent", contracts.AgentSendDedupeKey(another, key)
		item.MentionDedupeKeys = map[string]string{another: "the-key-of-a-mention"}
		refused := false
		handed, err := rig.handoff.handOffToLegion(testwait.Context(t), legionHandoffTarget{envelope: item, session: handoffAgent, refused: &refused})
		if err != nil || (handed != nil) != answer.Allowed || refused == answer.Allowed {
			t.Errorf("%s: handed over %+v, refused %t, %v; want it handed over: %t", key, handed, refused, err, answer.Allowed)
			continue
		}
		if handed == nil {
			continue
		}
		want := item
		if answer.Payload != "" {
			want.Payload = answer.Payload
		}
		if answer.OmitInReplyTo {
			want.Payload, want.InReplyTo = parentless, ""
		}
		if !answer.SeesAll {
			want.DedupeKey, want.MentionDedupeKeys = contracts.ReceiverDedupeKey(item.DedupeKey, handoffAgent), nil
		}
		if got, want := payloadJSON(t, handed.Envelope), payloadJSON(t, want); got != want {
			t.Errorf("%s: the daemon gets %s, want %s", key, got, want)
		}
	}
}

func TestAHandOffTooLargeToAskAboutFailsBeforeItIsPublished(t *testing.T) {
	t.Parallel()
	const limit = 64 << 10
	_, url := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", limit), []string{"-js"}, true)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newHandoffRigWithClient(t, 0, client)
	rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
	rig.beat(t, true, time.Now())
	asked := make(chan bus.DispatchSessionAccessRequest, 1)
	rig.askDispatch(t, func(_ context.Context, request bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		asked <- request
		return bus.DispatchSessionAccessAnswer{Allowed: true, Settled: true, SeesAll: true}, nil
	})
	retained := 0
	rig.handoff.retain = func(context.Context, string, []byte, string) (bus.StoredAck, error) {
		retained++
		return bus.StoredAck{Sequence: 1}, nil
	}
	for _, row := range []struct {
		name        string
		question    int
		sourceEvent string
		tooLarge    bool
	}{
		{"a question one byte past the server's limit", limit + 1, "42", true},
		{"one past it about an item that names no source event", limit + 1, "", true},
		{"a smaller one (control)", limit - 1024, "42", false},
	} {
		item := envelopeFor(contracts.LegacyAgentSubject(handoffAgent), "dispatch-42", "dispatch")
		item.SourceEventID, item.Role = row.sourceEvent, "a-role"
		withBody := func(body string) contracts.Envelope {
			sized := item
			sized.Payload = payloadJSON(t, map[string]any{"type": "message.created", "payload": map[string]string{"body": body}})
			return sized
		}
		item = withBody(bandText(t, func(body string) int {
			sized := withBody(body)
			return len(payloadJSON(t, bus.DispatchSessionAccessRequest{
				Session: handoffAgent, Credential: &listenerwire.SessionCredential{Projects: []string{"INFRA"}, Broker: true, HeldTo: "INFRA"}, Item: &sized,
			}))
		}, row.question))
		retained = 0
		handed, err := rig.handoff.handOffToLegion(testwait.Context(t), legionHandoffTarget{envelope: item, session: handoffAgent})
		if row.sourceEvent == "" {
			if len(asked) != 0 || !errors.Is(err, errHandoffUnjudged) || handed != nil || retained != 0 {
				t.Errorf("%s: %d questions, handed over %t after %d publishes, %v; want none of them and errHandoffUnjudged", row.name, len(asked), handed != nil, retained, err)
			}
			continue
		}
		if len(asked) != 1 {
			t.Fatalf("%s: the listener asked Dispatch nothing about the item: %v", row.name, err)
		}
		request := <-asked
		if !row.tooLarge {
			if err != nil || handed == nil || retained != 1 || payloadJSON(t, handed.Envelope) != payloadJSON(t, item) {
				t.Errorf("%s: handed over %t after %d publishes, %v; want the whole item published once", row.name, handed != nil, retained, err)
			}
			continue
		}
		want := listenerwire.SessionAccessItem{EventID: "dispatch-42", SourceEventID: "42", Topic: item.Topic, Role: "a-role"}
		if request.Item != nil || request.Named == nil || *request.Named != want {
			t.Errorf("%s: the listener names %+v and sends the item: %t, want %+v alone", row.name, request.Named, request.Item != nil, want)
		}
		if !errors.Is(err, bus.ErrTooLarge) || handed != nil || retained != 0 {
			t.Errorf("%s: handed over %t after %d publishes, %v; want bus.ErrTooLarge and no publish", row.name, handed != nil, retained, err)
		}
	}
}

func TestHandOffToLegionLeavesTheseAsTheyWere(t *testing.T) {
	t.Parallel()
	rig := newHandoffRig(t, time.Nanosecond)
	rig.register(t, handoffAgent, "INFRA-204", "implementer", "2026-10-26T03:00:00Z")
	rig.beat(t, true, time.Now())
	item := func(key string) contracts.Envelope {
		return envelopeFor(contracts.LegacyAgentSubject(handoffAgent), "agent."+handoffAgent+"."+key, "agent")
	}

	for _, tc := range []struct {
		name   string
		target legionHandoffTarget
	}{
		{"a session the registry does not name", legionHandoffTarget{envelope: item("a"), session: "ses-unknown"}},
		{"a session id the registry would not hold", legionHandoffTarget{envelope: item("b"), session: "ses bad/id"}},
		{"a role token that is no Legion role's", legionHandoffTarget{envelope: item("c"), roleToken: "reviewer"}},
		{"a role token no session holds", legionHandoffTarget{envelope: item("d"), roleToken: "legion-infra-infra-999-merger"}},
		{"a source of envoy", legionHandoffTarget{envelope: envelopeFor(contracts.LegacyAgentSubject(handoffAgent), "agent."+handoffAgent+".e", "envoy"), session: handoffAgent}},
		{"a body that opted out", legionHandoffTarget{envelope: item("f"), session: handoffAgent, optedOut: true}},
	} {
		handed, err := rig.handoff.handOffToLegion(context.Background(), tc.target)
		if err != nil || handed != nil {
			t.Errorf("%s = %v, %v; want it answered as before, with nothing handed off", tc.name, handed, err)
		}
	}

	if err := rig.sessions.Put(handoffAgent, session.SessionEntry{
		SelfSubscribed: true, MachineID: "handoff-test", Title: "Legion implementer · INFRA-204",
	}); err != nil {
		t.Fatalf("register %s: %v", handoffAgent, err)
	}
	if _, state := rig.sessions.Lookup(handoffAgent); state != session.Unresponsive {
		t.Fatalf("the session reads %s, want unresponsive: the case below would prove nothing", state)
	}
	handed, err := rig.handoff.handOffToLegion(context.Background(), legionHandoffTarget{envelope: item("g"), session: handoffAgent})
	if err != nil || handed != nil {
		t.Fatalf("an unresponsive session that is not gone = %v, %v; want it answered as before", handed, err)
	}

	kv, err := rig.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	const unreadableSession, unreadableRole = "ses-unreadable", "legion-infra-infra-777-tester"
	for _, key := range []string{"session." + unreadableSession, "role." + unreadableRole + "." + unreadableSession} {
		if _, err := kv.Put(key, []byte(unreadableLegionRecord)); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	const unread = "listener legion hand-off could not read the registry; answering as without one"
	for _, tc := range []struct {
		name   string
		target legionHandoffTarget
		named  map[string]any
		absent string
	}{
		{"a send to a session whose entry does not decode", legionHandoffTarget{envelope: item("h"), session: unreadableSession},
			map[string]any{"session_id": unreadableSession}, "role_token"},
		{"a role-marked send to a role whose key does not decode", legionHandoffTarget{envelope: item("i"), roleToken: unreadableRole},
			map[string]any{"role_token": unreadableRole}, "session_id"},
	} {
		logged := rig.logs.Len()
		if handed, err := rig.handoff.handOffToLegion(context.Background(), tc.target); err != nil || handed != nil {
			t.Errorf("%s = %v, %v; want it answered as before, with nothing handed off", tc.name, handed, err)
			continue
		}
		after := rig.logs.String()[logged:]
		lines := linesIn(after, unread, tc.named)
		if len(lines) != 1 {
			t.Errorf("%s: %d lines say the hand-off could not read the registry and name %v, want one:\n%s", tc.name, len(lines), tc.named, after)
			continue
		}
		if lines[0]["level"] != "WARN" || lines[0]["event_id"] != tc.target.envelope.EventID {
			t.Errorf("%s: the line is %v, want a WARN naming event %s", tc.name, lines[0], tc.target.envelope.EventID)
		}
		if value, named := lines[0][tc.absent]; named {
			t.Errorf("%s: the line names %s %v, which the target does not carry: %v", tc.name, tc.absent, value, lines[0])
		}
	}

	if count, data := handoffs(t, rig.client, handoffAgent); count != 0 {
		t.Fatalf("the stream holds %d hand-offs, want none; the last: %s", count, data)
	}
}

func TestHandOffToLegionHandsARoleOnlyToItsTokensOwnProject(t *testing.T) {
	t.Parallel()
	const stray = "ses-stray"
	rig := newHandoffRig(t, 0)
	rig.beat(t, true, time.Now())
	rig.want(t, http.StatusOK, http.MethodPut, "/v1/legion/projects/other",
		fmt.Sprintf(`{"answering":true,"updated_at":%q}`, time.Now().UTC().Format(time.RFC3339)))
	kv, err := rig.client.JS().KeyValue(bus.LegionAgentBucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	key := "role." + handoffRoleToken + "." + stray
	storeUnder := func(project string) {
		t.Helper()
		entry := strings.Replace(legionEntry(stray, "INFRA-204", "architect", "2026-10-26T03:00:00Z"),
			`"legion_project":"infra"`, `"legion_project":"`+project+`"`, 1)
		if _, err := kv.Put(key, []byte(entry)); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
	}
	storedFor := func(project string) uint64 {
		t.Helper()
		subject := listenerwire.LegionHandoffSubject(project, stray)
		info, err := rig.client.JS().StreamInfo(bus.Stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatalf("stream info: %v", err)
		}
		return info.State.Subjects[subject]
	}
	hand := func(dedupeKey string) (*legionHandedOff, error) {
		t.Helper()
		return rig.handoff.handOffToLegion(context.Background(), legionHandoffTarget{
			envelope: envelopeFor(contracts.RoleTopicPrefix+handoffRoleToken, dedupeKey, "agent"), roleToken: handoffRoleToken,
		})
	}

	const passedOver = "listener legion hand-off passed over a role's newest registry entry that names another project than its role token; answering as without one"
	storeUnder("other")
	if handed, err := hand("publish.other"); err != nil || handed != nil {
		t.Fatalf("case: a role publish whose newest entry under %s names the project other = %v, %v; want nothing handed off", key, handed, err)
	}
	for _, project := range []string{"other", "infra"} {
		if count := storedFor(project); count != 0 {
			t.Fatalf("case: the stream holds %d hand-offs for %s on project %s's subject, want none", count, stray, project)
		}
	}
	lines := linesIn(rig.logs.String(), passedOver, nil)
	if len(lines) != 1 {
		t.Fatalf("case: %d lines say the hand-off passed over the entry under %s, want one:\n%s", len(lines), key, rig.logs.String())
	}
	want := map[string]any{
		"level":         "WARN",
		"role_token":    handoffRoleToken,
		"session_id":    stray,
		"token_project": "infra",
		"entry_project": "other",
		"topic":         contracts.RoleTopicPrefix + handoffRoleToken,
		"event_id":      "publish.other",
	}
	for field, value := range lines[0] {
		switch field {
		case "time", "msg", "machine_id", "ts":
			continue
		}
		if wanted, named := want[field]; !named || value != wanted {
			t.Errorf("case: the line's %s is %v, want %v, and no field of the entry but its role token, session and project: %v", field, value, wanted, lines[0])
		}
	}
	for field, value := range want {
		if _, logged := lines[0][field]; !logged {
			t.Errorf("case: the line carries no %s, want %v: %v", field, value, lines[0])
		}
	}

	logged := rig.logs.Len()
	storeUnder("infra")
	handed, err := hand("publish.infra")
	if err != nil || handed == nil || handed.TargetSession != stray || handed.Project != "infra" {
		t.Fatalf("control: a role publish whose newest entry under %s names the project infra = %v, %v; want it handed to %s on infra", key, handed, err, stray)
	}
	if count := storedFor("infra"); count != 1 {
		t.Fatalf("control: the stream holds %d hand-offs for %s on infra's subject, want 1", count, stray)
	}
	if after := rig.logs.String()[logged:]; len(linesIn(after, passedOver, nil)) != 0 {
		t.Fatalf("control: an entry that names the token's own project logged that the hand-off passed it over:\n%s", after)
	}
}

func TestAnInterestPathMissForASessionTheLegionRegistryDoesNotHoldIsGivenUpAsWithoutTheHandoff(t *testing.T) {
	t.Parallel()
	harness := unplaceableHarness(t)
	ctx := testwait.Context(t)
	const sessionID = "ses-not-a-legion-agent"

	agents, err := legionagents.Open(t.Context(), harness.client.Conn, append(handoffRegistryOptions(t), legionagents.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	if _, err := agents.PutProject(ctx, "infra", legionagents.Project{
		Answering: true, UpdatedAt: time.Now().UTC().Format("2006-01-02T15:04:05Z"),
	}); err != nil {
		t.Fatalf("state that the project answers: %v", err)
	}

	cfg := harness.config
	cfg.handoff = &legionHandoff{
		client: cfg.client, registry: cfg.registry, sessions: cfg.sessions,
		agents: newLegionAgentRegistry(agents), logger: logging.NewWithWriter("test", harness.logs),
		clock: heldToTheGiveUp(t),
	}
	cfg.handoffGiveUpClock = heldToTheGiveUp(t)
	wakes := subscribeWakes(t, harness.client.Conn)
	handler := durableTestHandler(t, cfg)

	if _, err := harness.registry.Upsert(store.Interest{
		SessionID: sessionID, MachineID: cfg.machineID, Dir: "/legion/workspaces/infra-204",
	}, nil); err != nil {
		t.Fatalf("record the interest row the stopped session left: %v", err)
	}

	item := envelopeFor(contracts.AgentTopicPrefix+sessionID, "dispatch-17", "dispatch")
	probe, err := harness.client.Conn.SubscribeSync("notifications.envoy.exceptions." + item.Topic)
	if err != nil {
		t.Fatalf("subscribe the exception probe: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })

	handler(&nats.Msg{Data: marshalListenerEnvelope(t, item)})

	requireNoException(t, unplaceableDeliveryRun{harness: harness, item: item, exceptions: probe})
	if records := deliveryRecords(t, harness.logs.String(), "listener agent wake reported"); len(records) != 1 || records[0].SessionID != sessionID || records[0].EventID != item.EventID {
		t.Fatalf("%d lines report the wake, want one naming %s and event %s:\n%s", len(records), sessionID, item.EventID, harness.logs.String())
	}
	if got := counterValue(t, metricsBody(t, harness), deliveredSeries("failed")); got != -1 {
		t.Fatalf("%s = %d, want no series at all: a session with no record is woken, never failed, whatever its interest row names:\n%s", deliveredSeries("failed"), got, harness.logs.String())
	}
	awaitWake(t, wakes, wakeKindAgent, sessionID)
	requireNoWake(t, newWakeReporter(t.Context(), harness.client), wakes, wakeKindAgent, sessionID)
	if count, data := handoffs(t, harness.client, sessionID); count != 0 {
		t.Fatalf("the stream holds %d hand-offs for %s, want none: the registry names no such agent; the last: %s", count, sessionID, data)
	}
}

func handoffRegistryOptions(t testing.TB) []legionagents.Option {
	return []legionagents.Option{legionagents.WithScanClock(heldToTheGiveUp(t)), legionagents.WithOpenWait(untilGiveUp(t)), legionagents.WithReadWait(untilGiveUp(t))}
}

func untilGiveUp(t testing.TB) time.Duration {
	t.Helper()
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return time.Duration(1 << 60)
	}
	left := end.Sub(testwait.Now())
	if left <= 0 {
		t.Fatalf("the test's give-up (%s) has already passed: no request wait left", end.Format(time.RFC3339Nano))
	}
	return left
}

func answeredRequests(t testing.TB) bus.ConnectOption {
	return bus.WithRequestWait(untilGiveUp(t))
}

func answeredPublishes(t testing.TB) bus.ConnectOption {
	return bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t))
}

func startGuardAtGiveUp(t testing.TB) bus.ConnectOption {
	return bus.WithStartHangGuard(untilGiveUp(t))
}

func answeredSessionStores(t *testing.T) (*store.Registry, *session.SessionRegistry) {
	t.Helper()
	client := setupPublishTestClient(t, startGuardAtGiveUp(t))
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1), store.WithRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	waitForRegistry(t, registry)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	waitForSessions(t, sessions)
	return registry, sessions
}

func answeredKeptRoleDeps(t *testing.T) (*listenerDeps, *bus.Client) {
	t.Helper()
	client := setupPublishTestClient(t, startGuardAtGiveUp(t))
	registry, sessions := answeredSessionStores(t)
	deps := holdRouteBounds(withPublishRoute(t, &listenerDeps{client: client, registry: registry, sessions: sessions}))
	holdDeliveryBounds(deps.delivery)
	return deps, client
}

func subscribeWakes(t *testing.T, conn *nats.Conn) *nats.Subscription {
	t.Helper()
	wakes, err := conn.SubscribeSync(bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", bus.LegionWakeTopic, err)
	}
	t.Cleanup(func() { _ = wakes.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the wake subscription: %v", err)
	}
	return wakes
}

func TestIsLegionHandoffSubjectNamesTheHandOffSubjectAlone(t *testing.T) {
	t.Parallel()
	for subject, want := range map[string]bool{
		"notifications.legion.infra.agents.ses-impl":             true,
		listenerwire.LegionHandoffSubject("infra", handoffAgent): true,
		"notifications.legion.infra.agents":                      false,
		"notifications.legion.infra.agents.":                     false,
		"notifications.legion.infra.agents.a.b":                  false,
		"notifications.legion..agents.ses-impl":                  false,
		"notifications.legion.wake":                              false,
		"notifications.agent.ses-impl":                           false,
		"notifications.role.legion-infra-infra-204-tester":       false,
	} {
		if got := isLegionHandoffSubject(subject); got != want {
			t.Errorf("isLegionHandoffSubject(%q) = %t, want %t", subject, got, want)
		}
	}
}
