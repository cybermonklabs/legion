package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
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
		{"the shared bearer", true, func(rig *privateRig) *httptest.ResponseRecorder {
			return rig.callShared(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(privIntruder, "epoch-1", issueWild))
		}, true},
		{"no token", true, func(rig *privateRig) *httptest.ResponseRecorder {
			return rig.services(t)["open loopback"](http.MethodPost, "/v1/interests/subscribe", consumerRegistration(privIntruder, "epoch-1", issueWild))
		}, true},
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
				rig.awaitWithheld(t, withheldPrivateProject, 1, "PRIV's event")
				awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(withheldPrivateProject): 1, refusalSeries(metrics.Other): 0})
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

func checkStateFrame(t *testing.T, sources []contracts.DispatchCheckResultSource) (string, []byte) {
	t.Helper()
	var projects []string
	for _, source := range sources {
		projects = append(projects, source.Project)
	}
	return contracts.DispatchIssueSubject("INFRA", "INFRA-1", "check.state_changed"),
		dispatchFrame(t, fmt.Sprintf("check.state_changed on INFRA-1, with results of %q", projects))
}

func shownCheckState(t *testing.T, verdict frameVerdict, data []byte) string {
	t.Helper()
	if verdict.action != framePass {
		return fmt.Sprintf("action %d (%q)", verdict.action, verdict.reason)
	}
	text := frameprojects.Read(verdict.data(data))
	if text.EventErr != nil {
		t.Fatal(text.EventErr)
	}
	var shown struct {
		State   *string  `json:"state"`
		Roles   []string `json:"roles"`
		Results []string `json:"results"`
	}
	if err := json.Unmarshal(text.Event["payload"], &shown); err != nil {
		t.Fatal(err)
	}
	if shown.State == nil || *shown.State != "yes" || bytes.Contains(verdict.data(data), []byte(contracts.CheckResultSourcesField)) {
		return "no state, or where its results were recorded: " + string(text.Event["payload"])
	}
	return fmt.Sprint(shown.Roles, shown.Results)
}

const (
	bothResults = "[tester reviewer] [r-seen r-other]"
	seenResult  = "[tester] [r-seen]"
	noResult    = "[] []"
)

func atItsSession(verdict frameVerdict, data []byte) frameVerdict {
	return lastFrameStep(verdict, data, true, payloadSession, logging.New("test"))
}

func TestAnEventWithoutItsProjectsIsHiddenWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	relays := &sessionRelays{sessions: rig.deps.sessions, private: rig.private}
	for id, entry := range map[string]session.SessionEntry{
		"ses_infra":   {MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()},
		"ses_service": {MachineID: "test-machine", Projects: []string{}},
	} {
		if err := rig.deps.sessions.Put(id, entry); err != nil {
			t.Fatal(err)
		}
	}
	for _, step := range []struct {
		name   string
		hides  bool
		change func()
	}{
		{"nothing is private", false, func() { rig.read(t) }},
		{"PRIV is private", true, func() { rig.makePrivate(t, "PRIV") }},
		{"PRIV is public again", false, func() { rig.makePublic(t, "PRIV") }},
	} {
		step.change()
		for _, id := range []string{"ses_infra", "ses_service"} {
			subject, notice := undeliveredFrame(t, "INFRA")
			stateSubject, state := checkStateFrame(t, nil)
			told := judgedFrame(t, relays, id, bus.SessionMessage{Subject: subject, Data: notice})
			stands := judgedFrame(t, relays, id, bus.SessionMessage{Subject: stateSubject, Data: state})
			if step.hides {
				if shown := shownCheckState(t, stands, state); told.action != frameDrop || shown != noResult {
					t.Errorf("%s: %s gets the notice with action %d and the state with %s, want no notice and no result", step.name, id, told.action, shown)
				}
				continue
			}
			for what, got := range map[string]struct {
				verdict frameVerdict
				stored  []byte
			}{"notice": {told, notice}, "state": {stands, state}} {
				if got.verdict.action != framePass || !bytes.Equal(got.verdict.data(got.stored), got.stored) {
					t.Errorf("%s: %s gets the %s with action %d as %s, want it as stored: %s",
						step.name, id, what, got.verdict.action, got.verdict.data(got.stored), got.stored)
				}
			}
		}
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
		"ses_infra":       {MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true, ProjectsCheckedAt: known.now().UnixMilli()},
		"ses_pub":         {MachineID: "test-machine", Projects: []string{"PUB"}, BrokerToken: true, ProjectsCheckedAt: known.now().UnixMilli()},
		"ses_earlier":     {MachineID: "test-machine", Projects: []string{"INFRA"}},
		"ses_service":     {MachineID: "test-machine", Projects: []string{}},
		"ses_named":       {MachineID: "test-machine", Projects: []string{"INFRA", "PRIV"}},
		"ses_unconfirmed": {MachineID: "test-machine", Projects: []string{"INFRA", "PRIV"}, BrokerToken: true},
		"ses_refused":     {MachineID: "test-machine", Projects: []string{"INFRA", "PRIV", "PUB"}, RefusedProjects: []string{"PRIV", "PUB"}, BrokerToken: true, ProjectsCheckedAt: known.now().UnixMilli()},
		"ses_stale_pub":   {MachineID: "test-machine", Projects: []string{"PUB"}, BrokerToken: true, ProjectsCheckedAt: known.now().Add(-10 * time.Minute).UnixMilli()},
		"ses_stale":       {MachineID: "test-machine", Projects: []string{"INFRA", "PRIV"}, BrokerToken: true, ProjectsCheckedAt: known.now().Add(-10 * time.Minute).UnixMilli()},
		"ses_empty":       {MachineID: "test-machine", Projects: []string{}, BrokerToken: true, ProjectsCheckedAt: known.now().UnixMilli()},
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
		return dispatchFrame(t, "result.recorded on INFRA-1, naming the issue "+issue)
	}
	undeliveredSubject, _ := undeliveredFrame(t, "INFRA")
	undelivered := func(projects ...string) []byte {
		_, data := undeliveredFrame(t, "INFRA", projects...)
		return data
	}
	commentSubject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "comment.created")
	byAgent := withActor(t, dispatchComment(t, "INFRA", "a comment", commentSubject, ""), actorNamed(t, "alice, through ses_foreign_member"))
	quoting := dispatchEventFrame(t, "INFRA", "comment.created", json.RawMessage(
		`{"id":"c-1","body":"a reply","reply_block":{"node":"comment/11111111-1111-4111-8111-111111111111#quoted","block_id":"quoted","text":"a quote","quote":"a quote"}}`), commentSubject, "")
	updatedSubject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "issue.updated")
	cutReferences := dispatchEventFrame(t, "INFRA", "issue.updated", json.RawMessage(
		`{"title":"one","references_changed":[{"kind":"issue","id":"INFRA-2"},{"kind":"issue","id":"PUB-1"}],"references_changed_truncated":true,"references_changed_truncated_kinds":["issue"]}`), updatedSubject, "")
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
		{"a session without a token, PRIV private", known, "ses_service", privEvent, nil, frameDrop},
		{"a session without a token whose entry names PRIV, PRIV private", known, "ses_named", privEvent, nil, frameDrop},
		{"a session without a token, a public project", known, "ses_service", infraEvent, nil, framePass},
		{"a broker entry with no project confirmation, PRIV private", known, "ses_unconfirmed", privEvent, nil, frameGiveBack},
		{"a broker entry with no project confirmation, a public project", known, "ses_unconfirmed", infraEvent, nil, framePass},
		{"a broker entry with an expired project confirmation, PRIV private", known, "ses_stale", privEvent, nil, frameGiveBack},
		{"a broker entry with an expired project confirmation, a public project", known, "ses_stale", infraEvent, nil, framePass},
		{"a confirmed token with no projects, PRIV private", known, "ses_empty", privEvent, nil, frameDrop},
		{"a confirmed token with no projects, a public project", known, "ses_empty", infraEvent, nil, framePass},
		{"a broker session, a result that an issue of PRIV recorded", known, "ses_infra", resultSubject, recordedOn("PRIV-1"), frameDrop},
		{"a broker session, a result that its own project recorded", known, "ses_infra", resultSubject, recordedOn("INFRA-2"), framePass},
		{"a broker session, a notice of an event of PRIV", known, "ses_infra", undeliveredSubject, undelivered("INFRA", "PRIV"), frameDrop},
		{"a broker session, a notice of an event of its own project", known, "ses_infra", undeliveredSubject, undelivered("INFRA"), framePass},
		{"a broker session, a notice of an event of a public project that its token does not name", known, "ses_infra", undeliveredSubject, undelivered("INFRA", "PUB"), frameDrop},
		{"nothing private, the same", public, "ses_infra", undeliveredSubject, undelivered("INFRA", "PUB"), framePass},
		{"a broker session of another project, a notice of an event of the notice's own", known, "ses_pub", undeliveredSubject, undelivered("INFRA"), framePass},
		{"a broker session, a notice of an event under another condition", known, "ses_infra", undeliveredSubject, undelivered("", "INFRA"), frameDrop},
		{"a broker session, a notice that names no projects", known, "ses_infra", undeliveredSubject, undelivered(), frameDrop},
		{"a broker session, a notice that names no projects, no list", blind, "ses_infra", undeliveredSubject, undelivered(), frameGiveBack},
		{"a project is private, no entry, a notice that names no projects", known, "ses_unadmitted", undeliveredSubject, undelivered(), frameGiveBack},
		{"nothing private, no entry, a notice that names no projects", public, "ses_unadmitted", undeliveredSubject, undelivered(), framePass},
		{"a session without a token whose entry names PRIV, a notice of an event of PRIV", known, "ses_named", undeliveredSubject, undelivered("INFRA", "PRIV"), frameDrop},
		{"a session without a token, a notice of an event of a public project", known, "ses_service", undeliveredSubject, undelivered("INFRA", "PUB"), framePass},
		{"a session without a token, a notice of an event of a public project, no list", blind, "ses_service", undeliveredSubject, undelivered("INFRA", "PUB"), frameGiveBack},
		{"a session without a token, a notice that names no projects", known, "ses_service", undeliveredSubject, undelivered(), frameDrop},
		{"a broker entry with an expired project confirmation, a notice of an event of a public project that its token names", known, "ses_stale_pub", undeliveredSubject, undelivered("INFRA", "PUB"), framePass},
		{"a broker entry with an expired project confirmation, a notice of an event of a public project that its token does not name", known, "ses_stale", undeliveredSubject, undelivered("INFRA", "PUB"), frameDrop},
		{"a broker entry with an expired project confirmation, a notice that names no projects", known, "ses_stale", undeliveredSubject, undelivered(), frameDrop},
		{"a broker entry with an expired project confirmation, a notice of an event of PRIV", known, "ses_stale", undeliveredSubject, undelivered("INFRA", "PRIV"), frameGiveBack},
		{"a broker entry with an expired project confirmation, a notice of an event of PRIV, which its token does not name", known, "ses_stale_pub", undeliveredSubject, undelivered("INFRA", "PRIV"), frameGiveBack},
		{"a broker entry with an expired project confirmation, a notice of an event of a public project, no list", blind, "ses_stale_pub", undeliveredSubject, undelivered("INFRA", "PUB"), frameGiveBack},
		{"a broker session that PUB refused, a notice of an event of PUB, which is public again", known, "ses_refused", undeliveredSubject, undelivered("INFRA", "PUB"), framePass},
		{"a broker session that PRIV refused, a notice of an event of PRIV", known, "ses_refused", undeliveredSubject, undelivered("INFRA", "PRIV"), frameDrop},
		{"a broker session that PUB refused, a notice of an event of PUB, no list", blind, "ses_refused", undeliveredSubject, undelivered("INFRA", "PUB"), frameGiveBack},
		{"a broker entry with an expired project confirmation, a comment on a public issue that another agent wrote", known, "ses_stale", commentSubject, byAgent, framePass},
		{"a broker entry with an expired project confirmation, a reply on a public issue with a quote of no named project", known, "ses_stale", commentSubject, quoting, frameGiveBack},
		{"a broker entry with an expired project confirmation, a public event whose list of references was cut", known, "ses_stale", updatedSubject, cutReferences, framePass},
		{"a broker entry with an expired project confirmation, a public event whose list of references was cut, no list", blind, "ses_stale", updatedSubject, cutReferences, frameGiveBack},
		{"a broker session, a public event whose list of references was cut", known, "ses_infra", updatedSubject, cutReferences, framePass},
		{"no entry, a public event whose list of references was cut", known, "ses_unadmitted", updatedSubject, cutReferences, framePass},
		{"no entry, PRIV private", known, "ses_unadmitted", privEvent, nil, frameGiveBack},
		{"no entry, a public project", known, "ses_unadmitted", infraEvent, nil, framePass},
		{"a broker session, no list", blind, "ses_infra", privEvent, nil, frameGiveBack},
		{"a broker session, no list, its own project", blind, "ses_infra", infraEvent, nil, framePass},
		{"no entry, no list", blind, "ses_unadmitted", infraEvent, nil, frameGiveBack},
		{"no copy at all", nil, "ses_infra", privEvent, nil, framePass},
	} {
		judge, msg := relays(row.copied), bus.SessionMessage{Subject: row.subject, Data: row.data}
		if row.copied != nil {
			requireRecordedVerdict(t, row.name, judge, row.session, msg, judge.privateWithholds(row.session, msg))
		}
		got := judgedFrame(t, judge, row.session, msg)
		got = atItsSession(got, row.data)
		if got.action != row.want {
			t.Errorf("%s: action %d (%q), want %d", row.name, got.action, got.reason, row.want)
		}
		if sent := got.data(row.data); got.action == framePass && bytes.Contains(sent, []byte(contracts.UndeliveredProjectsField)) {
			t.Errorf("%s: the frame names the projects of the event that reached no session: %s", row.name, sent)
		}
		if sent := got.data(row.data); got.action == framePass && bytes.Contains(sent, []byte("references_changed_truncated")) {
			t.Errorf("%s: the frame says that its list of references was cut: %s", row.name, sent)
		}
	}
	for _, row := range []struct {
		name            string
		copied          *privateProjects
		projects        []string
		daemon, session frameAction
	}{
		{"a notice across two public projects", known, []string{"INFRA", "PUB"}, framePass, frameDrop},
		{"a notice across two public projects, no list", blind, []string{"INFRA", "PUB"}, frameGiveBack, frameGiveBack},
		{"a notice of an event of PRIV", known, []string{"INFRA", "PRIV"}, frameDrop, frameDrop},
		{"a notice that names no projects", known, nil, frameDrop, frameDrop},
		{"a notice that names no projects, no list", blind, nil, frameGiveBack, frameGiveBack},
	} {
		scope := storedScope(payloadSession, undeliveredSubject, undelivered(row.projects...))
		if got := row.copied.handOffVerdict(scope); got.action != row.daemon {
			t.Errorf("a Legion daemon, %s: action %d (%q), want %d", row.name, got.action, got.reason, row.daemon)
		}
		if got := privateFrameVerdict(mailAccess{known: true, receives: []string{"INFRA"}}, row.copied.visibilityList(), scope); got.action != row.session {
			t.Errorf("a session of INFRA, %s: action %d (%q), want %d", row.name, got.action, got.reason, row.session)
		}
	}

	for name, row := range map[string]struct {
		copied *privateProjects
		want   frameAction
	}{"nothing private": {public, framePass}, "PRIV private": {known, frameDrop}, "no list": {blind, frameGiveBack}} {
		if got := row.copied.handOffVerdict(storedScope(payloadSession, updatedSubject, cutReferences)); got.action != row.want {
			t.Errorf("a Legion daemon, %s, a public event whose list of references was cut: action %d (%q), want %d", name, got.action, got.reason, row.want)
		}
	}

	unlisted := privateRecordMessage(t, "PUB")
	for name, copied := range map[string]*privateProjects{"no list": nil, "a list without its project": known} {
		got := copied.handOffVerdict(storedScope(payloadSession, unlisted.Subject, unlisted.Data))
		if got.action != frameDrop || got.reason != withheldPrivateProject {
			t.Errorf("a Legion daemon, %s, a record on its project's private subject: action %d (%q), want %d (%q)", name, got.action, got.reason, frameDrop, withheldPrivateProject)
		}
	}
	asksLogin := protectedBy(t, dispatchComment(t, "INFRA", "a comment", infraEvent, ""), `["login:INFRA"]`)
	for name, copied := range map[string]*privateProjects{"no list read": nil, "nothing private": public} {
		got := copied.handOffVerdict(storedScope(payloadSession, infraEvent, asksLogin))
		if got.action != frameDrop || got.reason != withheldPrivateProject {
			t.Errorf("a Legion daemon, %s, an event that asks for a login: action %d (%q), want %d (%q)", name, got.action, got.reason, frameDrop, withheldPrivateProject)
		}
	}

	private := func(copied *privateProjects, session string) func(string, []byte) frameVerdict {
		return func(subject string, data []byte) frameVerdict {
			judge, msg := relays(copied), bus.SessionMessage{Subject: subject, Data: data}
			requireRecordedVerdict(t, "the state of a check, for "+session, judge, session, msg, judge.privateWithholds(session, msg))
			return atItsSession(judgedFrame(t, judge, session, msg), data)
		}
	}
	edge := func(subject string, data []byte) frameVerdict {
		verdict, err := (&relaySocket{session: payloadSession, admitted: ciphertoken.Caller{Projects: []string{"INFRA"}}}).frameVerdict(subject, &natsgo.Msg{Data: data})
		if err != nil {
			t.Fatal(err)
		}
		return atItsSession(verdict, data)
	}
	if notice := undelivered("INFRA"); edge(undeliveredSubject, notice).action != framePass ||
		bytes.Contains(edge(undeliveredSubject, notice).data(notice), []byte(contracts.UndeliveredProjectsField)) {
		t.Errorf("an edge session of INFRA, a notice of an event of its own project: it does not arrive, or names the event's projects: %s",
			edge(undeliveredSubject, notice).data(notice))
	}
	of := func(other string) []contracts.DispatchCheckResultSource {
		return []contracts.DispatchCheckResultSource{{Project: "INFRA", Role: "tester"}, {Project: other, Role: "reviewer"}}
	}
	waits := fmt.Sprintf("action %d (%q)", frameGiveBack, "")
	for _, row := range []struct {
		name    string
		judge   func(string, []byte) frameVerdict
		sources []contracts.DispatchCheckResultSource
		want    string
	}{
		{"a broker session, a state that a result of PRIV decides", private(known, "ses_infra"), of("PRIV"), seenResult},
		{"a broker session, a state that a result of a public project decides which its token does not name", private(known, "ses_infra"), of("PUB"), seenResult},
		{"nothing private, the same", private(public, "ses_infra"), of("PUB"), bothResults},
		{"a broker session, a state that its own project decides", private(known, "ses_infra"), of("INFRA"), bothResults},
		{"a broker session, a state that its project decides with the check's own", private(known, "ses_pub"), of("PUB"), bothResults},
		{"a broker session, no list, a state that does not say where its results were recorded", private(blind, "ses_infra"), nil, waits},
		{"a broker session, a state that does not say where its results were recorded", private(known, "ses_infra"), nil, noResult},
		{"a session without a token, a state that does not say where its results were recorded", private(known, "ses_service"), nil, noResult},
		{"a session without a token whose entry names PRIV, a state that a result of PRIV decides", private(known, "ses_named"), of("PRIV"), seenResult},
		{"a session without a token, a state that a result of a public project decides", private(known, "ses_service"), of("PUB"), bothResults},
		{"a session without a token, no list, a state that a result of a public project decides", private(blind, "ses_service"), of("PUB"), waits},
		{"a broker entry with an expired project confirmation, a state that a result of a public project decides which its token names", private(known, "ses_stale_pub"), of("PUB"), bothResults},
		{"a broker entry with an expired project confirmation, a state that a result of a public project decides which its token does not name", private(known, "ses_stale"), of("PUB"), seenResult},
		{"a broker entry with an expired project confirmation, a state that does not say where its results were recorded", private(known, "ses_stale"), nil, noResult},
		{"a broker entry with an expired project confirmation, a state that a result of PRIV decides", private(known, "ses_stale"), of("PRIV"), waits},
		{"a broker entry with an expired project confirmation, no list, a state that a result of a public project decides", private(blind, "ses_stale_pub"), of("PUB"), waits},
		{"a broker session that PUB refused, a state that a result of PUB decides, which is public again", private(known, "ses_refused"), of("PUB"), bothResults},
		{"a broker session that PRIV refused, a state that a result of PRIV decides", private(known, "ses_refused"), of("PRIV"), seenResult},
		{"an edge session of INFRA, a state that a result of PRIV decides", edge, of("PRIV"), seenResult},
		{"an edge session of INFRA, a state that does not say where its results were recorded", edge, nil, bothResults},
	} {
		subject, data := checkStateFrame(t, row.sources)
		if got := shownCheckState(t, row.judge(subject, data), data); got != row.want {
			t.Errorf("%s: the frame shows %s, want %s", row.name, got, row.want)
		}
	}
}

func TestPrivateVisibilityList(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name     string
		view     *privateProjectsView
		state    visible.ListState
		projects []string
	}{
		{"unread", nil, visible.ListUnread, nil},
		{"unknown", &privateProjectsView{readAt: at}, visible.ListUnread, nil},
		{"stale", &privateProjectsView{known: true, readAt: at.Add(-privateProjectsStale - time.Second), projects: []string{"PRIV"}}, visible.ListUnread, nil},
		{"whole", &privateProjectsView{known: true, readAt: at, projects: []string{"PRIV"}}, visible.ListWhole, []string{"PRIV"}},
		{"empty-whole", &privateProjectsView{known: true, readAt: at}, visible.ListWhole, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			private := newPrivateProjects(nil, nil)
			private.now = func() time.Time { return at }
			private.view.Store(row.view)
			got := private.visibilityList()
			if got.State != row.state || !slices.Equal(got.Projects, row.projects) {
				t.Fatalf("list %+v, want state %d, projects %v", got, row.state, row.projects)
			}
		})
	}
}

func TestRecordedPrivateVisibilityUsesTheStoredProjectionError(t *testing.T) {
	t.Parallel()
	subject := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "issue.updated")
	rules := newRulesBothWays(t, payloadSession)
	checkedAt := time.Now()
	if err := rules.sessions.Put(payloadSession, session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true, ProjectsCheckedAt: checkedAt.UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name       string
		payload    string
		outer      bool
		list       visible.ListState
		relay      visible.Answer
		readReason string
	}{
		{"full-unconditional", `{"blocked_by":["PUB-3","INFRA-2"],"x":1,"X":2}`, false, visible.ListWhole, visible.Whole, withheldAmbiguousKey},
		{"full-unconditional-list-unread", `{"blocked_by":["PUB-3","INFRA-2"],"x":1,"X":2}`, false, visible.ListUnread, visible.NotNow, withheldAmbiguousKey},
		{"full-conditional", `{"blocked_by":["PUB-3","INFRA-2"]}`, true, visible.ListWhole, visible.Whole, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			data := dispatchEventFrame(t, "INFRA", "issue.updated", json.RawMessage(row.payload), subject, "")
			if row.outer {
				data = []byte(strings.TrimSuffix(string(data), "}") + `,"x":1,"X":2}`)
			}
			relays := &sessionRelays{sessions: rules.sessions, private: newPrivateProjects(nil, nil)}
			relays.private.now = func() time.Time { return checkedAt }
			if row.list == visible.ListWhole {
				relays.private.view.Store(&privateProjectsView{known: true, readAt: relays.private.now()})
			}
			facts := relays.expiryCheckedAccessFacts(payloadSession, subject, checkedStoredFrame(t, subject, data))
			if !slices.Contains(facts.Projects, "INFRA") || facts.Unread != "" || facts.ReferencesUnread != row.readReason {
				t.Fatalf("recorded facts %+v, want INFRA, readable project facts and projection reason %q", facts, row.readReason)
			}
			if row.outer && !slices.Contains(facts.Referenced, "PUB") {
				t.Fatalf("recorded facts %+v, want the PUB mention", facts)
			}
			reader := visible.Reader{Session: payloadSession, Projects: []string{"INFRA"}, RightsKnown: true, Member: visible.FullMember, ScopeOpensMail: true}
			private := relays.private.visibilityList()
			live := visible.Judge(reader, private, copyScopeOf(payloadSession, subject, subject, data).copied)
			if live.Answer != row.relay {
				t.Fatalf("relay answer %d, error %v, want %d", live.Answer, live.Err, row.relay)
			}
			want := framePasses()
			if row.list == visible.ListUnread {
				want = frameDrops(withheldAmbiguousKey)
			}
			if verdict := relays.expiryVerdict(payloadSession, facts); verdict != want {
				t.Fatalf("expiry verdict %+v, want %+v for the live answer %d, error %v", verdict, want, live.Answer, live.Err)
			}
		})
	}
}

func TestThePrivateRuleCutsWhatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	subject := contracts.DispatchIssueSubject("PUB", "PUB-1", "issue.updated")
	data := dispatchFrame(t, "issue.updated on PUB-1, blocked by PRIV-2 and PUB-3, under PRIV-9")
	relays := &sessionRelays{sessions: rig.deps.sessions, private: listedCopy("PRIV")}
	for sessionID, projects := range map[string][]string{"ses_without": {"INFRA"}, "ses_with": {"INFRA", "PRIV"}} {
		if err := rig.deps.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", Projects: projects, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
			t.Fatal(err)
		}
		verdict := relays.privateWithholds(sessionID, bus.SessionMessage{Subject: subject, Data: data})
		seen := string(verdict.data(data))
		if verdict.action != framePass || !strings.Contains(seen, "PUB-3") {
			t.Errorf("%s: action %d, reason %q, frame %s", sessionID, verdict.action, verdict.reason, seen)
		}
		if whole := slices.Contains(projects, "PRIV"); strings.Contains(seen, "PRIV-2") != whole || strings.Contains(seen, "PRIV-9") != whole {
			t.Errorf("%s names PRIV: %t, and gets %s", sessionID, whole, seen)
		}
	}
	for sessionID, checkedAt := range map[string]int64{
		"ses_unconfirmed_references": 0,
		"ses_expired_references":     time.Now().Add(-10 * time.Minute).UnixMilli(),
	} {
		if err := rig.deps.sessions.Put(sessionID, session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA", "PRIV"}, BrokerToken: true, ProjectsCheckedAt: checkedAt}); err != nil {
			t.Fatal(err)
		}
		if verdict := relays.privateWithholds(sessionID, bus.SessionMessage{Subject: subject, Data: data}); verdict.action != frameGiveBack {
			t.Errorf("%s: a public frame naming PRIV has action %d (%q), want it to wait for confirmation", sessionID, verdict.action, verdict.reason)
		}
		if verdict := relays.privateWithholds(sessionID, bus.SessionMessage{Subject: infraEvent}); verdict.action != framePass {
			t.Errorf("%s: a public frame without a private reference has action %d (%q), want a pass", sessionID, verdict.action, verdict.reason)
		}
	}

	replied := contracts.DispatchIssueSubject("INFRA", "INFRA-1", "comment.created")
	quoting := dispatchEventFrame(t, "INFRA", "comment.created", map[string]any{
		"id": commentID, "author": json.RawMessage(personJSON), "body": "This reply stays visible.",
		"reply_block": map[string]string{"node": "comment/00000000-0000-4000-8000-000000000001#b2", "block_id": "b2", "text": "A quoted secret."},
	}, replied, "")
	reply := bus.SessionMessage{Subject: replied, Data: quoting}
	if verdict := relays.privateWithholds("ses_unrecorded", reply); verdict != frameGivesBack() {
		t.Errorf("without the session's rights, a reply in a public project: action %d, reason %q, want it given back", verdict.action, verdict.reason)
	}
	relays.private = newPrivateProjects(nil, nil)
	if verdict := relays.privateWithholds("ses_without", reply); verdict != frameGivesBack() {
		t.Errorf("without the list, a reply in the session's own project: action %d, reason %q, want it given back", verdict.action, verdict.reason)
	}

	uncuttable := []byte(strings.Replace(string(quoting), "{", `{"x":1,"X":2,`, 1))
	if verdict := relays.privateWithholds("ses_without", bus.SessionMessage{Subject: replied, Data: uncuttable}); verdict != frameDrops(withheldAmbiguousKey) {
		t.Errorf("without the list, a reply whose quote cannot be cut out: action %d, reason %q, want a drop for %q", verdict.action, verdict.reason, withheldAmbiguousKey)
	}
}

func TestPrivateProjectFramesOnAnAgentSubjectAreWithheld(t *testing.T) {
	t.Parallel()
	private := newPrivateProjects(nil, nil)
	private.view.Store(&privateProjectsView{projects: []string{"PRIV"}, readAt: private.now(), known: true})
	rig := newPrivateRig(t)
	if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true, ProjectsCheckedAt: private.now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	m := &sessionRelays{sessions: rig.deps.sessions, private: private}
	own := contracts.LegacyAgentSubject(payloadSession)
	freeLane := contracts.RoleTopicPrefix + "lead-reviewer"
	person := dispatchFrame(t, "a person's message in the session's own conversation")
	rows := []struct {
		name    string
		subject string
		data    []byte
		want    frameAction
	}{
		{"role forward", own, []byte(`{"topic":"notifications.role.PRIV.lead-reviewer"}`), frameDrop},
		{"role-marked send", own, []byte(`{"topic":"` + own + `","role":"legion-priv-priv-1-tester"}`), frameDrop},
		{"a lane forward marked with PRIV's role", own, []byte(`{"topic":"` + freeLane + `","role":"legion-priv-priv-1-tester"}`), frameDrop},
		{"role-marked Dispatch copy on the session's own form", "notifications.dispatch.agent.INFRA." + payloadSession,
			[]byte(strings.Replace(string(dispatchComment(t, "INFRA", "public", own, "")), `"topic":`, `"role":"legion-priv-priv-1-tester","topic":`, 1)), frameDrop},
		{"ambiguous role mark on the session's own Dispatch form", "notifications.dispatch.agent.INFRA." + payloadSession,
			[]byte(`{"topic":"` + own + `","role":"","Role":"legion-priv-priv-1-tester"}`), frameDrop},
		{"forwarded issue", own, []byte(`{"topic":"notifications.dispatch.issue.PRIV.PRIV-1.comment.created"}`), frameDrop},
		{"Dispatch issue", own, dispatchComment(t, "PRIV", "private", own, ""), frameDrop},
		{"Dispatch issue on a lane naming no project", freeLane, dispatchComment(t, "PRIV", "private", freeLane, ""), frameDrop},
		{"public Dispatch issue", own, dispatchComment(t, "PUB", "public", own, ""), framePass},
		{"the token's role", own, []byte(`{"topic":"notifications.role.INFRA.lead-reviewer"}`), framePass},
		{"a person's message in its own conversation", own, person, framePass},
		{"a direct send", own, []byte(`{"topic":"` + own + `","source":"agent","payload":"{\"project\":\"PRIV\"}"}`), framePass},
		{"Dispatch issue on the session's Dispatch form of PRIV", "notifications.dispatch.agent.PRIV." + payloadSession,
			dispatchComment(t, "PRIV", "private", contracts.AgentSubject("PRIV", payloadSession), ""), frameDrop},
		{"a person's message on the session's Dispatch form", "notifications.dispatch.agent._." + payloadSession, person, framePass},
		{"a person's message on the session's Dispatch form, its topic the session's agent subject of no project", "notifications.dispatch.agent._." + payloadSession,
			withTopic(t, person, contracts.AgentSubject(contracts.NoProject, payloadSession)), framePass},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			msg := bus.SessionMessage{Subject: row.subject, Data: row.data}
			if verdict := m.privateWithholds(payloadSession, msg); verdict.action != row.want {
				t.Errorf("the frame: action %v, want %v", verdict.action, row.want)
			}
		})
	}
	t.Run("the origin is authoritative only on the listener's forward subjects", func(t *testing.T) {
		for _, row := range []struct {
			subject, origin string
			want            frameAction
		}{
			{own, "notifications.envoy.notice.PRIV.ses_previous", frameDrop},
			{own, "notifications.envoy.notice.INFRA.ses_previous", framePass},
			{"notifications.dispatch.agent.PRIV." + payloadSession, "notifications.envoy.notice.INFRA.ses_previous", frameDrop},
			{"notifications.dispatch.agent.INFRA." + payloadSession, "notifications.envoy.notice.PRIV.ses_previous", framePass},
		} {
			msg := bus.SessionMessage{Subject: row.subject, Header: natsgo.Header{native.HeaderOriginSubject: {row.origin}},
				Data: []byte(`{"topic":"` + own + `","source":"envoy"}`)}
			if verdict := m.privateWithholds(payloadSession, msg); verdict.action != row.want {
				t.Errorf("stored subject %s, origin %s: action %v, want %v", row.subject, row.origin, verdict.action, row.want)
			}
		}
	})
	if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{MachineID: "test-machine", Projects: []string{}}); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		t.Run("without a token/"+row.name, func(t *testing.T) {
			msg := bus.SessionMessage{Subject: row.subject, Data: row.data}
			if verdict := m.privateWithholds(payloadSession, msg); verdict.action != row.want {
				t.Errorf("the frame: action %v, want %v", verdict.action, row.want)
			}
		})
	}
}

func TestASuccessorReceivesAPrivateNoticeOnlyWhenItsTokenNamesTheOriginProject(t *testing.T) {
	t.Parallel()
	for _, project := range []string{"INFRA", "PRIV"} {
		t.Run(project, func(t *testing.T) {
			t.Parallel()
			rig := newGateRig(t)
			private := newPrivateProjects(nil, nil)
			private.view.Store(&privateProjectsView{projects: []string{"PRIV"}, readAt: private.now(), known: true})
			rig.relays.private = private
			rig.relays.privateWithheld = newPrivateWithheldCounter(rig.harness.metrics)
			addStreamSubject(t, rig.harness.client.JS(), native.NoticePrefix+">")
			old := startCopiesStandIn(t, rig.url, gateReplaced, copiesHolderAnswer)
			rig.registerOn(t, rig.personPodToken(gateReplaced, gatePerson, "PRIV"), gateReplaced)
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(gateReplaced), "private-notice-handover")
			item.Source = "envoy"
			stored := natsgo.NewMsg(native.NoticePrefix + "PRIV." + gateReplaced)
			stored.Header.Set(natsgo.MsgIdHdr, writersID(t, native.NoticeKeptMessageID))
			stored.Data = marshalListenerEnvelope(t, item)
			if _, err := rig.harness.client.JS().PublishMsg(stored); err != nil {
				t.Fatalf("store the private notice: %v", err)
			}
			if got := receiveFrames(t, old, 1)[0].item.EventID; got != item.EventID {
				t.Fatalf("the original session received %s, want %s", got, item.EventID)
			}
			rig.crash(t, gateReplaced, old)
			rig.sessionClock.advance(session.LiveWindow + 30*time.Second)
			taker := startCopiesStandIn(t, rig.url, gateClaimant, answerDone)
			token := rig.personPodToken(gateClaimant, gatePerson, project)
			rig.registerOn(t, token, gateClaimant)
			for _, warning := range rig.claimOn(t, token) {
				if !strings.HasPrefix(warning, gateRole+" is the old form of ") {
					t.Fatalf("the same-principal claim warned %q, want only the old-form notice of its role's name", warning)
				}
			}
			var want []string
			if project == "PRIV" {
				want = []string{item.EventID}
			}
			received := rig.watch(t, taker, gateClaimant, gateRole, want...)
			if got := received[item.EventID]; (got > 0) != (project == "PRIV") {
				t.Errorf("the %s successor received the private notice %d times, want delivery only for PRIV", project, got)
			}
		})
	}
}

func TestThePrivateRulePassesADirectPostToItsOwnSession(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	if err := rig.deps.sessions.Put(payloadSession, session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA"}, BrokerToken: true, ProjectsCheckedAt: time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	m := &sessionRelays{sessions: rig.deps.sessions, private: listedCopy("PRIV")}
	const other = "ses_w"
	own, ownScoped := contracts.LegacyAgentSubject(payloadSession), contracts.AgentSubject("INFRA", payloadSession)
	target := "session:" + payloadSession
	unread := frameDrops(withheldDispatchProjectUnread)
	mention := func(issue string) []byte {
		return sentComment(t, payloadSession, issue, "@ses_v please look", target, commentID+":"+target+":steer")
	}
	type verdictCase struct {
		name    string
		subject string
		data    []byte
		want    frameVerdict
	}
	cases := []verdictCase{
		{"a comment of an issue of the private project", own, mention("PRIV-1"), frameDrops(withheldPrivateProject)},
		{"control: today's direct message", own, dispatchFrame(t, "a person's message in the session's own conversation"), framePasses()},
		{"control: a comment of an issue of the token's project", own, mention("INFRA-1"), framePasses()},
	}
	for _, frame := range directPostFrames() {
		cases = append(cases,
			verdictCase{frame, own, directPost(t, frame), framePasses()},
			verdictCase{frame + ", on the session's new-form subject", ownScoped, directPost(t, frame), framePasses()},
			verdictCase{frame + ", with the command that answers it", own, directPost(t, frame, directPostReplyWith), framePasses()},
			verdictCase{frame + ", on another session's subject", contracts.LegacyAgentSubject(other), directPost(t, frame), unread},
			verdictCase{frame + ", on another session's new-form subject", contracts.AgentSubject("INFRA", other), withTopic(t, directPost(t, frame), contracts.AgentSubject("INFRA", other)), unread},
			verdictCase{frame + ", to another session", own, directPost(t, frame, payloadSet("direct_session_id", other)), unread},
			verdictCase{frame + ", whose delivery line is aimed at another session", own, directPost(t, frame, deliverySet("target", "session:"+other)), unread},
			verdictCase{frame + ", with a payload key no such frame carries", own, directPost(t, frame, payloadSet("thread_logins", []string{"alice"})), unread})
	}
	for _, kind := range []string{"message", "comment"} {
		quoting := directPost(t, "a reply in the conversation", payloadSet("reply_block",
			map[string]any{"node": kind + "/" + parentID + "#b1", "block_id": "b1", "text": "The words that it quotes.", "removed": false}))
		cases = append(cases,
			verdictCase{"a reply that quotes a block of the " + kind + " it answers", own, quoting, framePasses()},
			verdictCase{"a reply that quotes a block of the " + kind + " it answers while the private project protects it", own,
				protectedBy(t, quoting, `["PRIV"]`), frameDrops(withheldPrivateProject)})
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verdict := m.privateWithholds(payloadSession, bus.SessionMessage{Subject: tc.subject, Data: tc.data})
			if verdict != tc.want {
				t.Fatalf("privateWithholds(subject=%q, %s) = {action %d, reason %q}, want {action %d, reason %q}",
					tc.subject, tc.data, verdict.action, verdict.reason, tc.want.action, tc.want.reason)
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
			notice := rig.callDispatch(t, http.MethodPost, "/v1/messages/publish", fmt.Sprintf(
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
			dispatched := stored(dispatchComment(t, "PRIV", "private", own, ""))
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
			back := newRoleGiveBackOn(t, rig, payloadSession, privRole)
			roleNotice := back.forwardOf(t, published.EventID)
			back.requireGivenBack(t, standIn, roleNotice)
			if len(back.frames) != 0 {
				t.Errorf("the session received %v while PRIV's role notice was given back, want nothing", back.frames)
			}
			rig.awaitWithheld(t, withheldPrivateProject, 1, "PRIV's comment")
			after, _ := rig.storeEvent(t, infraEvent)
			standIn.noneBefore(t, after)
			requireStatus(t, rig.subscribe(t, token, payloadSession, infraEvent), http.StatusOK, "the session's next registration, which releases PRIV's role")
			back.requireReleased(t, "the session's next registration")
			back.requireKeptOnce(t, standIn, roleNotice)
			if slices.Contains(back.frames, dispatched) {
				t.Errorf("the session received PRIV's comment %s, want it withheld", dispatched)
			}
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

			frame := secondIssueFrame(t, kind, "ALPHA-1", "PRIV-2")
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
			if got := frames[0].item.Payload; got != child.Payload {
				t.Errorf("the subscriber naming both projects received the child's event with the payload %s, want it as Dispatch wrote it: %s", got, child.Payload)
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

func readConsumer(t *testing.T, rig *privateRig, sessionID string) (*natsgo.ConsumerInfo, error) {
	t.Helper()
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no session consumer name for %s", sessionID)
	}
	return rig.harness.client.JS().ConsumerInfo(bus.Stream, name)
}

func consumerInfo(t *testing.T, rig *privateRig, sessionID string) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := readConsumer(t, rig, sessionID)
	if err != nil {
		t.Fatalf("read the session consumer of %s: %v", sessionID, err)
	}
	return info
}

func polledConsumer(t *testing.T, rig *privateRig, sessionID string) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := readConsumer(t, rig, sessionID)
	if err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("read the session consumer of %s: %v", sessionID, err)
	}
	return info
}

func awaitConsumer(t *testing.T, what string, rig *privateRig, sessionID string, done func(*natsgo.ConsumerInfo) bool) {
	t.Helper()
	testwait.Until(t, what, func() (*natsgo.ConsumerInfo, bool) {
		info := polledConsumer(t, rig, sessionID)
		return info, info != nil && done(info)
	})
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
	rig.awaitWithheld(t, withheldPrivateProject, 1, "PRIV's event while the project is private")
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeRefused): 1, refusalSeries(withheldPrivateProject): 1})
	testwait.Until(t, "the consumer's acknowledgement floor to pass the dropped frame", func() (*natsgo.ConsumerInfo, bool) {
		info := consumerInfo(t, rig, privIntruder)
		return info, info.AckFloor.Stream > droppedSeq
	})
	rig.makePublic(t, "PRIV")
	third, _ := rig.storeEvent(t, infraEvent)
	standIn.noneBefore(t, third)
}

func TestAListenerThatTakesOverAfterThePrivateListIsLostRelaysNoFrameTheOneBeforeItHeldBack(t *testing.T) {
	t.Parallel()
	for _, row := range privateListLosses {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before := newPrivateRigWith(t, privateRigOptions{nakDelay: 20 * time.Millisecond})
			standIn := startSessionStandIn(t, before.url, privIntruder, answerDone)
			requireStatus(t, before.subscribe(t, before.namedToken(privIntruder, "INFRA"), privIntruder, issueWild), http.StatusOK, "the INFRA session's registration of every issue's events")
			first, firstSeq := before.storeEvent(t, infraEvent)
			standIn.noneBefore(t, first)
			awaitAcked(t, before.consumers, privIntruder, firstSeq)

			row.lose(t, before)
			before.private.refresh(t.Context())
			if projects, ok := before.private.current(); ok {
				t.Fatalf("UNKNOWN: the first listener still acts on %v as the private projects once the list is lost, so the row tests nothing", projects)
			}
			held, heldSeq := before.storeEvent(t, privEvent)
			heldFrame := bus.SessionMessage{Subject: privEvent, Data: marshalListenerEnvelope(t, held)}
			testwait.Until(t, "the first listener to give PRIV's frame back", func() (*natsgo.ConsumerInfo, bool) {
				info := consumerInfo(t, before, privIntruder)
				return info, info.AckFloor.Stream == firstSeq && info.Delivered.Stream >= heldSeq && info.NumRedelivered >= 1
			})
			before.relays.clearOwned(nil)
			if !before.relays.runs.wait(testwait.Context(t)) {
				t.Fatal("the first listener's relays still ran at the test's deadline after its term ended")
			}
			if verdict := before.relays.privateWithholds(privIntruder, heldFrame); verdict.action != frameGiveBack {
				t.Fatalf("UNKNOWN: the first listener judges PRIV's frame {action %d, reason %q}, not a give-back, so the row tests nothing", verdict.action, verdict.reason)
			}

			after := newPrivateRigWith(t, privateRigOptions{url: before.url, noBucket: true, nakDelay: 20 * time.Millisecond})
			after.relays.clearOwned(nil)
			if !after.relays.runs.wait(testwait.Context(t)) {
				t.Fatal("the second listener's relays still ran at the test's deadline before it took the session over")
			}
			after.private.refresh(t.Context())
			if verdict := after.relays.privateWithholds(privIntruder, heldFrame); verdict.action != frameGiveBack {
				t.Errorf("the listener that started after the list was lost judges PRIV's frame {action %d, reason %q}, want it given back as the first listener does", verdict.action, verdict.reason)
			}
			naks := observeNaks(t, before.url, privIntruder, before, after)
			after.relays.setOwned(endlessTerm())
			for judged := false; !judged; {
				select {
				case frame := <-standIn.frames:
					t.Fatalf("the listener that took over sent the session %s at seq %d, a frame of PRIV that the first listener held back", frame.item.EventID, frame.seq)
				case seq := <-naks:
					judged = seq == heldSeq
				case <-time.After(listenerWaitBound(t)):
					t.Fatalf("UNKNOWN: the listener that took over neither gave back nor sent PRIV's frame within %s", listenerWaitBound(t))
				}
			}
			marker, _ := after.storeEvent(t, infraEvent)
			standIn.noneBefore(t, marker)

			row.restore(t, before.harness.client.JS(), "PRIV")
			after.read(t)
			if projects, _ := after.private.current(); !slices.Contains(projects, "PRIV") {
				t.Fatalf("UNKNOWN: the listener that took over reads %v as the private projects, want PRIV among them", projects)
			}
			testwait.Until(t, "the listener that took over to withhold PRIV's frame", func() (int64, bool) {
				got := after.withheld(t, withheldPrivateProject)
				return got, got == 1
			})
			last, _ := after.storeEvent(t, infraEvent)
			standIn.noneBefore(t, last)
		})
	}
}

func observeNaks(t *testing.T, url, sessionID string, listeners ...*privateRig) <-chan uint64 {
	t.Helper()
	for _, listener := range listeners {
		if err := listener.harness.client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("flush a listener's acknowledgements: %v", err)
		}
	}
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no session consumer name for %s", sessionID)
	}
	prefix := "$JS.ACK." + bus.Stream + "." + consumer + "."
	naks := make(chan uint64, 256)
	observer := testnats.Connect(t, url)
	if _, err := observer.Subscribe(prefix+">", func(msg *natsgo.Msg) {
		if !bytes.HasPrefix(msg.Data, []byte("-NAK")) {
			return
		}
		fields := strings.Split(strings.TrimPrefix(msg.Subject, prefix), ".")
		if len(fields) < 2 {
			return
		}
		if seq, err := strconv.ParseUint(fields[1], 10, 64); err == nil {
			select {
			case naks <- seq:
			default:
			}
		}
	}); err != nil {
		t.Fatalf("subscribe to the acknowledgements of %s: %v", consumer, err)
	}
	if err := observer.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the acknowledgement observer: %v", err)
	}
	return naks
}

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
				dispatchComment(t, "PRIV", "private", contracts.AgentSubject("PRIV", privIntruder), ""))
			person := store("notifications.dispatch.agent._."+privIntruder, withTopic(t, personsSend(t, payloadSession, privIntruder, "", "Look at the build.", "", "m-1:steer"),
				contracts.AgentSubject(contracts.NoProject, privIntruder)))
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
				rig.awaitWithheld(t, withheldPrivateProject, 1, "PRIV's comment to the agent")
			}
		})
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
	back := newRoleGiveBackOn(t, rig, privIntruder, privRole)
	forward := back.forwardOf(t, item.EventID)
	back.requireGivenBack(t, standIn, forward)
	if got := rig.withheld(t, withheldPrivateProject); got > 0 {
		t.Errorf("withheld private frames = %d, want none: the frame is given back, not dropped", got)
	}
	requireStatus(t, rig.subscribe(t, token, privIntruder, infraEvent), http.StatusOK, "the next registration, which releases PRIV's role")
	back.requireReleased(t, "the next registration")
	back.requireKeptOnce(t, standIn, forward)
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
	if got := other.privateWithholds(service, message); got.action != frameDrop {
		t.Errorf("registration without a token from another replica: action %v, want drop", got.action)
	}
	for _, sessionID := range []string{privIntruder, service} {
		if got := other.privateWithholds(sessionID, bus.SessionMessage{Subject: infraEvent}); got.action != framePass {
			t.Errorf("%s's public frame from another replica: action %v, want pass", sessionID, got.action)
		}
	}
}

func TestRelayProjectsPlanReferencesAgainstCurrentPrivacy(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const subject = "notifications.dispatch.issue.INFRA.INFRA-1.plan.recorded"
	const hiddenIssue = "PRIV-42"
	const hiddenRef = "dispatch://PRIV-42/artifact/plan-md#b-produce@v3"
	const publicRef = "dispatch://OPEN-7"
	const localNeed = "local-work"
	public := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	approved := startSessionStandIn(t, rig.url, privOwner, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder, subject), http.StatusOK, "subscribe without the producer project")
	requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "INFRA", "PRIV"), privOwner, subject), http.StatusOK, "subscribe with the producer project")
	plan := map[string]any{
		"issue": "INFRA-1", "source": "owner", "tasks": []map[string]any{
			{"id": "dependent", "needs": []string{localNeed, hiddenRef, publicRef},
				"qualified_needs": []map[string]string{
					{"reference": hiddenRef, "issue": hiddenIssue, "task_key": "plan-md#produce@v3"},
					{"reference": publicRef, "issue": "OPEN-7"},
				},
				"dependency_inputs": []map[string]string{
					{"issue": hiddenIssue, "task_key": "plan-md#produce@v3", "evidence": "private-proof"},
					{"issue": "OPEN-7", "evidence": "public-proof"},
				},
			},
			{"id": "delegated", "child_issue": hiddenIssue},
		},
	}
	publish := func(key string) {
		t.Helper()
		if _, err := rig.harness.client.JS().Publish(subject, dispatchEventFrame(t, "INFRA", "plan.recorded", plan, subject, key)); err != nil {
			t.Fatalf("publish a stored plan: %v", err)
		}
	}
	check := func(standIn *sessionStandIn, delivery string, visible bool) {
		t.Helper()
		frame := receiveFrames(t, standIn, 1)[0]
		if frame.item.DedupeKey != delivery {
			t.Fatalf("read delivery %q, want %q", frame.item.DedupeKey, delivery)
		}
		for _, text := range []string{"dependent", "delegated", localNeed, publicRef, "public-proof"} {
			if !strings.Contains(frame.item.Payload, text) {
				t.Errorf("delivery %s lost visible plan data %q", delivery, text)
			}
		}
		for _, text := range []string{hiddenRef, hiddenIssue, "private-proof"} {
			if present := strings.Contains(frame.item.Payload, text); present != visible {
				if present {
					t.Errorf("relay disclosed a newly private plan reference %q in %s", text, delivery)
				} else {
					t.Errorf("delivery %s hid authorized plan data %q", delivery, text)
				}
			}
		}
	}
	prior, known := rig.private.current()
	if !known || slices.Contains(prior, "PRIV") {
		t.Fatalf("the original visibility reading is not public: %v, known=%t", prior, known)
	}
	publish("plan-before-private")
	check(public, "plan-before-private", true)
	check(approved, "plan-before-private", true)
	rig.makePrivate(t, "PRIV")
	publish("plan-after-private")
	check(public, "plan-after-private", false)
	check(approved, "plan-after-private", true)
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAPrivateProjectsRoleMessageThatNamesNoProjectItselfReachesOnlyAHolderWithThatProject(t *testing.T) {
	const role = "lead-reviewer"
	eventLines := eventlinetest.Install(t, eventline.Listener, "private-role-messages", time.Hour)
	with, without := []string{"INFRA", "PRIV"}, []string{"INFRA"}
	for index, row := range []struct {
		name                            string
		projects                        []string
		subject                         string
		topic, key                      string
		reaches, withheld, ends, forged bool
		sentTo                          []string
	}{
		{name: "a holder without the project", projects: without, subject: "PRIV." + role, withheld: true, forged: true, sentTo: []string{role}},
		{name: "a holder with the project (control)", projects: with, subject: "PRIV." + role, forged: true, sentTo: []string{role}},
		{name: "genuine bare claim (control)", projects: without, subject: role, reaches: true, sentTo: []string{role}},
		{name: "genuine project form of the same claim (control)", projects: without, subject: "_." + role, reaches: true, sentTo: []string{role}},
		{name: "a role subject with an agent topic", projects: without, subject: role, topic: contracts.LegacyAgentSubject(privIntruder), forged: true},
		{name: "a role subject with an event topic", projects: without, subject: role, topic: privEvent, forged: true},
		{name: "a holder without the project, on a literal *", projects: without, subject: "PRIV.*", ends: true, sentTo: []string{role}},
		{name: "a holder without the project, on a literal >", projects: without, subject: "PRIV.>", ends: true, sentTo: []string{role}},
		{name: "a holder with the project, on a literal *", projects: with, subject: "PRIV.*", ends: true, sentTo: []string{role}},
		{name: "a literal * that the message's topic repeats", projects: with, subject: "PRIV.*", topic: contracts.RoleTopicPrefix + "PRIV.*", ends: true, sentTo: []string{"PRIV.*"}},
		{name: "a literal * under the holder's own agent topic", projects: without, subject: "PRIV.*", topic: contracts.LegacyAgentSubject(privIntruder), ends: true},
		{name: "a literal * whose topic names a project's own role", projects: with, subject: "PRIV.*", topic: contracts.RoleTopicPrefix + "PRIV." + privRole, ends: true, sentTo: []string{privRole}},
		{name: "a literal > under an event's topic", projects: without, subject: "PRIV.>", topic: privEvent, ends: true},
		{name: "a literal * under a forward's dedupe key", projects: without, subject: "PRIV.*", key: roleForwardDedupePrefix + "forged", ends: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sender := fmt.Sprintf("ses_priv_role_sender_%d", index)
			rig := newPrivateRig(t)
			token := rig.personToken(privIntruder, row.projects...)
			standIn := startSessionStandIn(t, rig.url, privIntruder, answerDone)
			requireStatus(t, rig.subscribe(t, token, privIntruder), http.StatusOK, "the holder's registration")
			requireStatus(t, rig.claimAs(t, token, privIntruder, role), http.StatusOK, "the role's claim")
			rig.makePrivate(t, "PRIV")

			lane := testnats.Connect(t, rig.url)
			if _, err := lane.Subscribe(contracts.RoleTopicPrefix+">", coreNATSDeliveryHandler(wireTestRoleForwarder(t, rig.harness.config))); err != nil {
				t.Fatalf("subscribe the role lane: %v", err)
			}
			publish := func(subject, topic, key, summary string) contracts.Envelope {
				t.Helper()
				item := listenerCopy(role, sender, summary)
				item.Topic, item.DedupeKey = cmp.Or(topic, item.Topic), cmp.Or(key, item.DedupeKey)
				if err := lane.Publish(contracts.RoleTopicPrefix+subject, marshalListenerEnvelope(t, item)); err != nil {
					t.Fatalf("publish on the role subject %s: %v", subject, err)
				}
				return item
			}
			skipped := func() int64 {
				count, _ := bodySeriesValue(metricsBody(t, rig.harness), `test_messages_delivered{delivery_status="skipped"}`)
				return max(int64(count), 0)
			}
			before := skipped()
			if row.forged {
				genuine := listenerCopy(role, sender, "for the holder of PRIV's role")
				genuine.Topic = contracts.RoleTopicPrefix + row.subject
				scope := messageScope(privIntruder, bus.SessionMessage{Subject: genuine.Topic, Data: marshalListenerEnvelope(t, genuine)})
				verdict := privateFrameVerdict(sessionScope{known: true, projects: row.projects}.mail(),
					visible.PrivateList{State: visible.ListWhole, Projects: []string{"PRIV"}}, scope)
				want := framePass
				if row.withheld {
					want = frameDrop
				}
				if verdict.action != want {
					t.Fatalf("private verdict of a genuine message on the subject: action %d, want %d", verdict.action, want)
				}
			}
			item := publish(row.subject, row.topic, row.key, "for the holder of PRIV's role")
			next := publish(role, "", "", "for the holder of the role")

			want := []string{next.EventID}
			if row.reaches {
				want = []string{item.EventID, next.EventID}
			}
			var got []string
			for _, frame := range receiveFrames(t, standIn, len(want)) {
				got = append(got, frame.item.EventID)
			}
			if !slices.Equal(got, want) {
				t.Errorf("the holder received %v, want %v", got, want)
			}
			if row.forged {
				lines := linesIn(rig.harness.logs.String(), forgedTopicRefusedLine, map[string]any{
					"event_id": item.EventID, "subject": contracts.RoleTopicPrefix + row.subject, "reason": "forged_topic",
				})
				if len(lines) != 1 || skipped()-before != 1 {
					t.Fatalf("forged role topic logged %d refusals, skipped %d; want one each", len(lines), skipped()-before)
				}
			} else {
				lines, ended := linesIn(rig.harness.logs.String(), roleSubjectRefusedLine, map[string]any{"level": "WARN", "event_id": item.EventID,
					"source": item.Source, "source_session": sender, "subject": contracts.RoleTopicPrefix + row.subject}), skipped()-before
				if wantLines := map[bool]int{true: 1}[row.ends]; len(lines) != wantLines || ended != int64(wantLines) {
					t.Errorf("the lane wrote %d lines of an ended message and counted %d, want %d", len(lines), ended, wantLines)
				}
			}
			var sentTo []string
			for _, entry := range eventLines.Entries(t) {
				if entry["event"] == "envoy.role_send" && entry["path"] == "core_lane" && entry["caller"] == sender {
					sentTo = append(sentTo, fmt.Sprint(entry["role"]))
				}
			}
			if wantSends := append(slices.Clone(row.sentTo), role); !slices.Equal(sentTo, wantSends) {
				t.Errorf("the lane's envoy.role_send lines name the roles %v, want %v", sentTo, wantSends)
			}
		})
	}
}

func TestARoleMessageOnAWildcardOrMalformedSubjectLeavesNoKeptCopyForARoleNobodyHolds(t *testing.T) {
	t.Parallel()
	const role = "lead-reviewer-unheld"
	rig := newPrivateRig(t)
	rig.makePrivate(t, "PRIV")
	deliver := func(subject string) string {
		t.Helper()
		item := listenerCopy(role, "ses_priv_role_sender", "for a role nobody holds")
		coreNATSDeliveryHandler(rig.harness.config)(&natsgo.Msg{Subject: contracts.RoleTopicPrefix + subject, Data: marshalListenerEnvelope(t, item)})
		return item.EventID
	}
	refusals := []string{"PRIV.*", "PRIV.>", "PRIV.." + role, "." + role, role + ".", "PRIV. " + role, "PRIV.\t" + role}
	for i, refused := range refusals {
		eventID, subject := deliver(refused), contracts.RoleTopicPrefix+refused
		if lines := linesIn(rig.harness.logs.String(), roleSubjectRefusedLine, map[string]any{"level": "WARN", "event_id": eventID, "subject": subject}); len(lines) != 1 {
			t.Errorf("the lane logged %v for the message on %q, want one line", lines, subject)
		}
		if skipped := counterValue(t, metricsBody(t, rig.harness), deliveredSeries("skipped")); skipped != int64(i+1) {
			t.Errorf("the lane counts %d messages skipped after the one on %q, want %d", skipped, subject, i+1)
		}
	}
	forged := deliver("PRIV." + role)
	want := []string{deliver("_." + role), deliver(role)}
	var kept []string
	for _, stored := range storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)) {
		kept = append(kept, stored.item.EventID)
	}
	if !slices.Equal(kept, want) {
		t.Errorf("the role's kept lane holds %v, want only the two messages whose subject and topic name one claim, %v, and not %s, whose subject names PRIV's claim and whose topic the bare one", kept, want, forged)
	}
}

func TestAStoredRoleMessageOnAWildcardSubjectLeavesNoKeptCopy(t *testing.T) {
	t.Parallel()
	const role, wild, named = "lead-reviewer-stored", contracts.DispatchIssueTopicPrefix + "PRIV.*", contracts.DispatchIssueTopicPrefix + "PRIV.PRIV-1.comment.created"
	keptOf := func(t *testing.T, rig *privateRig) []string {
		t.Helper()
		var kept []string
		for _, stored := range storedEnvelopes(t, rig.harness.client, bus.KeptRoleSubject(role)) {
			kept = append(kept, stored.item.EventID)
		}
		return kept
	}
	requireEnded := func(t *testing.T, rig *privateRig, item contracts.Envelope) {
		t.Helper()
		if lines := linesIn(rig.harness.logs.String(), roleSubjectRefusedLine, map[string]any{"level": "WARN", "event_id": item.EventID, "subject": wild}); len(lines) != 1 {
			t.Errorf("the listener logged %v for the message on %s, want one line", lines, wild)
		}
	}
	t.Run("the durable path", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		rig.makePrivate(t, "PRIV")
		deliver := func(subject string) contracts.Envelope {
			item := listenerCopy(role, "ses_priv_role_sender", "a stored message for the role")
			listenerDeliveryHandler(rig.harness.config)(deliveryMessage{frame: checkedStoredFrame(t, subject, marshalListenerEnvelope(t, item)), mode: durableDelivery, subject: subject, msg: &natsgo.Msg{}})
			return item
		}
		wildcard, concrete := deliver(wild), deliver(named)
		if kept := keptOf(t, rig); !slices.Equal(kept, []string{concrete.EventID}) {
			t.Errorf("the role's kept lane holds %v, want only the message on %s, %s", kept, named, concrete.EventID)
		}
		requireEnded(t, rig, wildcard)
	})
	t.Run("the relay of a session that follows the subject", func(t *testing.T) {
		t.Parallel()
		rig := newPrivateRig(t)
		owner := startSessionStandIn(t, rig.url, privOwner, answerDone)
		requireStatus(t, rig.subscribe(t, rig.personToken(privOwner, "INFRA", "PRIV"), privOwner, privTopic), http.StatusOK, "the follower's registration")
		intruder := rig.personToken(privIntruder, "INFRA")
		requireStatus(t, rig.subscribe(t, intruder, privIntruder), http.StatusOK, "the holder's registration")
		requireStatus(t, rig.claimAs(t, intruder, privIntruder, role), http.StatusOK, "the role's claim")
		rig.makePrivate(t, "PRIV")
		store := func(subject string) contracts.Envelope {
			item := listenerCopy(role, "ses_priv_role_sender", "a stored message for the role")
			if _, err := rig.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
				t.Fatalf("store the message on %s: %v", subject, err)
			}
			return item
		}
		wildcard, concrete := store(wild), store(named)
		marker, _ := rig.storeEvent(t, contracts.LegacyAgentSubject(privOwner))
		owner.noneBefore(t, marker)
		if kept := keptOf(t, rig); !slices.Equal(kept, []string{concrete.EventID}) {
			t.Errorf("the role's kept lane holds %v, want only the message on %s, %s", kept, named, concrete.EventID)
		}
		requireEnded(t, rig, wildcard)
	})
}

func judgedFrame(t *testing.T, relays *sessionRelays, session string, msg bus.SessionMessage) frameVerdict {
	t.Helper()
	verdict, _ := relays.judgeCheckedFrame(t.Context(), session, "", msg, checkedStoredFrame(t, msg.Subject, msg.Data), framePasses(), nil)
	return verdict
}
