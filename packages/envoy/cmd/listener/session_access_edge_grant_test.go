package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchstoretest "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
)

type sessionFinding struct {
	Listed, Conversation bool
	Written              string
}

func standInListener(t *testing.T, sessions map[string]bus.SessionCredential) string {
	t.Helper()
	info := func(session string) listenerwire.SessionInfo {
		return listenerwire.SessionInfo{SessionID: session, State: "live", Title: "A session", Capabilities: []string{rigDeliveryMode}}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		credential, known := sessions[session]
		status, answer := http.StatusOK, any(info(session))
		switch {
		case r.URL.Path == "/v1/sessions":
			var rows []listenerwire.SessionInfo
			for listed := range sessions {
				rows = append(rows, info(listed))
			}
			answer = rows
		case r.URL.Path == "/v1/messages/send":
			var message struct {
				Target string `json:"target_session"`
			}
			if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
				t.Errorf("decode a send: %v", err)
			}
			answer = map[string]string{"event_id": "an-envelope", "recipient": message.Target}
		case !known:
			status, answer = http.StatusNotFound, map[string]string{"error": contracts.NoLiveSession + " " + session}
		case r.URL.Query().Get("view") == listenerwire.SessionAccessView:
			answer = bus.SessionAccessRegistration{SessionID: session, Registration: "a-registration", Credential: &credential}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func TestSessionTransportABrokenInEdgeOnlyHidesASession(t *testing.T) {
	t.Parallel()
	const (
		machine, otherMachine = "edge-outside", "edge-other"

		limited, outsider, member = "limited@example.com", "outsider@example.com", "member@example.com"

		provenInPriv = "00000000-0000-4000-8000-000000002001"
		provenInNone = "00000000-0000-4000-8000-000000002002"
		knownInInfra = "00000000-0000-4000-8000-000000002003"
		asCluster    = "00000000-0000-4000-8000-000000002004"
		asOtherEdge  = "00000000-0000-4000-8000-000000002005"
		missing      = "00000000-0000-4000-8000-000000002009"

		sent = "sent"
	)
	heldToPriv := bus.SessionCredential{Person: limited, Projects: []string{"PRIV"}, Broker: true, HeldTo: "PRIV"}
	heldToInfra := bus.SessionCredential{Person: rigHuman, Projects: []string{"INFRA"}, Broker: true, HeldTo: "INFRA"}
	ofNoProject := bus.SessionCredential{Person: rigHuman, Broker: true}
	registered := map[string]bus.SessionCredential{provenInPriv: heldToPriv, provenInNone: ofNoProject, knownInInfra: heldToInfra}
	provenPriv := heldToPriv.Clone()
	provenPriv.SessionUse = &oauthwire.NumberedUse{
		Kind: oauthwire.UseRecord, Session: provenInPriv, Principal: new("edge-grant-fixture-principal"),
		TokenUse: oauthwire.TokenUse{
			Person: new(limited), Service: new(""), ProjectScope: new("named"), Projects: new([]string{"PRIV"}),
		},
	}
	provenInfra := heldToInfra.Clone()
	provenInfra.SessionUse = &oauthwire.NumberedUse{
		Kind: oauthwire.UseRecord, Session: knownInInfra, Principal: new("edge-grant-fixture-principal"),
		TokenUse: oauthwire.TokenUse{
			Person: new(rigHuman), Service: new(""), ProjectScope: new("named"), Projects: new([]string{"INFRA"}),
		},
	}
	provenNone := ofNoProject.Clone()
	provenNone.SessionUse = &oauthwire.NumberedUse{
		Kind: oauthwire.UseRecord, Session: provenInNone, Principal: new("edge-grant-fixture-principal"),
		TokenUse: oauthwire.TokenUse{Person: new(rigHuman), Service: new(""), ProjectScope: new("person")},
	}

	database := seedPostWriters(t, privOwner)
	dispatchstoretest.CompleteSessionHistory(t, database)
	if _, err := database.Pool.Exec(t.Context(), `insert into people(email, member_kind) values ('`+limited+`', 'restricted');
		insert into project_access(project_key, principal_kind, principal, added_by) values ('PRIV', 'person', '`+limited+`', '{"kind":"user","id":"alice"}')`); err != nil {
		t.Fatal(err)
	}

	var users []testnats.GrantedUser
	admit := func(grant natsgrant.Permissions) (seed string) {
		seed, public := testnats.User(t)
		users = append(users, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
		}})
		return seed
	}
	edgeGrant, err := natsgrant.Edge(machine, []string{"PRIV"})
	if err != nil {
		t.Fatal(err)
	}
	edgeSeed, clusterSeed, dispatchSeed := admit(edgeGrant), admit(natsgrant.Listener("a-cluster-listener")), admit(natsgrant.Dispatch("a-dispatch"))
	server := testnats.StartGranted(t, users...)
	stream, err := bus.ConnectOwningStream([]string{server.AdminURL}, bus.WithReplicas(1), bus.WithEnvironment(testnats.SeedOnly("")))
	if err != nil {
		t.Fatalf("create the stream as the admin: %v", err)
	}
	t.Cleanup(stream.Close)
	serveListenerAccessAs(t, server.URL(), dispatchSeed, server.AdminURL, database, withRecipientAccess(outbox.Deps{}).RecipientMayReadEnvelope)
	clusterListener, err := bus.Connect([]string{server.URL()}, bus.WithName("a-cluster-listener"), bus.WithEnvironment(testnats.SeedOnly(clusterSeed)))
	if err != nil {
		t.Fatalf("connect the listener in the cluster: %v", err)
	}
	t.Cleanup(clusterListener.Close)
	refusals := make(chan error, 8)
	edge, err := testnats.AwaitConnectSeed(t, server.URL(), edgeSeed, natsgo.CustomInboxPrefix(natsgrant.EdgeInboxPrefix(machine)),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) { refusals <- err }))
	if err != nil {
		t.Fatalf("connect as the edge: %v", err)
	}
	t.Cleanup(edge.Close)
	answers, err := edge.SubscribeSync(bus.EdgeSessionAccessReplyPrefix(machine) + ">")
	if err != nil {
		t.Fatal(err)
	}

	publish := func(t *testing.T, subject, reply, session string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"session": session, "credential": heldToPriv, "AtEdge": false})
		if err != nil {
			t.Fatal(err)
		}
		if err := edge.PublishRequest(subject, reply, body); err != nil {
			t.Fatal(err)
		}
	}
	edgeReportsPriv := func(t *testing.T, session string) {
		t.Helper()
		publish(t, bus.EdgeSessionAccessSubject(machine), bus.EdgeSessionAccessReplyPrefix(machine)+"answer", session)
		answer, err := answers.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("the edge's report of %s got no answer: %v", session, err)
		}
		if got, want := string(answer.Data), `{"allowed":true,"settled":false}`; got != want {
			t.Errorf("the edge's report of %s is answered %s, want %s", session, got, want)
		}
	}
	clusterReports := func(t *testing.T, session string, credential bus.SessionCredential) {
		t.Helper()
		answer, err := bus.NewDispatchSessionAccess(clusterListener).Request(testwait.Context(t), bus.DispatchSessionAccessRequest{Session: session, Credential: &credential})
		if err != nil || !answer.Allowed {
			t.Fatalf("the cluster listener's report of %s is answered %+v (%v), want it allowed", session, answer, err)
		}
	}

	source := agentstream.NewMemory()
	for session := range registered {
		source.SetHistory(session, "cursor", agentstream.Frame(`{"v":1,"kind":"history","session_id":"`+session+`","frames":[{"kind":"opaque","seq":1}]}`))
	}
	tokenFile := accountTokenFile(t, "a token that the stand-in listener does not read")
	dispatch := queueingDispatchMux(t, database, standInListener(t, registered), nil, nil, func(input *dispatchapi.DepsInput) {
		input.AgentStream = source
		input.ListenerTakeoverWindow = rigTakeoverWindow
		presentAccountToken(input, tokenFile)
	})
	writesOn := map[string]string{limited: "PRIV-1", outsider: "INFRA-1"}
	find := func(t *testing.T, person, session string) sessionFinding {
		t.Helper()
		call := func(method, path string, body any) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			dispatch.ServeHTTP(response, dispatchRequest(t, method, path, body, rigUserHeader, person))
			return response
		}
		var found sessionFinding
		if person != limited {
			agents := call(http.MethodGet, "/api/v1/agents", nil)
			requireStatus(t, agents, http.StatusOK, person+" lists the agents")
			found.Listed = slices.ContainsFunc(decodeRigBody[[]listenerwire.SessionInfo](t, agents), func(agent listenerwire.SessionInfo) bool {
				return agent.SessionID == session
			})
		}
		history := call(http.MethodGet, "/api/v2/agents/"+session+"/stream/history?before=cursor", nil)
		found.Conversation = history.Code == http.StatusOK
		if !found.Conversation {
			requireStatus(t, history, http.StatusConflict, person+" reads the conversation of "+session)
		}
		issue, writes := writesOn[person]
		if !writes {
			return found
		}
		written := call(http.MethodPost, "/api/v2/issues/"+issue+"/messages",
			map[string]any{"body": "Please check the build.", "target": "session:" + session, "delivery": rigDeliveryMode})
		if written.Code != http.StatusCreated {
			found.Written = fmt.Sprintf("%d %s", written.Code, decodeRigBody[struct{ Code string }](t, written).Code)
			return found
		}
		message := "/api/v2/messages/" + decodeRigBody[struct{ ID string }](t, written).ID
		found.Written = testwait.Until(t, person+"'s message to "+session+" to end", func() (string, bool) {
			read := call(http.MethodGet, message, nil)
			requireStatus(t, read, http.StatusOK, person+" reads the message")
			deliveries := decodeRigBody[struct{ Deliveries []rigDelivery }](t, read).Deliveries
			if len(deliveries) != 1 {
				t.Fatalf("the message to %s has the deliveries %+v, want one", session, deliveries)
			}
			end := deliveries[0].State
			if deliveries[0].Error != nil {
				end += ": " + strings.ReplaceAll(*deliveries[0].Error, session, "<session>")
			}
			return end, deliveries[0].State != "pending"
		})
		return found
	}
	requireFindings := func(t *testing.T, when, session string, want map[string]sessionFinding) {
		t.Helper()
		for person, finding := range want {
			if got := find(t, person, session); got != finding {
				t.Errorf("%s %s gets %+v of the session, want %+v", when, person, got, finding)
			}
		}
	}
	nothing := map[string]sessionFinding{limited: find(t, limited, missing), outsider: find(t, outsider, missing)}
	for person, finding := range nothing {
		if finding.Listed || finding.Conversation || !strings.Contains(finding.Written, contracts.NoLiveSession) {
			t.Fatalf("%s gets %+v of a session that does not exist, want nothing", person, finding)
		}
	}

	for _, refused := range []struct{ name, subject, replies, session string }{
		{"the cluster's subject", bus.DispatchSessionAccessSubject, bus.DispatchSessionAccessReplyPrefix, asCluster},
		{"another edge's subject", bus.EdgeSessionAccessSubject(otherMachine), bus.EdgeSessionAccessReplyPrefix(otherMachine), asOtherEdge},
	} {
		t.Run("the server refuses its report on "+refused.name, func(t *testing.T) {
			publish(t, refused.subject, refused.replies+"answer", refused.session)
			refusal := testwait.Receive(t, "the server's refusal", refusals)
			if want := fmt.Sprintf("Permissions Violation for Publish to %q", refused.subject); !strings.Contains(refusal.Error(), want) {
				t.Errorf("the server says %q, want %q", refusal, want)
			}
			var recorded bool
			if err := database.Pool.QueryRow(t.Context(), `select exists (select from agent_sessions where id = $1)`, refused.session).Scan(&recorded); err != nil || recorded {
				t.Errorf("Dispatch recorded the refused report: %t (%v), want no row", recorded, err)
			}
		})
	}

	for _, row := range []struct {
		name, session string
		proof         bus.SessionCredential
		proven        map[string]sessionFinding
	}{
		{"the credential that the edge reported", provenInPriv, provenPriv, map[string]sessionFinding{
			limited: {Conversation: true, Written: sent}, outsider: nothing[outsider], member: {Listed: true, Conversation: true},
		}},
		{"a credential of no project", provenInNone, provenNone, map[string]sessionFinding{
			limited: nothing[limited], outsider: {Listed: true, Written: sent}, member: {Listed: true, Conversation: true},
		}},
	} {
		t.Run("a session without a row, then proven by "+row.name, func(t *testing.T) {
			edgeReportsPriv(t, row.session)
			requireFindings(t, "after the edge's report", row.session, map[string]sessionFinding{
				limited: {Written: "503 ENVOY_UNAVAILABLE"}, outsider: nothing[outsider], member: {Listed: true},
			})
			clusterReports(t, row.session, row.proof)
			requireFindings(t, "after the cluster listener's report", row.session, row.proven)
		})
	}

	t.Run("a known session of INFRA", func(t *testing.T) {
		clusterReports(t, knownInInfra, provenInfra)
		requireFindings(t, "before the edge's report", knownInInfra, map[string]sessionFinding{
			limited: nothing[limited], outsider: {Listed: true, Conversation: true, Written: sent}, member: {Listed: true, Conversation: true},
		})
		edgeReportsPriv(t, knownInInfra)
		requireFindings(t, "after the edge's report", knownInInfra, map[string]sessionFinding{
			limited: nothing[limited], outsider: {Listed: true, Written: sent}, member: {Listed: true, Conversation: true},
		})
	})
}
