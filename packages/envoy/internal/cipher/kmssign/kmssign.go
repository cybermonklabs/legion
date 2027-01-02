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

const DefaultTimeout = 10 * time.Second

var ErrSign = errors.New("no signature from Cloud KMS")

var ErrPublicKey = errors.New("no public key from Cloud KMS")

type keyManagement interface {
	AsymmetricSign(ctx context.Context, req *kmspb.AsymmetricSignRequest, opts ...gax.CallOption) (*kmspb.AsymmetricSignResponse, error)
	GetPublicKey(ctx context.Context, req *kmspb.GetPublicKeyRequest, opts ...gax.CallOption) (*kmspb.PublicKey, error)
	Encrypt(ctx context.Context, req *kmspb.EncryptRequest, opts ...gax.CallOption) (*kmspb.EncryptResponse, error)
	Decrypt(ctx context.Context, req *kmspb.DecryptRequest, opts ...gax.CallOption) (*kmspb.DecryptResponse, error)
	Close() error
}

var errClosed = errors.New("the Cloud KMS client is closed")

type Client struct {
	Options []option.ClientOption
	Timeout time.Duration

	mu        sync.Mutex
	client    keyManagement
	making    chan struct{}
	madeErr   error
	closed    bool
	newClient func(ctx context.Context, opts ...option.ClientOption) (keyManagement, error)
}

func (c *Client) Signer(version string) githubappjwt.Signer {
	return signer{client: c, version: version}
}

func (c *Client) Sealer(key string) Sealer { return Sealer{client: c, key: key} }

type Sealer struct {
	client *Client
	key    string
}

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

func codeOf(err error) codes.Code {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return status.FromContextError(err).Code()
	}
	return status.Code(err)
}

// SignRS256 answers a failure as ErrSign, the bound key version, and a status code or this package's
// own words. A release hands that text to its caller, so it never repeats what Cloud KMS answered or
// what the client library said. A signature that the cancellation of ctx ended also holds that
// cancellation (errors.Is), which its text does not show, so a caller can tell its own leaving from a
// failure of Cloud KMS's.
func (s signer) SignRS256(ctx context.Context, digest [32]byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, s.client.timeout())
	defer cancel()
	client, err := s.client.keyManagement(ctx)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, fmt.Errorf("%w: make the Cloud KMS client to sign with %s: %w", ErrSign, s.version, ctx.Err())
	case err != nil:
		return nil, fmt.Errorf("%w: make the Cloud KMS client to sign with %s: %s", ErrSign, s.version, codeOf(err))
	}
	// arch: sends id=broker-key-service in="Secrets broker" to="Other outside services" via="gRPC" crosses="Signing requests and encrypted Slack login-chain state" direction="two-way" when="BROKER_KMS_APP_SECRETS or BROKER_SLACK_CHAIN_KMS_KEY"
	answer, err := client.AsymmetricSign(ctx, &kmspb.AsymmetricSignRequest{
		Name:         s.version,
		Digest:       &kmspb.Digest{Digest: &kmspb.Digest_Sha256{Sha256: digest[:]}},
		DigestCrc32C: wrapperspb.Int64(crc32c(digest[:])),
	})
	switch {
	case err != nil && codeOf(err) == codes.Canceled && errors.Is(ctx.Err(), context.Canceled):
		return nil, endedCall{fmt.Errorf("%w: asymmetric sign with %s failed: %s", ErrSign, s.version, codes.Canceled), ctx.Err()}
	case err != nil:
		return nil, fmt.Errorf("%w: asymmetric sign with %s failed: %s", ErrSign, s.version, codeOf(err))
	case !answer.GetVerifiedDigestCrc32C():
		return nil, fmt.Errorf("%w: asymmetric sign with %s: Cloud KMS did not verify the digest's CRC32C, so it may have signed another digest than the one sent", ErrSign, s.version)
	case answer.GetName() != s.version:
		return nil, fmt.Errorf("%w: asymmetric sign with %s: Cloud KMS answered for another key version than the bound one", ErrSign, s.version)
	case answer.GetSignatureCrc32C() == nil || answer.GetSignatureCrc32C().GetValue() != crc32c(answer.GetSignature()):
		return nil, fmt.Errorf("%w: asymmetric sign with %s: the signature does not match its CRC32C, so it changed on the way", ErrSign, s.version)
	}
	return answer.GetSignature(), nil
}

type endedCall struct {
	error
	ended error
}

func (e endedCall) Unwrap() []error { return []error{e.error, e.ended} }
