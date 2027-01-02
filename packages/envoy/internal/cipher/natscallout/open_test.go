//go:build unix

package natscallout

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslevel"
)

var emptyDirections = map[string]natsgrant.Permissions{
	"publish":   {Subscribe: []string{"_INBOX.>"}},
	"subscribe": {Publish: []string{"_INBOX.>"}},
}

func answering(grant natsgrant.Permissions) DecideFunc {
	return func(context.Context, Deps, []config.NATSService, Request) (Decision, error) {
		return Decision{Name: "session/test", Grant: grant, Expires: time.Now().Add(time.Hour)}, nil
	}
}

func TestAGrantOfBlankEntriesIsRefused(t *testing.T) {
	t.Parallel()
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	userKey, err := user.PublicKey()
	require.NoError(t, err)
	for direction, grant := range map[string]natsgrant.Permissions{
		"publish":   {Publish: []string{""}, Subscribe: []string{"_INBOX.>"}},
		"subscribe": {Publish: []string{"_INBOX.>"}, Subscribe: []string{" "}},
	} {
		t.Run(direction, func(t *testing.T) {
			now := time.Now()
			encoded, err := encodeAnswer(issuer, Request{UserNkey: userKey, ServerID: "NSERVER"}, now,
				Decision{Name: "session/ses_a", Grant: grant, Expires: now.Add(time.Hour)}, nil)
			require.NoError(t, err)
			response, err := jwt.DecodeAuthorizationResponseClaims(encoded)
			require.NoError(t, err)
			require.Equal(t, "grant opens every subject: its "+direction+" allow list is empty", response.Error)
			require.Empty(t, response.Jwt, "a user was encoded whose %s allow list is empty", direction)
		})
	}
}

func TestAGrantWithAnEmptyDirectionIsRefused(t *testing.T) {
	t.Parallel()
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	userKey, err := user.PublicKey()
	require.NoError(t, err)
	for direction, grant := range emptyDirections {
		t.Run(direction, func(t *testing.T) {
			now := time.Now()
			encoded, err := encodeAnswer(issuer, Request{UserNkey: userKey, ServerID: "NSERVER"}, now,
				Decision{Name: "session/ses_a", Grant: grant, Expires: now.Add(time.Hour)}, nil)
			require.NoError(t, err)
			response, err := jwt.DecodeAuthorizationResponseClaims(encoded)
			require.NoError(t, err)
			require.Equal(t, "grant opens every subject: its "+direction+" allow list is empty", response.Error)
			require.Empty(t, response.Jwt, "a user was encoded for a grant that opens its %s direction", direction)
			_, refused := admit(config.GlobalNATSAccount, fixtureInventory(t), natslevel.Newest(), Request{UserNkey: userKey, Received: now}, Decision{Grant: grant}, nil, now, nil)
			require.Equal(t, labelOpenDirection, refused.Label)
		})
	}
}
