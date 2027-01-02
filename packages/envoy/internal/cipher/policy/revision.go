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
	// PolicyIdentityBeside is PolicyIdentity for a scrape of GET /metrics, which has to answer also
	// while requests hold each connection of the pool.
	PolicyIdentityBeside(context.Context) (policyrev.Head, error)
	// CommitPolicyRevision commits candidate over the head it names as Base, or refuses it
	// (policyrev.ErrHeadMoved, ErrConfiguration, ErrIncomplete), and answers the head it left.
	CommitPolicyRevision(context.Context, policyrev.Candidate) (policyrev.Head, error)
}

// Activation is how a process takes part in activating a profile generation higher than the
// head's. Two deployments of the broker can serve one database at two addresses and roll on their
// own schedules, and a process behind a head of a higher generation refuses every decision
// (requests' fence), so the store commits such a generation only once every address it records has
// a live process ready to serve that very snapshot (policyrev.ErrActivationWaiting): until then
// the old processes go on deciding under the head they reach, and from then on each address has a
// process that commits or adopts the head without another read of the secret store.
// Current.Activate calls it.
type Activation interface {
	// Announce records candidacy as this process's: everything of its start that can fail has
	// succeeded, and it holds the complete load of the candidacy's snapshot ready to publish. A
	// write of this process's record never lands after a later one. For a staged process that answers
	// the NATS hub's sign-ins it first waits until the hub accepts it, or has said nothing for as long
	// as a new process waits for the hub, and records nothing once ctx, which ends when the load is too
	// old to offer, has ended. It answers ErrPrepareAgain in place of that wait while an earlier offer
	// stands. Any other error refuses the start.
	Announce(ctx context.Context, candidacy Candidacy) error
	// Withdraw takes back the snapshot this process offers: once it returns nil, no commit counts
	// the offer any more, and a commit that counted it has landed. A staged process runs it before
	// it replaces the load it offers.
	Withdraw(ctx context.Context) error
	// Wait answers nil once a commit of candidacy's snapshot would no longer wait, or the head is
	// no longer the revision the candidacy's load read over; ErrPrepareAgain once the addresses it
	// waits at offer another snapshot of the candidacy's generation, profile file and
	// configuration, or once the NATS hub refuses the process; and ctx's error once
	// ctx ends. Any other error refuses the start.
	Wait(ctx context.Context, candidacy Candidacy) error
}

// Candidacy is what a process offers at its address: its profile generation, profile-file digest
// and configuration digest, the snapshot digest of the complete load it holds ready (or serves),
// and Base, the revision of the head that load read before it listed.
type Candidacy struct {
	Generation    int64
	ProfileFile   string
	Configuration string
	Snapshot      string
	Base          int64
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
// OnKey is null when a preceding rule refused the source. Duplicates is each source of a name that
// more than one secret of the store holds (secretstore.Listing.Duplicates), sorted, and absent for
// a name one secret holds, so a second secret taking a name moves the observation, and the commit
// records its ReasonNameDuplicated as it records every other refusal. DuplicateTags is the tags of
// each of those sources, by source, where the store gives them. Value version, value bytes,
// callbacks, process-local value failures and the clock-dependent pending/refused classification
// are absent.
type sourceMetadata struct {
	ID              string                       `json:"id"`
	Source          string                       `json:"source"`
	Tags            map[string]string            `json:"tags"`
	KeyReference    string                       `json:"key_reference"`
	OnKey           *bool                        `json:"on_key"`
	HasCurrentValue bool                         `json:"has_current_value"`
	Unfilled        bool                         `json:"unfilled"`
	Created         time.Time                    `json:"created"`
	Duplicates      []string                     `json:"duplicates,omitempty"`
	DuplicateTags   map[string]map[string]string `json:"duplicate_tags,omitempty"`
}

func observeSource(ls secretstore.Listing) (secretstore.Listing, *sourceMetadata) {
	tags := maps.Clone(ls.Tags)
	if tags == nil {
		tags = map[string]string{}
	}
	observation := &sourceMetadata{ID: ls.ID, Source: ls.Source, Tags: tags, KeyReference: ls.KeyReference,
		HasCurrentValue: ls.HasCurrentValue, Unfilled: ls.Unfilled, Created: ls.Created.UTC()}
	if len(ls.Duplicates) > 1 {
		observation.Duplicates = slices.Sorted(slices.Values(ls.Duplicates))
		observation.DuplicateTags = maps.Clone(ls.DuplicateTags)
	}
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

// listing is the listing the head's observation o records, which observeSource of it observes as
// o again: its key check answers what o recorded, and fails where o recorded none, since a
// classification that reaches a check the head's did not is not the head's entry.
func (o *sourceMetadata) listing() secretstore.Listing {
	return secretstore.Listing{ID: o.ID, Source: o.Source, Tags: maps.Clone(o.Tags), KeyReference: o.KeyReference,
		HasCurrentValue: o.HasCurrentValue, Unfilled: o.Unfilled, Created: o.Created, Duplicates: slices.Clone(o.Duplicates),
		DuplicateTags: maps.Clone(o.DuplicateTags),
		OnKey: func(context.Context) (bool, error) {
			if o.OnKey == nil {
				return false, fmt.Errorf("the committed head recorded no agent-secrets key check of %s", o.ID)
			}
			return *o.OnKey, nil
		}}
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
	effective := loader.effective(set)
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
	tags, tagsOf := make(map[string]*string, len(set.observed)), loader.observedTags(set)
	for id := range set.observed {
		name, ok := NameOfSlug(strings.TrimPrefix(id, loader.Configuration.Prefix))
		if !ok {
			continue
		}
		tags[name] = nil
		if value, tagged := tagsOf(name)[TagOneLiveToken]; tagged {
			tags[name] = &value
		}
	}
	return policyrev.Candidate{SnapshotDigest: digest, ProfileGeneration: loader.Profiles.Generation(), ProfileFileDigest: loader.Profiles.FileDigest(), ConfigurationDigest: configurationDigest, DescriptorVersion: DescriptorVersion, Snapshot: snapshot, OneLiveTokenTags: tags}, nil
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

// candidateOf is the candidate a load of set over base, the head the load read before it started
// listing at start, commits. A load whose List the store did not hold is full: its commit confirms
// or commits the head and validates it at start. A load whose List the store answered from its
// last result (listAnswer.held) is not, since that answer is no listing of the store as it is now:
// it may commit a difference its describes read fresh, and validates nothing.
func (c *Current) candidateOf(set *Set, base int64, start time.Time, full bool) (policyrev.Candidate, error) {
	candidate, err := revisionCandidate(c.loader, set, c.descriptor, c.configurationDigest)
	if err != nil {
		return policyrev.Candidate{}, err
	}
	candidate.Base, candidate.Full = base, full
	if full {
		candidate.Started = start
	}
	return candidate, nil
}
