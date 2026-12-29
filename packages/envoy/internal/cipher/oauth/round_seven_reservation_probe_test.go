package oauth_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestFixedAccountExchangeCannotDisplaceALiveActor(t *testing.T) {
	f := pilotFixture(t)
	actor := registerPilot(t, f, newKey(t), 1)
	lapsePilotHold(t, f, "before configuring the name for the other account")
	pilot := google.Principal(signInMachine)

	config, identities := f.config, f.identities
	identities.machines = []google.GoogleEntry{{Account: secondMachine, Service: secondFleet, Session: pilotSession}}
	config.Registry, config.ActorPilot = identities.registry(t), nil
	config.MachineCredentials, config.PersonSignIns = recordCredential, f.record
	replica := newFixtureOn(t, f.dsn, func(c *oauth.Config) { c.Exchange = config })
	unfixed := holdAsAnEarlierConfiguration(t, f)
	reservationPassOf(t, replica, "on the replica fixing the name for a different account")
	expectReleased(t, f, unfixed, "after the different account's reservation pass")

	read := func(when string) (string, bool) {
		t.Helper()
		var holder string
		var forever bool
		if err := f.pool.QueryRow(t.Context(), `select principal, expires_at = 'infinity'::timestamptz
			from oauth_session_bindings where session = $1`, pilotSession).Scan(&holder, &forever); err != nil {
			t.Fatalf("%s: read the hold: %v", when, err)
		}
		return holder, forever
	}
	if holder, forever := read("after reservation"); holder != pilot || forever {
		t.Fatalf("reservation pass gave holder=%q, infinite=%t; want the lapsed pilot hold", holder, forever)
	}
	t.Log("the replica's first reservation pass left the pilot's lapsed hold in place")

	form := exchangeForm(f.machineToken(t, secondMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	status, _, body := replica.post(t, "/token", form, newKey(t))
	if status == http.StatusOK || body["access_token"] != nil {
		t.Errorf("the different account's fixed-name token exchange succeeded (status %d); want refusal while the pilot is live", status)
	}
	if live, err := f.store.ActorBindingForSession(t.Context(), pilotSession); err != nil || live.ID != actor.ID {
		t.Fatalf("the original actor binding is no longer live: %+v, %v", live, err)
	}
	if holder, forever := read("after the other account's trade"); holder != pilot || forever {
		t.Errorf("after the trade the hold is holder=%q, infinite=%t; want the pilot's lapsed hold", holder, forever)
	}

	fresh := f.withoutPilot(t, func(*oauth.Config) {})
	reservationPassOf(t, fresh, "on a fresh replica omitting both accounts")
	if holder, forever := read("after the omitting reservation pass"); holder != pilot || forever {
		t.Errorf("after the omitting pass the hold is holder=%q, infinite=%t; want the pilot's lapsed hold", holder, forever)
	}
}

func TestLegacyActorCanBootstrapAfterItsOwnReservationPassLeavesTheHold(t *testing.T) {
	f := pilotFixture(t)
	key := newKey(t)
	actor := registerPilot(t, f, key, 1)
	if changed, err := f.pool.Exec(t.Context(), `update oauth_actor_bindings set holder = null where id = $1`, actor.ID); err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("model a binding registered by the earlier release: %d rows, %v", changed.RowsAffected(), err)
	}
	lapsePilotHold(t, f, "before the pilot's own first reservation pass")
	reservationPassOf(t, f.fixture, "on the configured pilot's broker with a legacy binding")
	var lapsed bool
	if err := f.pool.QueryRow(t.Context(), `select expires_at <= now() from oauth_session_bindings where session = $1`, pilotSession).Scan(&lapsed); err != nil || !lapsed {
		t.Fatalf("after its own configured pass, the legacy hold is lapsed=%t, %v; want a lapsed hold", lapsed, err)
	}
	form := exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	status, body := f.exchange(t, form, key)
	accessTokenOf(t, status, body)
	pilotHasFixedHold(t, f, "after the legacy pilot's valid bootstrap")
}
