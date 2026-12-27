package api

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/privacyanswer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestListenerSessionUseCommitsBeforeAcknowledgementAndAuthorizationIsNotUse(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	seedSessionProjects(t, database, "FIRST", "SECOND")
	ctx := context.Background()
	first := listenerwire.SessionCredential{Person: "alice", Projects: []string{"FIRST"}, Broker: true, HeldTo: "FIRST"}
	authorize := func(context.Context, store.Queryer, model.Actor, contracts.Envelope) (bool, error) { return true, nil }
	request := bus.DispatchSessionAccessRequest{Session: "listener-only-user", Credential: &first}
	answer, err := listenerSessionAccess(ctx, database, authorize, request)
	if err != nil || !answer.Allowed {
		t.Fatalf("report answer %+v, %v", answer, err)
	}
	wantSessionUse(t, database, request.Session, "FIRST", "broker", "alice", "FIRST")
	second := listenerwire.SessionCredential{Person: "bob", Projects: []string{"SECOND"}, Broker: true, HeldTo: "SECOND"}
	request.Credential = &second
	request.Item = &contracts.Envelope{Source: "dispatch"}
	answer, err = listenerSessionAccess(ctx, database, authorize, request)
	if err != nil || !answer.Allowed {
		t.Fatalf("authorization answer %+v, %v", answer, err)
	}
	wantSessionUse(t, database, request.Session, "FIRST", "broker", "alice", "FIRST")
	request.Item = nil
	answer, err = listenerSessionAccess(ctx, database, authorize, request)
	if err != nil || !answer.Allowed {
		t.Fatalf("second report answer %+v, %v", answer, err)
	}
	wantSessionUse(t, database, request.Session, "FIRST", "broker", "", "FIRST", "SECOND")
}

func TestPrivacyAnswerIncludesClosingPrivateAndRestrictedMembership(t *testing.T) {
	t.Parallel()
	_, database, _ := newTestServer(t, testServerOptions{})
	seedSessionProjects(t, database, "STATUS")
	for _, step := range []struct {
		name      string
		statement string
		public    bool
	}{
		{"public", "", true},
		{"first preparation", `insert into project_privacy_preparations(project_key, revision, state, asked_by, asked_at) values ('STATUS', 1, 'preparing', 'alice', now())`, false},
		{"cancelled latest preparation", `insert into project_privacy_preparations(project_key, revision, state, asked_by, asked_at) values ('STATUS', 2, 'cancelled', 'alice', now())`, true},
		{"committed latest preparation", `insert into project_privacy_preparations(project_key, revision, state, asked_by, asked_at) values ('STATUS', 3, 'committed', 'alice', now())`, false},
		{"retired preparation", `insert into project_privacy_preparations(project_key, revision, state, asked_by, asked_at) values ('STATUS', 4, 'cancelled', 'alice', now())`, true},
		{"private project", `update projects set visibility = 'private' where key = 'STATUS'`, false},
		{"restricted member in otherwise public deployment", `update projects set visibility = 'public' where key = 'STATUS'; insert into people(email, member_kind) values ('status@example.com', 'restricted')`, false},
		{"full membership restored", `update people set member_kind = 'full' where email = 'status@example.com'`, true},
	} {
		t.Run(step.name, func(t *testing.T) {
			if step.statement != "" {
				if _, err := database.Pool.Exec(t.Context(), step.statement); err != nil {
					t.Fatal(err)
				}
			}
			required, err := privacyanswer.Required(t.Context(), database.Pool)
			if err != nil || !required != step.public {
				t.Fatalf("restriction required=%t, %v; public=%t, want %t", required, err, !required, step.public)
			}
		})
	}
}
