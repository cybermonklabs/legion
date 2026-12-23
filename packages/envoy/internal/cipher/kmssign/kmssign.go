// Package kmssign signs GitHub App JSON Web Tokens with Cloud Key Management Service (KMS) and
// seals brokered login chains with a symmetric Cloud KMS key. The broker (cmd/cipherd) uses its
// Client; agent-secrets decodes stored values but never signs or seals, so it links no Cloud KMS
// client.
//
// Each signature carries the digest's CRC32C, and Cloud KMS's answer is used only where it says it
// verified that checksum, names the key version the Signer is bound to, and carries a signature
// whose own CRC32C matches: the integrity checks Cloud KMS documents for AsymmetricSign and
// GetPublicKey (https://cloud.google.com/kms/docs/data-integrity-guidelines). Any other answer,
// and every failed or late call, is an error naming Cloud KMS; there is no other way to sign.
package kmssign

import (
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"strings"
	"sync"
	"time"

	kms "cloud.google.com/go/kms/apiv1"
	"cloud.google.com/go/kms/apiv1/kmspb"
	gax "github.com/googleapis/gax-go/v2"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/wrapperspb"

	"github.com/sjawhar/envoy/internal/githubappjwt"
)

// DefaultTimeout bounds one signature when Client.Timeout is zero: well inside the 30 s an
// agent-secrets client gives a whole call (leasetime.RenewClientTimeout), which a mint's GitHub
// calls share, and far past the tens of milliseconds an HSM signature takes.
const DefaultTimeout = 10 * time.Second

// ErrSign is every failure of a signature: Cloud KMS could not be reached, refused, failed or did
// not answer in time, or answered in a way the integrity checks refuse.
var ErrSign = errors.New("no signature from Cloud KMS")

// ErrPublicKey is every failure of a public-key read: Cloud KMS could not be reached, refused,
// failed or did not answer in time, or answered a public key the integrity checks refuse.
var ErrPublicKey = errors.New("no public key from Cloud KMS")

type keyManagement interface {
	AsymmetricSign(ctx context.Context, req *kmspb.AsymmetricSignRequest, opts ...gax.CallOption) (*kmspb.AsymmetricSignResponse, error)
	GetPublicKey(ctx context.Context, req *kmspb.GetPublicKeyRequest, opts ...gax.CallOption) (*kmspb.PublicKey, error)
	Encrypt(ctx context.Context, req *kmspb.EncryptRequest, opts ...gax.CallOption) (*kmspb.EncryptResponse, error)
	Decrypt(ctx context.Context, req *kmspb.DecryptRequest, opts ...gax.CallOption) (*kmspb.DecryptResponse, error)
	Close() error
}

var errClosed = errors.New("the Cloud KMS client is closed")

// Client binds signers and sealers to Cloud KMS keys. It opens the Cloud KMS client only on its
// first use, so a broker that uses neither needs no Cloud KMS credential. A failed make is tried
// again at the next call.
type Client struct {
	// Options are the options the Cloud KMS client is made with: none in production, where it
	// reaches Cloud KMS's own endpoint with the pod's Workload Identity credential, and a test's
	// endpoint of its own (kmssigntest).
	Options []option.ClientOption
	// Timeout bounds each operation, DefaultTimeout when zero.
	Timeout time.Duration

	mu     sync.Mutex
	client keyManagement
	// making is closed when the make in flight ends, and nil while none is; madeErr is the last
	// make's failure.
	making    chan struct{}
	madeErr   error
	closed    bool
	newClient func(ctx context.Context, opts ...option.ClientOption) (keyManagement, error)
}

// Signer is the Signer of version, the full resource name of a Cloud KMS key version
// (projects/…/cryptoKeyVersions/<n>). It signs with that version alone: an answer naming another
// is refused.
func (c *Client) Signer(version string) githubappjwt.Signer {
	return signer{client: c, version: version}
}

// Sealer uses the named symmetric CryptoKey, not a fixed version, so Cloud KMS can rotate the
// primary version without making older ciphertext unreadable.
func (c *Client) Sealer(key string) Sealer { return Sealer{client: c, key: key} }

// Sealer protects plaintext and its additional authenticated data using a Cloud KMS key.
type Sealer struct {
	client *Client
	key    string
}

// Seal encrypts plaintext and binds it to aad. It accepts only an integrity-checked KMS reply
// under the bound key.
func (s Sealer) Seal(ctx context.Context, plaintext, aad []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.client.timeout())
	defer cancel()
	client, err := s.client.keyManagement(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not open Cloud KMS to encrypt: %s", codeOf(err))
	}
	answer, err := client.Encrypt(ctx, &kmspb.EncryptRequest{
		Name: s.key, Plaintext: plaintext, AdditionalAuthenticatedData: aad,
		PlaintextCrc32C: wrapperspb.Int64(crc32c(plaintext)), AdditionalAuthenticatedDataCrc32C: wrapperspb.Int64(crc32c(aad)),
	})
	switch {
	case err != nil:
		return nil, fmt.Errorf("Cloud KMS encryption failed: %s", codeOf(err))
	case !answer.GetVerifiedPlaintextCrc32C() || !answer.GetVerifiedAdditionalAuthenticatedDataCrc32C():
		return nil, errors.New("Cloud KMS did not verify both encryption request checksums")
	case !strings.HasPrefix(answer.GetName(), s.key+"/cryptoKeyVersions/"):
		return nil, errors.New("Cloud KMS encrypted with a version outside the bound key")
	case answer.GetCiphertextCrc32C() == nil || answer.GetCiphertextCrc32C().GetValue() != crc32c(answer.GetCiphertext()):
		return nil, errors.New("Cloud KMS ciphertext does not match its checksum")
	}
	return answer.GetCiphertext(), nil
}

// Open decrypts ciphertext under the same key and aad. Cloud KMS rejects a bad request checksum
// on Decrypt; only the plaintext checksum comes back.
func (s Sealer) Open(ctx context.Context, ciphertext, aad []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.client.timeout())
	defer cancel()
	client, err := s.client.keyManagement(ctx)
	if err != nil {
		return nil, fmt.Errorf("could not open Cloud KMS to decrypt: %s", codeOf(err))
	}
	answer, err := client.Decrypt(ctx, &kmspb.DecryptRequest{
		Name: s.key, Ciphertext: ciphertext, AdditionalAuthenticatedData: aad,
		CiphertextCrc32C: wrapperspb.Int64(crc32c(ciphertext)), AdditionalAuthenticatedDataCrc32C: wrapperspb.Int64(crc32c(aad)),
	})
	switch {
	case err != nil:
		return nil, fmt.Errorf("Cloud KMS decryption failed: %s", codeOf(err))
	case answer.GetPlaintextCrc32C() == nil || answer.GetPlaintextCrc32C().GetValue() != crc32c(answer.GetPlaintext()):
		return nil, errors.New("Cloud KMS plaintext does not match its checksum")
	}
	return answer.GetPlaintext(), nil
}

// Close closes c's Cloud KMS client, and the one a make in flight ends with, which releases the
// SDK's connections and goroutines. Every signature after it fails.
func (c *Client) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
	client := c.client
	c.client = nil
	if client == nil {
		return nil
	}
	return client.Close()
}

// keyManagement is c's Cloud KMS client, made by one make that every caller waits on until its own
// context ends, so a slow make holds no signature past its timeout. The make runs on no caller's
// context, since the client outlives the signature that started it.
func (c *Client) keyManagement(ctx context.Context) (keyManagement, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errClosed
	}
	if c.client != nil {
		client := c.client
		c.mu.Unlock()
		return client, nil
	}
	if c.making == nil {
		c.making = make(chan struct{})
		go c.makeClient(c.making)
	}
	making := c.making
	c.mu.Unlock()
	select {
	case <-making:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.client != nil:
		return c.client, nil
	case c.closed:
		return nil, errClosed
	default:
		return nil, c.madeErr
	}
}

// makeClient makes c's Cloud KMS client and closes done; a client made after c's Close is closed at
// once. option.WithLogger discards the SDK's own debug log (GOOGLE_SDK_GO_LOGGING_LEVEL), which at
// debug level logs each request and answer as protojson, the signature among them; the broker's
// Secret Manager clients take the same precaution.
func (c *Client) makeClient(done chan struct{}) {
	newClient := c.newClient
	if newClient == nil {
		newClient = func(ctx context.Context, opts ...option.ClientOption) (keyManagement, error) {
			return kms.NewKeyManagementClient(ctx, opts...)
		}
	}
	client, err := newClient(context.Background(), append([]option.ClientOption{option.WithLogger(slog.New(slog.DiscardHandler))}, c.Options...)...)
	c.mu.Lock()
	switch {
	case err != nil:
	case c.closed:
		_ = client.Close()
	default:
		c.client = client
	}
	c.madeErr, c.making = err, nil
	c.mu.Unlock()
	close(done)
}

func (c *Client) timeout() time.Duration {
	if c.Timeout > 0 {
		return c.Timeout
	}
	return DefaultTimeout
}

// Fingerprint is the fingerprint of version's public key in the form GitHub lists an App's keys
// in: SHA256: and the standard base64 of the SHA-256 of the key's DER SubjectPublicKeyInfo, which
// is what GitHub's documented check computes
// (https://docs.github.com/en/apps/creating-github-apps/authenticating-with-a-github-app/managing-private-keys-for-github-apps#verifying-private-keys).
// It reads the key within the client's timeout, and its errors wrap ErrPublicKey and name the key
// version. Reading it needs cloudkms.cryptoKeyVersions.viewPublicKey, which signing does not.
func (c *Client) Fingerprint(ctx context.Context, version string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	client, err := c.keyManagement(ctx)
	if err != nil {
		return "", fmt.Errorf("%w: make the Cloud KMS client to read %s: %w", ErrPublicKey, version, err)
	}
	answer, err := client.GetPublicKey(ctx, &kmspb.GetPublicKeyRequest{Name: version})
	switch {
	case err != nil:
		return "", fmt.Errorf("%w: get the public key of %s failed: %s", ErrPublicKey, version, codeOf(err))
	case answer.GetName() != version:
		return "", fmt.Errorf("%w: get the public key of %s: Cloud KMS answered %q, not the key version asked for", ErrPublicKey, version, answer.GetName())
	case answer.GetPemCrc32C() == nil || answer.GetPemCrc32C().GetValue() != crc32c([]byte(answer.GetPem())):
		return "", fmt.Errorf("%w: get the public key of %s: the PEM does not match its CRC32C, so it changed on the way", ErrPublicKey, version)
	}
	block, _ := pem.Decode([]byte(answer.GetPem()))
	if block == nil || block.Type != "PUBLIC KEY" {
		return "", fmt.Errorf("%w: get the public key of %s: the answer holds no PEM public key", ErrPublicKey, version)
	}
	if _, err := x509.ParsePKIXPublicKey(block.Bytes); err != nil {
		return "", fmt.Errorf("%w: get the public key of %s: the answer holds no PEM public key: %w", ErrPublicKey, version, err)
	}
	sum := sha256.Sum256(block.Bytes)
	return "SHA256:" + base64.StdEncoding.EncodeToString(sum[:]), nil
}

type signer struct {
	client  *Client
	version string
}

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func crc32c(data []byte) int64 { return int64(crc32.Checksum(data, castagnoli)) }

// codeOf is the gRPC code that names err, a failed AsymmetricSign. The client retries a call
// Cloud KMS answered Unavailable or DeadlineExceeded, and a context that ends between two attempts
// ends the call with the context's own error rather than a status, so that error is named by the
// code it stands for.
func codeOf(err error) codes.Code {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return status.FromContextError(err).Code()
	}
	return status.Code(err)
}

// SignRS256 asks Cloud KMS for the RSASSA-PKCS1-v1_5 SHA-256 signature of digest with s's key
// version, within the client's timeout, which the wait for the Cloud KMS client counts against.
// Its errors wrap ErrSign, name the key version, and name a failed call by its gRPC code alone.
func (s signer) SignRS256(ctx context.Context, digest [32]byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.client.timeout())
	defer cancel()
	client, err := s.client.keyManagement(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: make the Cloud KMS client to sign with %s: %w", ErrSign, s.version, err)
	}
	answer, err := client.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{
		Name:         s.version,
		Digest:       &kmspb.Digest{Digest: &kmspb.Digest_Sha256{Sha256: digest[:]}},
		DigestCrc32C: wrapperspb.Int64(crc32c(digest[:])),
	})
	switch {
	case err != nil:
		return nil, fmt.Errorf("%w: asymmetric sign with %s failed: %s", ErrSign, s.version, codeOf(err))
	case !answer.GetVerifiedDigestCrc32C():
		return nil, fmt.Errorf("%w: asymmetric sign with %s: Cloud KMS did not verify the digest's CRC32C, so it may have signed another digest than the one sent", ErrSign, s.version)
	case answer.GetName() != s.version:
		return nil, fmt.Errorf("%w: asymmetric sign with %s: Cloud KMS signed with %q, not the bound key version", ErrSign, s.version, answer.GetName())
	case answer.GetSignatureCrc32C() == nil || answer.GetSignatureCrc32C().GetValue() != crc32c(answer.GetSignature()):
		return nil, fmt.Errorf("%w: asymmetric sign with %s: the signature does not match its CRC32C, so it changed on the way", ErrSign, s.version)
	}
	return answer.GetSignature(), nil
}
