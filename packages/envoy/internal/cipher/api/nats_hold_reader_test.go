package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const holdGoogleReader = "example-reader@example-project.iam.gserviceaccount.com"
const holdReaderAudience = "broker-readers"

func (r *holdRig) withGoogleReader() (*oidctest.Issuer, *oidctest.Key) {
	r.t.Helper()
	issuer := oidctest.New(r.t)
	key := issuer.PublishKey(r.t, "reader-key")
	keys, err := oidc.NewKeys(context.Background(), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(r.t)))
	if err != nil {
		r.t.Fatal(err)
	}
	verifier := googleCaller(r.t, issuer.URL(), keys, holdReaderAudience)
	r.deps.NATSHold.Readers = []identity.Account{ofGoogle(holdGoogleReader)}
	r.deps.NATSHold.ReaderToken = verifier.VerifyCaller
	r.deps.Callers = []identity.CallerVerifier{verifier}
	r.deps.Proof = &proof.Verifier{Skew: time.Minute}
	r.restart()
	return issuer, key
}

func holdReaderClaims(issuer *oidctest.Issuer) map[string]any {
	claims := issuer.Claims("1234567890", holdReaderAudience)
	claims["email"], claims["email_verified"] = holdGoogleReader, true
	claims["iat"], claims["exp"] = time.Now().Add(-5*time.Second).Unix(), time.Now().Add(50*time.Minute).Unix()
	return claims
}

func TestHoldReaderReadsOnlyAVerifiedSnapshot(t *testing.T) {
	rig := newHoldRig(t)
	issuer, key := rig.withGoogleReader()
	token := issuer.Mint(t, key, holdReaderClaims(issuer))
	written := rig.bootstrap()
	if len(written.fields) != 8 {
		t.Fatalf("operator write changed its signed-row contract: %s", written.body)
	}
	answer := rig.do(http.MethodGet, "/v1/nats-hold", token, nil).require(t, "the listed Google reader", http.StatusOK, "")
	for _, field := range []string{"gen", "phase", "hold_id", "reason", "updated_at", "updated_by", "signed_at", "sig"} {
		if string(answer.fields[field]) != string(written.fields[field]) {
			t.Errorf("reader changed stored %s: got %s want %s", field, answer.fields[field], written.fields[field])
		}
	}
	var databaseNow time.Time
	if err := rig.pool.QueryRow(context.Background(), `select now()`).Scan(&databaseNow); err != nil {
		t.Fatal(err)
	}
	now, err := time.Parse(time.RFC3339Nano, answer.str("now"))
	updated, updatedErr := time.Parse(time.RFC3339Nano, answer.str("updated_at"))
	if err != nil || updatedErr != nil || now.Before(updated) || now.After(databaseNow) {
		t.Fatalf("reader database clock = %q with updated_at %q and later DB now %s", answer.str("now"), answer.str("updated_at"), databaseNow)
	}
	if answer.str("effective_phase") != "released" || answer.str("effective_reason") != "" || answer.str("effective_at") != answer.str("updated_at") {
		t.Fatalf("ordinary effective metadata = %s", answer.body)
	}
	for name, change := range map[string]func(map[string]any){
		"missing audience":   func(c map[string]any) { delete(c, "aud") },
		"wrong audience":     func(c map[string]any) { c["aud"] = "elsewhere" },
		"missing email":      func(c map[string]any) { delete(c, "email") },
		"unverified email":   func(c map[string]any) { c["email_verified"] = false },
		"unlisted caller":    func(c map[string]any) { c["email"] = "other-reader@example-project.iam.gserviceaccount.com" },
		"missing issue time": func(c map[string]any) { delete(c, "iat") },
		"long token":         func(c map[string]any) { c["exp"] = time.Now().Add(2 * time.Hour).Unix() },
	} {
		t.Run(name, func(t *testing.T) {
			claims := holdReaderClaims(issuer)
			change(claims)
			got := rig.do(http.MethodGet, "/v1/nats-hold", issuer.Mint(t, key, claims), nil)
			if got.status != http.StatusForbidden || got.fields["gen"] != nil || got.fields["current"] != nil {
				t.Fatalf("%s = %d %s, want refusal without row", name, got.status, got.body)
			}
		})
	}
	stranger := oidctest.New(t)
	strangerKey := stranger.PublishKey(t, "stranger")
	rig.do(http.MethodGet, "/v1/nats-hold", stranger.Mint(t, strangerKey, holdReaderClaims(stranger)), nil).
		require(t, "another issuer", http.StatusForbidden, "")
	rig.do(http.MethodGet, "/v1/nats-hold", "", nil).require(t, "no token", http.StatusForbidden, "")
	for _, route := range []struct{ method, path string }{
		{http.MethodHead, "/v1/nats-hold"},
		{http.MethodGet, "/v1/nats-hold/records?hold_id=hold-r&kind=done"},
		{http.MethodGet, "/v1/nats-hold/cutover"},
		{http.MethodGet, "/v1/pending?approver=ada@example.com"},
	} {
		got := rig.do(route.method, route.path, token, nil)
		if got.status != http.StatusForbidden {
			t.Errorf("reader %s %s = %d %s, want 403", route.method, route.path, got.status, got.body)
		}
	}
	t.Run("each write with the body the operator's write takes", func(t *testing.T) {
		writes := newHoldRig(t)
		issuer, key := writes.withGoogleReader()
		token := issuer.Mint(t, key, holdReaderClaims(issuer))
		refusedThenAccepted := func(method, path string, body any, accepted int) {
			t.Helper()
			before := writes.holdTables()
			refused := writes.do(method, path, token, body)
			if refused.status != http.StatusForbidden || refused.str("error") != "not_operator" {
				t.Errorf("reader %s %s = %d %s, want 403 not_operator", method, path, refused.status, refused.body)
			}
			if after := writes.holdTables(); after != before {
				t.Fatalf("reader %s %s changed hold tables:\nbefore %s\nafter %s", method, path, before, after)
			}
			writes.do(method, path, writes.operator(), body).require(t, "the operator's "+method+" "+path+" with the reader's body", accepted, "")
		}
		refusedThenAccepted(http.MethodPost, "/v1/nats-hold/restore", writes.restoreBody(1, "released", ""), http.StatusOK)
		refusedThenAccepted(http.MethodPut, "/v1/nats-hold", writes.moveBody(1, "prepare", "hold-w"), http.StatusOK)
		refusedThenAccepted(http.MethodPut, "/v1/nats-hold/records", writes.recordBody("hold-w", "cohort", "cohort", 0, `{"threshold":3}`), http.StatusOK)
		refusedThenAccepted(http.MethodDelete, writes.signedDelete("hold-w", "cohort", "cohort", 1), nil, http.StatusNoContent)
		writes.move(2, "held", "hold-w")
		refusedThenAccepted(http.MethodPut, "/v1/nats-hold/cutover", writes.cutoverBody("session", "done", "hold-w", 3), http.StatusOK)
	})
	appOperation := map[string]any{"operation": "getApp"}
	t.Run("the same call from a reader BROKER_API_ACCOUNTS lists", func(t *testing.T) {
		listed := newHoldRig(t)
		issuer, key := listed.withGoogleReader()
		listed.deps.APIAccounts = map[identity.Account]api.Account{ofGoogle(holdGoogleReader): ciphertest.Caller(t, "legion-daemond")}
		listed.restart()
		got := listed.do(http.MethodPost, "/v1/github/app-operations", issuer.Mint(t, key, holdReaderClaims(issuer)), appOperation)
		if got.status != http.StatusServiceUnavailable || got.str("code") != "APP_OPERATIONS_UNBOUND" {
			t.Fatalf("listed reader POST /v1/github/app-operations = %d %s, want 503 APP_OPERATIONS_UNBOUND, the route's own answer on a rig that binds no App", got.status, got.body)
		}
	})
	if got := rig.do(http.MethodPost, "/v1/github/app-operations", token, appOperation); got.status != http.StatusForbidden || got.str("code") != "ACCOUNT_NOT_LISTED" {
		t.Fatalf("reader POST /v1/github/app-operations = %d %s, want 403 ACCOUNT_NOT_LISTED: a hold reader is no BROKER_API_ACCOUNTS caller", got.status, got.body)
	}
	if _, err := rig.pool.Exec(context.Background(), `update nats_hold set sig = ''`); err != nil {
		t.Fatal(err)
	}
	bad := rig.do(http.MethodGet, "/v1/nats-hold", token, nil)
	if bad.status != http.StatusConflict || bad.str("error") != "bad_signature" || bad.fields["gen"] != nil || bad.fields["current"] != nil {
		t.Fatalf("unverified reader row = %d %s, want 409 bad_signature without row", bad.status, bad.body)
	}
	operatorRaw := rig.do(http.MethodGet, "/v1/nats-hold", rig.operator(), nil).
		require(t, "operator still receives signed fields to verify itself", http.StatusOK, "")
	if operatorRaw.num("gen") != 1 || operatorRaw.str("sig") != "" {
		t.Fatalf("operator raw-row contract changed: %s", operatorRaw.body)
	}
	var sig string
	if err := json.Unmarshal(written.fields["sig"], &sig); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(context.Background(), `update nats_hold set sig = $1`, sig); err != nil {
		t.Fatal(err)
	}
	rig.move(1, "prepare", "hold-r")
	if _, err := rig.pool.Exec(context.Background(), `update nats_hold set gen = 1, phase = 'released', hold_id = '', signed_at = $1, sig = $2`, written.str("signed_at"), sig); err != nil {
		t.Fatal(err)
	}
	below := rig.do(http.MethodGet, "/v1/nats-hold", token, nil)
	if below.status != http.StatusConflict || below.str("error") != "below_floor" || below.fields["gen"] != nil || below.fields["current"] != nil {
		t.Fatalf("reader row below floor = %d %s, want 409 below_floor without row", below.status, below.body)
	}
}

func TestHoldReaderNoRowSaysWhetherCalloutReadsHold(t *testing.T) {
	for _, holdRead := range []bool{false, true} {
		rig := newHoldRig(t)
		issuer, key := rig.withGoogleReader()
		rig.deps.NATSHold.HoldRead = holdRead
		rig.restart()
		for _, token := range []string{issuer.Mint(t, key, holdReaderClaims(issuer)), rig.operator()} {
			answer := rig.do(http.MethodGet, "/v1/nats-hold", token, nil).require(t, "absent row", http.StatusNotFound, "no_row")
			var value *bool
			if err := json.Unmarshal(answer.fields["hold_read"], &value); err != nil || value == nil || *value != holdRead {
				t.Fatalf("no_row with HoldRead=%v = %s, want required matching boolean", holdRead, answer.body)
			}
		}
	}
}

func TestHoldReaderAnswersAnUnreadableGoogleKeySet503(t *testing.T) {
	rig := newHoldRig(t)
	issuer, key := rig.withGoogleReader()
	issuer.FailKeys(http.StatusServiceUnavailable)
	answeredHoldIssuerUnavailable(t, "Google reader with unreadable key set", bearerCall(t, rig.url, http.MethodGet, "/v1/nats-hold", issuer.Mint(t, key, holdReaderClaims(issuer))))
}
