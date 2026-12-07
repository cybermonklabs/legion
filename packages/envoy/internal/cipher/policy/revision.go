package policy

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/store"
)

// ErrHeadMoved is a refused publication, not a metadata-store failure. No candidate state or
// validation stamp was committed. ErrPolicyStale is a partial reread that cannot adopt the head
// after its one permitted catch-up, or whose immutable configuration cannot match it.
var (
	ErrHeadMoved   = store.ErrPolicyHeadMoved
	ErrPolicyStale = errors.New("the policy is behind the committed head")
)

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
	Sources    map[string]*sourceMetadata    `json:"sources"`
	Descriptor json.RawMessage               `json:"descriptor"`
	Kinds      []proxyrules.Kind             `json:"kinds"`
	Secrets    map[string]Secret             `json:"secrets"`
	Refused    map[string]Refusal            `json:"refused"`
	Pending    map[string]Pending            `json:"pending"`
	Audited    map[string]store.PolicyFields `json:"audited"`
}

func revisionCandidate(loader Loader, set *Set, descriptor []byte, configurationDigest string) (store.PolicyCandidate, error) {
	_, digest, err := CanonicalDigest(struct {
		Generation    string                     `json:"profile_generation"`
		File          string                     `json:"profile_file_digest"`
		Configuration string                     `json:"configuration_digest"`
		Sources       map[string]*sourceMetadata `json:"sources"`
	}{strconv.FormatInt(loader.Profiles.Generation(), 10), loader.Profiles.FileDigest(), configurationDigest, set.observed})
	if err != nil {
		return store.PolicyCandidate{}, err
	}
	effective := loader.Profiles.apply(set, loader.Prefix, loader.UppercaseNamesOff)
	fields := make(map[string]store.PolicyFields, len(effective.Secrets))
	for name, secret := range effective.Secrets {
		fields[name] = store.PolicyFields{Owner: secret.Owner, Tier: secret.Tier, Requesters: secret.Requesters, MaxGrant: secret.MaxGrant.String(), Judge: secret.Judge}
	}
	kinds := make([]proxyrules.Kind, len(effective.Kinds()))
	for i, kind := range effective.Kinds() {
		kinds[i] = kind.CanonicalScope()
	}
	slices.SortFunc(kinds, func(a, b proxyrules.Kind) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})
	snapshot, err := json.Marshal(revisionSnapshot{Sources: set.observed, Descriptor: descriptor, Kinds: kinds, Secrets: effective.Secrets, Refused: effective.Refused, Pending: effective.Pending, Audited: fields})
	if err != nil {
		return store.PolicyCandidate{}, err
	}
	return store.PolicyCandidate{SnapshotDigest: digest, ProfileGeneration: loader.Profiles.Generation(), ProfileFileDigest: loader.Profiles.FileDigest(), ConfigurationDigest: configurationDigest, DescriptorVersion: DescriptorVersion, Snapshot: snapshot}, nil
}

func sourcesIn(head store.PolicyHead) (map[string]*sourceMetadata, error) {
	if head.Revision == 0 {
		return nil, nil
	}
	var snapshot revisionSnapshot
	if err := json.Unmarshal(head.Snapshot, &snapshot); err != nil {
		return nil, err
	}
	return snapshot.Sources, nil
}

func sameSource(a, b *sourceMetadata) bool { return reflect.DeepEqual(a, b) }

func (c *Current) sameConfiguration(head store.PolicyHead) bool {
	return c.loader.Profiles.Generation() == head.ProfileGeneration && c.loader.Profiles.FileDigest() == head.ProfileFileDigest && c.configurationDigest == head.ConfigurationDigest
}

func (c *Current) commit(ctx context.Context, set *Set, base int64, full bool, start time.Time) (store.PolicyHead, error) {
	candidate, err := revisionCandidate(c.loader, set, c.descriptor, c.configurationDigest)
	if err != nil {
		return store.PolicyHead{}, err
	}
	candidate.Base, candidate.Full, candidate.Started = base, full, start
	return c.loader.Revisions.CommitPolicyRevision(ctx, candidate)
}

// rebuild recomputes the old Version and rules after a single-name merge while retaining raw
// source observations and the committed head. It never substitutes a value-read refusal.
func (c *Current) rebuild(set *Set) *Set {
	next := setOf(c.loader.Profiles, set.Secrets, set.Refused, set.Pending, set.versions)
	next.observed, next.Head = set.observed, set.Head
	return next
}
