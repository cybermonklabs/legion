package gcp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	secretmanager "cloud.google.com/go/secretmanager/apiv1"
	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	gax "github.com/googleapis/gax-go/v2"
	"google.golang.org/api/option"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

const Name = "gcp-secret-manager"

const gcpLatest = "latest"

var (
	gcpPrefixPattern    = regexp.MustCompile(`^projects/([0-9]+)/secrets/[A-Za-z0-9_-]*-$`)
	gcpSecretIDPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
	gcpKeyNamePattern   = regexp.MustCompile(`^projects/[^/\s]+/locations/global/keyRings/[A-Za-z0-9_-]{1,63}/cryptoKeys/[A-Za-z0-9_-]{1,63}$`)
	gcpKeyVersionSuffix = regexp.MustCompile(`/cryptoKeyVersions/[0-9]+$`)
)

func ValidPrefix(prefix string) error {
	if !gcpPrefixPattern.MatchString(prefix) {
		return fmt.Errorf("a Google Secret Manager prefix is projects/<project number>/secrets/<secret-id prefix>-, such as projects/000000000000/secrets/agent-secrets-, got %q (a project id in place of the number is refused: Secret Manager answers every resource name with the number; gcloud projects describe <id> --format='value(projectNumber)' finds it)", prefix)
	}
	return nil
}

func Project(prefix string) string {
	return gcpPrefixPattern.FindStringSubmatch(prefix)[1]
}

func ValidKeyName(name string) error {
	if !gcpKeyNamePattern.MatchString(name) {
		return fmt.Errorf("a Cloud KMS key name is projects/<project>/locations/global/keyRings/<ring>/cryptoKeys/<key>, got %q", name)
	}
	return nil
}

type Store struct {
	Client  *secretmanager.Client
	KeyName string
	held    *heldCache
	Words   secretstore.Words
}

func (g Store) words() secretstore.Words {
	if g.Words == nil {
		return secretstore.BrokerWords{Reduce: gcpErr}
	}
	return g.Words
}

const gcpHeldFor = 30 * time.Second

type heldCache struct {
	mu      sync.Mutex
	entries map[string]*heldEntry
	now     func() time.Time
}

type heldEntry struct {
	check sync.Mutex
	at    time.Time
	err   error
}

func New(client *secretmanager.Client, keyName string) Store {
	return Store{Client: client, KeyName: keyName, held: &heldCache{entries: map[string]*heldEntry{}, now: time.Now}}
}

func (h *heldCache) verdict(source string, look func() error) error {
	h.mu.Lock()
	now := h.now()
	for s, e := range h.entries {
		if e.check.TryLock() {
			if !e.at.IsZero() && now.Sub(e.at) >= 2*gcpHeldFor {
				delete(h.entries, s)
			}
			e.check.Unlock()
		}
	}
	e, ok := h.entries[source]
	if !ok {
		e = &heldEntry{}
		h.entries[source] = e
	}
	h.mu.Unlock()
	e.check.Lock()
	defer e.check.Unlock()
	if !e.at.IsZero() && h.now().Sub(e.at) < gcpHeldFor {
		return e.err
	}
	start := h.now()
	err := look()
	if err == nil || errors.Is(err, secretstore.ErrNotFound) {
		e.at, e.err = start, err
	}
	return err
}

func NewClient(ctx context.Context, opts ...option.ClientOption) (*secretmanager.Client, error) {
	client, err := secretmanager.NewClient(ctx, append([]option.ClientOption{option.WithLogger(slog.New(slog.DiscardHandler))}, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("open Secret Manager: %w", err)
	}
	retry := gax.WithRetry(func() gax.Retryer {
		return &boundedRetryer{inner: gax.OnCodes([]codes.Code{codes.Unavailable}, gax.Backoff{Initial: 200 * time.Millisecond, Max: 2 * time.Second, Multiplier: 2}), left: gcpMetadataAttempts - 1}
	})
	client.CallOptions.ListSecrets = append(client.CallOptions.ListSecrets, retry)
	client.CallOptions.GetSecret = append(client.CallOptions.GetSecret, retry)
	client.CallOptions.GetSecretVersion = append(client.CallOptions.GetSecretVersion, retry)
	return client, nil
}

const gcpMetadataAttempts = 3

type boundedRetryer struct {
	inner gax.Retryer
	left  int
}

func (b *boundedRetryer) Retry(err error) (time.Duration, bool) {
	if b.left <= 0 {
		return 0, false
	}
	pause, ok := b.inner.Retry(err)
	if ok {
		b.left--
	}
	return pause, ok
}

const gcpListLag = 6 * time.Hour

func (Store) ListLag() time.Duration { return gcpListLag }

func (g Store) ValidName(id string) error {
	_, secretID, ok := strings.Cut(id, "/secrets/")
	if !ok || !gcpSecretIDPattern.MatchString(secretID) {
		return fmt.Errorf("under the prefix it makes the secret id %q, not 1 to 255 letters, digits, hyphens and underscores as Secret Manager requires", secretID)
	}
	return nil
}

func (g Store) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	parent, idPrefix, ok := strings.Cut(prefix, "/secrets/")
	if !ok {
		return nil, fmt.Errorf("list secrets under %s: not a Secret Manager prefix", prefix)
	}
	var listings []secretstore.Listing
	it := g.Client.ListSecrets(ctx, &secretmanagerpb.ListSecretsRequest{Parent: parent, Filter: "name:" + idPrefix})
	for secret, err := range it.All() {
		if err != nil {
			return nil, g.words().Failed("list secrets under "+prefix, err)
		}
		if !strings.HasPrefix(secret.GetName(), prefix) || secret.GetExpireTime() != nil && !opts.IncludeDeleted {
			continue
		}
		ls, err := g.listing(ctx, secret, opts)
		if err != nil {
			return nil, g.words().OfSecret(secret.GetName(), err)
		}
		listings = append(listings, ls)
	}
	return listings, nil
}

func (g Store) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	secret, err := g.Client.GetSecret(ctx, &secretmanagerpb.GetSecretRequest{Name: id})
	if status.Code(err) == codes.NotFound {
		return secretstore.Listing{}, g.words().Missing(err)
	}
	if err != nil {
		return secretstore.Listing{}, g.words().Failed("describe "+id, err)
	}
	if secret.GetExpireTime() != nil && !opts.IncludeDeleted {
		return secretstore.Listing{}, secretstore.ErrNotFound
	}
	return g.listing(ctx, secret, opts)
}

func (g Store) listing(ctx context.Context, secret *secretmanagerpb.Secret, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	name := secret.GetName()
	ls := secretstore.Listing{ID: name, Source: name, Tags: secret.GetAnnotations()}
	if ls.Tags == nil {
		ls.Tags = map[string]string{}
	}
	if created := secret.GetCreateTime(); created != nil {
		ls.Created = created.AsTime()
	}
	if expires := secret.GetExpireTime(); expires != nil {
		ls.Deleted = expires.AsTime()
	}
	latest := name + "/versions/" + gcpLatest
	version, err := g.Client.GetSecretVersion(ctx, &secretmanagerpb.GetSecretVersionRequest{Name: latest})
	var onKey bool
	switch status.Code(err) {
	case codes.OK:
		ls.HasCurrentValue = version.GetState() == secretmanagerpb.SecretVersion_ENABLED
		if ls.HasCurrentValue {
			versionName := version.GetName()
			ls.Version = versionName[strings.LastIndex(versionName, "/")+1:]
		}
		ls.KeyReference = version.GetReplicationStatus().GetAutomatic().GetCustomerManagedEncryption().GetKmsKeyVersionName()
		onKey = g.onKey(ls.KeyReference)
	case codes.NotFound:
		ls.KeyReference = secret.GetReplication().GetAutomatic().GetCustomerManagedEncryption().GetKmsKeyName()
		onKey = ls.KeyReference == g.KeyName
		_, ls.Unfilled = secret.GetLabels()[secretstore.CreateLabel]
	default:
		return secretstore.Listing{}, g.words().Failed("describe "+latest, err)
	}
	ls.OnKey = func(context.Context) (bool, error) { return onKey, nil }
	if opts.Versions {
		if ls.Versions, err = g.versionStates(ctx, name); err != nil {
			return secretstore.Listing{}, g.words().Failed("list the versions of "+name, err)
		}
	}
	return ls, nil
}

func (g Store) versionStates(ctx context.Context, name string) (map[string][]string, error) {
	versions := map[string][]string{}
	for v, err := range g.Client.ListSecretVersions(ctx, &secretmanagerpb.ListSecretVersionsRequest{Parent: name}).All() {
		if err != nil {
			return nil, err
		}
		versions[v.GetName()[strings.LastIndex(v.GetName(), "/")+1:]] = []string{v.GetState().String()}
	}
	return versions, nil
}

func (g Store) onKey(keyVersion string) bool {
	if keyVersion == "" {
		return false
	}
	return gcpKeyVersionSuffix.ReplaceAllString(keyVersion, "") == g.KeyName
}

func (g Store) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	value, _, err := g.read(ctx, source, opts)
	return value, err
}

// ReadVersion checks the version returned with the value against the listed version.
func (g Store) ReadVersion(ctx context.Context, source, listedVersion string, opts secretstore.ReadOptions) (string, string, error) {
	value, version, err := g.read(ctx, source, opts)
	if (err == nil || errors.Is(err, secretstore.ErrValueNotText)) &&
		(listedVersion == "" || version != source+"/versions/"+listedVersion) {
		return "", "", errors.New("the payload version differs from the listed version")
	}
	return value, version, err
}

func (g Store) read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, string, error) {
	words := g.words()
	if !opts.IncludeDeleted {
		if err := g.held.verdict(source, func() error {
			secret, err := g.Client.GetSecret(ctx, &secretmanagerpb.GetSecretRequest{Name: source})
			switch status.Code(err) {
			case codes.OK:
				if secret.GetExpireTime() != nil {
					return secretstore.ErrNotFound
				}
				return nil
			case codes.NotFound:
				return words.Missing(err)
			default:
				return words.Failed("secret manager "+source, err)
			}
		}); err != nil {
			return "", "", err
		}
	}
	latest := source + "/versions/" + gcpLatest
	// arch: sends id=broker-secret-store in="Secrets broker" to="Other outside services" via="AWS Secrets Manager HTTPS API, Google Secret Manager gRPC, or 1Password SDK" crosses="Secret records, stored values, versions, and metadata" direction="two-way"
	out, err := g.Client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: latest})
	switch status.Code(err) {
	case codes.OK:
	case codes.NotFound:
		return "", "", words.Missing(err)
	case codes.FailedPrecondition:
		accessErr := err
		if err := g.held.verdict(latest, func() error {
			version, err := g.Client.GetSecretVersion(ctx, &secretmanagerpb.GetSecretVersionRequest{Name: latest})
			if err == nil && (version.GetState() == secretmanagerpb.SecretVersion_DISABLED || version.GetState() == secretmanagerpb.SecretVersion_DESTROYED) {
				return words.Missing(accessErr)
			}
			return words.Failed("secret manager "+latest, accessErr)
		}); err != nil {
			return "", "", err
		}
		return "", "", words.Failed("secret manager "+latest, accessErr)
	default:
		return "", "", words.Failed("secret manager "+latest, err)
	}
	data := out.GetPayload().GetData()
	if len(data) == 0 || !utf8.Valid(data) {
		return "", out.GetName(), words.NotText("secret manager "+latest, "a non-empty UTF-8 string")
	}
	return string(data), out.GetName(), nil
}

// gcpErr is err reduced to its status code, all of Secret Manager's answer that the broker's words
// repeat. A call that a cancellation ended, which Secret Manager's client answers as the code
// Canceled or the context's own error, also holds context.Canceled (errors.Is), which the text does
// not show, so a caller can tell its own leaving from a failure of the store's.
func gcpErr(err error) error {
	reduced := fmt.Errorf("%s", status.Code(err))
	if errors.Is(err, context.Canceled) || status.Code(err) == codes.Canceled {
		return cancelledCall{reduced}
	}
	return reduced
}

type cancelledCall struct{ error }

func (c cancelledCall) Unwrap() []error { return []error{c.error, context.Canceled} }
