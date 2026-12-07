package natscallout

import (
	"encoding/binary"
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

// The service's curve key refuses a server key that nkeys' own Seal and Open refuse: one whose
// prefix byte differs from a curve key's in its low 3 bits, under a CRC that holds. nkeys.Decode
// takes that key, since it compares the prefix byte with those bits masked; nkeys' Seal and Open
// compare it whole.
func TestTheServiceKeyRefusesAServerKeyNkeysRefuses(t *testing.T) {
	t.Parallel()
	curve, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	service, err := newCurveKey(curve)
	require.NoError(t, err)
	servicePublic, err := curve.PublicKey()
	require.NoError(t, err)
	server, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	serverPublic, err := server.PublicKey()
	require.NoError(t, err)
	request, err := server.Seal([]byte("a request"), servicePublic)
	require.NoError(t, err)

	raw, err := curvePublicEncoding.DecodeString(serverPublic)
	require.NoError(t, err)
	require.Len(t, raw, curvePublicBytes)
	body, sum := raw[:curvePublicBytes-2], raw[curvePublicBytes-2:]
	require.Equal(t, binary.LittleEndian.Uint16(sum), crc16XModem(body), "the test's CRC is not nkeys' own")
	raw[0] |= 0b001
	binary.LittleEndian.PutUint16(sum, crc16XModem(body))
	masked := curvePublicEncoding.EncodeToString(raw)
	_, err = nkeys.Decode(nkeys.PrefixByteCurve, []byte(masked))
	require.NoError(t, err, "nkeys.Decode refused the key, so it is not one whose prefix byte only its mask passes")

	_, err = curve.Seal([]byte("an answer"), masked)
	require.ErrorIs(t, err, nkeys.ErrInvalidRecipient, "nkeys' Seal sealed to the key")
	_, err = service.Seal([]byte("an answer"), masked)
	require.ErrorIs(t, err, nkeys.ErrInvalidRecipient, "the service's key sealed to a key nkeys' Seal refuses")
	_, err = curve.Open(request, masked)
	require.ErrorIs(t, err, nkeys.ErrInvalidSender, "nkeys' Open opened a box as the key's")
	_, err = service.Open(request, masked)
	require.ErrorIs(t, err, nkeys.ErrInvalidSender, "the service's key opened a box as a key nkeys' Open refuses")
	_, err = decodeCurvePublic(masked)
	require.ErrorIs(t, err, nkeys.ErrInvalidPublicKey, "the key's decode answers another error than nkeys' own")
}

// crc16XModem is the CRC-16 nkeys writes after a key's bytes (nkeys' crc16): XMODEM's, polynomial
// 0x1021 from zero.
func crc16XModem(data []byte) uint16 {
	var crc uint16
	for _, b := range data {
		crc ^= uint16(b) << 8
		for range 8 {
			if crc&0x8000 != 0 {
				crc = crc<<1 ^ 0x1021
			} else {
				crc <<= 1
			}
		}
	}
	return crc
}
