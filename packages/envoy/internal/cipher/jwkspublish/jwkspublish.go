// Package jwkspublish publishes the public keys that verify a broker's Google session assertions
// to a Google Secret Manager secret. The broker's issuer answers on its private network alone, so
// a verifier outside it cannot fetch the keys from the issuer and reads this secret instead.
//
// A publication names every key a verifier must accept, not the one that signs: during a rotation
// the set holds the outgoing and incoming keys together, so assertions already issued stay
// verifiable until they expire. Which key signs is the deployment's binding, not this document's.
//
// Adding a version carries no request id, so an add whose answer is lost cannot be told from one
// that never happened. A publication therefore records what it is about to add before it sends it
// and clears that record only on evidence: a numbered read of those exact bytes, or an outright
// refusal. Absence is never evidence, because a request that timed out may commit afterwards.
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
	"strconv"
	"strings"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"github.com/google/uuid"
	gax "github.com/googleapis/gax-go/v2"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sjawhar/envoy/googlesessionkeys"
)

// DefaultTimeout bounds one publication: every Cloud KMS read and every Secret Manager call it
// makes, together.
const DefaultTimeout = 30 * time.Second

var (
	// ErrPublish heads every failure of Publish. None of them yields a receipt.
	ErrPublish = errors.New("no Google session verification keys published")
	// ErrUncertain heads a failure that leaves an add unresolved: it was sent and its answer was
	// lost, or a replica stopped between recording what it would send and sending it. No replica
	// adds again while it stands, and a later check resolves it if the version appears. One that
	// no check resolves needs an operator, since no elapsed time proves an add did not commit.
	ErrUncertain = fmt.Errorf("%w: an add may have landed and nothing has settled it", ErrPublish)
	// ErrElsewhere is another replica holding the claim to publish this destination. It is not a
	// fault: the other replica is publishing, and this one looks again at its next check.
	ErrElsewhere = fmt.Errorf("%w: another replica is publishing to this destination", ErrPublish)
)

// Publication is one destination and the exact keys a verifier must hold for it.
type Publication struct {
	// Name is the stored google-session secret whose assertions these keys verify.
	Name string
	// Secret is the destination, projects/<project number>/secrets/<secret id>.
	Secret string
	// Pairs are the verification keys. The document orders them by key id and then key version,
	// so their order here changes nothing that is published.
	Pairs []googlesessionkeys.Pair
	// Revision is the commit of the deployment that configured this key set, which the receipt
	// carries so a reviewer can compare the published keys with the deployment they approved.
	// A publication without one is refused: a receipt naming no deployment names nothing a
	// reviewer can pin a provider change to.
	Revision string
}

// Document is one publication's content. It carries one entry per verification key, and names no
// signer: a reader forms the verifier's key set from the jwk members alone.
type Document struct {
	Keys []Entry `json:"keys"`
}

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

// Held is a destination's recorded state (store.GoogleSessionPublication).
type Held struct {
	Verified int64
	Intent   []byte
	Claim    string
	Against  int64
	// By is the replica that holds the claim and At is when it took it. They tell an add that may
	// still be in flight from one that nothing is working on.
	By string
	At time.Time
}

// State is the durable record that lets a replica decide without guessing. Every transition is a
// locked transaction of its own: the advisory lock that serializes one ends at its COMMIT, so the
// committed row, not the lock, is what keeps the other replicas from adding.
type State interface {
	Publication(ctx context.Context, secret string) (Held, error)
	// Claim records, before any add is sent, that this replica will add a document of this digest
	// under this claim id. It answers false where an intent is already outstanding, or where
	// verified has moved since the caller read it. It runs recheck once it holds the lock and
	// before it writes, and an error of recheck claims nothing.
	Claim(ctx context.Context, secret, by, claim string, digest []byte, verified int64, now time.Time, recheck func(context.Context) error) (bool, error)
	// Resolve records a version read back by number holding exactly the published bytes, and
	// clears the named claim, which it matches by id and by the verified value it was taken
	// against so a replaced writer's late answer cannot clear its replacement's.
	Resolve(ctx context.Context, secret, claim string, against, verified int64, now time.Time) error
	// Refuse clears a claim whose add the service refused outright, the one answer that proves no
	// version was made.
	Refuse(ctx context.Context, secret, claim string, against int64, now time.Time) error
}

type Publisher struct {
	Keys    PublicKeys
	Secrets Versions
	State   State
	// Replica names this process in a claim, so an operator reading a stopped publication knows
	// which one held it.
	Replica string
	// Recheck reads the live configuration and stored value again. It runs under the lock that
	// serializes a claim, before the claim is written and the add is sent, and once more before a
	// receipt is returned, so a binding that moved underneath a publication, or while it waited for
	// that lock, neither adds a version nor certifies one.
	Recheck func(ctx context.Context, pub Publication) error
	Now     func() time.Time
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

// Receipt names what a verifier may be pinned to. It exists only where the broker read the
// numbered version back and found exactly the keys it meant to publish.
type Receipt struct {
	Name     string
	Secret   string
	Version  string
	Number   string
	Revision string
	Keys     []KeyReceipt
	Outcome  Outcome
}

// KeyReceipt is one published key, as a reviewer compares it with the deployment they approved.
type KeyReceipt struct {
	Kid        string `json:"kid"`
	KeyVersion string `json:"kms_key_version"`
	Thumbprint string `json:"thumbprint"`
}

// once refuses the transport's own retries. An add that the transport repeats is an add this
// broker cannot account for, since the service gives it no request id to repeat under.
var once = gax.WithRetry(func() gax.Retryer { return noRetry{} })

type noRetry struct{}

func (noRetry) Retry(error) (time.Duration, bool) { return 0, false }

// Publish makes the destination's newest version hold exactly pub's keys and returns that version,
// read back by its number. It adds none where a version already holds them.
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
	digest := sha256.Sum256(want)
	held, err := p.State.Publication(ctx, pub.Secret)
	if err != nil {
		return Receipt{}, fmt.Errorf("%w: read the recorded state of %s: %w", ErrPublish, pub.Secret, err)
	}
	if len(held.Intent) > 0 {
		settled, settleErr := p.settle(ctx, pub, held)
		switch {
		case settleErr == nil:
			held = settled
		case errors.Is(settleErr, ErrUncertain) && held.By != "" && held.By != p.Replica && p.now().Sub(held.At) < p.timeout():
			// The other replica's add may still be in flight. A later check finds its version, or a
			// claim old enough to report.
			return Receipt{}, ErrElsewhere
		default:
			return Receipt{}, settleErr
		}
	}
	number, stored, err := p.reconcile(ctx, pub, held.Verified)
	if err != nil {
		return Receipt{}, err
	}
	outcome, claim, against := Unchanged, "", int64(0)
	if !bytes.Equal(stored, want) {
		claim, against = uuid.NewString(), held.Verified
		number, err = p.publish(ctx, pub, claim, against, digest[:], want)
		if errors.Is(err, ErrUncertain) {
			// The answer to the add was lost. The version those exact bytes made, if the add
			// landed, is the evidence that settles the record, and it can be read now: leaving
			// it for a later check would hold a published version uncertified while nothing
			// else could add. Where no version carries them, the add is unsettled as before.
			//
			// This keeps the publication's own deadline. Another replica takes a claim older than
			// that for one nothing is working on, so nothing may work on it for longer.
			if settled, settleErr := p.settle(ctx, pub, Held{
				Verified: against, Intent: digest[:], Claim: claim, Against: against,
			}); settleErr == nil {
				number, err = settled.Verified, nil
			}
		}
		if err != nil {
			return Receipt{}, err
		}
		outcome = Added
	}
	if err := p.confirm(ctx, pub, number, want); err != nil {
		return Receipt{}, err
	}
	if err := p.recheck(ctx, pub); err != nil {
		return Receipt{}, err
	}
	if err := p.State.Resolve(ctx, pub.Secret, claim, against, number, p.now()); err != nil {
		return Receipt{}, fmt.Errorf("%w: record version %d of %s as verified: %w", ErrPublish, number, pub.Secret, err)
	}
	return Receipt{
		Name:     pub.Name,
		Secret:   pub.Secret,
		Version:  pub.version(number),
		Number:   strconv.FormatInt(number, 10),
		Revision: pub.Revision,
		Keys:     keys,
		Outcome:  outcome,
	}, nil
}

// settle looks for the version an outstanding intent may have made. It clears the intent only by
// finding those exact bytes under a number. Not finding them settles nothing: the add may commit
// after the search passed the number it will take.
//
// The search starts above the version the intent was taken against, not above the row's current
// verified. Those differ whenever another replica certified a version while this intent stood:
// Resolve advances verified by greatest() on its unchanged path without clearing an intent it
// does not own, so a search from verified would step over the very version this add made and
// strand an intent that nothing could then clear.
func (p Publisher) settle(ctx context.Context, pub Publication, held Held) (Held, error) {
	for number := held.Against + 1; ; number++ {
		data, found, err := p.read(ctx, pub, number)
		if err != nil {
			return held, err
		}
		if !found {
			return held, fmt.Errorf("%w: %s holds no version above %d carrying the add recorded under the claim %s, which does not show that add did not land", ErrUncertain, pub.Secret, held.Against, held.Claim)
		}
		if sum := sha256.Sum256(data); bytes.Equal(sum[:], held.Intent) {
			if err := p.State.Resolve(ctx, pub.Secret, held.Claim, held.Against, number, p.now()); err != nil {
				return held, fmt.Errorf("%w: settle the add recorded for %s at version %d: %w", ErrPublish, pub.Secret, number, err)
			}
			return Held{Verified: number}, nil
		}
	}
}

// reconcile is the newest readable version at or above verified, and its content. A destination
// this broker has no record of is reconciled the same way, from version 1, so versions that exist
// already are read before any is added.
func (p Publisher) reconcile(ctx context.Context, pub Publication, verified int64) (int64, []byte, error) {
	number, stored := verified, []byte(nil)
	if verified > 0 {
		data, found, err := p.read(ctx, pub, verified)
		if err != nil {
			return 0, nil, err
		}
		if !found {
			return 0, nil, fmt.Errorf("%w: version %d of %s, which this broker verified, cannot be read: a version it published is gone or unreadable, and publishing over that would hide it", ErrPublish, verified, pub.Secret)
		}
		stored = data
	}
	for {
		data, found, err := p.read(ctx, pub, number+1)
		if err != nil {
			return 0, nil, err
		}
		if !found {
			return number, stored, nil
		}
		number, stored = number+1, data
	}
}

// read is one version by its number. A version that is absent answers found false; one that
// cannot be read answers an error, since an unreadable version is not an absent one. A disabled
// version is unreadable: adding its keys again would undo what a person did by disabling it.
func (p Publisher) read(ctx context.Context, pub Publication, number int64) ([]byte, bool, error) {
	name := pub.version(number)
	answer, err := p.Secrets.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: name}, once)
	switch code := status.Code(err); {
	case code == codes.NotFound:
		return nil, false, nil
	case err != nil:
		return nil, false, fmt.Errorf("%w: read %s for %s failed: %s", ErrPublish, name, pub.Name, code)
	case answer.GetName() != name:
		return nil, false, fmt.Errorf("%w: read %s for %s and Secret Manager answered %s", ErrPublish, name, pub.Name, answer.GetName())
	}
	return answer.GetPayload().GetData(), true, nil
}

// publish claims the destination, rechecking the deployment as it does, and sends one add. The
// claim is committed first: a replica that stops between the claim and the add leaves an intent
// that only evidence clears, which is the cost of never adding twice.
func (p Publisher) publish(ctx context.Context, pub Publication, claim string, verified int64, digest, want []byte) (int64, error) {
	var moved error
	claimed, err := p.State.Claim(ctx, pub.Secret, p.Replica, claim, digest, verified, p.now(), func(ctx context.Context) error {
		moved = p.recheck(ctx, pub)
		return moved
	})
	if moved != nil {
		return 0, moved
	}
	if err != nil {
		return 0, fmt.Errorf("%w: claim %s to publish: %w", ErrPublish, pub.Secret, err)
	}
	if !claimed {
		return 0, ErrElsewhere
	}
	added, err := p.Secrets.AddSecretVersion(ctx, &secretmanagerpb.AddSecretVersionRequest{
		Parent:  pub.Secret,
		Payload: &secretmanagerpb.SecretPayload{Data: want},
	}, once)
	if err == nil {
		number, numbered := numberOf(added.GetName())
		if !numbered {
			return 0, fmt.Errorf("%w: the version added to %s for %s is named %q, which ends in no number", ErrUncertain, pub.Secret, pub.Name, added.GetName())
		}
		return number, nil
	}
	code := status.Code(err)
	if refused(code) {
		// A refusal proves no version was made, so no later read can settle this record: it is
		// cleared here or by a person. The publication's own deadline must not decide which.
		if clearErr := p.clearRefused(context.WithoutCancel(ctx), pub.Secret, claim, verified); clearErr != nil {
			return 0, fmt.Errorf("%w: add to %s was refused %s, so it made no version, and its record under the claim %s could not be cleared and blocks every later add: %w", ErrPublish, pub.Secret, code, claim, clearErr)
		}
		return 0, fmt.Errorf("%w: add a version of %s for %s was refused: %s", ErrPublish, pub.Secret, pub.Name, code)
	}
	return 0, fmt.Errorf("%w: add a version of %s for %s answered %s, so it may still land", ErrUncertain, pub.Secret, pub.Name, code)
}

const (
	clearAttempts = 3
	clearPause    = 200 * time.Millisecond
	clearTimeout  = 5 * time.Second
)

// clearRefused clears the record of a refused add, trying again after a failure of the database.
func (p Publisher) clearRefused(ctx context.Context, secret, claim string, against int64) error {
	ctx, cancel := context.WithTimeout(ctx, clearTimeout)
	defer cancel()
	for attempt := 1; ; attempt++ {
		err := p.State.Refuse(ctx, secret, claim, against, p.now())
		if err == nil || attempt == clearAttempts {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(clearPause):
		}
	}
}

// refused is whether the service answered that it did no work. Every other answer, and every
// answer that did not arrive, leaves the add unsettled.
func refused(code codes.Code) bool {
	switch code {
	case codes.InvalidArgument, codes.PermissionDenied, codes.NotFound, codes.FailedPrecondition, codes.Unauthenticated, codes.OutOfRange:
		return true
	}
	return false
}

// confirm reads the version by its number and checks it holds exactly want. Adding a version and
// then reading it by its number is strongly consistent, which reading an alias is not
// (https://docs.cloud.google.com/secret-manager/docs/reference/consistency).
func (p Publisher) confirm(ctx context.Context, pub Publication, number int64, want []byte) error {
	data, found, err := p.read(ctx, pub, number)
	switch {
	case err != nil:
		return err
	case !found:
		return fmt.Errorf("%w: version %d of %s is not there to read back", ErrUncertain, number, pub.Secret)
	case !bytes.Equal(data, want):
		return fmt.Errorf("%w: version %d of %s holds keys other than the ones published for %s", ErrPublish, number, pub.Secret, pub.Name)
	}
	return nil
}

func (p Publisher) recheck(ctx context.Context, pub Publication) error {
	if p.Recheck == nil {
		return nil
	}
	if err := p.Recheck(ctx, pub); err != nil {
		return fmt.Errorf("%w: the deployment of %s changed under this publication: %w", ErrPublish, pub.Name, err)
	}
	return nil
}

func (pub Publication) valid() error {
	switch {
	case pub.Secret == "":
		return fmt.Errorf("%w: %s names no destination secret", ErrPublish, pub.Name)
	case len(pub.Pairs) == 0:
		return fmt.Errorf("%w: %s names no verification key", ErrPublish, pub.Name)
	case pub.Revision == "":
		return fmt.Errorf("%w: %s names no deployment revision, and a receipt that names no deployment names nothing a reviewer can pin", ErrPublish, pub.Name)
	}
	for _, pair := range pub.Pairs {
		if pair.Kid == "" || pair.KeyVersion == "" {
			return fmt.Errorf("%w: %s names a verification key with no key id or no Cloud KMS key version", ErrPublish, pub.Name)
		}
	}
	return nil
}

func (pub Publication) version(number int64) string {
	return pub.Secret + "/versions/" + strconv.FormatInt(number, 10)
}

// numberOf is a version's number. Version ids start at 1 and increment
// (https://docs.cloud.google.com/secret-manager/docs/reference/rest/v1/projects.secrets.versions).
func numberOf(version string) (int64, bool) {
	number, err := strconv.ParseInt(version[strings.LastIndex(version, "/")+1:], 10, 64)
	return number, err == nil && number > 0
}

func (p Publisher) timeout() time.Duration {
	if p.Timeout > 0 {
		return p.Timeout
	}
	return DefaultTimeout
}

func (p Publisher) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// document is the bytes to publish and the receipt lines for the keys in them, ordered by key id
// and then key version so one set of keys has one encoding. Every key is read from the Cloud KMS
// version the deployment named, so a pair naming a version of another key, or a version that
// holds no RSA key, publishes nothing at all rather than a partial set.
func (p Publisher) document(ctx context.Context, pub Publication) ([]byte, []KeyReceipt, error) {
	pairs := googlesessionkeys.Ordered(pub.Pairs)
	document := Document{Keys: make([]Entry, 0, len(pairs))}
	receipts := make([]KeyReceipt, 0, len(pairs))
	for _, pair := range pairs {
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
	encoded, err := json.Marshal(document)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: encode the keys for %s: %w", ErrPublish, pub.Name, err)
	}
	return encoded, receipts, nil
}
