// Package jwkspublish publishes the public keys that verify a broker's Google session assertions
// to a Google Secret Manager secret. The broker's issuer answers on its private network alone, so
// a verifier outside it cannot fetch the keys from the issuer and reads this secret instead.
//
// A publication names every key a verifier must accept, not the one that signs: during a rotation
// the set holds the outgoing and incoming keys together, so assertions already issued stay
// verifiable until they expire. Which key signs is the deployment's binding, not this document's.
package jwkspublish

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	gax "github.com/googleapis/gax-go/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// DefaultTimeout bounds one publication: every Cloud KMS read and every Secret Manager call it
// makes, together, where Publisher sets none. It also bounds how long a publication may hold the
// database lock that serializes it against the other replicas.
const DefaultTimeout = 30 * time.Second

var (
	// ErrPublish heads a failure that left the newest stored version as it was.
	ErrPublish = errors.New("no Google session verification keys published")
	// ErrUncertain heads a failure that may or may not have added a version: the add was sent and
	// its answer was lost. A caller may not add again on this error, and may not report a
	// receipt; the next publication reconciles what is stored.
	ErrUncertain = fmt.Errorf("%w: the outcome of an add is unknown", ErrPublish)
)

// Pair is one verification key: the key id assertions carry in their header, and the Cloud KMS
// key version whose public key verifies them. The deployment configures the pairs; the broker
// never lists a key's enabled versions to find them.
type Pair struct {
	Kid        string
	KeyVersion string
}

// Publication is one destination and the exact keys a verifier must hold for it.
type Publication struct {
	// Name is the stored google-session secret whose assertions these keys verify.
	Name string
	// Secret is the destination, projects/<project number>/secrets/<secret id>.
	Secret string
	// Pairs are the verification keys, in the order the deployment configured them, which is the
	// order the document carries so its bytes are stable.
	Pairs []Pair
}

// Document is one publication's content. It carries one entry per verification key, and names no
// signer: a reader forms the verifier's key set from the jwk members alone.
type Document struct {
	Keys []Entry `json:"keys"`
}

// Entry is one verification key and the Cloud KMS key version it was read from.
type Entry struct {
	KeyVersion string `json:"kms_key_version"`
	JWK        JWK    `json:"jwk"`
}

// JWK is one RSA public key (RFC 7517).
type JWK struct {
	Kty string `json:"kty"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	Kid string `json:"kid"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// NewJWK is the public half of an RSA signing key as a verifier reads it.
func NewJWK(kid string, public *rsa.PublicKey) JWK {
	return JWK{
		Kty: "RSA",
		Use: "sig",
		Alg: "RS256",
		Kid: kid,
		N:   base64.RawURLEncoding.EncodeToString(public.N.Bytes()),
		E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(public.E)).Bytes()),
	}
}

// Thumbprint is the key's SHA-256 JSON Web Key thumbprint (RFC 7638), base64url without padding.
// A reader compares it with the thumbprint of the key it was asked to approve, so a key swapped
// under an unchanged id does not pass.
func (k JWK) Thumbprint() string {
	canonical := `{"e":"` + k.E + `","kty":"` + k.Kty + `","n":"` + k.N + `"}`
	sum := sha256.Sum256([]byte(canonical))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// PublicKeys reads the public key of a Cloud KMS key version (kmssign.Client), which refuses an
// answer that names another version.
type PublicKeys interface {
	PublicKey(ctx context.Context, version string) (crypto.PublicKey, error)
}

// Versions is what a publication asks of Secret Manager (*secretmanager.Client).
type Versions interface {
	AccessSecretVersion(ctx context.Context, req *secretmanagerpb.AccessSecretVersionRequest, opts ...gax.CallOption) (*secretmanagerpb.AccessSecretVersionResponse, error)
	AddSecretVersion(ctx context.Context, req *secretmanagerpb.AddSecretVersionRequest, opts ...gax.CallOption) (*secretmanagerpb.SecretVersion, error)
}

// Publisher publishes a broker's verification keys.
type Publisher struct {
	Keys    PublicKeys
	Secrets Versions
	Timeout time.Duration
}

// Outcome is what one Publish did.
type Outcome int

const (
	// Unchanged is a stored version that already held exactly these keys.
	Unchanged Outcome = iota
	// Added is a version added because the stored keys differed.
	Added
)

func (o Outcome) String() string {
	if o == Added {
		return "added"
	}
	return "unchanged"
}

// Receipt names what a verifier may now be pinned to. It exists only where the broker read the
// numbered version back and found exactly the keys it meant to publish, so a caller may report it
// as eligible for a reviewed pin.
type Receipt struct {
	Name    string
	Secret  string
	Version string
	Number  string
	Keys    []KeyReceipt
	Outcome Outcome
}

// KeyReceipt is one published key, as a reviewer compares it with the deployment they approved.
type KeyReceipt struct {
	Kid        string `json:"kid"`
	KeyVersion string `json:"kms_key_version"`
	Thumbprint string `json:"thumbprint"`
}

// Publish makes the destination hold exactly p's keys and returns the numbered version it read
// back. It adds no version where the stored keys already match, and the version it reports is one
// it read by number: the latest alias can answer with an older version, so no receipt rests on it.
func (p Publisher) Publish(ctx context.Context, pub Publication) (Receipt, error) {
	if err := pub.valid(); err != nil {
		return Receipt{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, p.timeout())
	defer cancel()
	want, keys, err := p.document(ctx, pub)
	if err != nil {
		return Receipt{}, err
	}
	stored, version, err := p.newest(ctx, pub)
	if err != nil {
		return Receipt{}, err
	}
	outcome := Unchanged
	if !bytes.Equal(stored, want) {
		if version, err = p.add(ctx, pub, want); err != nil {
			return Receipt{}, err
		}
		outcome = Added
	}
	if err := p.confirm(ctx, pub, version, want); err != nil {
		return Receipt{}, err
	}
	return Receipt{
		Name:    pub.Name,
		Secret:  pub.Secret,
		Version: version,
		Number:  version[strings.LastIndex(version, "/")+1:],
		Keys:    keys,
		Outcome: outcome,
	}, nil
}

func (pub Publication) valid() error {
	switch {
	case pub.Secret == "":
		return fmt.Errorf("%w: %s names no destination secret", ErrPublish, pub.Name)
	case len(pub.Pairs) == 0:
		return fmt.Errorf("%w: %s names no verification key", ErrPublish, pub.Name)
	}
	for _, pair := range pub.Pairs {
		if pair.Kid == "" || pair.KeyVersion == "" {
			return fmt.Errorf("%w: %s names a verification key with no key id or no Cloud KMS key version", ErrPublish, pub.Name)
		}
	}
	return nil
}

func (p Publisher) timeout() time.Duration {
	if p.Timeout > 0 {
		return p.Timeout
	}
	return DefaultTimeout
}

// newest is the content of the newest stored version and the full name of the version it came
// from, and no content where the secret holds no version yet. A read that fails publishes
// nothing: adding a version without reading first would add one at every start.
func (p Publisher) newest(ctx context.Context, pub Publication) ([]byte, string, error) {
	answer, err := p.Secrets.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: pub.Secret + "/versions/latest"})
	switch {
	case status.Code(err) == codes.NotFound:
		return nil, "", nil
	case err != nil:
		return nil, "", fmt.Errorf("%w: read the newest version of %s for %s failed: %s", ErrPublish, pub.Secret, pub.Name, status.Code(err))
	}
	return answer.GetPayload().GetData(), answer.GetName(), nil
}

// add sends one add and returns the version it made. Where the answer is lost, it reconciles what
// is stored rather than sending a second add: a repeated add on an uncertain answer is how a
// destination collects a version per attempt.
func (p Publisher) add(ctx context.Context, pub Publication, want []byte) (string, error) {
	added, err := p.Secrets.AddSecretVersion(ctx, &secretmanagerpb.AddSecretVersionRequest{
		Parent:  pub.Secret,
		Payload: &secretmanagerpb.SecretPayload{Data: want},
	})
	if err == nil {
		return added.GetName(), nil
	}
	code := status.Code(err)
	if code != codes.Unavailable && code != codes.DeadlineExceeded && code != codes.Internal && code != codes.Unknown {
		return "", fmt.Errorf("%w: add a version of %s for %s failed: %s", ErrPublish, pub.Secret, pub.Name, code)
	}
	stored, version, readErr := p.newest(ctx, pub)
	if readErr != nil || !bytes.Equal(stored, want) {
		return "", fmt.Errorf("%w: add a version of %s for %s answered %s, and the stored keys do not show it landed", ErrUncertain, pub.Secret, pub.Name, code)
	}
	return version, nil
}

// confirm reads the numbered version and checks it holds exactly what was published. Reading the
// number rather than the alias is what makes the version safe to pin: Secret Manager may answer
// the alias with an older version.
func (p Publisher) confirm(ctx context.Context, pub Publication, version string, want []byte) error {
	if version == "" {
		return fmt.Errorf("%w: %s published to %s named no version to read back", ErrPublish, pub.Name, pub.Secret)
	}
	answer, err := p.Secrets.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: version})
	if err != nil {
		return fmt.Errorf("%w: read %s back for %s failed: %s", ErrPublish, version, pub.Name, status.Code(err))
	}
	if answer.GetName() != version {
		return fmt.Errorf("%w: read %s back for %s and Secret Manager answered %s", ErrPublish, version, pub.Name, answer.GetName())
	}
	if !bytes.Equal(answer.GetPayload().GetData(), want) {
		return fmt.Errorf("%w: %s holds keys other than the ones published for %s", ErrPublish, version, pub.Name)
	}
	return nil
}

// document is the bytes to publish and the receipt lines for the keys in them. Every key is read
// from the Cloud KMS version the deployment named, so a pair naming a version of another key, or
// a version that holds no RSA key, publishes nothing at all rather than a partial set.
func (p Publisher) document(ctx context.Context, pub Publication) ([]byte, []KeyReceipt, error) {
	document := Document{Keys: make([]Entry, 0, len(pub.Pairs))}
	receipts := make([]KeyReceipt, 0, len(pub.Pairs))
	for _, pair := range pub.Pairs {
		key, err := p.Keys.PublicKey(ctx, pair.KeyVersion)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: read %s for %s: %w", ErrPublish, pair.KeyVersion, pub.Name, err)
		}
		public, isRSA := key.(*rsa.PublicKey)
		if !isRSA {
			return nil, nil, fmt.Errorf("%w: %s for %s holds a %T, and a Google session assertion is signed RS256", ErrPublish, pair.KeyVersion, pub.Name, key)
		}
		jwk := NewJWK(pair.Kid, public)
		document.Keys = append(document.Keys, Entry{KeyVersion: pair.KeyVersion, JWK: jwk})
		receipts = append(receipts, KeyReceipt{Kid: pair.Kid, KeyVersion: pair.KeyVersion, Thumbprint: jwk.Thumbprint()})
	}
	bytes, err := json.Marshal(document)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: encode the keys for %s: %w", ErrPublish, pub.Name, err)
	}
	return bytes, receipts, nil
}
