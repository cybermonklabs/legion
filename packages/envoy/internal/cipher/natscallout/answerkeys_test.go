package natscallout

import (
	"testing"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"
)

// The service's keys answer as nkeys' own do: a server's curve key opens what the service's key
// seals to it and the service's key opens what the server's seals, for each server key it meets,
// past the bound of the shared keys it keeps too, and refuses a box another key sealed; and a claim
// the service's issuer signs carries nkeys' own signature and decodes as one the account issued.
func TestTheServiceKeysAnswerAsNkeysKeysDo(t *testing.T) {
	t.Parallel()
	curve, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	service, err := newCurveKey(curve)
	require.NoError(t, err)
	servicePublic, err := curve.PublicKey()
	require.NoError(t, err)
	stranger, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	strangerPublic, err := stranger.PublicKey()
	require.NoError(t, err)
	for range curveSharedBound + 2 {
		server, err := nkeys.CreateCurveKeys()
		require.NoError(t, err)
		serverPublic, err := server.PublicKey()
		require.NoError(t, err)
		sealed, err := service.Seal([]byte("an answer"), serverPublic)
		require.NoError(t, err)
		opened, err := server.Open(sealed, servicePublic)
		require.NoError(t, err, "the server's key opens what the service's key sealed to it")
		require.Equal(t, "an answer", string(opened))
		request, err := server.Seal([]byte("a request"), servicePublic)
		require.NoError(t, err)
		opened, err = service.Open(request, serverPublic)
		require.NoError(t, err, "the service's key opens what the server's key sealed to it")
		require.Equal(t, "a request", string(opened))
		_, err = service.Open(request, strangerPublic)
		require.ErrorIs(t, err, nkeys.ErrCouldNotDecrypt, "the service's key opened a box as another key's")
	}
	require.LessOrEqual(t, len(service.shared), curveSharedBound)

	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	issuer, err := newIssuerKey(account)
	require.NoError(t, err)
	accountPublic, err := account.PublicKey()
	require.NoError(t, err)
	signed, err := issuer.Sign([]byte("a claim"))
	require.NoError(t, err)
	want, err := account.Sign([]byte("a claim"))
	require.NoError(t, err)
	require.Equal(t, want, signed, "the issuer signs as the account's nkeys key does")
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	userPublic, err := user.PublicKey()
	require.NoError(t, err)
	encoded, err := jwt.NewUserClaims(userPublic).Encode(issuer)
	require.NoError(t, err)
	decoded, err := jwt.DecodeUserClaims(encoded)
	require.NoError(t, err, "a user the issuer signed decodes, its signature verified")
	require.Equal(t, accountPublic, decoded.Issuer)
}
