package oauth_test

import (
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

func TestRuntimeScopeComesFromTheProjectsConfiguredWorkload(t *testing.T) {
	t.Parallel()
	const runtimeAccount = "system:serviceaccount:example-ns:runtime"
	const runtimeSession = "legion-runtime:" + project
	f := newExchangeFixture(t, func(*oauth.Config) {}, func(id *identities) {
		id.accounts = append(id.accounts, kubernetes.AccountEntry{Account: runtimeAccount, Person: person, Project: project, Session: runtimeSession})
	})
	// A worker on the same project cannot obtain the configured runtime identity by asking for it.
	name := exchangeForm(f.podToken(t, "pod-uid-worker", nil), oauthwire.SubjectTokenTypeKubernetes, runtimeSession)
	if status, body := f.exchange(t, name, newKey(t)); status != http.StatusBadRequest || body["error"] != "invalid_request" {
		t.Fatalf("worker asking for runtime session: status=%d body=%v", status, body)
	}
	for _, row := range []struct {
		name, uid, scope string
	}{
		{name: "no scope", uid: "pod-uid-runtime"},
		{name: "requests read", uid: "pod-uid-runtime", scope: oauthwire.ScopeRead},
		{name: "replacement pod", uid: "pod-uid-replacement"},
	} {
		t.Run(row.name, func(t *testing.T) {
			trade := exchangeForm(f.podTokenOf(t, runtimeAccount, row.uid), oauthwire.SubjectTokenTypeKubernetes, "")
			if row.scope != "" {
				trade.Set("scope", row.scope)
			}
			key := newKey(t)
			status, body := f.exchange(t, trade, key)
			answer := f.introspected(t, accessTokenOf(t, status, body))
			if body["scope"] != "legion-runtime" || !answer.Active || answer.Session != runtimeSession ||
				answer.Scope != "legion-runtime" || answer.ProjectScope != oauthwire.ProjectScopeNamed ||
				answer.Service != runtimeAccount || answer.Person != "" || !reflect.DeepEqual(answer.Projects, []string{project}) ||
				answer.Thumbprint != thumbprint(t, key) || answer.AsOf != "" {
				t.Fatalf("configured runtime exchange: scope=%v introspection=%+v", body["scope"], answer)
			}
			if _, err := ciphertoken.SessionCaller(answer); !errors.Is(err, ciphertoken.ErrNotASession) {
				t.Fatalf("verifier without a runtime policy accepted runtime token: %v", err)
			}
		})
	}

	key, holder := newKey(t), newKey(t)
	tokenURL := f.url + "/token"
	proofs := func() http.Header {
		return http.Header{
			"DPoP":                     {dpopProof(t, key, tokenURL)},
			oauthwire.HeaderDPoPHolder: {dpopProof(t, holder, tokenURL)},
		}
	}
	runtime := exchangeForm(f.podTokenOf(t, runtimeAccount, "pod-uid-runtime"), oauthwire.SubjectTokenTypeKubernetes, "")
	runtime.Set("scope", oauthwire.ScopeRead)
	status, body := f.postWithHeaders(t, runtime, proofs())
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", oauthwire.HeaderDPoPHolder)
	cut := time.Now().Add(-time.Minute).UTC().Truncate(time.Second)
	runtime.Set(oauthwire.FormAsOf, cut.Format(time.RFC3339))
	status, body = f.exchange(t, runtime, key)
	refusedSaying(t, status, body, http.StatusBadRequest, "invalid_request", oauthwire.FormAsOf)

	reader := f.readPodForm(t)
	reader.Set("scope", oauthwire.ScopeRead)
	reader.Set(oauthwire.FormAsOf, cut.Format(time.RFC3339))
	status, body = f.postWithHeaders(t, reader, proofs())
	answer := f.introspected(t, accessTokenOf(t, status, body))
	if answer.Scope != "read" || answer.Thumbprint != thumbprint(t, holder) || answer.AsOf != cut.Format("2006-01-02T15:04:05.000000Z") {
		t.Fatalf("ordinary read exchange did not honor the holder proof and cut: %+v", answer)
	}
}
