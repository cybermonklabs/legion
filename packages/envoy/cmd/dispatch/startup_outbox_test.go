package main

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheOutboxDepsJudgeCopiesThroughTheRegisteredServersRule(t *testing.T) {
	t.Parallel()
	var startup startupState
	deps := startup.roleHolderDeps(&store.Store{})
	if deps.WriterJudge == nil {
		t.Fatal("outbox and write-recipients would run without a judge")
	}
	writer := model.Actor{Kind: "user", ID: "writer"}
	route := model.Route{Kind: "role", ID: "legion-private-priv-1-reviewer"}
	issue := new("T-1")
	artifact := new("document-id")
	if allowed, err := deps.WriterJudge(t.Context(), writer, issue, artifact)(route); allowed || err == nil {
		t.Fatalf("before API registration: allowed=%t, error=%v; want a retryable error", allowed, err)
	}
	var calls int
	judge := func(_ context.Context, gotWriter model.Actor, gotIssue, gotArtifact *string) func(model.Route) (bool, error) {
		return func(gotRoute model.Route) (bool, error) {
			calls++
			if !gotWriter.SameAs(writer) || gotIssue != issue || gotArtifact != artifact || gotRoute != route {
				t.Errorf("API judge got %v, %v, %v, %v", gotWriter, gotIssue, gotArtifact, gotRoute)
			}
			return false, nil
		}
	}
	startup.writerJudge.Store(&judge)
	if allowed, err := deps.WriterJudge(t.Context(), writer, issue, artifact)(route); allowed || err != nil || calls != 1 {
		t.Fatalf("after API registration: allowed=%t, error=%v, API calls=%d; want false, nil, one call", allowed, err, calls)
	}
}

func TestTheOutboxDepsReadControllerRolesFromTheSuppliedStore(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	if _, err := db.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee)
			values ('ACCT', 'Accounts', 'owner');
		insert into legion_settings (project, state_url, created_by)
			values ('ACCT', 'https://daemon.example/v1/state', '{"kind":"user","id":"owner"}');
		insert into legion_current (project, issue_key, field, value, observed_at)
			values ('ACCT', '', 'settings', '{"project":"Night Shift"}', now());
	`); err != nil {
		t.Fatal(err)
	}
	var startup startupState
	deps := startup.roleHolderDeps(db)
	if deps.ReadControllerRoles == nil {
		t.Fatal("the outbox and write-recipient resolver have no controller-role reader")
	}
	roles, err := deps.ReadControllerRoles(t.Context())
	if err != nil || len(roles) != 1 || !slices.Equal(roles["legion-nightshift-controller"], []string{"ACCT"}) {
		t.Fatalf("controller roles = (%v, %v), want the daemon's recorded role for ACCT", roles, err)
	}
}
