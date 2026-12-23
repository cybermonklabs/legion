package oauth_test

import (
	"errors"
	"net/http"
	"reflect"
	"testing"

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
	for _, uid := range []string{"pod-uid-runtime", "pod-uid-replacement"} {
		trade := exchangeForm(f.podTokenOf(t, runtimeAccount, uid), oauthwire.SubjectTokenTypeKubernetes, "")
		answer := f.introspected(t, f.exchanged(t, trade, newKey(t)))
		if !answer.Active || answer.Session != runtimeSession || answer.Scope != "legion-runtime" || answer.Service != runtimeAccount || answer.Person != "" || !reflect.DeepEqual(answer.Projects, []string{project}) {
			t.Fatalf("configured runtime exchange: %+v", answer)
		}
		if _, err := ciphertoken.SessionCaller(answer); !errors.Is(err, ciphertoken.ErrNotASession) {
			t.Fatalf("verifier without a runtime policy accepted runtime token: %v", err)
		}
	}
}
