//go:build testhooks

package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	mailTeamTopic    = "notifications.team.authorization"
	mailProjectTopic = "notifications.legion.priv.notes"
	mailPublicRole   = "authorization-public-role"
)

type mailCall func(method, path, body string) *httptest.ResponseRecorder

func tokenCall(t *testing.T, rig *privateRig, token string) mailCall {
	return func(method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.call(t, method, token, path, body)
	}
}

func followMail(t *testing.T, rig *privateRig, call mailCall, sessionID string, topics ...string) *sessionStandIn {
	t.Helper()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, call(http.MethodPost, subscribeRoute, consumerRegistration(sessionID, "epoch-1", topics...)), http.StatusOK, "register "+sessionID)
	return standIn
}

func postMail(t *testing.T, call mailCall, path, words string, fields map[string]any) contracts.Envelope {
	t.Helper()
	body := map[string]any{"source_session": privOwner, "message": words}
	maps.Copy(body, fields)
	answer := call(http.MethodPost, path, marshalled(t, body))
	if answer.Code != http.StatusOK && answer.Code != http.StatusAccepted {
		t.Fatalf("post %q to %s: %d %s", words, path, answer.Code, answer.Body.String())
	}
	var item contracts.Envelope
	if err := json.Unmarshal(answer.Body.Bytes(), &item); err != nil {
		t.Fatalf("decode the answer to %q: %v", words, err)
	}
	return item
}

func storedSender(roles ...string) *contracts.EnvelopeSender {
	return &contracts.EnvelopeSender{SessionID: privOwner, Machine: "test-machine", Cwd: "/private/claimant", Title: "private claimant title", Roles: roles}
}

func requireArrival(t *testing.T, standIn *sessionStandIn, who, words string, want *contracts.EnvelopeSender) contracts.Envelope {
	t.Helper()
	item := standIn.receive(t, 1)[0].item
	if item.PayloadSummary != words || !reflect.DeepEqual(item.Sender, want) {
		t.Fatalf("%s received %q from %+v, want %q from %+v", who, item.PayloadSummary, item.Sender, words, want)
	}
	return item
}

func requireStoredSender(t *testing.T, client *bus.Client, topic string, item contracts.Envelope, want *contracts.EnvelopeSender) {
	t.Helper()
	stored, err := client.JS().GetLastMsg(bus.Stream, topic)
	if err != nil {
		t.Fatalf("read the message stored on %s: %v", topic, err)
	}
	var saved contracts.Envelope
	if err := json.Unmarshal(stored.Data, &saved); err != nil {
		t.Fatalf("decode the message stored on %s: %v", topic, err)
	}
	if saved.EventID != item.EventID || !reflect.DeepEqual(saved.Sender, want) {
		t.Fatalf("stored %s from %+v, want %s from %+v", saved.EventID, saved.Sender, item.EventID, want)
	}
}

func TestTheReadersOfAPlaceDecideWhatItsMessagesSayOfAPrivateSender(t *testing.T) {
	t.Parallel()
	const (
		member      = "ses_mail_member"
		outsider    = "ses_mail_outsider"
		shared      = "ses_mail_shared"
		tokenless   = "ses_mail_tokenless"
		privateRole = "legion-priv-priv-8-architect"
	)
	rig := newPrivateRig(t)
	ownerToken, _ := mailAuthorizationClaimant(t, rig, "PRIV")
	rig.makePrivate(t, "PRIV")
	services := rig.services(t)
	memberToken := rig.personToken(member, "PRIV")
	readers := map[string]*sessionStandIn{
		member:    followMail(t, rig, tokenCall(t, rig, memberToken), member, mailTeamTopic),
		outsider:  followMail(t, rig, tokenCall(t, rig, rig.personToken(outsider, "PUB")), outsider, mailTeamTopic),
		shared:    followMail(t, rig, services["the shared bearer"], shared, mailTeamTopic),
		tokenless: followMail(t, rig, services["open loopback"], tokenless, mailTeamTopic),
	}
	for _, role := range []string{mailPublicRole, privateRole} {
		requireStatus(t, rig.claimAs(t, memberToken, member, role), http.StatusOK, "claim "+role)
	}
	owner := tokenCall(t, rig, ownerToken)
	dispatch := func(method, path, body string) *httptest.ResponseRecorder {
		return rig.callDispatch(t, method, path, body)
	}
	idAlone, whole := &contracts.EnvelopeSender{SessionID: privOwner}, storedSender(privRole)
	for _, row := range []struct {
		name    string
		call    mailCall
		path    string
		fields  map[string]any
		readers []string
		want    *contracts.EnvelopeSender
	}{
		{"a public topic", owner, publishRoute, map[string]any{"topic": mailTeamTopic}, []string{member, outsider, shared, tokenless}, idAlone},
		{"the project's topic", owner, publishRoute, map[string]any{"topic": mailProjectTopic}, nil, whole},
		{"a public role", owner, publishRoute, map[string]any{"topic": contracts.RoleTopicPrefix + mailPublicRole}, []string{member}, idAlone},
		{"the project's role", owner, publishRoute, map[string]any{"topic": contracts.RoleTopicPrefix + privateRole}, []string{member}, whole},
		{"a send marked with a public role", dispatch, sendRoute, map[string]any{"target_session": member, "role": mailPublicRole}, []string{member}, idAlone},
		{"a send marked with the project's role", dispatch, sendRoute, map[string]any{"target_session": member, "role": privateRole}, []string{member}, whole},
		{"a direct message to a member", owner, sendRoute, map[string]any{"target_session": member}, []string{member}, whole},
		{"a direct message to an outsider", owner, sendRoute, map[string]any{"target_session": outsider}, []string{outsider}, idAlone},
		{"a direct message to a session of the shared key", owner, sendRoute, map[string]any{"target_session": shared}, []string{shared}, idAlone},
		{"a direct message to a session without a token", owner, sendRoute, map[string]any{"target_session": tokenless}, []string{tokenless}, idAlone},
	} {
		words := "words on " + row.name
		item := postMail(t, row.call, row.path, words, row.fields)
		if len(row.readers) == 0 {
			requireStoredSender(t, rig.harness.client, row.fields["topic"].(string), item, row.want)
		}
		for _, reader := range row.readers {
			requireArrival(t, readers[reader], reader, words, row.want)
		}
	}
}

func TestASendersRoleOutsideItsReadersProjectsIsLeftOut(t *testing.T) {
	t.Parallel()
	const (
		reader     = "ses_mail_reader"
		publicRole = "legion-pub-pub-1-architect"
		otherRole  = "legion-other-other-1-architect"
	)
	for _, row := range []struct {
		name           string
		private        []string
		senderProjects []string
		secondRole     string
		readerProjects []string
		path           string
		fields         map[string]any
		follows        []string
		want           *contracts.EnvelopeSender
	}{
		{
			name:           "a private and a public project, on a public topic",
			private:        []string{"PRIV"},
			senderProjects: []string{"PRIV", "PUB"},
			secondRole:     publicRole,
			readerProjects: []string{"INFRA"},
			path:           publishRoute,
			fields:         map[string]any{"topic": mailTeamTopic},
			follows:        []string{mailTeamTopic},
			want:           storedSender(publicRole),
		},
		{
			name:           "two private projects, on the second one's topic",
			private:        []string{"PRIV", "OTHER"},
			senderProjects: []string{"PRIV", "OTHER"},
			readerProjects: []string{"OTHER"},
			path:           publishRoute,
			fields:         map[string]any{"topic": "notifications.legion.other.notes"},
			want:           storedSender(),
		},
		{
			name:           "two private projects each, one shared, straight to the reader",
			private:        []string{"PRIV", "OTHER", "THIRD"},
			senderProjects: []string{"PRIV", "OTHER"},
			secondRole:     otherRole,
			readerProjects: []string{"OTHER", "THIRD"},
			path:           sendRoute,
			fields:         map[string]any{"target_session": reader},
			want:           storedSender(otherRole),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			ownerToken, _ := mailAuthorizationClaimant(t, rig, row.senderProjects...)
			if row.secondRole != "" {
				requireStatus(t, rig.claimAs(t, ownerToken, privOwner, row.secondRole), http.StatusOK, "claim "+row.secondRole)
			}
			for _, project := range row.private {
				rig.makePrivate(t, project)
			}
			standIn := followMail(t, rig, tokenCall(t, rig, rig.personToken(reader, row.readerProjects...)), reader, row.follows...)
			item := postMail(t, tokenCall(t, rig, ownerToken), row.path, "words between projects", row.fields)
			if row.path == publishRoute && len(row.follows) == 0 {
				requireStoredSender(t, rig.harness.client, row.fields["topic"].(string), item, row.want)
			} else {
				requireArrival(t, standIn, reader, "words between projects", row.want)
			}
		})
	}
}

func resolveHandOff(t *testing.T, d *listenerDeps, sessionID, words string) {
	t.Helper()
	item := contracts.AgentSendEnvelope(sessionID, "", contracts.Message{Source: "dispatch", SourceSession: privOwner, Text: words})
	item.Payload = messageTo(t, "PUB-7", sessionID, words)
	request := endpointRequest(t, id.New(), resolveRequest(item, sessionID))
	answer := serveDispatchEndpoint(testwait.Context(t), d, logging.New("test"), newEndpointCall(native.DispatchEndpointSendsResolve, request), request)
	if answer.outcome != listenerwire.DispatchOutcomeHandedOff {
		t.Fatalf("Dispatch's send to %s is answered %s (%s), want %s", sessionID, answer.outcome, answer.failure, listenerwire.DispatchOutcomeHandedOff)
	}
}

func TestAHandOffSaysOfItsSenderWhatItsDaemonsProjectMaySee(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	ownerToken, _ := mailAuthorizationClaimant(t, rig, "PRIV")
	inProject := legionAgentEntry("ses_mail_stopped_priv", "PRIV-31", "implementer")
	inProject.LegionProject, inProject.RoleToken = "priv", legionclaim.RoleToken("priv", "PRIV-31", "implementer")
	elsewhere := legionAgentEntry("ses_mail_stopped_pub", "PUB-31", "implementer")
	recordedInProject := legionAgentEntry("ses_mail_recorded_priv", "PRIV-32", "implementer")
	recordedInProject.LegionProject, recordedInProject.RoleToken = "priv", legionclaim.RoleToken("priv", "PRIV-32", "implementer")
	recordedElsewhere := legionAgentEntry("ses_mail_recorded_pub", "PUB-32", "implementer")
	agents := withLegionAgent(t, rig.deps, inProject)
	putLegionAgent(t, agents, elsewhere)
	putLegionAgent(t, agents, recordedInProject)
	putLegionAgent(t, agents, recordedElsewhere)
	registerScoped(t, rig.deps.known, "named:PRIV:fleet@example.com", []string{"PRIV"}, recordedInProject.SessionID, recordedElsewhere.SessionID)
	stateAnswering(t, agents, inProject.LegionProject, true)
	rig.rebuildRoutes()
	rig.makePrivate(t, "PRIV")
	for _, row := range []struct {
		session, project, role string
		want                   *contracts.EnvelopeSender
	}{
		{inProject.SessionID, inProject.LegionProject, inProject.RoleToken, storedSender(privRole)},
		{elsewhere.SessionID, elsewhere.LegionProject, elsewhere.RoleToken, &contracts.EnvelopeSender{SessionID: privOwner}},
		{recordedInProject.SessionID, recordedInProject.LegionProject, recordedInProject.RoleToken, storedSender(privRole)},
		{recordedElsewhere.SessionID, recordedElsewhere.LegionProject, recordedElsewhere.RoleToken, &contracts.EnvelopeSender{SessionID: privOwner}},
	} {
		for _, send := range []struct {
			words  string
			call   mailCall
			fields map[string]any
		}{
			{"straight to a stopped agent", tokenCall(t, rig, ownerToken), map[string]any{"target_session": row.session}},
			{"to a stopped agent's role", func(method, path, body string) *httptest.ResponseRecorder {
				return rig.callDispatch(t, method, path, body)
			}, map[string]any{"target_session": row.session, "role": row.role}},
			{"through Dispatch's endpoint", nil, nil},
		} {
			if send.call == nil {
				resolveHandOff(t, rig.deps, row.session, send.words)
			} else {
				postMail(t, send.call, sendRoute, send.words, send.fields)
			}
			last, err := rig.harness.client.JS().GetLastMsg(bus.Stream, listenerwire.LegionHandoffSubject(row.project, row.session))
			if err != nil {
				t.Fatalf("read what the daemon of %s gets %s: %v", row.project, send.words, err)
			}
			var item contracts.Envelope
			if err := json.Unmarshal(decodeHandoff(t, last.Data).Envelope, &item); err != nil {
				t.Fatalf("decode what the daemon of %s gets: %v", row.project, err)
			}
			if item.PayloadSummary != send.words || !reflect.DeepEqual(item.Sender, row.want) {
				t.Errorf("the daemon of %s gets %q from %+v, want %q from %+v", row.project, item.PayloadSummary, item.Sender, send.words, row.want)
			}
		}
	}
}

func TestADirectMessageToAnAgentWhoseCheckAgedCarriesItsSendersIDAlone(t *testing.T) {
	t.Parallel()
	const reader = "ses_mail_never_again"
	var offset atomic.Int64
	base := time.Now()
	rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time { return base.Add(time.Duration(offset.Load())) }})
	ownerToken, _ := mailAuthorizationClaimant(t, rig, "PRIV")
	rig.makePrivate(t, "PRIV")
	standIn := followMail(t, rig, tokenCall(t, rig, mailTokenAt(rig, reader, base.UnixMilli(), "PRIV")), reader)
	fields := map[string]any{"target_session": reader}
	postMail(t, tokenCall(t, rig, ownerToken), sendRoute, "while the check counts", fields)
	requireArrival(t, standIn, reader, "while the check counts", storedSender(privRole))
	offset.Store(int64(10 * time.Minute))
	rig.read(t)
	postMail(t, tokenCall(t, rig, ownerToken), sendRoute, "ten minutes after the check", fields)
	requireArrival(t, standIn, reader, "ten minutes after the check", &contracts.EnvelopeSender{SessionID: privOwner})
}

func TestAnUnknownListOfPrivateProjectsLeavesASenderItsIDAlone(t *testing.T) {
	t.Parallel()
	const reader = "ses_mail_unknown_list"
	rig := newPrivateRig(t)
	ownerToken, _ := mailAuthorizationClaimant(t, rig, "PRIV")
	rig.makePrivate(t, "PRIV")
	standIn := followMail(t, rig, tokenCall(t, rig, rig.personToken(reader, "PRIV")), reader)
	rig.private.view.Store(nil)
	for path, fields := range map[string]map[string]any{
		publishRoute: {"topic": mailProjectTopic},
		sendRoute:    {"target_session": reader},
	} {
		words := "words without a list by " + path
		item := postMail(t, tokenCall(t, rig, ownerToken), path, words, fields)
		want := &contracts.EnvelopeSender{SessionID: privOwner}
		if path == publishRoute {
			requireStoredSender(t, rig.harness.client, mailProjectTopic, item, want)
		} else {
			requireArrival(t, standIn, reader, words, want)
		}
	}
}

func TestASubagentsMailCarriesWhatItsReaderMaySeeOfItsOwner(t *testing.T) {
	t.Parallel()
	const member, outsider = "ses_mail_alias_member", "ses_mail_alias_outsider"
	rig := newPrivateRig(t)
	alias := taskSubagentOf(privOwner)
	owner := tokenCall(t, rig, rig.personToken(privOwner, "PRIV"))
	requireStatus(t, owner(http.MethodPost, subscribeRoute, marshalled(t, map[string]any{
		"session_id": privOwner,
		"title":      "private claimant title",
		"dir":        "/private/claimant",
		"topics":     []string{contracts.LegacyAgentSubject(alias)},
		"delivery":   map[string]any{"consumer": true, "epoch": "epoch-1"},
	})), http.StatusOK, "register the owner and its subagent")
	requireStatus(t, owner(http.MethodPost, "/v1/roles/set", marshalled(t, map[string]any{"session_id": privOwner, "role": privRole})), http.StatusOK, "claim the private role")
	rig.makePrivate(t, "PRIV")
	for _, row := range []struct {
		reader, project string
		want            *contracts.EnvelopeSender
	}{
		{member, "PRIV", storedSender(privRole)},
		{outsider, "PUB", &contracts.EnvelopeSender{SessionID: privOwner}},
	} {
		standIn := followMail(t, rig, tokenCall(t, rig, rig.personToken(row.reader, row.project)), row.reader)
		postMail(t, owner, sendRoute, "words of a subagent", map[string]any{"target_session": row.reader, "source_session": alias})
		if item := requireArrival(t, standIn, row.reader, "words of a subagent", row.want); item.SourceSession != alias {
			t.Errorf("%s received the subagent's words from source session %q, want %q", row.reader, item.SourceSession, alias)
		}
	}
}

func TestAnAnswerCutsTheStoredSenderToWhatItsCallerMaySee(t *testing.T) {
	t.Parallel()
	const reader = "ses_mail_two_projects"
	rig := newPrivateRig(t)
	mailAuthorizationClaimant(t, rig, "PRIV")
	rig.makePrivate(t, "PRIV")
	standIn := followMail(t, rig, tokenCall(t, rig, rig.personToken(reader, "PRIV", "PUB")), reader)
	shared := mailCall(rig.services(t)["the shared bearer"])
	fields := map[string]any{"target_session": reader, "idempotency_key": "authorization-answer-cut"}
	idAlone := &contracts.EnvelopeSender{SessionID: privOwner}
	first := postMail(t, shared, sendRoute, "words of the shared key", fields)
	requireArrival(t, standIn, reader, "words of the shared key", storedSender(privRole))
	repeat := postMail(t, shared, sendRoute, "words of the shared key", fields)
	for name, answer := range map[string]contracts.Envelope{"the first answer": first, "the repeat's answer": repeat} {
		if !reflect.DeepEqual(answer.Sender, idAlone) {
			t.Errorf("%s to the shared key names the sender %+v, want %+v", name, answer.Sender, idAlone)
		}
	}
	dispatch := postMail(t, func(method, path, body string) *httptest.ResponseRecorder {
		return rig.callDispatch(t, method, path, body)
	}, sendRoute, "words of the shared key", fields)
	if dispatch.EventID != first.EventID || !reflect.DeepEqual(dispatch.Sender, storedSender(privRole)) {
		t.Errorf("Dispatch reads the stored copy as event %s from %+v, want %s from %+v", dispatch.EventID, dispatch.Sender, first.EventID, storedSender(privRole))
	}
}

func TestAnEdgeWithoutAPrivateListStoresAndDeliversOnlyTheSendersID(t *testing.T) {
	t.Parallel()
	const reader, infraRole = "ses_mail_edge_reader", "legion-infra-infra-7-architect"
	projects := []string{"INFRA", "PRIV"}
	rig := newEdgeRigServing(t, projects)
	rig.deps.privateProjects = privateProjectsFor(config.Service{EdgeProjects: projects}, false, rig.harness.client, rig.harness.config.logger, nil)
	if rig.deps.privateProjects != nil {
		t.Fatal("an edge listener constructed a private-project list")
	}
	ownerToken := rig.personToken(privOwner, projects...)
	owner := func(method, path, body string) *httptest.ResponseRecorder {
		return rig.call(t, method, ownerToken, path, body)
	}
	requireStatus(t, owner(http.MethodPost, subscribeRoute, marshalled(t, map[string]any{
		"session_id": privOwner, "title": "private claimant title", "dir": "/private/claimant", "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
	})), http.StatusOK, "register the edge sender")
	for _, role := range []string{privRole, infraRole} {
		requireStatus(t, owner(http.MethodPost, "/v1/roles/set", marshalled(t, map[string]any{"session_id": privOwner, "role": role})), http.StatusOK, "claim "+role)
	}
	standIn := startSessionStandIn(t, rig.url, reader, answerDone)
	requireStatus(t, rig.subscribe(t, rig.personToken(reader, "INFRA"), reader), http.StatusOK, "register the INFRA-only edge reader")
	item := postMail(t, owner, sendRoute, "words through an edge with no private list", map[string]any{"target_session": reader})
	want := &contracts.EnvelopeSender{SessionID: privOwner}
	requireArrival(t, standIn, reader, item.PayloadSummary, want)
	stored, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(reader))
	if err != nil {
		t.Fatalf("read the edge's stored direct message: %v", err)
	}
	var saved contracts.Envelope
	if err := json.Unmarshal(stored.Data, &saved); err != nil {
		t.Fatalf("decode the edge's stored direct message: %v", err)
	}
	if saved.EventID != item.EventID || !reflect.DeepEqual(saved.Sender, want) {
		t.Fatalf("the edge stored %s from %+v, want %s from %+v", saved.EventID, saved.Sender, item.EventID, want)
	}
}
