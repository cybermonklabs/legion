// Package gcp is the secret store over Google Cloud Secret Manager, with the agent-secrets key in
// Cloud KMS: Store, the broker's reads, and Backend, its registry entry. Its fake Secret Manager
// is gcptest.FakeSecretManager.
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

// Name is BROKER_SECRETS_STORE's value for Google Cloud Secret Manager, with the agent-secrets
// key in Cloud KMS.
const Name = "gcp-secret-manager"

// gcpLatest is the alias of the version Secret Manager reads by default: the newest one.
const gcpLatest = "latest"

var (
	// gcpPrefixPattern is BROKER_SECRETS_PREFIX's form with the GCP store: the project by its
	// number, since Secret Manager answers every resource name with the number and the policy's
	// prefix cut must see what the API answers, and a secret-id prefix ending in "-".
	gcpPrefixPattern = regexp.MustCompile(`^projects/([0-9]+)/secrets/[A-Za-z0-9_-]*-$`)
	// gcpSecretIDPattern is a Secret Manager secret id: 1 to 255 of letters, digits, hyphens and
	// underscores (the REST reference's rule for Secret.name's last segment).
	gcpSecretIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
	// gcpKeyNamePattern is a Cloud KMS key's resource name in the global location, the one a
	// secret with automatic replication can be encrypted with.
	gcpKeyNamePattern = regexp.MustCompile(`^projects/[^/\s]+/locations/global/keyRings/[A-Za-z0-9_-]{1,63}/cryptoKeys/[A-Za-z0-9_-]{1,63}$`)
	// gcpKeyVersionSuffix is what a version's kms_key_version_name carries past the key's name.
	gcpKeyVersionSuffix = regexp.MustCompile(`/cryptoKeyVersions/[0-9]+$`)
)

// ValidPrefix refuses a BROKER_SECRETS_PREFIX the GCP store cannot list under:
// projects/<project number>/secrets/<secret-id prefix>-, the project by its number.
func ValidPrefix(prefix string) error {
	if !gcpPrefixPattern.MatchString(prefix) {
		return fmt.Errorf("a Google Secret Manager prefix is projects/<project number>/secrets/<secret-id prefix>-, such as projects/000000000000/secrets/agent-secrets-, got %q (a project id in place of the number is refused: Secret Manager answers every resource name with the number; gcloud projects describe <id> --format='value(projectNumber)' finds it)", prefix)
	}
	return nil
}

// Project answers the project number a prefix ValidPrefix accepts names.
func Project(prefix string) string {
	return gcpPrefixPattern.FindStringSubmatch(prefix)[1]
}

// ValidKeyName refuses a BROKER_SECRETS_KMS_KEY_NAME that is not a Cloud KMS key's resource
// name in the global location: projects/<project>/locations/global/keyRings/<ring>/cryptoKeys/<key>.
// A secret with automatic replication, the only replication the store serves, takes a global key.
func ValidKeyName(name string) error {
	if !gcpKeyNamePattern.MatchString(name) {
		return fmt.Errorf("a Cloud KMS key name is projects/<project>/locations/global/keyRings/<ring>/cryptoKeys/<key>, got %q", name)
	}
	return nil
}

// Store is the store over Google Cloud Secret Manager. Build it with New.
type Store struct {
	// Client reads the secrets: Secret Manager's own client, which the tests dial to a fake
	// Secret Manager over gRPC.
	Client *secretmanager.Client
	// KeyName is the agent-secrets key's resource name (BROKER_SECRETS_KMS_KEY_NAME); a secret
	// whose current version is encrypted with any other key, Google's default one included, is
	// not OnKey.
	KeyName string
	// held remembers, per source, Read's last metadata verdict (readable, or not: absent or
	// scheduled for deletion), so releasing the same secret again within gcpHeldFor costs no
	// metadata read whatever the verdict was.
	held *heldCache
	// Words words the store's failures: the broker's (BrokerWords with the status code alone,
	// gcpErr) where it is unset, or the agent-secrets CLI's (secretstore.ClientWords), which the
	// GCP writer sets. It changes how a failure reads, never which reads fail.
	Words secretstore.Words
}

// words is g.Words, or the broker's where it is unset.
func (g Store) words() secretstore.Words {
	if g.Words == nil {
		return secretstore.BrokerWords{Reduce: gcpErr}
	}
	return g.Words
}

// gcpHeldFor is how long Read trusts its last metadata verdict on a secret. Value releases cost
// metadata reads per distinct secret per 30 s, not per release; a delete is refused at most 30 s
// after Secret Manager's own metadata shows it (which Google documents as eventually consistent).
const gcpHeldFor = 30 * time.Second

// heldCache is each source's last metadata verdict, with one check at a time per source.
type heldCache struct {
	mu      sync.Mutex
	entries map[string]*heldEntry
	now     func() time.Time
}

// heldEntry is one source's verdict: err is nil for readable, ErrNotFound for absent or
// scheduled for deletion. check serialises the source's metadata reads, so concurrent releases of
// a cold source make one.
type heldEntry struct {
	check sync.Mutex
	at    time.Time
	err   error
}

// New is the Store over client, on the agent-secrets key keyName.
func New(client *secretmanager.Client, keyName string) Store {
	return Store{Client: client, KeyName: keyName, held: &heldCache{entries: map[string]*heldEntry{}, now: time.Now}}
}

// verdict answers source's metadata verdict, from the cache while it is younger than gcpHeldFor
// and otherwise from look, whose answer it caches unless look failed for another reason.
// Concurrent callers for one source wait for one look.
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
	// The verdict dates from before the lookup, so a slow one does not stretch gcpHeldFor.
	start := h.now()
	err := look()
	if err == nil || errors.Is(err, secretstore.ErrNotFound) {
		e.at, e.err = start, err
	}
	return err
}

// NewClient opens Secret Manager under Application Default Credentials: on GKE the metadata
// server and Workload Identity Federation for the pod's ServiceAccount, with no key file. The
// client library's logging is off whatever GOOGLE_SDK_GO_LOGGING_LEVEL says: at debug it prints
// every request and response, and a Read's response carries the value. opts are the tests' dial
// to a fake Secret Manager.
func NewClient(ctx context.Context, opts ...option.ClientOption) (*secretmanager.Client, error) {
	client, err := secretmanager.NewClient(ctx, append([]option.ClientOption{option.WithLogger(slog.New(slog.DiscardHandler))}, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("open Secret Manager: %w", err)
	}
	// The library retries only AccessSecretVersion; the metadata calls a reload and a reread make
	// get a retry of UNAVAILABLE, at most gcpMetadataAttempts calls in all, so one transient failure
	// neither fails a reload (and so writes no failed-load line) nor a value release, and a lasting
	// outage fails each call within seconds with its own code, as the AWS SDK's three attempts do.
	// RESOURCE_EXHAUSTED is not retried: the read quota is shared by the whole project, and
	// retrying into it only spends more of it.
	retry := gax.WithRetry(func() gax.Retryer {
		return &boundedRetryer{inner: gax.OnCodes([]codes.Code{codes.Unavailable}, gax.Backoff{Initial: 200 * time.Millisecond, Max: 2 * time.Second, Multiplier: 2}), left: gcpMetadataAttempts - 1}
	})
	client.CallOptions.ListSecrets = append(client.CallOptions.ListSecrets, retry)
	client.CallOptions.GetSecret = append(client.CallOptions.GetSecret, retry)
	client.CallOptions.GetSecretVersion = append(client.CallOptions.GetSecretVersion, retry)
	return client, nil
}

// gcpMetadataAttempts is how many times a metadata call is made before an UNAVAILABLE answer is
// returned: the AWS SDK's standard retryer's three.
const gcpMetadataAttempts = 3

// boundedRetryer is inner with at most left retries.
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

// gcpListLag is this driver's six-hour operational window for reread anchors. Google documents
// List and Get as eventually consistent, typically converging within minutes but possibly taking
// hours, and states no maximum (Secret Manager's resource consistency reference).
const gcpListLag = 6 * time.Hour

// ListLag is the driver's chosen anchor window, not a Google-documented convergence bound.
func (Store) ListLag() time.Duration { return gcpListLag }

// ValidName refuses a full name whose secret id (the segment after secrets/) is not 1 to 255 of
// letters, digits, hyphens and underscores, the only ids Secret Manager gives a secret.
func (g Store) ValidName(id string) error {
	_, secretID, ok := strings.Cut(id, "/secrets/")
	if !ok || !gcpSecretIDPattern.MatchString(secretID) {
		return fmt.Errorf("under the prefix it makes the secret id %q, not 1 to 255 letters, digits, hyphens and underscores as Secret Manager requires", secretID)
	}
	return nil
}

// List lists every secret of the prefix's project whose id starts with the prefix's id prefix:
// ListSecrets' name filter (name:<id prefix>) is a case-insensitive substring match, so a listed
// secret whose full name does not start with prefix, byte for byte, is dropped here before any
// call is made for it, as is one with an expire_time, scheduled for deletion, unless
// opts.IncludeDeleted asks for it. It reads every page, then each kept secret's latest version
// with one GetSecretVersion for its state and key, and with opts.Versions its versions with one
// ListSecretVersions. A failed call fails the whole List.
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

// Describe reads one secret with GetSecret, then its latest version with GetSecretVersion:
// ErrNotFound for one Secret Manager does not hold, and, unless opts.IncludeDeleted asks for it,
// for one with an expire_time: `agent-secrets secret delete` schedules a deletion by setting one
// (Secret Manager deletes the secret, with every version, when that time comes), so a secret with
// one is the counterpart of a Secrets Manager secret in its recovery window, which the broker stops
// serving at once.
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

// listing is the Listing of one Secret the API answered, with its latest version read: its state
// and key, and, when it is ENABLED, its number (the last segment of the version's resource name,
// which GetSecretVersion answers for the latest one), the Listing's Version. Its expire_time, the
// moment Secret Manager deletes it, is its Deleted; with opts.Versions its versions are listed,
// each number to its state.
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
		// The version's own key is what encrypts the value; a version made before the secret's
		// replication policy was changed stays on the key it was made with.
		ls.KeyReference = version.GetReplicationStatus().GetAutomatic().GetCustomerManagedEncryption().GetKmsKeyVersionName()
		onKey = g.onKey(ls.KeyReference)
	case codes.NotFound:
		// A secret with no version: the policy refuses it for its missing value, unless its
		// replication policy names another key, which a value alone would not fix, or it is a
		// create still waiting for its value (Unfilled).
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

// versionStates maps each of the secret name's version numbers to its one-element state (ENABLED,
// DISABLED, DESTROYED), the GCP counterpart of AWS's version-to-stages map: what a listing with
// ReadOptions.Versions holds, and what the writer counts a create's versions from.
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

// onKey reports whether keyVersion, a version's kms_key_version_name
// (<key name>/cryptoKeyVersions/<n>), names a version of the agent-secrets key. An empty one is
// Google's default encryption.
func (g Store) onKey(keyVersion string) bool {
	if keyVersion == "" {
		return false
	}
	return gcpKeyVersionSuffix.ReplaceAllString(keyVersion, "") == g.KeyName
}

// Read answers the secret's current value with AccessSecretVersion on versions/latest, after a
// GetSecret that refuses one scheduled for deletion: Secret Manager reads a secret until its
// expire_time, so without that check a grant made before `agent-secrets secret delete` would keep
// reading it until the policy drops it, where Secrets Manager refuses a secret in its recovery
// window at once. That GetSecret counts against the project's shared metadata read quota, so its
// verdict (readable, or absent or scheduled for deletion) is trusted for gcpHeldFor (30 s), with
// one check at a time per secret: a busy fleet's releases, including repeated releases of a
// deleted secret through a grant the policy has not dropped yet, cost a read per distinct secret
// per 30 s, and a delete is refused at most 30 s after Secret Manager's metadata shows it.
// ErrNotFound when Secret Manager holds no such secret or no version (NOT_FOUND), when the
// secret has an expire_time, or when the latest version is disabled or destroyed
// (FAILED_PRECONDITION), all the same answer to the caller: the secret is not readable. The value
// must be non-empty UTF-8, since the broker injects it into an environment, and one that is not is
// refused as ErrValueNotText; an error names the secret and never the bytes. The broker's store
// and the CLI's take this one path; Words changes only how its failures read. opts.IncludeDeleted,
// which the broker never sets and the CLI's retag does, skips the GetSecret that refuses a secret
// scheduled for deletion, so the read is AccessSecretVersion's alone, as main's CLI made it: Secret
// Manager serves such a secret's value until its expire_time. No verdict of that read is held, so
// the broker's held verdicts stay its own.
func (g Store) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (secretstore.Value, error) {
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
			return secretstore.Value{}, err
		}
	}
	latest := source + "/versions/" + gcpLatest
	out, err := g.Client.AccessSecretVersion(ctx, &secretmanagerpb.AccessSecretVersionRequest{Name: latest})
	switch status.Code(err) {
	case codes.OK:
	case codes.NotFound:
		return secretstore.Value{}, words.Missing(err)
	case codes.FailedPrecondition:
		// A disabled or destroyed latest version answers FAILED_PRECONDITION, and that is the
		// secret having no value. Google does not document it as the code's only meaning (an
		// unusable CMEK key may answer it too), so the version's own state decides: anything but
		// DISABLED or DESTROYED stays an error the broker logs.
		// That check is a metadata read too, so its "no value" verdict is cached under the same
		// 30 s as Read's other check, keyed on the version: it is consulted only after a fresh
		// FAILED_PRECONDITION, so a re-enabled or new version is served at once.
		accessErr := err
		if err := g.held.verdict(latest, func() error {
			version, err := g.Client.GetSecretVersion(ctx, &secretmanagerpb.GetSecretVersionRequest{Name: latest})
			if err == nil && (version.GetState() == secretmanagerpb.SecretVersion_DISABLED || version.GetState() == secretmanagerpb.SecretVersion_DESTROYED) {
				return words.Missing(accessErr)
			}
			return words.Failed("secret manager "+latest, accessErr)
		}); err != nil {
			return secretstore.Value{}, err
		}
		return secretstore.Value{}, words.Failed("secret manager "+latest, accessErr)
	default:
		return secretstore.Value{}, words.Failed("secret manager "+latest, err)
	}
	data := out.GetPayload().GetData()
	if len(data) == 0 || !utf8.Valid(data) {
		return secretstore.Value{}, words.NotText("secret manager "+latest, "a non-empty UTF-8 string")
	}
	return secretstore.Value{Text: string(data), Version: out.GetName()[strings.LastIndex(out.GetName(), "/")+1:]}, nil
}

// gcpErr is a Secret Manager error as the broker logs it: the call's gRPC status code alone, never
// the status message, which can quote the request or a value.
func gcpErr(err error) error {
	return fmt.Errorf("%s", status.Code(err))
}
