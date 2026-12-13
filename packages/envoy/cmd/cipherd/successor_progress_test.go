package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipherclient"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/podclient"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestASuccessorThatWouldNotEndLaterInsertsNothing(t *testing.T) {
	t.Parallel()
	rig := newGrantProtocolRig(t, false)
	var schema string
	var fixed time.Time
	if err := rig.db.QueryRow(t.Context(), `select current_schema(), clock_timestamp()`).Scan(&schema, &fixed); err != nil {
		t.Fatal(err)
	}
	setClock := func(at time.Time) {
		t.Helper()
		statement := fmt.Sprintf(`create or replace function %s.now() returns timestamptz language sql stable as $$ select '%s'::timestamptz $$`, pgx.Identifier{schema}.Sanitize(), at.UTC().Format(time.RFC3339Nano))
		if _, err := rig.db.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	setClock(fixed)
	database, err := url.Parse(rig.db.Config().ConnString())
	if err != nil {
		t.Fatal("the isolated database URL could not be parsed")
	}
	query := database.Query()
	query.Set("search_path", schema+",pg_catalog")
	database.RawQuery = query.Encode()
	broker := startBroker(t, brokerOptions{Env: append(append([]string{}, rig.env...), "BROKER_DATABASE_URL="+database.String())})
	rig.pods.Base = "http://" + broker.Addr
	first := protocolGranted(t, rig.pods, rig.pod, "CONCURRENT_KEY", 3600, "")
	_, end, _ := protocolGrantTimes(t, rig.db, first.GrantID)
	if !end.Equal(fixed.Add(time.Hour)) {
		t.Fatalf("predecessor expiry = %s, want held clock plus lifetime %s", end, fixed.Add(time.Hour))
	}
	counts := func() [3]int {
		t.Helper()
		var n [3]int
		if err := rig.db.QueryRow(t.Context(), `select (select count(*) from requests), (select count(*) from grants), (select count(*) from audit)`).Scan(&n[0], &n[1], &n[2]); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := counts()
	ctx := testwait.Context(t)
	tx := protocolHoldNames(t, ctx, rig)
	request := podclient.Request{Names: []string{"CONCURRENT_KEY"}, LifetimeSeconds: new(3600), Replaces: first.GrantID}
	a, b := protocolStartRequest(t, ctx, rig, request), protocolStartRequest(t, ctx, rig, request)
	protocolAwaitLocked(t, ctx, tx, 2)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, answers := range []<-chan protocolResult{a, b} {
		answer := protocolRead(t, ctx, answers)
		var refusal struct {
			Code              string    `json:"code"`
			ReplacedExpiresAt time.Time `json:"replaced_expires_at"`
		}
		if err := json.Unmarshal(answer.body, &refusal); err != nil {
			t.Fatal(err)
		}
		typed := cipherclient.SuccessorNotLater(answer.body)
		if typed == nil || !typed.ReplacedExpiresAt.Equal(end) {
			t.Fatalf("typed no-progress refusal = %v; want replaced expiry %s", typed, end)
		}
		if answer.status != http.StatusConflict || refusal.Code != "SUCCESSOR_NOT_LATER" || !refusal.ReplacedExpiresAt.Equal(end) {
			t.Fatalf("non-advancing successor = %d %s; want 409 SUCCESSOR_NOT_LATER naming %s", answer.status, answer.body, end)
		}
	}
	if after := counts(); after != before {
		t.Fatalf("non-advancing successors changed request/grant/audit counts: before=%v after=%v", before, after)
	}
	if status, body := rig.pods.Signed(rig.pod, http.MethodPost, "/v1/grants/"+first.GrantID+"/values", nil); status != http.StatusOK {
		t.Fatalf("predecessor release after 409 = %d (body length %d)", status, len(body))
	}
	setClock(fixed.Add(time.Second))
	successor := protocolGranted(t, rig.pods, rig.pod, "CONCURRENT_KEY", 3600, first.GrantID)
	_, successorEnd, revoked := protocolGrantTimes(t, rig.db, successor.GrantID)
	if revoked || successor.GrantID == first.GrantID || !successorEnd.After(end) {
		t.Fatalf("clock advancement did not yield a later successor: end=%s predecessor=%s revoked=%t", successorEnd, end, revoked)
	}
	var count int
	if err := rig.db.QueryRow(context.Background(), `select count(*) from grants where enrollment_id=$1`, rig.pod.EnrollmentID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("grants after the clock advanced = %d, %v; want predecessor and one successor", count, err)
	}
}
