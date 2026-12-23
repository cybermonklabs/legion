//go:build unix

package natscallout

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

// emptyDirections are the two grants that open a direction: one with no publish allow list and
// one with no subscribe allow list. Either would admit a user who may publish, or subscribe, to
// every subject (natsgrant.OpenDirection).
var emptyDirections = map[string]natsgrant.Permissions{
	"publish":   {Subscribe: []string{"_INBOX.>"}},
	"subscribe": {Publish: []string{"_INBOX.>"}},
}

// answering is a DecideFunc that admits every request with grant, so a test hands the answer a
// grant of its own and only the guard in admit stands between that grant and the server.
func answering(grant natsgrant.Permissions) DecideFunc {
	return func(context.Context, Deps, []config.NATSService, Request) (Decision, error) {
		return Decision{Name: "session/test", Grant: grant, Expires: time.Now().Add(time.Hour)}, nil
	}
}

// A grant whose list holds only a blank entry is the same fault by another road. jwt drops an
// empty entry when it adds it to a user (StringList.Add skips ""), so a list of "" encodes as an
// empty one; a whitespace entry names no subject any client could be granted. OpenDirection counts
// both as an open direction, so each is refused naming the direction, and no user is encoded.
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

// A grant with an empty allow list in either direction is refused by the guard every answer passes
// (admit), naming the direction, and no user is encoded for it. No grant natsgrant builds, each row
// of natsgrant.Grants, opens either direction.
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
			_, refused := admit(config.GlobalNATSAccount, Request{UserNkey: userKey}, now, Decision{Grant: grant}, nil)
			require.Equal(t, labelOpenDirection, refused.Label)
		})
	}
}
