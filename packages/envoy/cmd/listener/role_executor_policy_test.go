package main

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestExecutorHolderPolicyUsesAttemptLeadersAndPreservesAbsenceRules(t *testing.T) {
	e, owner := executorRig(t)
	ctx := testwait.Context(t)
	reader := executorHolderPolicy(e.cfg.client, e.cfg)
	claims, err := bus.OpenKeyValue(ctx, owner.Connection(), owner.JS(), bus.RoleClaimBucket)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := bus.OpenKeyValue(ctx, owner.Connection(), owner.JS(), bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	const role, holder = "executor-policy", "ses_executor_policy"
	if _, err := claims.PutWithin(ctx, role, []byte(`{"holder_session_id":"ses_executor_policy","client_instance_id":"policy-process"}`)); err != nil {
		t.Fatal(err)
	}
	entry := session.SessionEntry{SessionID: holder, MachineID: "policy-machine", UpdatedAt: time.Now().UnixMilli(), Projects: []string{}}
	body, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sessions.PutWithin(ctx, holder, body); err != nil {
		t.Fatal(err)
	}
	resolved, err := reader(ctx, role)
	if err != nil || resolved.State != roles.Live || resolved.Holder != holder || resolved.HolderClientInstanceID != "policy-process" {
		t.Fatalf("attempt leader policy = %+v, %v", resolved, err)
	}
	if err := sessions.Delete(holder); err != nil {
		t.Fatal(err)
	}
	resolved, err = reader(ctx, role)
	if err != nil || resolved.Holder != holder || resolved.HolderState != session.Gone {
		t.Fatalf("deleted holder registration = %+v, %v", resolved, err)
	}
	if _, err := sessions.PutWithin(ctx, holder, []byte(`{"session_id":"ses_another","machine_id":"policy-machine","updated_at":1,"projects":[]}`)); err != nil {
		t.Fatal(err)
	}
	resolved, err = reader(ctx, role)
	if err != nil || resolved.HolderState != session.Gone {
		t.Fatalf("malformed holder registration = %+v, %v", resolved, err)
	}
	if err := claims.Delete(role); err != nil {
		t.Fatal(err)
	}
	resolved, err = reader(ctx, role)
	if err != nil || resolved.State != roles.Unclaimed {
		t.Fatalf("deleted role claim = %+v, %v", resolved, err)
	}
	if _, err := claims.PutWithin(ctx, role, []byte(`{"holder_session_id":"ses_never_registered"}`)); err != nil {
		t.Fatal(err)
	}
	resolved, err = reader(ctx, role)
	if err != nil || resolved.Holder != "ses_never_registered" || resolved.HolderState != session.Gone {
		t.Fatalf("unlisted holder registration = %+v, %v", resolved, err)
	}
	if _, err := claims.PutWithin(ctx, role, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := reader(ctx, role); !errors.Is(err, store.ErrMalformedRoleClaim) {
		t.Fatalf("malformed claim = %v", err)
	}
	if _, err := claims.PutWithin(ctx, role, []byte(holder)); err != nil {
		t.Fatal(err)
	}
	if _, err := reader(ctx, "executor-policy-missing"); err != nil {
		t.Fatalf("leader-confirmed missing claim = %v", err)
	}
	e.cfg.client.Connection().Close()
	if _, err := reader(ctx, role); err == nil || errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("ended attempt used the ordinary owner's policy connection or treated loss as absence: %v", err)
	}
	if !owner.Connected() {
		t.Fatal("policy attempt loss closed the ordinary owner")
	}
}
