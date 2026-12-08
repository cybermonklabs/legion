package policy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// Revisions is the committed policy revision store a bound Current reads and commits through:
// in the broker, internal/cipher/store's Store on its Postgres pool. Each read and the commit
// take a pool connection of their own and hold none past their return.
type Revisions interface {
	// PolicyHead reads the committed head and its stored snapshot in one statement; a database
	// whose first complete load has not committed answers Revision zero.
	PolicyHead(context.Context) (policyrev.Head, error)
	// PolicyIdentity is PolicyHead without the stored snapshot: the identity and the
	// validation pair alone.
	PolicyIdentity(context.Context) (policyrev.Head, error)
	// CommitPolicyRevision commits candidate over the head it names as Base, or refuses it
	// (policyrev.ErrHeadMoved, ErrConfiguration, ErrIncomplete, ErrClaimLost), and answers the
	// head it left. A candidate carrying a scheduled claim marks that claim's period served in the
	// same transaction.
	CommitPolicyRevision(context.Context, policyrev.Candidate) (policyrev.Head, error)
	// ClaimPolicyLoad decides a scheduled period claim in a short transaction of its own and
	// commits the attempt it admits before answering (policyrev.DecideClaim).
	ClaimPolicyLoad(context.Context, policyrev.LoaderRequest) (policyrev.LoaderAnswer, error)
	// ReleasePolicyLoad ends a known failure of a claimed attempt that is still the period's and
	// unserved, setting the period's shared retry time, and answers how long until the failed
	// process may claim again; zero where it released nothing.
	ReleasePolicyLoad(context.Context, policyrev.LoaderClaim) (time.Duration, error)
	// PolicyLoaderPeriod reads the period row of one period length as stored.
	PolicyLoaderPeriod(context.Context, int64) (policyrev.LoaderPeriod, error)
}

// ErrPolicyStale is a process that cannot use the committed head: a partial reread that cannot
// adopt it after the operation's one catch-up (OneCatchUp), or whose immutable configuration
// cannot match it; a catch-up that could not reach it (CatchUp); and, in requests, a decision or
// release whose fence still finds it behind after that catch-up, or whose shared full validation
// is 600 seconds old. The broker answers it 503 POLICY_STALE. A load whose commit finds its start
// head moved, or that would publish a head older than the one this process published, answers
// policyrev.ErrHeadMoved: a refused publication, not a metadata-store failure.
var ErrPolicyStale = errors.New("the policy is behind the committed head")

// sourceMetadata retains the raw metadata read by policy, including the lazy key-check result.
// OnKey is null when a preceding rule refused the source. Value version, value bytes, callbacks,
// process-local value failures and the clock-dependent pending/refused classification are absent.
type sourceMetadata struct {
	ID              string            `json:"id"`
	Source          string            `json:"source"`
	Tags            map[string]string `json:"tags"`
	KeyReference    string            `json:"key_reference"`
	OnKey           *bool             `json:"on_key"`
	HasCurrentValue bool              `json:"has_current_value"`
	Unfilled        bool              `json:"unfilled"`
	Created         time.Time         `json:"created"`
}

func observeSource(ls secretstore.Listing) (secretstore.Listing, *sourceMetadata) {
	tags := maps.Clone(ls.Tags)
	if tags == nil {
		tags = map[string]string{}
	}
	observation := &sourceMetadata{ID: ls.ID, Source: ls.Source, Tags: tags, KeyReference: ls.KeyReference,
		HasCurrentValue: ls.HasCurrentValue, Unfilled: ls.Unfilled, Created: ls.Created.UTC()}
	check := ls.OnKey
	ls.OnKey = func(ctx context.Context) (bool, error) {
		on, err := check(ctx)
		if err == nil {
			observation.OnKey = new(on)
		}
		return on, err
	}
	return ls, observation
}

type revisionSnapshot struct {
	Sources    map[string]*sourceMetadata  `json:"sources"`
	Descriptor json.RawMessage             `json:"descriptor"`
	Kinds      []proxyrules.Kind           `json:"kinds"`
	Secrets    map[string]Secret           `json:"secrets"`
	Refused    map[string]Refusal          `json:"refused"`
	Pending    map[string]Pending          `json:"pending"`
	Audited    map[string]policyrev.Fields `json:"audited"`
}

func revisionCandidate(loader Loader, set *Set, descriptor []byte, configurationDigest string) (policyrev.Candidate, error) {
	_, digest, err := CanonicalDigest(struct {
		Generation    string                     `json:"profile_generation"`
		File          string                     `json:"profile_file_digest"`
		Configuration string                     `json:"configuration_digest"`
		Sources       map[string]*sourceMetadata `json:"sources"`
	}{strconv.FormatInt(loader.Profiles.Generation(), 10), loader.Profiles.FileDigest(), configurationDigest, set.observed})
	if err != nil {
		return policyrev.Candidate{}, err
	}
	effective := loader.Profiles.apply(set, loader.Configuration.Prefix, loader.Configuration.UppercaseNamesOff)
	fields := make(map[string]policyrev.Fields, len(effective.Secrets))
	for name, secret := range effective.Secrets {
		fields[name] = policyrev.Fields{Owner: secret.Owner, Tier: secret.Tier, Requesters: secret.Requesters, MaxGrant: secret.MaxGrant.String(), Judge: secret.Judge}
	}
	kinds := make([]proxyrules.Kind, len(effective.Kinds()))
	for i, kind := range effective.Kinds() {
		kinds[i] = kind.CanonicalScope()
	}
	slices.SortFunc(kinds, func(a, b proxyrules.Kind) int { return strings.Compare(a.Name, b.Name) })
	snapshot, err := json.Marshal(revisionSnapshot{Sources: set.observed, Descriptor: descriptor, Kinds: kinds, Secrets: effective.Secrets, Refused: effective.Refused, Pending: effective.Pending, Audited: fields})
	if err != nil {
		return policyrev.Candidate{}, err
	}
	return policyrev.Candidate{SnapshotDigest: digest, ProfileGeneration: loader.Profiles.Generation(), ProfileFileDigest: loader.Profiles.FileDigest(), ConfigurationDigest: configurationDigest, DescriptorVersion: DescriptorVersion, Snapshot: snapshot}, nil
}

func sourcesIn(head policyrev.Head) (map[string]*sourceMetadata, error) {
	var snapshot struct {
		Sources map[string]*sourceMetadata `json:"sources"`
	}
	if err := json.Unmarshal(head.Snapshot, &snapshot); err != nil {
		return nil, err
	}
	return snapshot.Sources, nil
}

func sameSource(a, b *sourceMetadata) bool { return reflect.DeepEqual(a, b) }

func (c *Current) sameConfiguration(head policyrev.Head) bool {
	return c.loader.Profiles.Generation() == head.ProfileGeneration && c.loader.Profiles.FileDigest() == head.ProfileFileDigest && c.configurationDigest == head.ConfigurationDigest
}

// reaches reports whether a full load of this process can commit over head or adopt it: an empty
// head, a head of a lower generation, which this process's complete load activates, or a head of
// this process's own generation, profile file and configuration. A head of a higher generation,
// or of the same generation with another file or configuration digest, is one no load of this
// process's immutable profile file and configuration reaches (policyrev.ErrConfiguration).
func (c *Current) reaches(head policyrev.Head) bool {
	return head.Revision == 0 || head.Admits(c.loader.Profiles.Generation(), c.loader.Profiles.FileDigest(), c.configurationDigest)
}

// older reports whether head is older than the revision this process has published, which no
// publish path takes: a full or catch-up load whose commit answers it (reloadFrom) and a partial
// reread or a notified peer's that would adopt it (reread) both drop it, so the published set,
// which requests' fences and its chain check read, never moves to an older revision. Revisions
// only grow, so only a head row put back by hand, as in a restored database, is older than a set
// this process published.
func (c *Current) older(head policyrev.Head) bool {
	return c.base != nil && head.Revision < c.base.Head.Revision
}

// commit is the guarded commit of a full load's set, built over head, the head the load read
// before it listed (Candidate.Base), its observation stamped at start, its listing start. mode's
// claim rides on the candidate, so the commit marks that period served or refuses the whole
// commit. In mode's verify the candidate commits only where its complete identity is the head's,
// which leaves the commit nothing to do but validate that same head; a candidate of another
// identity commits nothing (errViewDiffers). A scheduled commit whose answer did not say it was
// refused is reconciled against the durable period and the head before anything is published
// (reconcile).
func (c *Current) commit(ctx context.Context, set *Set, head policyrev.Head, start time.Time, mode fullLoad) (policyrev.Head, error) {
	candidate, err := revisionCandidate(c.loader, set, c.descriptor, c.configurationDigest)
	if err != nil {
		return policyrev.Head{}, err
	}
	candidate.Base, candidate.Full, candidate.Started, candidate.Claim = head.Revision, true, start, mode.claim
	if mode.verify && !candidate.SameIdentity(head) {
		return policyrev.Head{}, fmt.Errorf("%w: its snapshot %s at generation %d (file %s, configuration %s, descriptor %d); the head's, revision %d, %s at generation %d (file %s, configuration %s, descriptor %d)",
			errViewDiffers, candidate.SnapshotDigest, candidate.ProfileGeneration, candidate.ProfileFileDigest, candidate.ConfigurationDigest, candidate.DescriptorVersion,
			head.Revision, head.SnapshotDigest, head.ProfileGeneration, head.ProfileFileDigest, head.ConfigurationDigest, head.DescriptorVersion)
	}
	committed, err := c.loader.Revisions.CommitPolicyRevision(ctx, candidate)
	if err == nil || mode.claim == nil || refusedCommit(err) {
		return committed, err
	}
	return c.reconcile(ctx, candidate, *mode.claim, err)
}

// refusedCommit reports whether err is one of the guarded commit's own refusals, each a commit
// that rolled back before it answered, and so no answer a lost acknowledgment could hide.
func refusedCommit(err error) bool {
	return errors.Is(err, policyrev.ErrHeadMoved) || errors.Is(err, policyrev.ErrConfiguration) ||
		errors.Is(err, policyrev.ErrIncomplete) || errors.Is(err, policyrev.ErrClaimLost)
}
