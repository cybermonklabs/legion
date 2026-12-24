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
	tokens := PlatformTokens{Verifiers: []identity.CallerVerifier{provider.CallerVerifier([]string{"envoy-nats"})}}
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
	other := oidctest.New(t)
	otherKey := other.PublishKey(t, "sts-key")

	listed, err := config.ParseNATSServices("listener/example-hub/*="+stsListenerRole, boot.Settings{})
	require.NoError(t, err)
	dispatchListed, err := config.ParseNATSServices("listener/example-hub/*="+stsDispatchRole, boot.Settings{})
	require.NoError(t, err)
	deps := Deps{ServiceToken: tokens.Verify, Now: func() time.Time { return now }}

	decision, err := Decide(t.Context(), deps, listed, serviceRequest(listener))
	require.NoError(t, err)
	require.Equal(t, Decision{Name: "listener/example-hub", Grant: listenerAnswer("example-hub"), Expires: now.Add(time.Hour)}, decision)

	for _, row := range []struct {
		name     string
		services []config.NATSService
		raw      string
		label    string
	}{
		{"the role's token where the entry names another role", dispatchListed, listener, labelServiceNotListed},
		{"another role's token", listed, sts.Mint(t, stsKey, claims(sts, "envoy-nats", stsDispatchRole, time.Hour)), labelServiceNotListed},
		{"an assumed-role session's token", listed, sts.Mint(t, stsKey, claims(sts, "envoy-nats", "arn:aws:sts::111122223333:assumed-role/example-listener/example-task", time.Hour)), labelServiceToken},
		{"another issuer's token", listed, other.Mint(t, otherKey, claims(other, "envoy-nats", stsListenerRole, time.Hour)), labelServiceToken},
		{"a token for another audience", listed, sts.Mint(t, stsKey, claims(sts, "envoy-elsewhere", stsListenerRole, time.Hour)), labelServiceToken},
		{"a token living longer than an hour", listed, sts.Mint(t, stsKey, claims(sts, "envoy-nats", stsListenerRole, 2*time.Hour)), labelTokenTooLong},
		{"a token with no iat", listed, sts.Mint(t, stsKey, noIssuedAt), labelTokenTooLong},
	} {
		t.Run(row.name, func(t *testing.T) {
			decision, err := Decide(t.Context(), deps, row.services, serviceRequest(row.raw))
			var refusal *Refusal
			require.ErrorAs(t, err, &refusal)
			require.Equal(t, row.label, refusal.Label)
			require.Equal(t, Decision{}, decision)
		})
	}
}
