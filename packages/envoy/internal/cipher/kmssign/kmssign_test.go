package kmssign_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/kmssign"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
)

const version = "projects/acme/locations/us-central1/keyRings/github-apps/cryptoKeys/widgets-app/cryptoKeyVersions/1"

var testKey = sync.OnceValues(func() (*rsa.PrivateKey, error) { return rsa.GenerateKey(rand.Reader, 2048) })

func started(t *testing.T) (*kmssigntest.Server, *rsa.PrivateKey) {
	t.Helper()
	key, err := testKey()
	if err != nil {
		t.Fatal(err)
	}
	server := kmssigntest.Start(t)
	server.AddVersion(version, key)
	return server, key
}

// TestASignatureIsTheKeyVersionsSignatureOfTheDigest: the signature Cloud KMS answers is the
// RSASSA-PKCS1-v1_5 SHA-256 signature of the digest sent, with the key of the version the Signer is
// bound to, and that version is the one asked for. Named revert: send the digest in another field
// than sha256, or another version's name, and the fake answers no signature that verifies.
func TestASignatureIsTheKeyVersionsSignatureOfTheDigest(t *testing.T) {
	t.Parallel()
	server, key := started(t)
	digest := sha256.Sum256([]byte("header.claims"))
	signature, err := server.Client().Signer(version).SignRS256(t.Context(), digest)
	if err != nil {
		t.Fatalf("SignRS256: %v", err)
	}
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], signature); err != nil {
		t.Fatalf("the signature does not verify against the key version's key: %v", err)
	}
	if asked := server.Asked(); !slices.Equal(asked, []string{version}) {
		t.Fatalf("Cloud KMS was asked for %q; want the bound version alone", asked)
	}
}

// TestAnAnswerTheIntegrityChecksRefuseIsNoSignature: an answer that does not say Cloud KMS verified
// the digest's checksum, one naming another key version than the bound one, and one whose
// signature does not match its checksum are each refused with ErrSign naming the key version; the
// answer with none of those faults is the control, and signs. Named revert: drop any one of the
// three checks, and its row answers a signature.
func TestAnAnswerTheIntegrityChecksRefuseIsNoSignature(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		fault   kmssigntest.Fault
		refused bool
	}{
		{"the answer of Cloud KMS", kmssigntest.NoFault, false},
		{"a digest checksum not verified", kmssigntest.DigestUnverified, true},
		{"another key version", kmssigntest.OtherVersion, true},
		{"a corrupted signature", kmssigntest.SignatureCorrupted, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, _ := started(t)
			server.SetFault(row.fault)
			signature, err := server.Client().Signer(version).SignRS256(t.Context(), sha256.Sum256([]byte("header.claims")))
			if !row.refused {
				if err != nil || len(signature) == 0 {
					t.Fatalf("SignRS256 = %d bytes, %v; want a signature", len(signature), err)
				}
				return
			}
			if signature != nil || !errors.Is(err, kmssign.ErrSign) || !strings.Contains(err.Error(), version) {
				t.Fatalf("SignRS256 = %d bytes, %v; want no signature, and ErrSign naming %s", len(signature), err, version)
			}
		})
	}
}

// TestARefusedOrLateSignatureNamesCloudKMSAndItsCode: Cloud KMS refusing the call, failing it,
// naming a version it does not hold, answering Unavailable until the Client's timeout (the client
// retries that code), or not answering within the timeout gives no signature and an error wrapping
// ErrSign that names the version and the call's gRPC code; a late call ends at the timeout rather
// than at the caller's own deadline. Only the two rows that end at the timeout have a short one:
// the timeout counts the making of the Cloud KMS client too, which a loaded machine can stretch.
// Named revert: drop the timeout, and the hanging row runs until the test's deadline.
func TestARefusedOrLateSignatureNamesCloudKMSAndItsCode(t *testing.T) {
	t.Parallel()
	const short = 200 * time.Millisecond
	for _, row := range []struct {
		name    string
		refusal codes.Code
		fault   kmssigntest.Fault
		version string
		timeout time.Duration
		code    string
	}{
		{"refused", codes.PermissionDenied, kmssigntest.NoFault, version, 0, "PermissionDenied"},
		{"failed", codes.Internal, kmssigntest.NoFault, version, 0, "Internal"},
		{"unavailable until the timeout", codes.Unavailable, kmssigntest.NoFault, version, short, "DeadlineExceeded"},
		{"a version Cloud KMS does not hold", codes.OK, kmssigntest.NoFault, version + "9", 0, "NotFound"},
		{"late", codes.OK, kmssigntest.Hang, version, short, "DeadlineExceeded"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, _ := started(t)
			server.Refuse(row.refusal)
			server.SetFault(row.fault)
			client := server.Client()
			client.Timeout = row.timeout
			started := time.Now()
			signature, err := client.Signer(row.version).SignRS256(t.Context(), sha256.Sum256([]byte("header.claims")))
			// A short timeout can end while the Cloud KMS client is still being made, before any
			// call has a gRPC code to name; that is the same timeout, read as the context's deadline.
			namesWhy := func(err error) bool {
				return strings.Contains(err.Error(), row.code) || row.timeout > 0 && errors.Is(err, context.DeadlineExceeded)
			}
			if signature != nil || !errors.Is(err, kmssign.ErrSign) || !strings.Contains(err.Error(), row.version) || !namesWhy(err) {
				t.Fatalf("SignRS256 = %d bytes, %v; want no signature, ErrSign naming %s and %s", len(signature), err, row.version, row.code)
			}
			if took := time.Since(started); took > 20*time.Second {
				t.Fatalf("SignRS256 answered after %s; want it bounded by the client's timeout", took)
			}
		})
	}
}

// TestASignatureWaitingForItsClientEndsAtItsTimeout: the timeout bounds the whole signature,
// making the Cloud KMS client included: two signatures that wait on a make that does not end each
// fail within the timeout, naming Cloud KMS and the deadline, instead of waiting on the make or on
// each other. Named revert: start the timeout after the client is made, or make it under a lock its
// waiters cannot leave, and the signatures wait until the test's deadline.
func TestASignatureWaitingForItsClientEndsAtItsTimeout(t *testing.T) {
	t.Parallel()
	client := &kmssign.Client{Timeout: 200 * time.Millisecond}
	_, release := kmssign.FakeClientForTest(client, true)
	defer release()
	errs := make(chan error, 2)
	started := time.Now()
	for range 2 {
		go func() {
			_, err := client.Signer(version).SignRS256(t.Context(), sha256.Sum256([]byte("header.claims")))
			errs <- err
		}()
	}
	for range 2 {
		select {
		case err := <-errs:
			if !errors.Is(err, kmssign.ErrSign) || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("SignRS256 waiting on its client = %v; want ErrSign at the timeout's deadline", err)
			}
		case <-time.After(20 * time.Second):
			t.Fatalf("SignRS256 waiting on its client had not answered %s after it started; want it bounded by the client's timeout", time.Since(started))
		}
	}
}

// TestCloseClosesTheClientAndOneAMakeFinishesAfterIt: Close closes the Cloud KMS client a signature
// made, and a client whose make was still in flight when Close ran is closed when that make ends,
// and kept by nobody; a signature after Close fails as ErrSign. Named revert: keep a client made
// after Close, and its close count stays 0.
func TestCloseClosesTheClientAndOneAMakeFinishesAfterIt(t *testing.T) {
	t.Parallel()
	digest := sha256.Sum256([]byte("header.claims"))
	made := &kmssign.Client{Timeout: time.Second}
	closed, _ := kmssign.FakeClientForTest(made, false)
	if _, err := made.Signer(version).SignRS256(t.Context(), digest); !errors.Is(err, kmssign.ErrSign) {
		t.Fatalf("SignRS256 at the fake = %v; want ErrSign", err)
	}
	if err := made.Close(); err != nil || len(closed) != 1 {
		t.Fatalf("Close = %v after one make, with %d clients closed; want nil and 1", err, len(closed))
	}
	<-closed
	if _, err := made.Signer(version).SignRS256(t.Context(), digest); !errors.Is(err, kmssign.ErrSign) || len(closed) != 0 {
		t.Fatalf("SignRS256 after Close = %v, with %d more clients closed; want ErrSign and no new client", err, len(closed))
	}

	making := &kmssign.Client{Timeout: 100 * time.Millisecond}
	closed, release := kmssign.FakeClientForTest(making, true)
	defer release()
	if _, err := making.Signer(version).SignRS256(t.Context(), digest); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("SignRS256 waiting on a stalled make = %v; want its deadline", err)
	}
	if err := making.Close(); err != nil || len(closed) != 0 {
		t.Fatalf("Close with a make in flight = %v, with %d clients closed; want nil and 0", err, len(closed))
	}
	ended := kmssign.MakingForTest(making)
	release()
	<-ended
	if len(closed) != 1 {
		t.Fatalf("a client whose make ended after Close was closed %d times; want 1", len(closed))
	}
}

// vectorPublicKey and vectorPublicKeyPlusSlash are public keys whose fingerprints, by the command
// GitHub documents for an App's keys (`openssl rsa -in KEY -pubout -outform DER | openssl sha256
// -binary | openssl base64`,
// https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/managing-private-keys-for-github-apps#verifying-private-keys),
// are their fingerprint constants less the SHA256: prefix, which GitHub's key list shows before
// them. The second's holds a + and a /, the two characters standard base64 has and URL-safe base64
// writes otherwise.
const (
	vectorPublicKey = `-----BEGIN PUBLIC KEY-----
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEAruJL4KiShI1DwW2TRoNM
IzYSoABWE5x9XvtsOeIE1QTCGBBbg3dO7Knr0VAM6xTBuyW7fCLpjvAFQFmqZesK
wFUSndJEf8ylM7hS+BL8tWgK/9jwC57VSYQQGj/xQFmmL3LcPb2HeWQjgckLvo6v
vX2zYrIZ0RagruXy3Dg+CIx/nBIUO/cw3w+yZ/UuA9DGCgcNqexsRqQ9xW0ug/Ie
tzMpdeRRQe3ty04/1gYoMSCdLaP60cSsF7uxrnEo4qqiR3GA0126ap/41YXqR96b
SIlxzQ2UnWfnayAIPN4+s6i7VzbTogvsa0Xi/6ngaCVWRjXvdRKuHK1ibFyOcLV2
TwIDAQAB
-----END PUBLIC KEY-----
`
	vectorFingerprint = "SHA256:JIdBlZd4xR7ogjypuPyG7tni2OFy6GYZjlVclrMf72s="

	vectorPublicKeyPlusSlash = `-----BEGIN PUBLIC KEY-----
MIIBIjANBgkqhkiG9w0BAQEFAAOCAQ8AMIIBCgKCAQEA2190sJ8DWZZIvZqKkJd9
vKVMTprCMjDkv2p8TkzVw72N1jxt1in0ulk4yY4LQOGv+j3rJkX3kUTZG+Vdw4+M
FCeiEe8Yi4lPfFx0MkPYfipPfMIgF6dRAZXeeKSafpCFnGlfM2KwW2uYk0+oMVcx
olNyi7lRtax1akUbwTH83NG4PgavlKAeM/4JT70o1fC31KP3HlQnyn6Cw/wDKdQ4
PI7mMPt7mmJo84ufWL6Ts2BQtff0yGUeu1j9SBp+cAowYnkUL4sQj5NhA+0GYvX2
DU2zPC8byUXJEBg2YeFwbmMVflVHWaK00Rh6Bxi81+/x7A8OAX0wkP3YEqDMLTW4
9QIDAQAB
-----END PUBLIC KEY-----
`
	vectorFingerprintPlusSlash = "SHA256:BkfolSAfSrEukpO+0n8EKPmu652JJuJUs2/tG2DSogw="
)

// TestTheFingerprintIsTheOneGitHubShowsForTheKey: the fingerprint of a key version's public key is
// the one GitHub shows for the App key of that public key, so the two lists can be matched as
// text. Named revert: hash the PKCS #1 encoding, or the PEM's text, drop the SHA256: prefix, or
// write URL-safe base64, and a fingerprint differs from GitHub's.
func TestTheFingerprintIsTheOneGitHubShowsForTheKey(t *testing.T) {
	t.Parallel()
	for pemText, want := range map[string]string{vectorPublicKey: vectorFingerprint, vectorPublicKeyPlusSlash: vectorFingerprintPlusSlash} {
		server := kmssigntest.Start(t)
		server.SetPublicKeyPEM(version, pemText)
		fingerprint, err := server.Client().Fingerprint(t.Context(), version)
		if err != nil || fingerprint != want {
			t.Fatalf("Fingerprint = %q, %v; want %q", fingerprint, err, want)
		}
		if asked := server.PublicKeysAsked(); !slices.Equal(asked, []string{version}) {
			t.Fatalf("Cloud KMS was asked for the public keys of %q; want the bound version alone", asked)
		}
	}
}

// TestAPublicKeyTheChecksRefuseIsNoFingerprint: a public key Cloud KMS refuses, one it answers for
// another key version, one whose PEM does not match its CRC32C, and one that is no PEM public key
// give no fingerprint and an error wrapping ErrPublicKey that names the key version and, for a
// refused call, its gRPC code. Named revert: drop the version or the checksum check, and its row
// gives a fingerprint.
func TestAPublicKeyTheChecksRefuseIsNoFingerprint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refusal codes.Code
		fault   kmssigntest.Fault
		pem     string
		code    string
	}{
		{"refused", codes.PermissionDenied, kmssigntest.NoFault, vectorPublicKey, codes.PermissionDenied.String()},
		{"another key version", codes.OK, kmssigntest.OtherVersion, vectorPublicKey, ""},
		{"a corrupted PEM", codes.OK, kmssigntest.PEMCorrupted, vectorPublicKey, ""},
		{"no public key", codes.OK, kmssigntest.NoFault, "not a PEM block", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := kmssigntest.Start(t)
			server.SetPublicKeyPEM(version, row.pem)
			server.RefusePublicKey(row.refusal)
			server.SetPublicKeyFault(row.fault)
			fingerprint, err := server.Client().Fingerprint(t.Context(), version)
			if fingerprint != "" || !errors.Is(err, kmssign.ErrPublicKey) || !strings.Contains(err.Error(), row.code) || !strings.Contains(err.Error(), version) {
				t.Fatalf("Fingerprint = %q, %v; want none, and ErrPublicKey naming %s and %q", fingerprint, err, version, row.code)
			}
		})
	}
}
