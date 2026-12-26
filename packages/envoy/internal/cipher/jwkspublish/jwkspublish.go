// Package jwkspublish publishes the public key of a google-session signing key to a Google Secret
// Manager secret, as a JSON Web Key Set beside the Cloud KMS key version it describes. The
// broker's issuer answers on the tailnet alone, so a verifier outside it cannot fetch the key set
// from the issuer and reads the secret instead.
package jwkspublish

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	gax "github.com/googleapis/gax-go/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// DefaultTimeout bounds one publication, the Cloud KMS read and both Secret Manager calls
// together, where Publisher sets none.
const DefaultTimeout = 30 * time.Second

// ErrPublish heads every failure of Publish. Each one leaves the newest stored version as it was.
var ErrPublish = errors.New("no Google session key set published")

// Binding is one google-session secret, the Cloud KMS key version bound to sign for it, the key id
// the broker writes in each assertion it signs with that version, and the Secret Manager secret
// the key set is published to (projects/<project number>/secrets/<secret id>).
type Binding struct {
	Name       string
	KeyVersion string
	Kid        string
	Secret     string
}

// Document is one publication. A reader hands JWKS to the verifier it configures, and refuses to
// do so where KeyVersion is not the key version the broker it verifies is deployed with.
type Document struct {
	KeyVersion string `json:"kms_key_version"`
	Kid        string `json:"kid"`
	JWKS       KeySet `json:"jwks"`
}

// KeySet is a JSON Web Key Set, the form Google Workload Identity Federation takes a provider's
// keys in.
type KeySet struct {
	Keys []JWK `json:"keys"`
}

// JWK is one RSA public key of a KeySet.
type JWK struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// PublicKeys reads the public key of a Cloud KMS key version (kmssign.Client).
type PublicKeys interface {
	PublicKey(ctx context.Context, version string) (crypto.PublicKey, error)
}

// Versions is what a publication asks of Secret Manager (*secretmanager.Client).
type Versions interface {
	AccessSecretVersion(ctx context.Context, req *secretmanagerpb.AccessSecretVersionRequest, opts ...gax.CallOption) (*secretmanagerpb.AccessSecretVersionResponse, error)
	AddSecretVersion(ctx context.Context, req *secretmanagerpb.AddSecretVersionRequest, opts ...gax.CallOption) (*secretmanagerpb.SecretVersion, error)
}

// Publisher publishes the key sets of a broker's google-session bindings.
type Publisher struct {
	Keys    PublicKeys
	Secrets Versions
	Timeout time.Duration
}

// Outcome is what one Publish did.
type Outcome int

const (
	// Unchanged is the newest stored version already holding this key set.
	Unchanged Outcome = iota
	// Added is a version added, holding a key set the secret did not hold.
	Added
)

func (o Outcome) String() string {
	if o == Added {
		return "added"
	}
	return "unchanged"
}

// Publish adds a version of b.Secret holding b's key set, unless the newest version there holds
// that key set already. It reads that version rather than remembering what it published, so a
// restart with an unchanged key adds none.
func (p Publisher) Publish(ctx context.Context, b Binding) (Outcome, error) {
	if b.Secret == "" || b.KeyVersion == "" || b.Kid == "" {
		return Unchanged, fmt.Errorf("%w: %s needs a destination secret, a key version and a key id, got %q, %q and %q", ErrPublish, b.Name, b.Secret, b.KeyVersion, b.Kid)
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	document, err := p.document(ctx, b)
	if err != nil {
		return Unchanged, err
	}
	stored, err := p.stored(ctx, b)
	if err != nil {
		return Unchanged, err
	}
	if bytes.Equal(stored, document) {
		return Unchanged, nil
	}
	if _, err := p.Secrets.AddSecretVersion(ctx, &secretmanagerpb.AddSecretVersionRequest{
		Parent:  b.Secret,
		Payload: &secretmanagerpb.SecretPayload{Data: document},
	}); err != nil {
		return Unchanged, fmt.Errorf("%w: add a version of %s for %s failed: %s", ErrPublish, b.Secret, b.Name, status.Code(err))
	}
	return Added, nil
}

func (p Publisher) timeout() time.Duration {
	if p.Timeout > 0 {
		return p.Timeout
	}
	return DefaultTimeout
}

// stored is the newest published document, and nil where the secret holds no version yet. A read
// that fails is no publication: adding a version without it would add one at every start.
func (p Publisher) stored(ctx context.Context, b Binding) ([]byte, error) {
	answer, err := p.Secrets.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: b.Secret + "/versions/latest"})
	switch {
	case status.Code(err) == codes.NotFound:
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("%w: read the newest version of %s for %s failed: %s", ErrPublish, b.Secret, b.Name, status.Code(err))
	}
	return answer.GetPayload().GetData(), nil
}

func (p Publisher) document(ctx context.Context, b Binding) ([]byte, error) {
	key, err := p.Keys.PublicKey(ctx, b.KeyVersion)
	if err != nil {
		return nil, fmt.Errorf("%w: %s for %s: %w", ErrPublish, b.KeyVersion, b.Name, err)
	}
	public, rsaKey := key.(*rsa.PublicKey)
	if !rsaKey {
		return nil, fmt.Errorf("%w: %s for %s holds a %T, and a Google session assertion is signed RS256", ErrPublish, b.KeyVersion, b.Name, key)
	}
	return json.Marshal(Document{
		KeyVersion: b.KeyVersion,
		Kid:        b.Kid,
		JWKS: KeySet{Keys: []JWK{{
			Kty: "RSA",
			Use: "sig",
			Alg: "RS256",
			Kid: b.Kid,
			N:   base64.RawURLEncoding.EncodeToString(public.N.Bytes()),
			E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(public.E)).Bytes()),
		}}},
	})
}
