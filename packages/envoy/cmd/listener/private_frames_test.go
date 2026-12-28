package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	privEvent  = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	infraEvent = "notifications.dispatch.issue.INFRA.INFRA-1.comment.created"
	issueWild  = "notifications.dispatch.issue.>"
)

func TestAStoredWildcardHandsNoFrameOfAProjectMadePrivate(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		private  bool
		register func(rig *privateRig) *httptest.ResponseRecorder
		withheld bool
	}{
		{"private", true, func(rig *privateRig) *httptest.ResponseRecorder {
			return rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, issueWild)
		}, true},
		{"public (control)", false, func(rig *privateRig) *httptest.ResponseRecorder {
			return rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, issueWild)
		}, false},
		{"a token naming the project (control)", true, func(rig *privateRig) *httptest.ResponseRecorder {
			return rig.subscribe(t, rig.personToken(privIntruder, "INFRA", "PRIV"), privIntruder, issueWild)
		}, false},
		{"the shared bearer (control)", true, func(rig *privateRig) *httptest.ResponseRecorder {
			return rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(privIntruder, "epoch-1", issueWild))
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			standIn := startSessionStandIn(t, rig.url, privIntruder, answerDone)
			requireStatus(t, row.register(rig), http.StatusOK, "the session's registration of "+issueWild)
			if row.private {
				rig.makePrivate(t, "PRIV")
			}
			priv, _ := rig.storeEvent(t, privEvent)
			marker, _ := rig.storeEvent(t, infraEvent)
			if row.withheld {
				standIn.noneBefore(t, marker)
				if got := rig.withheld(t, withheldPrivateProject); got != 1 {
					t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d, want 1", withheldPrivateProject, got)
				}
				requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(withheldPrivateProject): 1, refusalSeries(metrics.Other): 0})
				return
			}
			frames := receiveFrames(t, standIn, 2)
			if frames[0].item.EventID != priv.EventID || frames[1].item.EventID != marker.EventID {
				t.Errorf("the session received %s then %s, want PRIV's event %s then INFRA's %s",
					frames[0].item.EventID, frames[1].item.EventID, priv.EventID, marker.EventID)
			}
		})
	}
}

func TestThePrivateFrameVerdict(t *testing.T) {
	t.Parallel()
	known := newPrivateProjects(nil, nil)
	known.view.Store(&privateProjectsView{projects: []string{"PRIV"}, readAt: known.now(), known: true})
	blind := newPrivateProjects(nil, nil)
	public := newPrivateProjects(nil, nil)
	public.view.Store(&privateProjectsView{readAt: public.now(), known: true})
	rig := newPrivateRig(t)
	for id, entry := range map[string]session.SessionEntry{
		"ses_infra":   {MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true},
		"ses_earlier": {MachineID: "test-machine", Projects: []string{"INFRA"}},
		"ses_service": {MachineID: "test-machine", Projects: []string{}},
	} {
		if err := rig.deps.sessions.Put(id, entry); err != nil {
			t.Fatal(err)
		}
	}
	relays := func(copied *privateProjects) *sessionRelays {
		return &sessionRelays{sessions: rig.deps.sessions, private: copied}
	}
	resultSubject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "result.recorded")
	recordedOn := func(issue string) []byte {
		return routed(t, issueEvent("INFRA", "result.recorded", map[string]string{"issue": issue}), resultSubject, "")
	}
	undeliveredSubject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", model.RoleUndeliveredEventType)
	undelivered := func(projects ...string) []byte {
		return routed(t, issueEvent("INFRA", model.RoleUndeliveredEventType, model.RoleUndeliveredEventPayload{EventID: 7, EventProjects: projects}), undeliveredSubject, "")
	}
	for _, row := range []struct {
		name    string
		copied  *privateProjects
		session string
		subject string
		data    []byte
		want    frameAction
	}{
		{"a broker session, PRIV private", known, "ses_infra", privEvent, nil, frameDrop},
		{"an earlier build's entry naming INFRA, PRIV private", known, "ses_earlier", privEvent, nil, frameDrop},
		{"a broker session, its own project", known, "ses_infra", infraEvent, nil, framePass},
		{"a broker session, a public project", known, "ses_infra", "notifications.dispatch.issue.PUB.PUB-1.comment.created", nil, framePass},
		{"a broker session, its own agent subject", known, "ses_infra", "notifications.agent.PRIV.ses_infra", []byte(`{"topic":"notifications.agent.PRIV.ses_infra"}`), framePass},
		{"a broker session, a subject of no project", known, "ses_infra", "notifications.github.acme.widgets.pr", nil, framePass},
		{"a broker session, a result that an issue of PRIV recorded", known, "ses_infra", resultSubject, recordedOn("PRIV-1"), frameDrop},
		{"a broker session, a result that its own project recorded", known, "ses_infra", resultSubject, recordedOn("INFRA-2"), framePass},
		{"a broker session, a notice of an event of PRIV", known, "ses_infra", undeliveredSubject, undelivered("INFRA", "PRIV"), frameDrop},
		{"a broker session, a notice of an event of its own project", known, "ses_infra", undeliveredSubject, undelivered("INFRA"), framePass},
		{"a broker session, a notice of an event of a public project", known, "ses_infra", undeliveredSubject, undelivered("INFRA", "PUB"), framePass},
		{"a broker session, a notice of an event under another condition", known, "ses_infra", undeliveredSubject, undelivered("", "INFRA"), frameDrop},
		{"a broker session, a notice that names no projects", known, "ses_infra", undeliveredSubject, undelivered(), frameDrop},
		{"a broker session, a notice that names no projects, nothing private", public, "ses_infra", undeliveredSubject, undelivered(), framePass},
		{"a broker session, a notice that names no projects, no list", blind, "ses_infra", undeliveredSubject, undelivered(), frameGiveBack},
		{"a service session, a notice of an event of PRIV", known, "ses_service", undeliveredSubject, undelivered("INFRA", "PRIV"), framePass},
		{"a service session, PRIV private", known, "ses_service", privEvent, nil, framePass},
		{"no entry, PRIV private", known, "ses_unadmitted", privEvent, nil, frameGiveBack},
		{"no entry, a public project", known, "ses_unadmitted", infraEvent, nil, framePass},
		{"a broker session, no list", blind, "ses_infra", privEvent, nil, frameGiveBack},
		{"a broker session, no list, its own project", blind, "ses_infra", infraEvent, nil, framePass},
		{"no entry, no list", blind, "ses_unadmitted", infraEvent, nil, frameGiveBack},
		{"no copy at all", nil, "ses_infra", privEvent, nil, framePass},
	} {
		got := relays(row.copied).privateWithholds(row.session, bus.SessionMessage{Subject: row.subject, Data: row.data})
		if got.action != row.want {
			t.Errorf("%s: action %d (%q), want %d", row.name, got.action, got.reason, row.want)
		}
	}

	private := func(copied *privateProjects, session string) func(string, []byte) frameVerdict {
		return func(subject string, data []byte) frameVerdict {
			return relays(copied).privateWithholds(session, bus.SessionMessage{Subject: subject, Data: data})
		}
	}
	edge := func(subject string, data []byte) frameVerdict {
		return edgeFrameVerdict(nil, payloadSession, []string{"INFRA"}, subject, data)
	}
	sources := []contracts.DispatchCheckResultSource{{Project: "INFRA", Role: "tester"}, {Project: "PRIV", Role: "reviewer"}}
	const whole, seen, none = "[tester reviewer] [r-seen r-hidden]", "[tester] [r-seen]", "[] []"
	for _, row := range []struct {
		name    string
		judge   func(string, []byte) frameVerdict
		sources []contracts.DispatchCheckResultSource
		want    string
	}{
		{"a broker session, a state that a result of PRIV decides", private(known, "ses_infra"), sources, seen},
		{"a broker session, a state that does not say where its results were recorded", private(known, "ses_infra"), nil, none},
		{"a broker session, nothing private", private(public, "ses_infra"), nil, whole},
		{"a service session", private(known, "ses_service"), nil, whole},
		{"an edge session of INFRA, a state that a result of PRIV decides", edge, sources, seen},
		{"an edge session of INFRA, a state that does not say where its results were recorded", edge, nil, whole},
	} {
		subject, state := contracts.DispatchIssueSubject("INFRA", "INFRA-1", model.CheckStateChangedEventType), model.PassStandsYes
		data := routed(t, issueEvent("INFRA", model.CheckStateChangedEventType, model.CheckStateChangedEventPayload{
			Issue: "INFRA-1", State: &state, Roles: []string{"tester", "reviewer"}, Results: []string{"r-seen", "r-hidden"}, ResultSources: row.sources,
		}), subject, "")
		verdict := row.judge(subject, data)
		if verdict.action != framePass {
			t.Errorf("%s: action %d (%q), want the frame", row.name, verdict.action, verdict.reason)
			continue
		}
		event, _, err := dispatchFrameEvent(verdict.data(data))
		if err != nil {
			t.Fatal(err)
		}
		var shown model.CheckStateChangedEventPayload
		if err := json.Unmarshal(event["payload"], &shown); err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(shown.Roles, shown.Results); got != row.want || shown.State == nil || *shown.State != state || shown.ResultSources != nil {
			t.Errorf("%s: the frame shows %s, want the state %s with %s alone", row.name, event["payload"], state, row.want)
		}
	}
}

func TestPrivateProjectFramesOnAnAgentSubjectAreWithheld(t *testing.T) {
	t.Parallel()
	private := newPrivateProjects(nil, nil)
	private.view.Store(&privateProjectsView{projects: []string{"PRIV"}, readAt: private.now(), known: true})
	rig := newPrivateRig(t)
	for id, entry := range map[string]session.SessionEntry{
		payloadSession: {MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true},
		"ses_service":  {MachineID: "test-machine", Projects: []string{}},
	} {
		if err := rig.deps.sessions.Put(id, entry); err != nil {
			t.Fatal(err)
		}
	}
	m := &sessionRelays{sessions: rig.deps.sessions, private: private}
	own := contracts.LegacyAgentSubject(payloadSession)
	freeLane := contracts.RoleTopicPrefix + "lead-reviewer"
	person := sent(t, apiEvent("", "message.created", message("", "Look at the build.", "session:"+payloadSession)),
		map[string]any{"attempt": 1, "mode": "steer"}, "m-1:steer", "")
	for _, row := range []struct {
		name    string
		subject string
		data    []byte
		want    frameAction
	}{
		{"role forward", own, []byte(`{"topic":"notifications.role.PRIV.lead-reviewer"}`), frameDrop},
		{"role-marked send", own, []byte(`{"topic":"` + own + `","role":"legion-priv-priv-1-tester"}`), frameDrop},
		{"a lane forward marked with PRIV's role", own, []byte(`{"topic":"` + freeLane + `","role":"legion-priv-priv-1-tester"}`), frameDrop},
		{"forwarded issue", own, []byte(`{"topic":"notifications.dispatch.issue.PRIV.PRIV-1.comment.created"}`), frameDrop},
		{"Dispatch issue", own, routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "private")), own, ""), frameDrop},
		{"Dispatch issue on a lane naming no project", freeLane, routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "private")), freeLane, ""), frameDrop},
		{"public Dispatch issue", own, routed(t, issueEvent("PUB", "comment.created", comment("PUB-1", "public")), own, ""), framePass},
		{"the token's role", own, []byte(`{"topic":"notifications.role.INFRA.lead-reviewer"}`), framePass},
		{"a person's message in its own conversation", own, person, framePass},
		{"a direct send", own, []byte(`{"topic":"` + own + `","source":"agent","payload":"{\"project\":\"PRIV\"}"}`), framePass},
	} {
		t.Run(row.name, func(t *testing.T) {
			msg := bus.SessionMessage{Subject: row.subject, Data: row.data}
			if verdict := m.privateWithholds(payloadSession, msg); verdict.action != row.want {
				t.Errorf("the frame: action %v, want %v", verdict.action, row.want)
			}
			if verdict := m.privateWithholds("ses_service", msg); verdict.action != framePass {
				t.Errorf("service control: action %v, want a pass", verdict.action)
			}
		})
	}
}

func TestARoleClaimedWhileItsProjectWasPublicHandsNothingOnceItIsPrivate(t *testing.T) {
	t.Parallel()
	own := contracts.LegacyAgentSubject(payloadSession)
	for _, row := range []struct {
		name     string
		private  bool
		withheld bool
		token    func(*privateRig) string
	}{
		{"private", true, true, func(rig *privateRig) string { return rig.namedToken(payloadSession, "INFRA") }},
		{"public (control)", false, false, func(rig *privateRig) string { return rig.namedToken(payloadSession, "INFRA") }},
		{"a token naming the project (control)", true, false, func(rig *privateRig) string { return rig.personToken(payloadSession, "INFRA", "PRIV") }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			standIn := startSessionStandIn(t, rig.url, payloadSession, answerDone)
			token := row.token(rig)
			requireStatus(t, rig.subscribe(t, token, payloadSession, infraEvent), http.StatusOK, "the session's registration")
			requireStatus(t, rig.claimAs(t, token, payloadSession, privRole), http.StatusOK, "the session's claim of PRIV's role while PRIV is public")
			requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner), http.StatusOK, "the publisher's registration")
			if row.private {
				rig.makePrivate(t, "PRIV")
			}
			notice := rig.callShared(t, http.MethodPost, "/v1/messages/publish", fmt.Sprintf(
				`{"topic":%q,"message":"for PRIV's architect","source":"agent","source_session":%q}`, contracts.RoleSubject("PRIV", privRole), privOwner))
			requireStatus(t, notice, http.StatusOK, "the role notice published to PRIV's lane")
			var published listenerwire.PublishResponse
			if err := json.Unmarshal(notice.Body.Bytes(), &published); err != nil {
				t.Fatalf("decode the publish answer %s: %v", notice.Body.String(), err)
			}
			stored := func(data []byte) string {
				t.Helper()
				var item contracts.Envelope
				if err := json.Unmarshal(data, &item); err != nil {
					t.Fatal(err)
				}
				if _, err := rig.harness.client.JS().Publish(own, data); err != nil {
					t.Fatalf("store %s on %s: %v", item.EventID, own, err)
				}
				return item.EventID
			}
			dispatched := stored(routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "private")), own, ""))
			person := stored(sent(t, apiEvent("", "message.created", message("", "Look at the build.", "session:"+payloadSession)),
				map[string]any{"attempt": 1, "mode": "steer"}, "m-1:steer", ""))
			marker, _ := rig.storeEvent(t, infraEvent)
			want := []string{published.EventID, dispatched, person, marker.EventID}
			if row.withheld {
				want = []string{person, marker.EventID}
			}
			var got []string
			for _, frame := range receiveFrames(t, standIn, len(want)) {
				got = append(got, frame.item.EventID)
			}
			slices.Sort(got)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("the session received %v, want %v", got, want)
			}
			if !row.withheld {
				return
			}
			testwait.Eventually(t, "the relay to count PRIV's two frames withheld", func() bool {
				return rig.withheld(t, withheldPrivateProject) == 2
			})
			after, _ := rig.storeEvent(t, infraEvent)
			standIn.noneBefore(t, after)
		})
	}
}

func consumerInfo(t *testing.T, rig *privateRig, sessionID string) *natsgo.ConsumerInfo {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no session consumer name for %s", sessionID)
	}
	info, err := rig.harness.client.JS().ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatalf("read the session consumer of %s: %v", sessionID, err)
	}
	return info
}

func TestAGivenBackFrameWaitsAndADroppedFrameIsNotDeliveredLater(t *testing.T) {
	t.Parallel()
	var offset atomic.Int64
	rig := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond,
		now: func() time.Time { return time.Now().Add(time.Duration(offset.Load())) }})
	standIn := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, issueWild), http.StatusOK, "the INFRA session's registration of every issue's events")

	offset.Store(int64(privateProjectsStale + time.Minute))
	waiting, waitingSeq := rig.storeEvent(t, privEvent)
	marker, markerSeq := rig.storeEvent(t, infraEvent)
	standIn.noneBefore(t, marker)
	testwait.Until(t, "the consumer to hold PRIV's frame unacknowledged below INFRA's acknowledged one", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, rig, privIntruder)
		return info, info.AckFloor.Stream < waitingSeq && info.NumAckPending >= 1 && info.Delivered.Stream >= markerSeq
	})
	if got := rig.withheld(t, withheldPrivateProject); got != -1 {
		t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d with a frame given back, want no series", withheldPrivateProject, got)
	}
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 0})
	offset.Store(0)
	if frames := receiveFrames(t, standIn, 1); frames[0].item.EventID != waiting.EventID {
		t.Errorf("once the list answers, the session received %s, want the frame given back %s", frames[0].item.EventID, waiting.EventID)
	}

	rig.makePrivate(t, "PRIV")
	_, droppedSeq := rig.storeEvent(t, privEvent)
	second, _ := rig.storeEvent(t, infraEvent)
	standIn.noneBefore(t, second)
	if got := rig.withheld(t, withheldPrivateProject); got != 1 {
		t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d, want 1", withheldPrivateProject, got)
	}
	requireCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(withheldPrivateProject): 1})
	testwait.Until(t, "the consumer's acknowledgement floor to pass the dropped frame", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, rig, privIntruder)
		return info, info.AckFloor.Stream > droppedSeq
	})
	rig.makePublic(t, "PRIV")
	third, _ := rig.storeEvent(t, infraEvent)
	standIn.noneBefore(t, third)
}

func TestAMisroutedPrivateRoleFrameIsKeptForItsCurrentHolder(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	intruder := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	owner := startSessionStandIn(t, rig.url, privOwner, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, infraEvent), http.StatusOK, "the INFRA registration")
	requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner), http.StatusOK, "the PRIV registration")
	requireStatus(t, rig.claimAs(t, rig.namedToken(privOwner, "PRIV"), privOwner, privRole), http.StatusOK, "the private role's current holder")
	rig.makePrivate(t, "PRIV")
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+privRole, "private-misrouted-role")
	if _, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(privIntruder), marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	marker, _ := rig.storeEvent(t, infraEvent)
	intruder.noneBefore(t, marker)
	frames := receiveFrames(t, owner, 1)
	if frames[0].item.EventID != item.EventID {
		t.Errorf("the private role's holder received %s, want %s", frames[0].item.EventID, item.EventID)
	}
}

func TestThePrivateRoleFrameGateRunsAfterTheClaimRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	token := rig.namedToken(privIntruder, "INFRA")
	standIn := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, "the registration")
	requireStatus(t, rig.claimAs(t, token, privIntruder, privRole), http.StatusOK, "the public role's claim")
	reached, release := make(chan struct{}, 1), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	t.Cleanup(letGo)
	setTakeoverFaults(t, rig.harness.config, takeoverFaultSet{
		relayClaimRead: func(string) error {
			select {
			case reached <- struct{}{}:
			default:
			}
			<-release
			return nil
		},
	})
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+privRole, "private-during-claim-read")
	if _, err := rig.harness.client.JS().Publish(contracts.LegacyAgentSubject(privIntruder), marshalListenerEnvelope(t, item)); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the relay's role-claim read", reached)
	rig.makePrivate(t, "PRIV")
	letGo()
	marker, _ := rig.storeEvent(t, infraEvent)
	standIn.noneBefore(t, marker)
	if got := rig.withheld(t, withheldPrivateProject); got != 1 {
		t.Errorf("withheld private frames = %d, want 1", got)
	}
}

func TestPrivateRelayUsesRegistrationFromAnotherReplica(t *testing.T) {
	t.Parallel()
	const service = "ses_remote_service"
	rig := newPrivateRig(t)
	intruder := rig.namedToken(privIntruder, "INFRA")
	requireStatus(t, rig.subscribe(t, intruder, privIntruder), http.StatusOK, "broker registration")
	requireStatus(t, rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(service, "epoch-1")), http.StatusOK, "service registration")
	rig.makePrivate(t, "PRIV")
	other := &sessionRelays{sessions: rig.deps.sessions, delivery: &sessionDelivery{}, private: rig.private}
	message := bus.SessionMessage{Subject: privEvent}
	if got := other.privateWithholds(privIntruder, message); got.action != frameDrop {
		t.Errorf("broker registration from another replica: action %v, want drop", got.action)
	}
	if got := other.privateWithholds(service, message); got.action != framePass {
		t.Errorf("service registration from another replica: action %v, want pass", got.action)
	}
}
