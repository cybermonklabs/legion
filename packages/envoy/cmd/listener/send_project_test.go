package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestASendWithAProjectIsHeldToTheCallersGrant(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	rig.deps.dispatchPrincipal = testDispatchPrincipal
	for _, row := range []struct {
		name, principal, project, scope, payload string
		projects                                 []string
		broker, edge, absent                     bool
		status                                   int
	}{
		{name: "Dispatch project", principal: testDispatchPrincipal, project: "INFRA", status: 200},
		{name: "Dispatch no-project", principal: testDispatchPrincipal, project: contracts.NoProject, status: 200},
		{name: "named broker token", broker: true, scope: ciphertoken.ProjectScopeNamed, projects: []string{"INFRA"}, project: "INFRA", status: 403},
		{name: "person broker token", broker: true, scope: ciphertoken.ProjectScopePerson, projects: []string{"INFRA"}, project: "INFRA", status: 403},
		{name: "no credential proves no caller grant", project: "INFRA", status: 403},
		{name: "another OIDC principal", principal: "system:serviceaccount:example-ns:other", project: "INFRA", status: 403},
		{name: "edge project", broker: true, edge: true, scope: ciphertoken.ProjectScopeNamed, projects: []string{"INFRA"}, project: "INFRA", status: 403},
		{name: "edge no-project", broker: true, edge: true, scope: ciphertoken.ProjectScopeNamed, projects: []string{"INFRA"}, project: contracts.NoProject, status: 403},
		{name: "lowercase", principal: testDispatchPrincipal, project: "infra", status: 400},
		{name: "dotted", principal: testDispatchPrincipal, project: "INFRA.X", status: 400},
		{name: "single wildcard", principal: testDispatchPrincipal, project: "*", status: 400},
		{name: "tail wildcard", principal: testDispatchPrincipal, project: ">", status: 400},
		{name: "absent with no credential", absent: true, status: 200},
		{name: "absent from Dispatch", absent: true, principal: testDispatchPrincipal, status: 200},
		{name: "absent from Dispatch with payload project", absent: true, principal: testDispatchPrincipal, payload: `{"project":"INFRA"}`, status: 200},
		{name: "absent from Dispatch with payload issue", absent: true, principal: testDispatchPrincipal, payload: `{"issue_key":"INFRA-12"}`, status: 200},
		{name: "absent with payload project", absent: true, payload: `{"project":"INFRA"}`, status: 200},
		{name: "absent with payload issue", absent: true, payload: `{"issue_key":"INFRA-12"}`, status: 200},
		{name: "absent with enrollment project", absent: true, broker: true, scope: ciphertoken.ProjectScopeNamed, projects: []string{"INFRA"}, status: 200},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := "ses_project_" + id.New()
			if err := rig.deps.sessions.Put(target, session.SessionEntry{MachineID: "test-machine", Projects: []string{"INFRA"}, SelfSubscribed: true}); err != nil {
				t.Fatal(err)
			}
			fields := map[string]any{"idempotency_key": id.New()}
			if !row.absent {
				fields["project"] = row.project
			}
			if row.payload != "" {
				fields["payload"] = row.payload
			}
			request := rig.sendRequestFrom(t, "ses_project_sender", target, fields)
			ctx := request.Context()
			if row.principal != "" {
				ctx = withVerifiedPrincipal(ctx, row.principal)
			}
			if row.broker {
				ctx = withBrokerCaller(ctx, ciphertoken.Caller{Session: "ses_project_sender", ProjectScope: row.scope, Projects: row.projects})
			}
			if row.edge {
				ctx = withEdgeHold(ctx, logging.New("test"))
			}
			answer := serveLimited(t, rig.mux, rig.harness.logs.String, request.WithContext(ctx))
			answer.requireStatus(t, row.name, row.status)
			if row.status != http.StatusOK {
				var refusal listenerwire.APIError
				if err := json.Unmarshal([]byte(answer.raw), &refusal); err != nil {
					t.Fatal(err)
				}
				if !slices.Equal(refusal.Expected, []string{"project"}) {
					t.Fatalf("refusal %s does not name only project", answer.raw)
				}
				if row.status == http.StatusForbidden && refusal.Code != listenerwire.CodeProjectNotGranted {
					t.Fatalf("refusal %s does not carry project_not_granted", answer.raw)
				}
				if got := storedAgentCopies(t, rig.harness.client, target); got != 0 {
					t.Fatalf("refused send stored %d messages", got)
				}
				return
			}
			var sent listenerwire.SendResponse
			if err := json.Unmarshal([]byte(answer.raw), &sent); err != nil {
				t.Fatal(err)
			}
			want := contracts.LegacyAgentSubject(target)
			if !row.absent {
				want = contracts.AgentSubject(row.project, target)
			}
			if sent.Topic != want {
				t.Fatalf("topic %q, want %q", sent.Topic, want)
			}
			stored, err := rig.harness.client.JS().GetLastMsg(bus.Stream, want)
			if err != nil {
				t.Fatalf("read the stored send: %v", err)
			}
			if stored.Subject != want || stored.Header.Get(natsgo.MsgIdHdr) != bus.ForwardMsgID(sent.DedupeKey, contracts.LegacyAgentSubject(target)) {
				t.Fatalf("stored subject %q, id %q; want %q under the legacy subject's id", stored.Subject, stored.Header.Get(natsgo.MsgIdHdr), want)
			}
		})
	}
}

func storedAgentCopies(t *testing.T, client *bus.Client, target string) uint64 {
	t.Helper()
	var copies uint64
	for _, form := range contracts.TopicForms(contracts.LegacyAgentSubject(target)) {
		info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: form})
		if err != nil {
			t.Fatal(err)
		}
		for _, count := range info.State.Subjects {
			copies += count
		}
	}
	return copies
}

func TestAnOlderListenerIgnoresTheProjectField(t *testing.T) {
	t.Parallel()
	// This is the base SendRequest's shape; its decoder leaves unknown JSON fields alone.
	var older struct {
		listenerwire.MessageBody
		TargetSession string `json:"target_session,omitempty"`
		ConnectedOnly bool   `json:"connected_only,omitempty"`
		Role          string `json:"role,omitempty"`
		KeepFor       string `json:"keep_for,omitempty"`
	}
	request := postJSON("/v1/messages/send", `{"project":"INFRA","target_session":"ses_older","message":"hello"}`)
	status, reason := readAPIBody(httptest.NewRecorder(), request.WithContext(context.Background()), &older)
	if status != 0 || older.TargetSession != "ses_older" || older.Message != "hello" {
		t.Fatalf("older decode = %d %s %+v", status, reason, older)
	}
}
