package main

// private_frames_test.go holds the relay's half of the private rule (private_frames.go): on a
// shared listener's rig (newPrivateRig), a session that stored a wildcard reaching PRIV's issue
// events while PRIV was public receives none of them from the moment PRIV is private, and the
// controls beside it receive the same event.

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
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	privEvent  = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	infraEvent = "notifications.dispatch.issue.INFRA.INFRA-1.comment.created"
	issueWild  = "notifications.dispatch.issue.>"
)

// A session registers the wildcard of every issue's events while PRIV is public. PRIV is then made
// private before the session's next registration. With a token naming only INFRA, PRIV's event does
// not reach the session, counted once, and INFRA's after it does. The controls receive PRIV's event:
// PRIV left public, a token naming PRIV, and a session registered on the shared bearer.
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

// The verdict itself, for each registration entry and each state of the copy: a frame of PRIV to a
// session whose entry says a broker token naming only INFRA registered it is dropped while the
// copy reads PRIV private, and given back while the copy cannot be acted on; so is one to a session
// whose entry an earlier build wrote, which names INFRA and carries no broker-token mark. A session
// registered with no broker token, and a frame of the token's own project, of a public project or
// of no project, pass. A session the cache holds no entry of has a frame of PRIV given back, and
// every frame of a project while the copy cannot be acted on.
func TestThePrivateFrameVerdict(t *testing.T) {
	t.Parallel()
	known := newPrivateProjects(nil, nil)
	known.view.Store(&privateProjectsView{projects: []string{"PRIV"}, readAt: known.now(), known: true})
	blind := newPrivateProjects(nil, nil)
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
}

// A frame on the session's own agent subject is judged by what its envelope carries, as the
// edge's frame rule reads it: a role forward by its lane's project, a role-marked send by its
// role's, a forwarded topic by its topic's, a Dispatch frame by its event's project, on the
// session's subject or on a role lane whose name holds no project. A frame of PRIV is dropped for
// a token naming only INFRA; the token's own role, a public project's event, a person's message in
// the session's own conversation and a session's send, which name no private project, pass; and a
// session registered with no broker token is handed every one of them. On the session's own
// Dispatch form the form's project counts too, and a person's message passes there as on its agent
// subject.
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
		{"Dispatch issue on the session's Dispatch form of PRIV", "notifications.dispatch.agent.PRIV." + payloadSession,
			routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "private")), contracts.AgentSubject("PRIV", payloadSession), ""), frameDrop},
		{"a person's message on the session's Dispatch form", "notifications.dispatch.agent._." + payloadSession, person, framePass},
		{"a person's message on the session's Dispatch form, its topic the session's agent subject of no project", "notifications.dispatch.agent._." + payloadSession,
			withTopic(t, person, contracts.AgentSubject(contracts.NoProject, payloadSession)), framePass},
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

// A session whose token names only INFRA claims PRIV's role while PRIV is public and stays
// registered as PRIV becomes private, with no registration after. A role notice published to PRIV's
// lane, which the role forwarder hands to the holder's own agent subject, and Dispatch's event of a
// PRIV issue routed to that subject are dropped and counted, and nothing of them reaches the
// session before a marker: what it receives is a person's message in its own conversation, which
// names no project, and an INFRA event. The controls receive all four: PRIV left public, and a
// token naming PRIV.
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

// consumerInfo is the server's state of sessionID's session consumer.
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

// A frame the relay cannot judge yet is given back, not dropped: while the copy holds no list it
// may act on, a frame of PRIV to a session whose token names only INFRA is left unacknowledged
// and uncounted while an INFRA event after it is delivered and acknowledged, and it reaches the
// session once the list answers with PRIV public. A frame the relay dropped is acknowledged: once
// PRIV is private a frame of PRIV is counted and the consumer's acknowledgement floor passes it,
// and when PRIV is public again it is not delivered, the session's next frame being a marker
// stored after the switch.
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
	testwait.Until(t, "the consumer's acknowledgement floor to pass the dropped frame", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, rig, privIntruder)
		return info, info.AckFloor.Stream > droppedSeq
	})
	rig.makePublic(t, "PRIV")
	third, _ := rig.storeEvent(t, infraEvent)
	standIn.noneBefore(t, third)
}

// A misrouted role message of PRIV's role - stored on the agent subject of a session whose token
// names only INFRA while PRIV's own session holds the role, or on that session's Dispatch form of
// PRIV, as Dispatch's keep-again forward of a role copy is - is moved to the holder rather than
// dropped: on a listener that holds private projects, the relay reads the role's claim before it
// judges a frame on an agent subject or on the session's own form (judgeFrame). The INFRA session
// receives nothing of it before a marker, and PRIV's holder receives it.
func TestAMisroutedPrivateRoleFrameIsKeptForItsCurrentHolder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, subject string }{
		{"on the session's agent subject", contracts.LegacyAgentSubject(privIntruder)},
		{"on the session's Dispatch form of PRIV", "notifications.dispatch.agent.PRIV." + privIntruder},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			intruder := startSessionStandIn(t, rig.url, privIntruder, answerDone)
			owner := startSessionStandIn(t, rig.url, privOwner, answerDone)
			requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, infraEvent), http.StatusOK, "the INFRA registration")
			requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner), http.StatusOK, "the PRIV registration")
			requireStatus(t, rig.claimAs(t, rig.namedToken(privOwner, "PRIV"), privOwner, privRole), http.StatusOK, "the private role's current holder")
			rig.makePrivate(t, "PRIV")
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+privRole, "private-misrouted-role")
			if _, err := rig.harness.client.JS().Publish(row.subject, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatal(err)
			}
			marker, _ := rig.storeEvent(t, infraEvent)
			intruder.noneBefore(t, marker)
			frames := receiveFrames(t, owner, 1)
			if frames[0].item.EventID != item.EventID {
				t.Errorf("the private role's holder received %s, want %s", frames[0].item.EventID, item.EventID)
			}
		})
	}
}

// A copy on a session's own Dispatch form is held to the project the form names, as one on its
// agent subject is held to the project its envelope names: with PRIV private and the session's
// token naming only INFRA, Dispatch's copy of a PRIV event on the session's Dispatch form of PRIV is
// dropped and counted, while a person's message in the session's own conversation on its Dispatch
// form of no project reaches it. The control, a token naming PRIV, receives both.
func TestTheSessionsDispatchFormOfAPrivateProjectItsTokenDoesNotNameIsWithheld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		token    func(*privateRig) string
		withheld bool
	}{
		{"a token naming only INFRA", func(rig *privateRig) string { return rig.namedToken(privIntruder, "INFRA") }, true},
		{"a token naming PRIV (control)", func(rig *privateRig) string { return rig.personToken(privIntruder, "INFRA", "PRIV") }, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			standIn := startSessionStandIn(t, rig.url, privIntruder, answerDone)
			requireStatus(t, rig.subscribe(t, row.token(rig), privIntruder), http.StatusOK, "the session's registration")
			rig.makePrivate(t, "PRIV")
			store := func(subject string, data []byte) string {
				t.Helper()
				var item contracts.Envelope
				if err := json.Unmarshal(data, &item); err != nil {
					t.Fatal(err)
				}
				if _, err := rig.harness.client.JS().Publish(subject, data); err != nil {
					t.Fatalf("store %s on %s: %v", item.EventID, subject, err)
				}
				return item.EventID
			}
			private := store("notifications.dispatch.agent.PRIV."+privIntruder,
				routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "private")), contracts.AgentSubject("PRIV", privIntruder), ""))
			person := store("notifications.dispatch.agent._."+privIntruder, withTopic(t, sent(t, apiEvent("", "message.created", message("", "Look at the build.", "session:"+privIntruder)),
				map[string]any{"attempt": 1, "mode": "steer"}, "m-1:steer", ""), contracts.AgentSubject(contracts.NoProject, privIntruder)))
			marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(privIntruder))
			want := []string{private, person, marker.EventID}
			if row.withheld {
				want = []string{person, marker.EventID}
			}
			var got []string
			for _, frame := range receiveFrames(t, standIn, len(want)) {
				got = append(got, frame.item.EventID)
			}
			if !slices.Equal(got, want) {
				t.Errorf("the session received %v, want %v", got, want)
			}
			if row.withheld {
				if withheld := rig.withheld(t, withheldPrivateProject); withheld != 1 {
					t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d, want 1", withheldPrivateProject, withheld)
				}
			}
		})
	}
}

// A session whose token names only INFRA holds PRIV's role, claimed while PRIV was public, and a
// role message of it reaches the relay while the relay's read of the role's claim waits. PRIV
// becomes private during that read: the relay judges the frame by the list as it stands once the
// read has answered, so the frame is dropped and counted, and the session receives nothing of it
// before a marker.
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

// The relay holds a session to the registration entry the session registry replicates, not to
// anything the replica that took the registration kept: a relay with no state of its own, as a
// replica that took no registration of either session, drops a frame of PRIV to a session a
// broker token naming only INFRA registered and passes it to one the shared bearer registered.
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
