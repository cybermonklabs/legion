package oauth_test

import (
	"crypto/ecdsa"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	pilotSession = "pilot-session"
	pilotUID     = "actor-uid"
	pilotOwner   = "theorem-session"

	fixedAccount = "system:serviceaccount:example-ns:example-fixed"
	fixedSession = "example-fixed-session"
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
// misconfigured broker would, so only the pilot fences stand between the pilot and a pane trade. A
// third entry, no registrar, fixes a session of its own.
func pilotPaneFixture(t *testing.T) *signInFixture {
	t.Helper()
	return pilotFixtureWith(t, func(c *oauth.Config) {
		c.Exchange.PaneRegistrars = []identity.Account{
			{Kind: google.Kind, Address: signInMachine},
			{Kind: c.Exchange.Registry.Pods().Kind(), Address: daemonAccount},
		}
	}, []kubernetes.AccountEntry{
		{Account: daemonAccount, Project: project, Person: person, Session: daemonSession},
		{Account: fixedAccount, Project: project, Person: person, Session: fixedSession},
	})
}

// TestPilotRegistersNoPaneSession's ordinary registration takes the name the pilot was refused,
// which a name the refusal left bound to the pilot would refuse as held. The ordinary registrar's
// registration of a session another entry fixes, the pilot's or another machine's, is refused
// exchange.ErrSessionInvalid and writes no row.
func TestPilotRegistersNoPaneSession(t *testing.T) {
	t.Parallel()
	f := pilotPaneFixture(t)
	jkt := thumbprint(t, newKey(t))
	pilot, daemon := google.Principal(signInMachine), kubernetes.Principal(daemonAccount)
	stored, err := f.provider.RegisterPaneSession(t.Context(), pilot, "pilot-pane", jkt, 1)
	if !errors.Is(err, oauth.ErrMachineRefused) || !strings.Contains(err.Error(), pilot) {
		t.Fatalf("the pilot's pane registration = %+v, %v; want oauth.ErrMachineRefused naming %s", stored, err, pilot)
	}
	if bound, err := f.store.PaneSessionRegistered(t.Context(), pilot, "pilot-pane"); err != nil || bound != "" {
		t.Fatalf("the pilot's refused registration left a live row bound to %q (%v); want none", bound, err)
	}
	stored, err = f.provider.RegisterPaneSession(t.Context(), daemon, "pilot-pane", jkt, 1)
	if err != nil || !stored.Applied {
		t.Fatalf("the ordinary registrar's pane registration of the name the pilot was refused = %+v, %v; want it applied", stored, err)
	}
	for _, fixed := range []string{pilotSession, fixedSession} {
		stored, err := f.provider.RegisterPaneSession(t.Context(), daemon, fixed, jkt, 1)
		if !errors.Is(err, exchange.ErrSessionInvalid) {
			t.Errorf("the ordinary registrar's pane registration of %s, a session another entry fixes = %+v, %v; want exchange.ErrSessionInvalid", fixed, stored, err)
		}
		if bound, err := f.store.PaneSessionRegistered(t.Context(), daemon, fixed); err != nil || bound != "" {
			t.Errorf("the refused registration of %s left a live row bound to %q (%v); want none", fixed, bound, err)
		}
	}
}

// TestPilotPaneRowTradesNothing writes the registration rows to the store directly, as a row left
// from before the pilot was configured, or before registration refused a session an entry fixes,
// would be, so the trade's own fence is the one tested. The ordinary registrar's first trade
// reserves each fixed session name for its entry; that hold has lapsed by the trade under the name,
// so the fixed claim at mint, which the hold makes, does not refuse it. Each refused trade gets the
// answer of a trade under a session no registration names, so a caller cannot tell them apart.
func TestPilotPaneRowTradesNothing(t *testing.T) {
	t.Parallel()
	f := pilotPaneFixture(t)
	daemon := kubernetes.Principal(daemonAccount)
	var unregistered map[string]any
	for _, row := range []struct {
		name, machine, session string
		trades                 bool
	}{
		{"ordinary registrar", daemon, "daemon-pane", true},
		{"pilot", google.Principal(signInMachine), "pilot-pane", false},
		{"ordinary registrar under the pilot's session", daemon, pilotSession, false},
		{"ordinary registrar under another machine's fixed session", daemon, fixedSession, false},
	} {
		key := newKey(t)
		if _, err := f.store.RegisterPaneSession(t.Context(), row.machine, row.session, thumbprint(t, key), 1); err != nil {
			t.Fatalf("%s: write the pane registration row: %v", row.name, err)
		}
		if row.session == pilotSession || row.session == fixedSession {
			lapsed, err := f.pool.Exec(t.Context(), `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, row.session)
			if err != nil || lapsed.RowsAffected() != 1 {
				t.Fatalf("%s: lapse the entry's hold on its session name: %d rows, %v; want 1", row.name, lapsed.RowsAffected(), err)
			}
		}
		status, body := f.exchange(t, exchangeForm(row.machine, oauthwire.SubjectTokenTypePaneSession, row.session), key)
		if row.trades {
			accessTokenOf(t, status, body)
			_, unregistered = f.exchange(t, exchangeForm(row.machine, oauthwire.SubjectTokenTypePaneSession, "never-registered-pane"), key)
			continue
		}
		if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
			t.Fatalf("%s's pane trade = %d %v; want 400 invalid_grant and no access token", row.name, status, body)
		}
		if !reflect.DeepEqual(body, unregistered) {
			t.Errorf("%s's pane trade answered %v; want the answer of a trade under a session no registration names, %v", row.name, body, unregistered)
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

// TestPilotRegistrationTakesTheSessionName gives another account a live claim on the pilot's name
// before the registration, as the session's home before its move holds one. It then ages every
// finite claim on the name, so a hold that ends with that claim lets another account in.
func TestPilotRegistrationTakesTheSessionName(t *testing.T) {
	t.Parallel()
	f := pilotFixtureWith(t, func(*oauth.Config) {}, []kubernetes.AccountEntry{
		{Account: account, Project: project, Person: person},
		{Account: otherAccount, Project: project, Person: person},
	})
	ctx := t.Context()
	if _, err := f.store.BindSession(ctx, pilotSession, kubernetes.Principal(account), false, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.registers(t, account, "prior-pod", pilotSession)
	f.registers(t, otherAccount, "other-pod", pilotSession)
	pilotKey := newKey(t)
	registerPilot(t, f, pilotKey, 1)
	var holder string
	var forever bool
	if err := f.pool.QueryRow(ctx, `select principal, expires_at = 'infinity'::timestamptz from oauth_session_bindings where session = $1`,
		pilotSession).Scan(&holder, &forever); err != nil || holder != google.Principal(signInMachine) || !forever {
		t.Errorf("after the pilot's registration its session name is held by %q with no expiry: %t (%v); want %s with no expiry",
			holder, forever, err, google.Principal(signInMachine))
	}
	refused := func(trade string, form url.Values) {
		t.Helper()
		if status, body := f.exchange(t, form, newKey(t)); status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
			t.Errorf("%s after the pilot's registration = %d %v; want 400 invalid_grant and no access token", trade, status, body)
		}
	}
	other := exchangeForm(f.podTokenOf(t, otherAccount, "other-pod"), oauthwire.SubjectTokenTypeKubernetes, pilotSession)
	refused("the earlier holder's trade", exchangeForm(f.podTokenOf(t, account, "prior-pod"), oauthwire.SubjectTokenTypeKubernetes, pilotSession))
	refused("another account's trade", other)
	if _, err := f.pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second'
		where session = $1 and expires_at <> 'infinity'::timestamptz`, pilotSession); err != nil {
		t.Fatal(err)
	}
	refused("another account's trade once every finite claim on the name lapsed", other)
	status, body := f.exchange(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), pilotKey)
	accessTokenOf(t, status, body)
	if body["owner"] != pilotOwner || body["binding_generation"] != float64(1) {
		t.Errorf("the pilot's bound exchange returned owner=%v and binding_generation=%v, want %s and 1", body["owner"], body["binding_generation"], pilotOwner)
	}
	if holder, err := f.store.SessionHolder(ctx, pilotSession); err != nil || holder != google.Principal(signInMachine) {
		t.Errorf("after the pilot's bound exchange its session name is held by %q (%v), want %s", holder, err, google.Principal(signInMachine))
	}
}

// TestTheSweepKeepsAHoldRegisteredWhileItWaits starts the sweep while the registration that
// replaces a lapsed claim holds its row lock, so the sweep selected the row as lapsed and deletes
// it only after the hold commits.
func TestTheSweepKeepsAHoldRegisteredWhileItWaits(t *testing.T) {
	t.Parallel()
	f := pilotFixtureWith(t, func(*oauth.Config) {}, []kubernetes.AccountEntry{{Account: otherAccount, Project: project, Person: person}})
	ctx := t.Context()
	if _, err := f.store.BindSession(ctx, pilotSession, kubernetes.Principal(otherAccount), false, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	f.registers(t, otherAccount, "other-pod", pilotSession)
	if _, err := f.pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, pilotSession); err != nil {
		t.Fatal(err)
	}
	tx, err := f.store.BeginTX(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.store.Rollback(tx) }()
	if _, err := f.provider.RegisterActorBinding(tx, registrar, oauthstore.ActorBinding{
		ActorUID: pilotUID, Session: pilotSession, Generation: 1, Thumbprint: thumbprint(t, newKey(t))}); err != nil {
		t.Fatal(err)
	}
	swept := make(chan error, 1)
	go func() { swept <- f.store.Sweep(ctx) }()
	waitForLockOn(t, f, "delete from oauth_session_bindings%")
	if err := f.store.Commit(tx); err != nil {
		t.Fatal(err)
	}
	if err := <-swept; err != nil {
		t.Fatal(err)
	}
	var holder string
	var forever bool
	if err := f.pool.QueryRow(ctx, `select principal, expires_at = 'infinity'::timestamptz from oauth_session_bindings where session = $1`,
		pilotSession).Scan(&holder, &forever); err != nil || holder != google.Principal(signInMachine) || !forever {
		t.Errorf("after the sweep the session name is held by %q with no expiry: %t (%v); want %s with no expiry",
			holder, forever, err, google.Principal(signInMachine))
	}
	form := exchangeForm(f.podTokenOf(t, otherAccount, "other-pod"), oauthwire.SubjectTokenTypeKubernetes, pilotSession)
	if status, body := f.exchange(t, form, newKey(t)); status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
		t.Errorf("another account's trade after the sweep = %d %v; want 400 invalid_grant and no access token", status, body)
	}
}

func waitForLockOn(t *testing.T, f *signInFixture, query string) {
	t.Helper()
	for waiting := 0; waiting == 0; time.Sleep(10 * time.Millisecond) {
		if err := f.pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database()
			and wait_event_type = 'Lock' and query like $1`, query).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheRegistrationWarnsOfTheHolderAConcurrentTradeRevived holds the lapsed claim's row lock in
// an ordinary trade's transaction while the registration starts, and revives the claim before it
// commits, so a registration that read the holder without that lock takes the name unreported.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (logtest.SetDefault, logtest.Swap, slog.SetDefault).
func TestTheRegistrationWarnsOfTheHolderAConcurrentTradeRevived(t *testing.T) {
	capture := &logtest.Recorder{}
	logtest.SetDefault(t, capture)
	f := pilotFixture(t)
	ctx := t.Context()
	revived := kubernetes.Principal(otherAccount)
	if _, err := f.store.BindSession(ctx, pilotSession, revived, false, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() - interval '1 second' where session = $1`, pilotSession); err != nil {
		t.Fatal(err)
	}
	trade, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = trade.Rollback(ctx) }()
	if _, err := trade.Exec(ctx, `select 1 from oauth_session_bindings where session = $1 for update`, pilotSession); err != nil {
		t.Fatal(err)
	}
	registered := make(chan error, 1)
	go func() {
		_, err := f.provider.RegisterActorBinding(ctx, registrar, oauthstore.ActorBinding{
			ActorUID: pilotUID, Session: pilotSession, Generation: 1, Thumbprint: thumbprint(t, newKey(t))})
		registered <- err
	}()
	waitForLockOn(t, f, "%oauth_session_bindings%")
	if _, err := trade.Exec(ctx, `update oauth_session_bindings set expires_at = now() + interval '1 hour' where session = $1`, pilotSession); err != nil {
		t.Fatal(err)
	}
	if err := trade.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-registered; err != nil {
		t.Fatal(err)
	}
	var from []string
	for _, record := range capture.Records() {
		if record.Level != slog.LevelWarn {
			continue
		}
		fields := map[string]string{}
		record.Attrs(func(a slog.Attr) bool {
			fields[a.Key] = a.Value.String()
			return true
		})
		if fields["session"] == pilotSession && fields["generation"] == "1" {
			from = append(from, fields["from"])
		}
	}
	if !slices.Equal(from, []string{revived}) {
		t.Errorf("the registration's warnings for %s named holders %q, want one naming %s", pilotSession, from, revived)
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
