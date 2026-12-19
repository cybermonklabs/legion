package natscallout

import (
	"bytes"
	"encoding/base32"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"
)

// curvePublicBytes is the length of a curve public key as nkeys encodes it, once decoded: its
// prefix byte, the raw key and a CRC-16.
const curvePublicBytes = 1 + curveKeyBytes + 2

// curvePublicEncoding is nkeys' own encoding of a key: base32 with no padding (nkeys' b32Enc).
var curvePublicEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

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

// The service's curve key refuses each server key nkeys' own Seal and Open refuse, and takes each
// they take, with nkeys' errors: one whose prefix byte differs from a curve key's in its low 3
// bits, under a CRC that holds (nkeys v0.4's generic Decode took it, masking those bits, though
// its Seal and Open compared the byte whole; v0.5.1 reads them as the key's algorithm and refuses
// it); the all-zero key, of low order, whose shared key with any key is all zeros (nkeys v0.5.1
// refuses it before nacl's box, through crypto/ecdh); and a server key with a line break inside,
// which nkeys v0.5.1 drops before it reads the key.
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
	lowOrder, err := nkeys.EncodeWithAlg(nkeys.PrefixByteCurve, nkeys.AlgX25519, make([]byte, curveKeyBytes))
	require.NoError(t, err)

	for _, row := range []struct {
		name, key string
		taken     bool
	}{
		{"a prefix byte whose low bits differ", masked, false},
		{"the all-zero key, of low order", string(lowOrder), false},
		{"the server's key with a line break inside", serverPublic[:28] + "\n" + serverPublic[28:], true},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, wantSeal := curve.Seal([]byte("an answer"), row.key)
			_, gotSeal := service.Seal([]byte("an answer"), row.key)
			wantOpened, wantOpen := curve.Open(request, row.key)
			gotOpened, gotOpen := service.Open(request, row.key)
			if row.taken {
				require.NoError(t, wantSeal, "nkeys' Seal refused the key")
				require.NoError(t, wantOpen, "nkeys' Open refused the key")
			} else {
				require.ErrorIs(t, wantSeal, nkeys.ErrInvalidRecipient, "nkeys' Seal sealed to the key")
				require.ErrorIs(t, wantOpen, nkeys.ErrInvalidSender, "nkeys' Open opened a box as the key's")
			}
			require.Equal(t, wantSeal, gotSeal, "the service's key sealed to the key otherwise than nkeys' Seal")
			require.Equal(t, wantOpen, gotOpen, "the service's key opened a box as the key's otherwise than nkeys' Open")
			require.Equal(t, wantOpened, gotOpened)
		})
	}
	_, err = decodeCurvePublic(masked)
	require.Error(t, err, "the key's decode took a key nkeys refuses")
	_, err = decodeCurvePublic(serverPublic)
	require.NoError(t, err)
}

// The service's keys stay compatible with nkeys across concurrent requests on one server, across
// eviction past the shared-key cache bound, and when an evicted server's key is used again while
// other goroutines keep triggering map clears.
func TestTheServiceKeysRemainCompatibleAcrossConcurrentRequestsAndEviction(t *testing.T) {
	t.Parallel()
	curve, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	service, err := newCurveKey(curve)
	require.NoError(t, err)
	servicePublic, err := curve.PublicKey()
	require.NoError(t, err)

	resident, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	residentPublic, err := resident.PublicKey()
	require.NoError(t, err)

	// Prime resident's shared key and hold a reference across a map clear to confirm the returned
	// shared key object is immutable and remains valid after eviction.
	initialShared, err := service.sharedWith(residentPublic)
	require.NoError(t, err)
	initialCopy := *initialShared

	others := make([]nkeys.KeyPair, curveSharedBound+6)
	otherPublics := make([]string, len(others))
	for i := range others {
		kp, err := nkeys.CreateCurveKeys()
		require.NoError(t, err)
		pub, err := kp.PublicKey()
		require.NoError(t, err)
		others[i], otherPublics[i] = kp, pub
	}

	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	issuer, err := newIssuerKey(account)
	require.NoError(t, err)
	accountPublic, err := account.PublicKey()
	require.NoError(t, err)

	// Drive concurrent Open/Seal on the resident server alongside churn across more than curveSharedBound
	// distinct servers so repeated clear(k.shared) events overlap with in-flight encryption/decryption.
	const workers = 8
	const rounds = 20
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for r := range rounds {
				payload := fmt.Appendf(nil, "resident-%d-%d", worker, r)
				sealed, err := service.Seal(payload, residentPublic)
				if err != nil {
					errs <- fmt.Errorf("resident seal: %w", err)
					return
				}
				opened, err := resident.Open(sealed, servicePublic)
				if err != nil || !bytes.Equal(opened, payload) {
					errs <- fmt.Errorf("resident open: %v (%q != %q)", err, opened, payload)
					return
				}
				req, err := resident.Seal(payload, servicePublic)
				if err != nil {
					errs <- fmt.Errorf("resident server seal: %w", err)
					return
				}
				opened, err = service.Open(req, residentPublic)
				if err != nil || !bytes.Equal(opened, payload) {
					errs <- fmt.Errorf("service open resident: %v (%q != %q)", err, opened, payload)
					return
				}

				idx := (worker*rounds + r) % len(others)
				other, otherPub := others[idx], otherPublics[idx]
				otherPayload := fmt.Appendf(nil, "other-%d-%d", worker, r)
				otherSealed, err := service.Seal(otherPayload, otherPub)
				if err != nil {
					errs <- fmt.Errorf("other seal %d: %w", idx, err)
					return
				}
				otherOpened, err := other.Open(otherSealed, servicePublic)
				if err != nil || !bytes.Equal(otherOpened, otherPayload) {
					errs <- fmt.Errorf("other open %d: %v", idx, err)
					return
				}
				otherReq, err := other.Seal(otherPayload, servicePublic)
				if err != nil {
					errs <- fmt.Errorf("other server seal %d: %w", idx, err)
					return
				}
				otherOpened, err = service.Open(otherReq, otherPub)
				if err != nil || !bytes.Equal(otherOpened, otherPayload) {
					errs <- fmt.Errorf("service open other %d: %v", idx, err)
					return
				}

				// Concurrent issuer signing and public key reads.
				pub, err := issuer.PublicKey()
				if err != nil || pub != accountPublic {
					errs <- fmt.Errorf("issuer public key: %q (%v)", pub, err)
					return
				}
				sig, err := issuer.Sign(payload)
				if err != nil {
					errs <- fmt.Errorf("issuer sign: %w", err)
					return
				}
				if err := account.Verify(payload, sig); err != nil {
					errs <- fmt.Errorf("account verify issuer signature: %w", err)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}

	require.Equal(t, initialCopy, *initialShared, "an in-flight shared key object was mutated across eviction")
	service.mu.Lock()
	cacheLen := len(service.shared)
	service.mu.Unlock()
	require.LessOrEqual(t, cacheLen, curveSharedBound, "shared key cache exceeded curveSharedBound")

	// Reuse resident after eviction past curveSharedBound.
	reused, err := service.Seal([]byte("after-eviction"), residentPublic)
	require.NoError(t, err)
	opened, err := resident.Open(reused, servicePublic)
	require.NoError(t, err)
	require.Equal(t, "after-eviction", string(opened))
}

// failingReader returns err after yielding prefix, for testing SealWithRand nonce-reader failures.
type failingReader struct {
	prefix []byte
	err    error
}

func (r *failingReader) Read(p []byte) (int, error) {
	if len(r.prefix) > 0 {
		n := copy(p, r.prefix)
		r.prefix = r.prefix[n:]
		return n, nil
	}
	return 0, r.err
}

// The service's curve key matches nkeys' SealWithRand wire bytes under a deterministic nonce and
// matches nkeys' error behavior for malformed keys, malformed boxes, wrong senders, and nonce
// reader failures.
func TestTheServiceSealWithRandKeepsNkeysWireAndErrorBehavior(t *testing.T) {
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
	stranger, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	strangerPublic, err := stranger.PublicKey()
	require.NoError(t, err)

	// Deterministic nonce produces identical wire bytes (xkv1 + nonce + nacl box) as nkeys.
	nonce := bytes.Repeat([]byte{0x42}, curveNonceBytes)
	plaintext := []byte("deterministic-callout-response")
	wantWire, err := curve.SealWithRand(plaintext, serverPublic, bytes.NewReader(nonce))
	require.NoError(t, err)
	gotWire, err := service.SealWithRand(plaintext, serverPublic, bytes.NewReader(nonce))
	require.NoError(t, err)
	require.Equal(t, wantWire, gotWire, "SealWithRand must produce byte-identical xkv1 output to nkeys")

	// Nonce-reader errors propagate like nkeys.
	boom := errors.New("entropy failed")
	_, err = service.SealWithRand(plaintext, serverPublic, &failingReader{err: boom})
	require.ErrorIs(t, err, boom)
	_, err = service.SealWithRand(plaintext, serverPublic, &failingReader{prefix: []byte{1, 2, 3}, err: io.EOF})
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	// A nil reader is crypto/rand's, as nkeys' own SealWithRand takes it: the server opens the box.
	_, err = curve.SealWithRand(plaintext, serverPublic, nil)
	require.NoError(t, err, "nkeys' SealWithRand refused a nil reader")
	sealed, err := service.SealWithRand(plaintext, serverPublic, nil)
	require.NoError(t, err, "the service's key refused a nil reader")
	opened, err := server.Open(sealed, servicePublic)
	require.NoError(t, err)
	require.Equal(t, plaintext, opened)

	// Malformed recipient/sender keys match nkeys' error classification.
	badCRC := []byte(serverPublic)
	if badCRC[len(badCRC)-1] == 'A' {
		badCRC[len(badCRC)-1] = 'B'
	} else {
		badCRC[len(badCRC)-1] = 'A'
	}
	account, err := nkeys.CreateAccount()
	require.NoError(t, err)
	accountPublic, err := account.PublicKey()
	require.NoError(t, err)
	overlong := curvePublicEncoding.EncodeToString(make([]byte, curvePublicBytes+8))

	validRequest, err := server.Seal([]byte("request"), servicePublic)
	require.NoError(t, err)
	for _, badKey := range []string{
		"",
		"!!!not-base32!!!",
		"XSHORT",
		overlong,
		accountPublic,
		string(badCRC),
	} {
		_, err = service.Seal(plaintext, badKey)
		require.ErrorIs(t, err, nkeys.ErrInvalidRecipient, "Seal must refuse malformed key %q", badKey)
		_, want := curve.Seal(plaintext, badKey)
		require.Equal(t, want, err, "Seal refused malformed key %q otherwise than nkeys", badKey)
		_, err = service.SealWithRand(plaintext, badKey, bytes.NewReader(nonce))
		require.ErrorIs(t, err, nkeys.ErrInvalidRecipient, "SealWithRand must refuse malformed key %q", badKey)
		_, err = service.Open(validRequest, badKey)
		require.ErrorIs(t, err, nkeys.ErrInvalidSender, "Open must refuse malformed sender %q", badKey)
		_, want = curve.Open(validRequest, badKey)
		require.Equal(t, want, err, "Open refused malformed sender %q otherwise than nkeys", badKey)
	}

	// Malformed boxes and a wrong sender: the service's key answers nkeys' own Open error for each,
	// in nkeys' order of checks.
	headerLen := len(nkeys.XKeyVersionV1) + curveNonceBytes
	badVersion := append([]byte(nil), validRequest...)
	badVersion[0] = 'y'
	tampered := append([]byte(nil), validRequest...)
	tampered[len(tampered)-1] ^= 0xff
	for _, box := range []struct {
		name   string
		input  []byte
		sender string
		want   error
	}{
		{"shorter than the version", []byte("xk"), serverPublic, nkeys.ErrInvalidEncrypted},
		{"a header of zeros, no version", make([]byte, headerLen), serverPublic, nkeys.ErrInvalidEncVersion},
		{"the version and a nonce, no box", validRequest[:headerLen], serverPublic, nkeys.ErrInvalidEncrypted},
		{"the version, a nonce and less than a box's overhead", validRequest[:headerLen+8], serverPublic, nkeys.ErrInvalidEncrypted},
		{"another version", badVersion, serverPublic, nkeys.ErrInvalidEncVersion},
		{"a tampered box", tampered, serverPublic, nkeys.ErrCouldNotDecrypt},
		{"another sender", validRequest, strangerPublic, nkeys.ErrCouldNotDecrypt},
	} {
		_, want := curve.Open(box.input, box.sender)
		require.ErrorIs(t, want, box.want, "nkeys' Open answered %s otherwise than the row says", box.name)
		_, err = service.Open(box.input, box.sender)
		require.Equal(t, want, err, "the service's key opened %s otherwise than nkeys", box.name)
	}

	// Delegated nkeys.KeyPair methods remain compatible on both wrappers.
	gotSeed, err := service.Seed()
	require.NoError(t, err)
	wantSeed, err := curve.Seed()
	require.NoError(t, err)
	require.Equal(t, wantSeed, gotSeed)

	issuer, err := newIssuerKey(account)
	require.NoError(t, err)
	gotIssuerSeed, err := issuer.Seed()
	require.NoError(t, err)
	wantIssuerSeed, err := account.Seed()
	require.NoError(t, err)
	require.Equal(t, wantIssuerSeed, gotIssuerSeed)
}

// The service's keys answer as nkeys' own do once wiped. nkeys' Wipe leaves an account key no
// seed, so the wiped issuer's PublicKey and Sign, and a claim it signs, answer the errors the
// account's wiped nkeys key answers. It leaves a curve key wiped (nkeys v0.5.1), so the wiped
// service's key answers nkeys' error for its public key and seed, and for a seal to and an open from
// a server key it met before Wipe and one it had not met, and so does not open, from the shared key
// it kept, a box sealed to the key it was.
func TestTheServiceKeysKeepNkeysBehaviorAfterWipe(t *testing.T) {
	t.Parallel()
	t.Run("the issuer", func(t *testing.T) {
		account, err := nkeys.CreateAccount()
		require.NoError(t, err)
		issuer, err := newIssuerKey(account)
		require.NoError(t, err)
		user, err := nkeys.CreateUser()
		require.NoError(t, err)
		userPublic, err := user.PublicKey()
		require.NoError(t, err)
		_, err = jwt.NewUserClaims(userPublic).Encode(issuer)
		require.NoError(t, err)

		issuer.Wipe()
		wantPublic, wantErr := account.PublicKey()
		require.Error(t, wantErr, "the account's nkeys key reported a public key once wiped")
		gotPublic, err := issuer.PublicKey()
		require.ErrorIs(t, err, wantErr, "the wiped issuer reported a public key the wiped account key does not")
		require.Equal(t, wantPublic, gotPublic)
		wantSigned, wantErr := account.Sign([]byte("a claim"))
		require.Error(t, wantErr, "the account's nkeys key signed once wiped")
		gotSigned, err := issuer.Sign([]byte("a claim"))
		require.ErrorIs(t, err, wantErr, "the wiped issuer signed where the wiped account key does not")
		require.Equal(t, wantSigned, gotSigned)
		_, wantErr = jwt.NewUserClaims(userPublic).Encode(account)
		require.Error(t, wantErr, "the account's wiped nkeys key signed a claim")
		_, err = jwt.NewUserClaims(userPublic).Encode(issuer)
		require.EqualError(t, err, wantErr.Error(), "the wiped issuer signed a claim the wiped account key does not")
	})
	t.Run("the curve key", func(t *testing.T) {
		curve, err := nkeys.CreateCurveKeys()
		require.NoError(t, err)
		service, err := newCurveKey(curve)
		require.NoError(t, err)
		before, err := service.PublicKey()
		require.NoError(t, err)
		met, err := nkeys.CreateCurveKeys()
		require.NoError(t, err)
		metPublic, err := met.PublicKey()
		require.NoError(t, err)
		earlier, err := met.Seal([]byte("a request"), before)
		require.NoError(t, err)
		_, err = service.Open(earlier, metPublic)
		require.NoError(t, err, "the service's key did not open what a server key sealed to it")
		unmet, err := nkeys.CreateCurveKeys()
		require.NoError(t, err)

		service.Wipe()
		_, wantErr := curve.PublicKey()
		require.Error(t, wantErr, "the wiped nkeys curve key reported a public key")
		_, err = service.PublicKey()
		require.Equal(t, wantErr, err, "the wiped service's key answered its public key otherwise than its wiped nkeys key")
		_, wantErr = curve.Seed()
		_, err = service.Seed()
		require.Equal(t, wantErr, err, "the wiped service's key answered its seed otherwise than its wiped nkeys key")
		nonce := bytes.Repeat([]byte{0x42}, curveNonceBytes)
		for _, server := range []struct {
			name string
			key  nkeys.KeyPair
		}{{"a server key met before Wipe", met}, {"a server key not met before Wipe", unmet}} {
			serverPublic, err := server.key.PublicKey()
			require.NoError(t, err)
			request, err := server.key.Seal([]byte("a request"), before)
			require.NoError(t, err)
			_, wantErr := curve.Open(request, serverPublic)
			require.Error(t, wantErr, "the wiped nkeys curve key opened what %s sealed to it", server.name)
			_, err = service.Open(request, serverPublic)
			require.Equal(t, wantErr, err, "the wiped service's key opened what %s sealed otherwise than its wiped nkeys key", server.name)
			_, wantErr = curve.SealWithRand([]byte("an answer"), serverPublic, bytes.NewReader(nonce))
			require.Error(t, wantErr, "the wiped nkeys curve key sealed to %s", server.name)
			_, err = service.SealWithRand([]byte("an answer"), serverPublic, bytes.NewReader(nonce))
			require.Equal(t, wantErr, err, "the wiped service's key sealed to %s otherwise than its wiped nkeys key", server.name)
		}
		_, wantErr = curve.Open(earlier, metPublic)
		_, err = service.Open(earlier, metPublic)
		require.Equal(t, wantErr, err, "the wiped service's key opened, from the shared key it kept, a box sealed to the key it was")
	})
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
