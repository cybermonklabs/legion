// Package secretstore is the one seam between the broker and the store that holds the agent
// secrets: Store, the interface the policy lists and describes them through and a grant's value
// is read through, and Backend, a store's entry in the registry (secretstore/backends), which
// cipherd opens its store from. Each store is one package under this one (aws, gcp, memory), and
// secretstoretest holds the contract each of them runs.
package secretstore

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/ratelimit"
)

// ErrNotFound is a secret the store does not hold: Describe's answer for a name no secret carries,
// and Read's for a source the store no longer holds or that has no current value.
var ErrNotFound = errors.New("secret not found in the store")

// NotFound is err, a client's failure that says the store holds no such secret, as a store
// answers it where its client words its own failures (the agent-secrets CLI's do): it matches
// ErrNotFound, prints as the client worded it, and unwraps to it.
func NotFound(err error) error { return notFound{err} }

type notFound struct{ err error }

func (n notFound) Error() string        { return n.err.Error() }
func (n notFound) Unwrap() error        { return n.err }
func (n notFound) Is(target error) bool { return target == ErrNotFound }

// ErrValueNotText is what Read's error wraps for a current value that is not text the broker can
// hand a command - an empty value, a Secrets Manager SecretBinary with no SecretString, a Secret
// Manager payload that is not UTF-8 - so no release and no mint could use it. It is the value's
// fault and not the read's, so the policy refuses such a type secret as it refuses one its
// decoder refuses (policy.ReasonValueMalformed), rather than reading it again at every load.
var ErrValueNotText = errors.New("value is not a non-empty UTF-8 string")

// NotText is ErrValueNotText as a store answers it where its client words its own failures (the
// agent-secrets CLI's do): it prints words, the client's own, and matches ErrValueNotText.
func NotText(words string) error { return notText(words) }

type notText string

func (n notText) Error() string        { return string(n) }
func (n notText) Is(target error) bool { return target == ErrValueNotText }

// SecretFailure is a List's failure on one secret it lists, as a store answers it where its
// client words its own failures: ID is that secret's name, so the client can say which read
// failed, and Err the client's failure, which it prints as and unwraps to.
type SecretFailure struct {
	ID  string
	Err error
}

func (f SecretFailure) Error() string { return f.Err.Error() }
func (f SecretFailure) Unwrap() error { return f.Err }

// CreateLabel is the label `agent-secrets secret create` puts on a Secret Manager secret it makes
// before its value, set to a random value of that create's own. The broker reads only whether a
// secret carries it, never its value, and never as a tag the policy weighs: on Secret Manager it is
// a label, which no listing's Tags carries. On Secrets Manager no create writes it, since a create
// there makes the secret with its value; the AWS store reads a tag of that name the same way,
// which only another writer, such as a fake a test fills, can set.
const CreateLabel = "agent-secrets-create"

// DefaultName is the store a deployment that names none runs on (BROKER_SECRETS_STORE unset), and
// the store a broker from before the settings' store field holds the secrets in: AWS Secrets
// Manager.
const DefaultName = "aws-secrets-manager"

// DefaultRereadBudget is the whole fleet's budget of POST /v1/secrets/{name}/reread on a store
// that names none of its own (Backend.RereadBudget): four rereads a second, a burst of ten.
// internal/cipher/api divides it among the pods (RereadOverallFor), and says why it is this rate.
var DefaultRereadBudget = ratelimit.Limit{Every: 250 * time.Millisecond, Burst: 10}

// Reader answers a granted secret's value: what releasing a grant needs, and nothing more.
type Reader interface {
	// Read answers the current value of the secret source names (Listing.Source): ErrNotFound
	// for one the store no longer holds, one with no current value and, unless opts.IncludeDeleted
	// asks for it where the store's service still serves one, one scheduled for deletion; and an
	// error wrapping ErrValueNotText for a current value that is not text. The broker sets no
	// option; the agent-secrets CLI's retag reads with IncludeDeleted, as main's did.
	//
	// "Current" is bounded by the store's read lag, which the store documents and its contract rig
	// declares (secretstoretest.StoreRig.ReadLag): a store that asks its service for every value,
	// the AWS, GCP and memory stores among them, has none and answers what the service holds now;
	// a store that answers from what an earlier metadata read kept, to stay inside a request
	// budget, may answer the value, or the not-found, that was current at that read, for as long
	// as its own ReadLag says (onepassword.ReadLag). A caller that must see a write, or a
	// removal, waits that long, and a store whose metadata reads can themselves be held longer
	// says so where it documents the hold.
	Read(ctx context.Context, source string, opts ReadOptions) (string, error)
}

// ReadOptions asks List, Describe and Read for more, or for less, than the policy reads. The
// broker sets FromLastList alone, on the miss path's rereads; the agent-secrets CLI's list, show
// and retag set the other two.
type ReadOptions struct {
	// IncludeDeleted also answers a secret scheduled for deletion, with Listing.Deleted set, and
	// Read its value where the store's service still serves one (Secret Manager does until the
	// secret's expire_time; Secrets Manager refuses one in its recovery window).
	IncludeDeleted bool
	// Versions fills Listing.Versions, which may cost a call of its own per secret.
	Versions bool
	// FromLastList lets Describe answer what the store's last List kept instead of asking
	// its service again. Freshness follows the last good reload, even when reloads fail;
	// it does not extend the value read's lag. The broker sets it on the reread a session's
	// request makes for a name the live policy does not serve
	// (policy.Current.RefreshUnserved), which any session may make every few seconds, and never on
	// the reread that follows a write, whose caller must see that write. A store with no read lag
	// has nothing kept to answer from, and ignores it.
	FromLastList bool
}

// Store is what the broker reads agent secrets with. List and Describe answer the metadata the
// policy decides from, and Read answers a granted value; nothing here writes a secret.
type Store interface {
	Reader
	// List answers every secret whose full name starts with prefix, byte for byte, in no promised
	// order. A secret scheduled for deletion is one the store does not hold unless
	// opts.IncludeDeleted asks for it: List leaves it out, Describe and Read answer ErrNotFound for
	// it.
	List(ctx context.Context, prefix string, opts ReadOptions) ([]Listing, error)
	// Describe answers one secret by its full name, or ErrNotFound when none exists or, unless
	// opts.IncludeDeleted asks for it, it is scheduled for deletion.
	Describe(ctx context.Context, id string, opts ReadOptions) (Listing, error)
	// ValidName refuses, before any call is made, a full name no secret of this store can carry:
	// one past its length limit, or outside its character set. The error names the rule and never
	// wraps a lookup's failure.
	ValidName(id string) error
	// ListLag is the driver's operational window for keeping and re-describing single-name
	// reread anchors. It is not a provider-order guarantee; a provider may state no maximum
	// convergence time.
	ListLag() time.Duration
}

// HeldLister is a Store that keeps a last result (1Password). ListHeld is its List, and answers
// beside the listings whether they are that result rather than what the store lists now (held),
// as when its request budget holds a List or the reads it needs: an empty answer included, which
// no listing's mark could carry. A held List is no listing of the store as it is now, so the
// policy's full load that meets one validates nothing (policy.Current).
type HeldLister interface {
	ListHeld(ctx context.Context, prefix string, opts ReadOptions) (listings []Listing, held bool, err error)
}

// Listing is one secret's metadata, the same shape from List and Describe.
type Listing struct {
	// ID is the secret's full name under the prefix: its name in the store, the prefix included.
	ID string
	// Source is what Read takes: the store's own handle on the secret, such as an ARN or a
	// resource name. No store's source starts with "mint:", which opens a type secret's source
	// in the policy.
	Source string
	// Tags carry the policy's owner and tier, and every other tag the policy reads.
	Tags map[string]string
	// KeyReference is the key evidence already returned with this metadata: AWS's KmsKeyId,
	// GCP's current version's key-version name (or replication key without a version), or the
	// memory store's OffKey state. It causes no key lookup. The loader separately records the
	// actual lazy OnKey result, since an AWS alias can retarget without changing this string.
	KeyReference string
	// OnKey answers whether the secret is encrypted with the agent-secrets key the store was
	// built with; a store with no key of its own answers true but for a secret its writer marked
	// off the key. It may make a call (the AWS store resolves the key's aliases, at most once per
	// List or Describe). The policy asks after its name, owner, namespace and tier checks and
	// before later tag rules; a failed call fails the whole load.
	OnKey func(ctx context.Context) (bool, error)
	// HasCurrentValue is whether a read would answer a value.
	HasCurrentValue bool
	// Version is the id of the version a Read answers now, "" when HasCurrentValue is false. It
	// comes from the call that answers HasCurrentValue, so it costs no call of its own, and it is
	// the store's own id, never a digest of the value. The policy decodes a type secret's value
	// once for each version and type it lists (policy.Current), so a write of a new value is
	// decoded at the next load and an unchanged one is read at no load.
	Version string
	// Created is when the store created the secret, and the zero time where its answer named none.
	// The policy reads it for an Unfilled secret alone: one created less than
	// policy.PendingValueWindow ago is a create still waiting for its value.
	Created time.Time
	// Unfilled is whether the secret carries CreateLabel and holds no version at all: a secret
	// `agent-secrets secret create` made before its value and has not given one. A secret with any
	// version (a disabled one included), or without the label, is not.
	Unfilled bool
	// LastChanged is when the secret was last changed; Deleted is the deletion time the store
	// names for a secret scheduled for deletion (when the delete ran, or when the store will
	// remove it, or, for a store that records no deletion time, the secret's last change before its
	// deletion, as 1Password's is), set, never zero, for such a secret and answered only to a read
	// with ReadOptions.IncludeDeleted; and EarliestPurge is
	// the earliest moment the store may remove it for good, where that is not Deleted itself. Each
	// is the zero time where the store answers none.
	LastChanged, Deleted, EarliestPurge time.Time
	// PurgeWindow is the store's own words for what EarliestPurge adds to Deleted ("Secrets
	// Manager's 7-day minimum recovery window"), set beside EarliestPurge, "" where that is unset.
	PurgeWindow string
	// Versions maps each version id to its labels or state, as the store names them; nil unless
	// the read set ReadOptions.Versions. Version, when set, is one of its keys.
	Versions map[string][]string
	// Duplicates is the Source of every secret that holds this ID, Source's own among them, where
	// more than one does: a store whose names are not unique (on 1Password, two active items of
	// one title) lists such a name once, with this mark, and the policy refuses it naming each
	// (policy.ReasonNameDuplicated). It is nil where one secret holds the ID.
	Duplicates []string
	// Held marks a Describe answer the store gave from its last result rather than from what it
	// holds now: one its request budget held, or one asked with ReadOptions.FromLastList. A
	// Describe that answers ErrNotFound from its last result answers a Listing with Held set
	// beside that error.
	// Only a store that keeps a last result marks one (on 1Password); a held answer is no evidence
	// that the store changed, so the policy keeps the committed head's entry for its source
	// (policy.Current). A List answer is not marked here, since an empty one has no listing to
	// carry the mark: such a store answers whether its List was held through HeldLister.
	Held bool
}
