//go:build testhooks

package api

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
)

// A presented broker token decides even when a valid cookie rides beside it. A project-scoped
// broker session that can read the document joins read-only, not as the writable cookie's person.
// An inactive token and a limited read-only broker token get the broker token's refusal.
func TestADocumentSocketUpgradePresentingATokenBesideACookieIsTheTokens(t *testing.T) {
	t.Parallel()
	rig := newDocumentSocketTokenRig(t, time.Hour, clocktest.New(time.Now()))
	rig.createSpec(t)
	url := "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/" + rig.artifactID
	for _, beside := range []struct {
		name   string
		answer func(jkt string) ciphertoken.Introspection
		status int
		code   string
	}{
		{"an inactive broker token", nil, http.StatusUnauthorized, "BROKER_TOKEN_NOT_ACTIVE"},
		{"a limited read-only broker token", readOnlyToken, http.StatusForbidden, "READ_ONLY_TOKEN"},
		{"an eligible project-scoped broker session", liveNamedToken, http.StatusSwitchingProtocols, ""},
	} {
		caller := newBrokerCaller(t)
		var session string
		token := "a-token-beside-the-cookie: " + beside.name
		if beside.answer != nil {
			answer := beside.answer(caller.jkt)
			session = answer.Session
			rig.broker.Says(token, answer)
		}
		headers := presentedHeaders(caller.presenting(t, http.MethodGet, "/ws/doc/"+rig.artifactID, token, nil))
		looked := rig.logins.looked.Load()
		if beside.status == http.StatusSwitchingProtocols {
			peer := rig.openDocument(t, rig.artifactID, true, headers)
			if scope := tokenMessageScope(t, peer); scope != "readonly" {
				t.Errorf("%s beside a valid cookie: scope %q, want readonly", beside.name, scope)
			}
			registered := rig.documents.ConnectedActors(rig.artifactID)
			if len(registered) != 1 || registered[0].Kind != "session" || registered[0].ID != session {
				t.Fatalf("room registered %+v, want the broker session %q alone, not the cookie's person", registered, session)
			}
			requireEditDropped(t, rig.database, peer, rig.artifactID, "Typed through the project-scoped broker session beside a cookie.")
			peer.closeAndWait(t)
		} else if status, heard, code := documentSocketAnswer(t, url, http.Header{
			"Authorization": headers.Values("Authorization"), "DPoP": headers.Values("DPoP"),
			"Cookie": {rig.cookie.Name + "=" + rig.cookie.Value},
		}); code != beside.code || status != beside.status {
			t.Errorf("%s beside a valid cookie: %d %s, want %d %s", beside.name, status, heard, beside.status, beside.code)
		}
		if got := rig.logins.looked.Load() - looked; got != 0 {
			t.Errorf("%s read the cookie %d times, want none", beside.name, got)
		}
	}
}
