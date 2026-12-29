package oauth_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func TestRound6LiveActorWithUnknownHolderRefusesPane(t *testing.T) {
	for _, row := range []struct {
		name, expiry string
		ended        bool
	}{
		{name: "no-expiry", expiry: "'infinity'::timestamptz"},
		{name: "live-expiry", expiry: "now() + interval '90 days'"},
		{name: "past-expiry", expiry: "now() - interval '1 second'"},
		{name: "swept-hold"},
		{name: "ended-actor", ended: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := t.Context()
			f := pilotFixtureWith(t, func(*oauth.Config) {}, []kubernetes.AccountEntry{{Account: otherAccount, Project: otherProject, Person: otherPerson}})
			if _, err := f.pool.Exec(ctx, `insert into oauth_actor_bindings
				(id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects, ended_at)
				values (gen_random_uuid(), $1, $2, 1, $3, $4, $5, $6, 'named', array[$7::text], case when $8 then now() end)`,
				pilotSession, pilotUID, registrar, pilotOwner, thumbprint(t, newKey(t)), person, project, row.ended); err != nil {
				t.Fatalf("write a binding as an earlier release did: %v", err)
			}
			var recordedHolder *string
			if err := f.pool.QueryRow(ctx, `select to_jsonb(actor)->>'holder' from oauth_actor_bindings actor where session = $1`, pilotSession).Scan(&recordedHolder); err != nil || recordedHolder != nil {
				t.Fatalf("read the legacy binding's holder: %v, %v; want null", recordedHolder, err)
			}
			if row.expiry != "" {
				if _, err := f.pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at) values ($1, $2, `+row.expiry+`)`, pilotSession, google.Principal(signInMachine)); err != nil {
					t.Fatalf("write the pilot hold: %v", err)
				}
			}
			config, identities := f.config, f.identities
			identities.machines = nil
			config.Registry, config.ActorPilot = identities.registry(t), nil
			config.MachineCredentials, config.PersonSignIns = recordCredential, f.record
			replica := newFixtureOn(t, f.dsn, func(c *oauth.Config) {
				c.Exchange = config
				listsPaneRegistrars(c, otherAccount)
			})
			stored, err := replica.provider.RegisterPaneSession(ctx, kubernetes.Principal(otherAccount), pilotSession, thumbprint(t, newKey(t)), 1)
			wantRows := 0
			if row.ended {
				wantRows = 1
				if err != nil || !stored.Applied {
					t.Errorf("pane under an ended binding: applied=%t, %v; want a write", stored.Applied, err)
				}
			} else {
				var held *oauthstore.PaneSessionHeldError
				if !errors.As(err, &held) || !held.Bound || held.Person != "" || stored.Applied {
					t.Errorf("pane under a live null-holder actor: applied=%t, %v; want a bound refusal with no person", stored.Applied, err)
				}
			}
			var paneRows, ownerRows int
			if err := f.pool.QueryRow(ctx, `select (select count(*) from oauth_pane_sessions where session = $1),
				(select count(*) from pane_session_registrars where session_name = $1)`, pilotSession).Scan(&paneRows, &ownerRows); err != nil || paneRows != wantRows || ownerRows != wantRows {
				t.Errorf("pane and owner rows = %d, %d (%v); want %d of each", paneRows, ownerRows, err, wantRows)
			}
		})
	}
}
