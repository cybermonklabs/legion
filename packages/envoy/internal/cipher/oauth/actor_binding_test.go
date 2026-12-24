package oauth_test

import (
	"crypto/ecdsa"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	pilotSession = "pilot-session"
	pilotUID     = "actor-uid"
	pilotOwner   = "theorem-session"
)

func pilotFixture(t *testing.T) *signInFixture {
	t.Helper()
	return pilotFixtureWith(t, func(*oauth.Config) {}, nil)
}

func pilotFixtureWith(t *testing.T, adjust func(*oauth.Config), accounts []kubernetes.AccountEntry) *signInFixture {
	t.Helper()
	return newSignInFixtureWith(t, func(c *oauth.Config) {
		c.Exchange.ActorPilot = &exchange.ActorPilot{Account: signInMachine, Subject: "110" + signInMachine, ActorUID: pilotUID,
			Registrar: registrar, Owner: pilotOwner, Session: pilotSession, Person: person, Project: project}
		adjust(c)
	}, listing(accounts, nil, google.GoogleEntry{
		Account: signInMachine, Service: signInFleet, Project: project, Person: person, Session: pilotSession,
	}))
}

// pilotPaneFixture lists the pilot as a pane registrar beside an ordinary daemon, as a
// misconfigured broker would, so only the pilot fences stand between the pilot and a pane trade.
func pilotPaneFixture(t *testing.T) *signInFixture {
	t.Helper()
	return pilotFixtureWith(t, func(c *oauth.Config) {
		c.Exchange.PaneRegistrars = []identity.Account{
			{Kind: google.Kind, Address: signInMachine},
			{Kind: c.Exchange.Registry.Pods().Kind(), Address: daemonAccount},
		}
	}, []kubernetes.AccountEntry{{Account: daemonAccount, Project: project, Person: person, Session: daemonSession}})
}

// TestPilotRegistersNoPaneSession's ordinary registration takes the name the pilot was refused,
// which a name the refusal left bound to the pilot would refuse as held.
func TestPilotRegistersNoPaneSession(t *testing.T) {
	t.Parallel()
	f := pilotPaneFixture(t)
	jkt := thumbprint(t, newKey(t))
	pilot := google.Principal(signInMachine)
	stored, err := f.provider.RegisterPaneSession(t.Context(), pilot, "pilot-pane", jkt, 1)
	if !errors.Is(err, oauth.ErrMachineRefused) || !strings.Contains(err.Error(), pilot) {
		t.Fatalf("the pilot's pane registration = %+v, %v; want oauth.ErrMachineRefused naming %s", stored, err, pilot)
	}
	if bound, err := f.store.PaneSessionRegistered(t.Context(), pilot, "pilot-pane"); err != nil || bound != "" {
		t.Fatalf("the pilot's refused registration left a live row bound to %q (%v); want none", bound, err)
	}
	stored, err = f.provider.RegisterPaneSession(t.Context(), kubernetes.Principal(daemonAccount), "pilot-pane", jkt, 1)
	if err != nil || !stored.Applied {
		t.Fatalf("the ordinary registrar's pane registration of the name the pilot was refused = %+v, %v; want it applied", stored, err)
	}
}

// TestPilotPaneRowTradesNothing writes the registration rows to the store directly, as a row left
// from before the pilot was configured would be, so the trade's own fence is the one tested.
func TestPilotPaneRowTradesNothing(t *testing.T) {
	t.Parallel()
	f := pilotPaneFixture(t)
	for _, row := range []struct {
		name, machine, session string
		trades                 bool
	}{
		{"pilot", google.Principal(signInMachine), "pilot-pane", false},
		{"ordinary registrar", kubernetes.Principal(daemonAccount), "daemon-pane", true},
	} {
		key := newKey(t)
		if _, err := f.store.RegisterPaneSession(t.Context(), row.machine, row.session, thumbprint(t, key), 1); err != nil {
			t.Fatalf("%s: write the pane registration row: %v", row.name, err)
		}
		status, body := f.exchange(t, exchangeForm(row.machine, oauthwire.SubjectTokenTypePaneSession, row.session), key)
		if row.trades {
			accessTokenOf(t, status, body)
		} else if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
			t.Fatalf("%s's pane trade = %d %v; want 400 invalid_grant and no access token", row.name, status, body)
		}
	}
}

func registerPilot(t *testing.T, f *signInFixture, key *ecdsa.PrivateKey, gen int64) oauthstore.ActorBinding {
	t.Helper()
	b := oauthstore.ActorBinding{ActorUID: pilotUID, Session: pilotSession, Generation: gen, Thumbprint: thumbprint(t, key)}
	b, err := f.provider.RegisterActorBinding(t.Context(), registrar, b)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPilotExchangeRequiresRegisteredKey(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, newKey(t))
	if status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("unregistered key: status=%d, access token issued=%t; want refusal", status, body["access_token"] != nil)
	}
	key := newKey(t)
	registerPilot(t, f, key, 1)
	status, body = f.exchange(t, form, newKey(t))
	if status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("different key: status=%d, access token issued=%t; want refusal", status, body["access_token"] != nil)
	}
	status, body = f.exchange(t, form, key)
	accessTokenOf(t, status, body)
	if body["credential_id"] != nil {
		t.Fatal("pilot exchange issued a machine launcher credential")
	}
}

func TestPilotEndBeforeRegistrationCannotBeUndone(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	binding := oauthstore.ActorBinding{Session: pilotSession, ActorUID: pilotUID, Generation: 1, Thumbprint: thumbprint(t, key)}
	if err := f.provider.EndActorBinding(t.Context(), registrar, binding); err != nil {
		t.Fatalf("end before registration: %v", err)
	}
	if _, err := f.provider.RegisterActorBinding(t.Context(), registrar, binding); !errors.Is(err, oauthstore.ErrActorBindingUnavailable) {
		t.Errorf("delayed registration: got %v, want binding unavailable", err)
	}
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, key)
	if status != http.StatusBadRequest || body["access_token"] != nil {
		t.Fatalf("ended generation: status=%d, access token issued=%t; want refusal", status, body["access_token"] != nil)
	}
	registerPilot(t, f, key, 2)
	status, body = f.exchange(t, form, key)
	accessTokenOf(t, status, body)
}

func TestPilotRenewsThreeTimesWithOnlyTheBoundKey(t *testing.T) {
	t.Parallel()
	f := pilotFixture(t)
	key := newKey(t)
	b := registerPilot(t, f, key, 1)
	path := "/actor-bindings/" + b.ID + "/renew"
	if status, _, _ := f.post(t, path, nil, key); status != http.StatusBadRequest {
		t.Fatalf("renew before bootstrap = %d, want 400", status)
	}
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, key)
	check := func(status int, body map[string]any, generation int64) string {
		t.Helper()
		token := accessTokenOf(t, status, body)
		if body["owner"] != pilotOwner || body["binding_generation"] != float64(generation) {
			t.Fatalf("mint returned owner=%v and binding_generation=%v, want %s and %d", body["owner"], body["binding_generation"], pilotOwner, generation)
		}
		answer := f.introspected(t, token)
		if !answer.Active || answer.Owner != pilotOwner || answer.BindingGeneration != generation || answer.ActorUID != pilotUID ||
			answer.Thumbprint != thumbprint(t, key) || answer.Session != pilotSession || answer.Person != person || len(answer.Projects) != 1 || answer.Projects[0] != project {
			t.Fatalf("actor token introspection: %+v", answer)
		}
		return token
	}
	tokens := []string{check(status, body, 1)}
	if status, _, _ := f.post(t, path, nil, newKey(t)); status != http.StatusBadRequest {
		t.Fatalf("renew with another key = %d, want 400", status)
	}
	for range 3 {
		status, _, body := f.post(t, path, nil, key)
		token := check(status, body, 1)
		if slices.Contains(tokens, token) {
			t.Fatalf("renewal %d reused an access token", len(tokens))
		}
		tokens = append(tokens, token)
	}
	if err := f.provider.EndActorBinding(t.Context(), registrar, b); err != nil {
		t.Fatal(err)
	}
	for i, token := range tokens {
		if answer := f.introspected(t, token); answer.Active {
			t.Errorf("token %d is still active after ending its binding", i)
		}
	}
	if status, _, _ := f.post(t, path, nil, key); status != http.StatusBadRequest {
		t.Fatalf("renew after end = %d, want 400", status)
	}
	next := registerPilot(t, f, key, 2)
	if next.ID == b.ID {
		t.Fatal("a new generation reused the old binding ID")
	}
	status, body = f.exchange(t, form, key)
	token := check(status, body, 2)
	if err := f.provider.EndActorBinding(t.Context(), registrar, b); err != nil {
		t.Fatal(err)
	}
	if answer := f.introspected(t, token); !answer.Active || answer.BindingGeneration != 2 {
		t.Fatalf("ending generation 1 touched the newer token: %+v", answer)
	}
}
