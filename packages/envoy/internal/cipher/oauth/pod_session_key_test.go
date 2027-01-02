package oauth_test

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

const (
	issuePod = "pod-uid-issue"
	roleA    = "implementer-g1"
	roleB    = "reviewer-g1"
)

func (f *exchangeFixture) registersBound(t *testing.T, of, uid, session, jkt string) {
	t.Helper()
	if _, err := f.provider.RegisterPodSession(context.Background(), registrar, serviceends.Origin{}, oauthstore.PodEvidence{Account: of}, uid, session, jkt, 0); err != nil {
		t.Fatalf("register %s's pod %s for %s bound to %s: %v", of, uid, session, jkt, err)
	}
}

func (f *exchangeFixture) podTrade(t *testing.T, session string) url.Values {
	t.Helper()
	return exchangeForm(f.podToken(t, issuePod, nil), oauthwire.SubjectTokenTypeKubernetes, session)
}

// If this test fails because it is brittle, delete it.
func TestASiblingRoleCannotTradeForAnotherRolesSession(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	kA, kB := newKey(t), newKey(t)
	f.registersBound(t, account, issuePod, roleA, thumbprint(t, kA))
	f.registersBound(t, account, issuePod, roleB, thumbprint(t, kB))

	status, body := f.exchange(t, f.podTrade(t, roleB), kA)
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Fatalf("role A's trade for %s's session = %d %v, want 400 invalid_grant and no token: a sibling role trades only for its own session", roleB, status, body)
	}
	want := "this pod's registration for session '" + roleB + "' is bound to another key; a role trades only for its own session"
	if description, _ := body["error_description"].(string); !strings.Contains(description, want) {
		t.Errorf("the refusal reads %q, want it to say %q", description, want)
	}

	f.introspectsAs(t, f.exchanged(t, f.podTrade(t, roleB), kB), roleB, person, project)
	f.introspectsAs(t, f.exchanged(t, f.podTrade(t, roleA), kA), roleA, person, project)
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // logtest.SetDefault
func TestASiblingRolesRefusedTradeLogsALineOfItsOwn(t *testing.T) {
	logs := capturedLog(t)
	f := newExchangeFixture(t, func(*oauth.Config) {})
	kA, kB := newKey(t), newKey(t)
	f.registersBound(t, account, issuePod, roleA, thumbprint(t, kA))
	f.registersBound(t, account, issuePod, roleB, thumbprint(t, kB))

	sibling := f.podTrade(t, roleB)
	if status, body := f.exchange(t, sibling, kA); status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("role A's trade for %s's session = %d %v, want 400 invalid_grant", roleB, status, body)
	}
	f.exchanged(t, f.podTrade(t, roleB), kB)
	f.exchanged(t, f.podTrade(t, roleA), kA)

	const message = "broker: the token exchange refused a pod's trade proved with a key other than the one its registration for the session is bound to"
	lines := logs.lines(`"msg":"` + message + `"`)
	if len(lines) != 1 {
		t.Fatalf("the refused sibling trade and the two admitted trades logged %d lines %q, want exactly 1, the refusal's own:\n%s",
			len(lines), message, strings.Join(logs.lines(), "\n"))
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &got); err != nil {
		t.Fatalf("the logged line %s: %v", lines[0], err)
	}
	delete(got, "time")
	want := map[string]any{
		"level": "WARN", "msg": message, "principal": kubernetes.Principal(account), "pod": issuePod, "session": roleB,
		"bound_thumbprint": thumbprint(t, kB), "presented_thumbprint": thumbprint(t, kA),
		"person": "none", "member_kind": "unknown", "reason": "the registration of the pod for the session is bound to another key",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the refusal's line = %v, want %v", got, want)
	}
	if subject := sibling.Get("subject_token"); len(logs.lines(subject)) != 0 {
		t.Errorf("a logged line repeats the refused trade's subject token:\n%s", strings.Join(logs.lines(subject), "\n"))
	}
}

func TestARegistrationWithNoThumbprintIsPodBound(t *testing.T) {
	t.Parallel()
	f := newExchangeFixture(t, func(*oauth.Config) {})
	f.registers(t, account, issuePod, roleA)
	for _, key := range []*ecdsa.PrivateKey{newKey(t), newKey(t)} {
		f.introspectsAs(t, f.exchanged(t, f.podTrade(t, roleA), key), roleA, person, project)
	}
}
