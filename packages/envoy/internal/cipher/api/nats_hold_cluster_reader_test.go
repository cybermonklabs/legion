package api_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsholdwire"
)

const holdClusterReader = "system:serviceaccount:example-ns:example-topology"

func (r *holdRig) withClusterReader() (*oidctest.Issuer, *oidctest.Key) {
	r.t.Helper()
	other := oidctest.New(r.t)
	otherKey := other.PublishKey(r.t, "other-key")
	provider, err := kubernetes.New(kubernetes.Config{
		Issuers: []oidc.NamedIssuer{{Name: "example-cluster", URL: r.issuer.URL()}, {Name: "other-cluster", URL: other.URL()}},
		WaitArm: testwait.BoundArm(r.t),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	tokens := natscallout.PlatformTokens{Verifiers: []identity.CallerVerifier{provider.CallerVerifier([]string{holdNATSAudience})}}
	r.deps.NATSHold.OperatorToken, r.deps.NATSHold.OperatorIssuers = tokens.Verify, []string{"example-cluster"}
	r.deps.NATSHold.ClusterReaders = []api.HoldClusterReader{
		{Account: inCluster(holdOperatorAccount), Issuer: "example-cluster"}, {Account: inCluster(holdClusterReader), Issuer: "example-cluster"},
	}
	r.deps.Callers = []identity.CallerVerifier{provider.CallerVerifier([]string{holdReaderAudience})}
	r.deps.Proof = &proof.Verifier{Skew: time.Minute}
	r.restart()
	return other, otherKey
}

func TestHoldClusterReaderReadsOnlyTheVerifiedRow(t *testing.T) {
	rig := newHoldRig(t)
	other, otherKey := rig.withClusterReader()
	written := rig.bootstrap()
	token := rig.token(holdClusterReader)
	answer := rig.do(http.MethodGet, "/v1/nats-hold", token, nil).require(t, "the listed reader", http.StatusOK, "")
	for _, field := range []string{"gen", "phase", "hold_id", "reason", "updated_at", "signed_at", "sig"} {
		if string(answer.fields[field]) != string(written.fields[field]) {
			t.Errorf("the reader's %s = %s, want the stored %s", field, answer.fields[field], written.fields[field])
		}
	}
	claims := func(issuer *oidctest.Issuer, account, audience string, issued, expires time.Duration) map[string]any {
		out := issuer.Claims(account, audience)
		out["iat"], out["exp"] = time.Now().Add(issued).Unix(), time.Now().Add(expires).Unix()
		return out
	}
	noIssueTime := claims(rig.issuer, holdClusterReader, holdNATSAudience, 0, 10*time.Minute)
	delete(noIssueTime, "iat")
	for name, refused := range map[string]string{
		"the same account of another cluster": other.Mint(t, otherKey, claims(other, holdClusterReader, holdNATSAudience, -5*time.Second, 10*time.Minute)),
		"another account of the cluster":      rig.token("system:serviceaccount:example-ns:unlisted"),
		"another audience":                    rig.issuer.Mint(t, rig.signer, claims(rig.issuer, holdClusterReader, holdReaderAudience, -5*time.Second, 10*time.Minute)),
		"an expired token":                    rig.issuer.Mint(t, rig.signer, claims(rig.issuer, holdClusterReader, holdNATSAudience, -20*time.Minute, -10*time.Minute)),
		"a token of two hours":                rig.issuer.Mint(t, rig.signer, claims(rig.issuer, holdClusterReader, holdNATSAudience, -5*time.Second, 2*time.Hour)),
		"a token with no issue time":          rig.issuer.Mint(t, rig.signer, noIssueTime),
		"a key the issuer never published":    rig.issuer.Mint(t, neverPublished(t), claims(rig.issuer, holdClusterReader, holdNATSAudience, -5*time.Second, 10*time.Minute)),
		"no token":                            "",
	} {
		t.Run(name, func(t *testing.T) {
			got := rig.do(http.MethodGet, "/v1/nats-hold", refused, nil).require(t, name, http.StatusForbidden, "not_operator")
			if got.fields["gen"] != nil || got.fields["current"] != nil {
				t.Fatalf("%s was refused with the row: %s", name, got.body)
			}
		})
	}
	before := rig.holdTables()
	for _, route := range []struct {
		method, path string
		body         any
	}{
		{http.MethodHead, "/v1/nats-hold", nil},
		{http.MethodPut, "/v1/nats-hold", rig.moveBody(1, "prepare", "hold-w")},
		{http.MethodPost, "/v1/nats-hold/restore", rig.restoreBody(2, "released", "")},
		{http.MethodGet, "/v1/nats-hold/records?hold_id=hold-r&kind=done", nil},
		{http.MethodPut, "/v1/nats-hold/records", rig.recordBody("hold-w", "cohort", "cohort", 0, `{"threshold":3}`)},
		{http.MethodDelete, rig.signedDelete("hold-w", "cohort", "cohort", 1), nil},
		{http.MethodGet, "/v1/nats-hold/cutover", nil},
		{http.MethodPut, "/v1/nats-hold/cutover", rig.cutoverBody("session", "done", "hold-w", 3)},
		{http.MethodGet, "/v1/pending?approver=ada@example.com", nil},
		{http.MethodPost, "/v1/github/app-operations", map[string]any{"operation": "getApp"}},
	} {
		got := rig.do(route.method, route.path, token, route.body, http.Header{natsholdwire.SnapshotHeader: {"1"}})
		if got.status != http.StatusForbidden && got.status != http.StatusUnauthorized {
			t.Errorf("the reader's %s %s = %d %s, want a refusal of the caller", route.method, route.path, got.status, got.body)
		}
	}
	if after := rig.holdTables(); after != before {
		t.Fatalf("the reader changed the hold's tables:\nbefore %s\nafter %s", before, after)
	}
	rig.do(http.MethodPut, "/v1/nats-hold", rig.operator(), rig.moveBody(1, "prepare", "hold-w")).
		require(t, "the same move by the operator", http.StatusOK, "")
	if _, err := rig.pool.Exec(context.Background(), `update nats_hold set sig = ''`); err != nil {
		t.Fatal(err)
	}
	rig.do(http.MethodGet, "/v1/nats-hold", rig.operator(), nil).require(t, "a row no key signed, to the operator that is a listed reader too", http.StatusOK, "")
	unsigned := rig.do(http.MethodGet, "/v1/nats-hold", token, nil).require(t, "a row no key signed", http.StatusConflict, "bad_signature")
	if unsigned.fields["gen"] != nil {
		t.Fatalf("the reader was answered a row no key signed: %s", unsigned.body)
	}
}

func TestHoldClusterReaderNeedsNoOperatorAndLeavesTheGoogleReader(t *testing.T) {
	rig := newHoldRig(t)
	google, googleKey := rig.withGoogleReader()
	googleReaders, googleToken := rig.deps.NATSHold.Readers, rig.deps.NATSHold.ReaderToken
	rig.withClusterReader()
	rig.deps.NATSHold.OperatorAccount = identity.Account{}
	rig.deps.NATSHold.Readers, rig.deps.NATSHold.ReaderToken = nil, nil
	rig.restart()
	rig.do(http.MethodGet, "/v1/nats-hold", rig.token(holdClusterReader), nil).require(t, "the cluster's reader alone", http.StatusNotFound, "no_row")
	rig.do(http.MethodGet, "/v1/nats-hold", google.Mint(t, googleKey, holdReaderClaims(google)), nil).
		require(t, "a Google account no setting lists", http.StatusForbidden, "not_operator")

	rig.deps.NATSHold.Readers, rig.deps.NATSHold.ReaderToken = googleReaders, googleToken
	rig.restart()
	rig.do(http.MethodGet, "/v1/nats-hold", rig.token(holdClusterReader), nil).require(t, "the cluster's reader beside Google's", http.StatusNotFound, "no_row")
	rig.do(http.MethodGet, "/v1/nats-hold", google.Mint(t, googleKey, holdReaderClaims(google)), nil).
		require(t, "Google's reader beside the cluster's", http.StatusNotFound, "no_row")
}

func TestHoldClusterReaderAnswersAnUnreadableKeySet503(t *testing.T) {
	rig := newHoldRig(t)
	rig.withClusterReader()
	rig.deps.NATSHold.OperatorAccount = identity.Account{}
	rig.restart()
	rig.issuer.FailKeys(http.StatusServiceUnavailable)
	answeredHoldIssuerUnavailable(t, "the reader's token", bearerCall(t, rig.url, http.MethodGet, "/v1/nats-hold", rig.token(holdClusterReader)))
}
