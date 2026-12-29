package oauth_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestReservationPassDoesNotMakeAnUnrelatedTradeHoldPermanent(t *testing.T) {
	f := pilotFixture(t)
	binding := registerPilot(t, f, newKey(t), 1)
	ctx := t.Context()
	pilot := google.Principal(signInMachine)
	claimant := google.Principal(secondMachine)
	changed, err := f.pool.Exec(ctx, `update oauth_session_bindings
		set expires_at = now() - interval '1 second' where session = $1 and principal = $2`, pilotSession, pilot)
	if err != nil || changed.RowsAffected() != 1 {
		t.Fatalf("age the hold an older pass made finite: %d rows, %v", changed.RowsAffected(), err)
	}

	config, identities := f.config, f.identities
	identities.machines = []google.GoogleEntry{{Account: secondMachine, Service: secondFleet}}
	config.Registry, config.ActorPilot = identities.registry(t), nil
	config.MachineCredentials, config.PersonSignIns = recordCredential, f.record
	trading := newFixtureOn(t, f.dsn, func(c *oauth.Config) { c.Exchange = config })
	form := exchangeForm(f.machineToken(t, secondMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
	form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
	status, _, body := trading.post(t, "/token", form, newKey(t))
	accessTokenOf(t, status, body)

	read := func() (holder string, finite bool) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `select principal, isfinite(expires_at) and expires_at > now()
			from oauth_session_bindings where session = $1`, pilotSession).Scan(&holder, &finite); err != nil {
			t.Fatalf("read the traded hold: %v", err)
		}
		return holder, finite
	}
	if holder, finite := read(); holder != claimant || !finite {
		t.Fatalf("after the trade: holder=%q, finite and live=%t; want %q, true", holder, finite, claimant)
	}
	t.Logf("trade returned %d and gave %q a finite live hold", status, claimant)

	fresh := f.withoutPilot(t, func(*oauth.Config) {})
	unfixed := holdAsAnEarlierConfiguration(t, f)
	status, _, body = fresh.post(t, "/token", exchangeForm("unregistered", oauthwire.SubjectTokenTypePaneSession, "unregistered-pane"), newKey(t))
	if status != http.StatusBadRequest || body["error"] != "invalid_grant" {
		t.Fatalf("exchange triggering the fresh pass: %d %v; want 400 invalid_grant", status, body)
	}
	expectReleased(t, f, unfixed, "after the fresh reservation pass")
	if still, err := f.store.ActorBindingForSession(ctx, pilotSession); err != nil || still.ID != binding.ID {
		t.Fatalf("the pilot's actor binding did not stay live: %+v, %v", still, err)
	}
	if holder, finite := read(); holder != claimant || !finite {
		t.Fatalf("after the reservation pass: holder=%q, finite and live=%t; want %q, true", holder, finite, claimant)
	}
}
