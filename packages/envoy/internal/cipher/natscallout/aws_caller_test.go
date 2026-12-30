//go:build unix

package natscallout

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	stsListenerRole = "arn:aws:iam::111122223333:role/envoy/example-listener"
	stsDispatchRole = "arn:aws:iam::111122223333:role/envoy/example-dispatch"
)

func TestAnSTSTokenConnectsAsTheServiceItsRoleIsListedFor(t *testing.T) {
	t.Parallel()
	sts := oidctest.New(t)
	stsKey := sts.PublishKey(t, "sts-key")
	keys, err := oidc.NewKeys(testwait.Context(t), sts.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	require.NoError(t, err)
	provider := aws.New(aws.Config{Issuer: sts.URL(), Keys: keys, NATSAudience: "envoy-nats"})
	verified := func(verifiers ...identity.CallerVerifier) Deps {
		return Deps{ServiceToken: PlatformTokens{Verifiers: verifiers}.Verify, Now: time.Now}
	}
	now := time.Now().Truncate(time.Second)
	claims := func(issuer *oidctest.Issuer, audience, principal string, life time.Duration) map[string]any {
		c := issuer.Claims(principal, audience)
		c["iat"], c["exp"] = now.Unix(), now.Add(life).Unix()
		c["https://sts.amazonaws.com/"] = map[string]any{"aws_account": "111122223333", "source_region": "us-east-1", "principal_id": principal}
		return c
	}
	listener := sts.Mint(t, stsKey, claims(sts, "envoy-nats", stsListenerRole, time.Hour))
	noIssuedAt := claims(sts, "envoy-nats", stsListenerRole, time.Hour)
	delete(noIssuedAt, "iat")
	expired := claims(sts, "envoy-nats", stsListenerRole, time.Hour)
	expired["iat"], expired["exp"] = now.Add(-2*time.Hour).Unix(), now.Add(-time.Hour).Unix()
	other := oidctest.New(t)
	otherKey := other.PublishKey(t, "sts-key")
	otherKeys, err := oidc.NewKeys(testwait.Context(t), other.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	require.NoError(t, err)

	listed, err := config.ParseNATSServices("listener/example-hub/*="+stsListenerRole, boot.Settings{})
	require.NoError(t, err)
	dispatchListed, err := config.ParseNATSServices("listener/example-hub/*="+stsDispatchRole, boot.Settings{})
	require.NoError(t, err)
	deps := verified(provider.CallerVerifier([]string{"envoy-nats"}))
	bothAudiences := verified(provider.CallerVerifier([]string{"envoy-nats", "envoy-elsewhere"}))
	bothIssuers := verified(provider.CallerVerifier([]string{"envoy-nats"}),
		aws.New(aws.Config{Issuer: other.URL(), Keys: otherKeys, NATSAudience: "envoy-nats"}).CallerVerifier([]string{"envoy-nats"}))

	decision, err := Decide(t.Context(), deps, listed, serviceRequest(listener))
	require.NoError(t, err)
	require.Equal(t, Decision{Name: "listener/example-hub", Grant: listenerAnswer("example-hub"), Expires: now.Add(time.Hour)}, decision)

	type admission struct {
		deps     Deps
		services []config.NATSService
		raw      string
	}
	dispatchToken := sts.Mint(t, stsKey, claims(sts, "envoy-nats", stsDispatchRole, time.Hour))
	otherIssuers := other.Mint(t, otherKey, claims(other, "envoy-nats", stsListenerRole, time.Hour))
	elsewhere := sts.Mint(t, stsKey, claims(sts, "envoy-elsewhere", stsListenerRole, time.Hour))
	for _, row := range []struct {
		name     string
		services []config.NATSService
		raw      string
		label    string
		control  *admission
	}{
		{"the role's token where the entry names another role", dispatchListed, listener, labelServiceNotListed, &admission{deps, listed, listener}},
		{"another role's token", listed, dispatchToken, labelServiceNotListed, &admission{deps, dispatchListed, dispatchToken}},
		{"another issuer's token", listed, otherIssuers, labelServiceToken, &admission{bothIssuers, listed, otherIssuers}},
		{"a token for another audience", listed, elsewhere, labelServiceToken, &admission{bothAudiences, listed, elsewhere}},
		{"an expired token", listed, sts.Mint(t, stsKey, expired), labelServiceToken, &admission{deps, listed, listener}},
		{"an assumed-role session's token", listed, sts.Mint(t, stsKey, claims(sts, "envoy-nats", "arn:aws:sts::111122223333:assumed-role/example-listener/example-task", time.Hour)), labelServiceToken, nil},
		{"a token living longer than an hour", listed, sts.Mint(t, stsKey, claims(sts, "envoy-nats", stsListenerRole, 2*time.Hour)), labelTokenTooLong, nil},
		{"a token with no iat", listed, sts.Mint(t, stsKey, noIssuedAt), labelTokenTooLong, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, row.services, serviceRequest(row.raw))
			var refusal *Refusal
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, row.label, refusal.Label)
			require.Equal(t, Decision{}, decision)
			if row.control != nil {
				admitted, err := Decide(t.Context(), row.control.deps, row.control.services, serviceRequest(row.control.raw))
				require.NoError(t, err, "control: the refused token's own rule taken away")
				require.Equal(t, "listener/example-hub", admitted.Name)
			}
		})
	}
}
