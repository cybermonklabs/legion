package oauth_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

func TestRound6OnlyOwnRegistrarRepairsLegacyHolder(t *testing.T) {
	ctx := t.Context()
	f := pilotFixture(t)
	binding := pilotBinding(t, newKey(t), 1)
	var legacyID string
	if err := f.pool.QueryRow(ctx, `insert into oauth_actor_bindings
		(id, session, actor_uid, generation, registrar, owner, thumbprint, person, project_scope, projects)
		values (gen_random_uuid(), $1, $2, $3, $4, $5, $6, $7, $8, $9) returning id`,
		binding.Session, binding.ActorUID, binding.Generation, registrar, pilotOwner, binding.Thumbprint,
		binding.Person, binding.ProjectScope, binding.Projects).Scan(&legacyID); err != nil {
		t.Fatalf("register the legacy binding: %v", err)
	}
	pilot := google.Principal(signInMachine)
	if _, err := f.pool.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at)
		values ($1, $2, now() + interval '90 days')`, binding.Session, pilot); err != nil {
		t.Fatalf("give the legacy hold a live expiry: %v", err)
	}
	check := func(when string, wantHolder bool, wantPermanent bool) {
		t.Helper()
		var recorded *string
		var actual string
		var finite, live bool
		if err := f.pool.QueryRow(ctx, `select to_jsonb(actor)->>'holder', held.principal, isfinite(held.expires_at), held.expires_at > now()
			from oauth_actor_bindings actor join oauth_session_bindings held using (session) where actor.id = $1`, legacyID).
			Scan(&recorded, &actual, &finite, &live); err != nil {
			t.Fatalf("%s: read the actor binding and hold: %v", when, err)
		}
		if wantHolder && (recorded == nil || *recorded != pilot) {
			t.Errorf("%s: the binding did not record its registrar's principal %s", when, pilot)
		}
		if !wantHolder && recorded != nil {
			t.Errorf("%s: the binding recorded %q; want null", when, *recorded)
		}
		if actual != pilot || finite == wantPermanent || !live {
			t.Errorf("%s: hold principal=%q finite=%t live=%t; want %q finite=%t live=true", when, actual, finite, live, pilot, !wantPermanent)
		}
	}
	check("as left by the previous release", false, false)
	if _, err := f.store.ReserveSessions(ctx, nil); err != nil {
		t.Fatalf("unconfigured pass before retry: %v", err)
	}
	check("after the pass with no recorded holder", false, false)
	const differentRegistrar = "system:serviceaccount:example-ns:competing-registrar"
	if _, err := f.provider.RegisterActorBinding(ctx, differentRegistrar, binding); !errors.Is(err, oauth.ErrActorRegistrarNotAllowed) {
		t.Errorf("another registrar's retry = %v; want ErrActorRegistrarNotAllowed", err)
	}
	competing := binding
	competing.Registrar, competing.Owner = differentRegistrar, pilotOwner
	if _, _, err := f.store.RegisterActorBinding(ctx, competing, google.Principal(secondMachine)); !errors.Is(err, oauthstore.ErrActorBindingUnavailable) {
		t.Errorf("different registrar reached the store: %v; want ErrActorBindingUnavailable", err)
	}
	if _, err := f.provider.RegisterActorBinding(ctx, registrar, pilotBinding(t, newKey(t), 1)); !errors.Is(err, oauthstore.ErrActorBindingUnavailable) {
		t.Errorf("own registrar with a different key: %v; want ErrActorBindingUnavailable", err)
	}
	check("after all refused registrations", false, false)
	if stored, err := f.provider.RegisterActorBinding(ctx, registrar, binding); err != nil || stored.ID != legacyID {
		t.Fatalf("own registrar's exact retry = %s, %v; want the original row %s", stored.ID, err, legacyID)
	}
	check("after the exact retry", true, true)
	if _, err := f.pool.Exec(ctx, `update oauth_session_bindings set expires_at = now() + interval '90 days' where session = $1`, binding.Session); err != nil {
		t.Fatalf("age the repaired hold as an earlier rollout replica would: %v", err)
	}
	if _, err := f.store.ReserveSessions(ctx, nil); err != nil {
		t.Fatalf("unconfigured pass after retry: %v", err)
	}
	check("after the pass with a recorded holder", true, true)
}
