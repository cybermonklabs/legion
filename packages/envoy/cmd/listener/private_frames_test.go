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
	person := dispatchFrame(t, "a person's message in the session's own conversation")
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
		{"Dispatch issue", own, dispatchFrame(t, "owner route: PRIV's issue event"), frameDrop},
		{"Dispatch issue on a lane naming no project", freeLane, dispatchFrame(t, "role forward: PRIV's issue event on a lane naming no project"), frameDrop},
		{"public Dispatch issue", own, dispatchFrame(t, "owner route: PUB's issue event"), framePass},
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
			dispatched := stored(dispatchFrame(t, "owner route: PRIV's issue event"))
			person := stored(dispatchFrame(t, "a person's message in the session's own conversation"))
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

func TestAParentSubscriptionRespectsTheChildsProject(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"child.status", "child.added", "child.removed"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			rig.makePrivate(t, "PRIV")
			limited := startSessionStandIn(t, rig.url, privIntruder, answerDone)
			allowed := startSessionStandIn(t, rig.url, privOwner, answerDone)
			markerSubject := contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "issue.marker")
			topics := []string{contracts.DispatchIssueSubject("ALPHA", "ALPHA-1", "child.>"), markerSubject}
			requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "ALPHA"), privIntruder, topics...), http.StatusOK, "parent-only subscription")
			requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "ALPHA", "PRIV"), privOwner, topics...), http.StatusOK, "subscription with both projects")

			frame := childEventFrame(t, kind, "ALPHA-1", "PRIV-2")
			var child contracts.Envelope
			if err := json.Unmarshal(frame, &child); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.harness.client.JS().Publish(child.Topic, frame); err != nil {
				t.Fatalf("store the child's event on %s: %v", child.Topic, err)
			}
			marker, _ := rig.storeEvent(t, markerSubject)
			limited.noneBefore(t, marker)
			frames := receiveFrames(t, allowed, 2)
			if frames[0].item.EventID != child.EventID || frames[1].item.EventID != marker.EventID {
				t.Errorf("the subscriber naming both projects received %s then %s, want the child's event %s then the marker %s",
					frames[0].item.EventID, frames[1].item.EventID, child.EventID, marker.EventID)
			}
		})
	}
}

func TestAnIssueSubscriptionConcealsPrivateRelationships(t *testing.T) {
	t.Parallel()
	const issue, parent, blocker, cited, public = "ALPHA-1", "PRIV-1", "PRIV-2", "PRIV-3", "ALPHA-2"
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	limited := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	allowed := startSessionStandIn(t, rig.url, privOwner, answerDone)
	markerSubject := contracts.DispatchIssueSubject("ALPHA", public, "issue.marker")
	topics := []string{contracts.DispatchIssueSubject("ALPHA", "*", "issue.created"), markerSubject}
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "ALPHA"), privIntruder, topics...), http.StatusOK, "one-project subscription")
	requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "ALPHA", "PRIV"), privOwner, topics...), http.StatusOK, "subscription with both projects")
	frame := dispatchFrame(t, "issue.created on ALPHA-1, naming PRIV's parent, dependency and citation")
	var created contracts.Envelope
	if err := json.Unmarshal(frame, &created); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.harness.client.JS().Publish(created.Topic, frame); err != nil {
		t.Fatalf("store the visible issue's event on %s: %v", created.Topic, err)
	}
	type reference struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	check := func(raw string, authorized bool) bool {
		t.Helper()
		var event struct {
			Type    string `json:"type"`
			Payload struct {
				Key               string      `json:"key"`
				Parent            *string     `json:"parent"`
				Ancestors         []string    `json:"ancestors"`
				BlockedBy         []string    `json:"blocked_by"`
				Needs             []string    `json:"needs"`
				ReferencesChanged []reference `json:"references_changed"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			t.Fatalf("decode issue event: %v", err)
		}
		data := event.Payload
		if event.Type != "issue.created" || data.Key != issue {
			return false
		}
		hasReference := func(key string) bool {
			return slices.Contains(data.ReferencesChanged, reference{Kind: "issue", ID: key})
		}
		for _, row := range []struct {
			field string
			found bool
		}{
			{"parent", data.Parent != nil && *data.Parent == parent},
			{"ancestors", slices.Contains(data.Ancestors, parent)},
			{"blocked_by", slices.Contains(data.BlockedBy, blocker)},
			{"needs", slices.Contains(data.Needs, blocker)},
			{"references_changed", hasReference(cited)},
		} {
			if row.found != authorized {
				t.Errorf("%s contains a private issue: %t, want %t", row.field, row.found, authorized)
			}
		}
		if !slices.Contains(data.BlockedBy, public) || !slices.Contains(data.Needs, public) || !hasReference(public) {
			t.Errorf("public relationships missing: %s", raw)
		}
		return true
	}
	for delivered := false; !delivered; {
		frame := testwait.Receive(t, "issue.created delivered to the authorized subscriber", allowed.frames)
		delivered = check(frame.item.Payload, true)
	}
	marker, _ := rig.storeEvent(t, markerSubject)
	seen := false
	for {
		frame := testwait.Receive(t, "one-project frames through the marker", limited.frames)
		if frame.item.EventID == marker.EventID {
			break
		}
		seen = check(frame.item.Payload, false) || seen
	}
	if !seen {
		t.Fatal("the one-project subscriber did not receive the visible issue's event")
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
