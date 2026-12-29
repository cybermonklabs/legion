package api_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
)

func TestTesterBindingPersonSources(t *testing.T) {
	t.Run("legacy pane", func(t *testing.T) {
		ts := newProfiledTestServer(t, "", func(*api.Deps) {}, ciphertest.WithPaneRegistrar(otherPersonPaneAccount, otherPerson, otherPersonSession))
		const name = "tester-legacy-pane-binding"
		machine := kubernetes.Principal(ciphertest.DaemonExchangeAccount)
		key := newSigningKey(t)
		thumbprint := thumbprintOf(t, key)
		ownerToken := ts.machineToken(t, ciphertest.DaemonExchangeAccount, "legacy-pane-owner")
		ts.registersPane(t, "legacy machine's registration", ownerToken, name, thumbprint, 1,
			wirePaneSession{Machine: machine, Session: name, Thumbprint: thumbprint, Generation: 1})
		// Restore the stored state that migration 0073 preserved for old registrations.
		if row, err := ts.Store.Pool.Exec(t.Context(), `update pane_session_registrars set person = null where session_name = $1`, name); err != nil || row.RowsAffected() != 1 {
			t.Fatalf("prepare the legacy registrar row: %v %v", row, err)
		}
		otherToken := ts.machineToken(t, otherPersonPaneAccount, "legacy-pane-registrant")
		otherThumbprint := thumbprintOf(t, newSigningKey(t))
		const code = "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR"
		controlStatus, controlBody := ts.registerPane(t, otherToken, name, otherThumbprint, 1)
		control := decode[wireError](t, controlBody)
		if controlStatus != http.StatusConflict || control.Code != code || strings.Contains(control.Error, "live session binding") {
			t.Fatalf("before a pane trade, want a pane-ownership refusal: %d %s", controlStatus, controlBody)
		}
		t.Logf("before pane trade: registrant HTTP %d, description %q", controlStatus, control.Error)
		ts.paneTrades(t, "the legacy pane trades under its existing registration", key, machine, name)
		var pane, personNull bool
		var holder, registrar string
		const state = `select b.principal, b.pane, r.machine, r.person is null from oauth_session_bindings b join pane_session_registrars r on r.session_name = b.session where b.session = $1 and b.expires_at > now()`
		if err := ts.Store.Pool.QueryRow(t.Context(), state, name).Scan(&holder, &pane, &registrar, &personNull); err != nil || !pane || !personNull || holder != machine || registrar != machine {
			t.Fatalf("want an unexpired pane binding and a registrar with NULL person: holder=%s pane=%t registrar=%s person_null=%t error=%v", holder, pane, registrar, personNull, err)
		}
		status, body := ts.registerPane(t, otherToken, name, otherThumbprint, 1)
		refusal := decode[wireError](t, body)
		if status != http.StatusConflict || refusal.Code != code || !strings.Contains(refusal.Error, "live session binding") {
			t.Fatalf("after the pane trade, want a live-binding refusal: %d %s", status, body)
		}
		t.Logf("after pane trade: pane=%t registrar.person IS NULL=%t, registrant HTTP %d %s, description %q", pane, personNull, status, refusal.Code, refusal.Error)
	})

	t.Run("remapped actor", func(t *testing.T) {
		r := newPilotRig(t)
		if status, body := r.register(t, testPilot.Person); status != http.StatusOK {
			t.Fatalf("register original pilot: %d %s", status, body)
		}
		changed := testPilot
		changed.Session = "tester-remapped-pilot"
		changed.Person = otherPerson
		changed.ActorUID = "tester-remapped-uid"
		deps := r.deps
		deps.OAuth = ciphertest.NewOAuthProvider(t, r.Store, r.podIssuer,
			ciphertest.WithGoogleIssuer(r.google), ciphertest.WithActorPilot(changed))
		mux := http.NewServeMux()
		api.Register(mux, deps)
		server := httptest.NewServer(mux)
		t.Cleanup(server.Close)
		replica := &testServer{URL: server.URL}
		oldBinding, err := r.sessions.ActorBindingForSession(t.Context(), testPilot.Session)
		if err != nil || oldBinding.Person != ciphertest.ExchangePerson || oldBinding.Person == changed.Person {
			t.Fatalf("want original actor binding for the machine's person and a different configured person: %v %v", oldBinding, err)
		}
		token := r.machineToken(t, ciphertest.DaemonExchangeAccount, "tester-original-pilot-person")
		status, body := replica.registerPane(t, token, testPilot.Session, thumbprintOf(t, newSigningKey(t)), 1)
		refusal := decode[wireError](t, body)
		if status != http.StatusConflict || refusal.Code != "SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR" || !strings.Contains(refusal.Error, "live session binding") {
			t.Fatalf("want the live-binding refusal: %d %s", status, body)
		}
		t.Logf("grant and registering machine: %s; replica maps holder to %s; registrant HTTP %d %s, description %q", oldBinding.Person, changed.Person, status, refusal.Code, refusal.Error)
	})
}
