package oauth_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

func TestRound8ConfiguredExchangeRespectsLiveActorBinding(t *testing.T) {
	for _, row := range []struct {
		name  string
		swept bool
	}{{name: "lapsed"}, {name: "swept", swept: true}} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			f := pilotFixture(t)
			binding := registerPilot(t, f, newKey(t), 1)
			lapsePilotHold(t, f, "before a remapped replica starts")
			wantHolder := google.Principal(signInMachine)
			if row.swept {
				if err := f.store.Sweep(ctx); err != nil {
					t.Fatal(err)
				}
				wantHolder = ""
			}
			config, identities := f.config, f.identities
			identities.machines = []google.GoogleEntry{{Account: secondMachine, Service: secondFleet, Session: pilotSession}}
			config.Registry, config.ActorPilot = identities.registry(t), nil
			config.MachineCredentials, config.PersonSignIns = recordCredential, f.record
			replica := newFixtureOn(t, f.dsn, func(c *oauth.Config) { c.Exchange = config })
			checkHold := func(when string, fatal bool) {
				t.Helper()
				var holder string
				var permanent bool
				if err := f.pool.QueryRow(ctx, `select coalesce((select principal from oauth_session_bindings where session = $1), ''),
					exists(select 1 from oauth_session_bindings where session = $1 and expires_at = 'infinity'::timestamptz)`,
					pilotSession).Scan(&holder, &permanent); err != nil || holder != wantHolder || permanent {
					if fatal {
						t.Fatalf("%s: holder=%q permanent=%t, err=%v; want %q, permanent=false", when, holder, permanent, err, wantHolder)
					}
					t.Errorf("%s: holder=%q permanent=%t, err=%v; want %q, permanent=false", when, holder, permanent, err, wantHolder)
				}
			}
			reservationPassOf(t, replica, "on the remapped replica")
			checkHold("after the remapped replica's reservation pass", true)
			form := exchangeForm(f.machineToken(t, secondMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession)
			form.Set(oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
			status, _, body := replica.post(t, "/token", form, newKey(t))
			if status != http.StatusBadRequest || body["error"] != "invalid_grant" || body["access_token"] != nil {
				t.Errorf("remapped account's exchange = HTTP %d, error=%v, issued token=%t; want 400 invalid_grant and no token", status, body["error"], body["access_token"] != nil)
			}
			checkHold("after the remapped account's exchange", false)
			reservationPassOf(t, f.withoutPilot(t, func(*oauth.Config) {}), "on a third replica without either setting")
			checkHold("after the third replica's pass", false)
			if live, err := f.store.ActorBindingForSession(ctx, pilotSession); err != nil || live.ID != binding.ID {
				t.Fatalf("pilot binding after exchange and both passes = %s, %v; want %s", live.ID, err, binding.ID)
			}
		})
	}
}

func TestRound8OwnPilotBootstrapsLegacyActorAfterPass(t *testing.T) {
	ctx := t.Context()
	f := pilotFixture(t)
	key := newKey(t)
	binding := registerPilot(t, f, key, 1)
	if _, err := f.pool.Exec(ctx, `update oauth_actor_bindings set holder = null where id = $1`, binding.ID); err != nil {
		t.Fatal(err)
	}
	lapsePilotHold(t, f, "before the pilot's own broker runs its pass")
	pilot := google.Principal(signInMachine)
	if left, err := f.store.ReserveSessions(ctx, map[string]string{pilotSession: pilot}); err != nil || left[pilotSession] != pilot {
		t.Fatalf("own broker's pass for the legacy binding = %v, %v; want the pilot's lapsed hold reported", left, err)
	}
	status, body := f.exchange(t, exchangeForm(f.machineToken(t, signInMachine, machineAudience, true), oauthwire.SubjectTokenTypeGoogle, pilotSession), key)
	accessTokenOf(t, status, body)
	if body["binding_id"] != binding.ID {
		t.Errorf("bootstrapped binding = %v; want %s", body["binding_id"], binding.ID)
	}
	pilotHasFixedHold(t, f, "after the pilot's authenticated exchange")
	var missing bool
	if err := f.pool.QueryRow(ctx, `select holder is null from oauth_actor_bindings where id = $1`, binding.ID).Scan(&missing); err != nil || !missing {
		t.Fatalf("legacy binding holder is null = %t, %v; want true until the registrar retries", missing, err)
	}
}
