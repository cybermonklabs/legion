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
	// (policyrev.ErrHeadMoved, ErrConfiguration, ErrIncomplete, and ErrActivationRequired for a
	// generation higher than the head's), and answers the head it left.
	CommitPolicyRevision(context.Context, policyrev.Candidate) (policyrev.Head, error)
	// ActivatedRevision answers the head that the activation of generation committed, without its
	// snapshot and its validation, and false where no activation of it has a receipt.
	ActivatedRevision(ctx context.Context, generation int64) (policyrev.Head, bool, error)
}

// Activation is how a process takes part in activating a profile generation higher than the
// head's. Two deployments of the broker can serve one database at two addresses and roll on their
// own schedules, and a process behind a head of a higher generation refuses every decision
// (requests' fence), so no load raises the generation (policyrev.ErrActivationRequired) and the
// one transaction that does, driven by the deployment's own activation request, raises it only
// once every registered process holds that very snapshot and one at each address the request names
// serves (store.ActivatePolicy, policyrev.ErrActivationIncomplete): until then the old processes go on
// deciding under the head they reach, and from then on each address has a process that adopts the
// head without another read of the secret store. Current.Activate calls it.
type Activation interface {
	// Announce records candidacy as this process's: everything of its start that can fail has
	// succeeded, and it holds the complete load of the candidacy's snapshot ready to publish. A
	// write of this process's record never lands after a later one. Its error refuses the start.
	Announce(ctx context.Context, candidacy Candidacy) error
	// Withdraw takes back the snapshot this process offers: once it returns nil, no commit counts
	// the offer any more, and a commit that counted it has landed. A staged process runs it before
	// it replaces the load it offers.
	Withdraw(ctx context.Context) error
	// Wait answers nil only once the committed head is no longer the revision the candidacy's load
	// read over (Candidacy.Base), and ctx's error once ctx ends. It does not answer that every
	// address is ready: store.ActivatePolicy alone decides that. Any other error refuses the start.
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

// ErrHeadUnread is a committed head that could not be read (AtHeadRevision, readHead): the database did not answer for
// it, for the policy rows of its revision or for whether its store has converted, in the first read or
// in one of the catch-up load. It says nothing of whether this process is behind, which ErrPolicyStale
// says, and wraps the read's own error, so errors.Is still finds a caller that left first in it.
var ErrHeadUnread = errors.New("the committed policy head could not be read")

// sourceMetadata retains the raw metadata read by policy, including the lazy key-check result.
// OnKey is null when a preceding rule refused the source. Duplicates is each source of a name that
// more than one secret of the store holds (secretstore.Listing.Duplicates), sorted, and absent for
// a name one secret holds, so a second secret taking a name moves the observation, and the commit
// records its ReasonNameDuplicated as it records every other refusal. Value version, value bytes,
// callbacks, process-local value failures and the clock-dependent pending/refused classification
// are absent.
type sourceMetadata struct {
	ID              string            `json:"id"`
	Source          string            `json:"source"`
	Tags            map[string]string `json:"tags"`
	KeyReference    string            `json:"key_reference"`
	OnKey           *bool             `json:"on_key"`
	HasCurrentValue bool              `json:"has_current_value"`
	Unfilled        bool              `json:"unfilled"`
	Created         time.Time         `json:"created"`
	Duplicates      []string          `json:"duplicates,omitempty"`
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
	// Cedar is the identity of the policy store's rows this revision holds
	// (CredentialPolicies.Digest), and "" for a process that reads no policy store, which writes
	// the bytes it wrote before the store existed. A policy change the secret store cannot see
	// moves this member alone, which is what makes its commit create a revision at all
	// (store.CommitPolicyRevision creates none for an equal snapshot digest).
	Cedar string `json:"cedar,omitempty"`
}

// revisionIdentity is what a revision's snapshot digest covers. It is the one statement of that
// digest: a load (revisionCandidate) and a policy change (PolicyChangeCandidate) each fill it, so
// the two name one content by one digest and a process adopts a policy change without a listing
// (Current.adoptRecorded).
type revisionIdentity struct {
	Generation    string                     `json:"profile_generation"`
	File          string                     `json:"profile_file_digest"`
	Configuration string                     `json:"configuration_digest"`
	Sources       map[string]*sourceMetadata `json:"sources"`
	Cedar         string                     `json:"cedar,omitempty"`
}

func (i revisionIdentity) digest() (string, error) {
	_, digest, err := CanonicalDigest(i)
	return digest, err
}

// policyChangeCandidate is the identity a change of the policy store alone leaves: the head's
// own snapshot with the rows' identity (CredentialPolicies.Digest) as cedarDigest, and every
// other member the head's. Current.PolicyChangeCandidate cross-checks the candidate it builds
// from this process's own load against the digest here, which reads the head alone, so the two
// disagree exactly where this process's listing or configuration is not the head's. Nothing in
// production commits what it returns: a revision's members come from what the new rows serve.
func policyChangeCandidate(head policyrev.Head, cedarDigest string) (policyrev.Candidate, error) {
	sources, err := sourcesIn(head)
	if err != nil {
		return policyrev.Candidate{}, fmt.Errorf("read the sources of revision %d: %w", head.Revision, err)
	}
	digest, err := revisionIdentity{strconv.FormatInt(head.ProfileGeneration, 10), head.ProfileFileDigest, head.ConfigurationDigest, sources, cedarDigest}.digest()
	if err != nil {
		return policyrev.Candidate{}, err
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(head.Snapshot, &members); err != nil {
		return policyrev.Candidate{}, fmt.Errorf("read the snapshot of revision %d: %w", head.Revision, err)
	}
	if members["cedar"], err = json.Marshal(cedarDigest); err != nil {
		return policyrev.Candidate{}, err
	}
	snapshot, err := json.Marshal(members)
	if err != nil {
		return policyrev.Candidate{}, err
	}
	return policyrev.Candidate{Base: head.Revision, SnapshotDigest: digest, ProfileGeneration: head.ProfileGeneration, ProfileFileDigest: head.ProfileFileDigest,
		ConfigurationDigest: head.ConfigurationDigest, DescriptorVersion: head.DescriptorVersion, Snapshot: snapshot}, nil
}

// PolicyChangeCandidate is the candidate of a change of the policy store alone, built by the
// function a load builds its own with (revisionCandidate) over this process's raw set and the
// rows policies holds: so every member of the revision it commits — what each name is served as
// and the fields an audit row compares (revisionSnapshot's secrets and audited) — is what the
// new rows serve, and not a copy of the head's. A change that moves a served name's owner, tier,
// requesters, grant cap or judge seconds therefore moves those members, which is what makes the
// commit write that name's policy.changed row (store.writePolicyChanges).
//
// It adopts head first (AtHeadRevision), so the raw set it reads is the one the head was committed over,
// and then holds the writer's lock while it reads that set, as every reader of base does.
//
// The cross-check is what keeps one process from recording what it alone happens to serve: the
// identity the head's own sources, generation, file digest and configuration digest give with
// the new rows' digest must be the identity this process's load computes. They differ when this
// process's listing or configuration is not the head's, and then it is no process to build the
// change's revision: it refuses with policyrev.ErrConfiguration, which the write path answers
// POLICY_CONFIGURATION_MOVED and the author proposes again.
//
// The identity itself is unchanged by any of this: revisionIdentity covers the generation, the
// file digest, the configuration digest, the sources and the rows' digest, and neither secrets
// nor audited, so a load after the change computes the same digest and commits no second
// revision (Current.adoptRecorded).
func (c *Current) PolicyChangeCandidate(ctx context.Context, head policyrev.Head, policies CredentialPolicies) (policyrev.Candidate, error) {
	if _, err := c.AtHeadRevision(ctx); err != nil {
		return policyrev.Candidate{}, err
	}
	if err := c.lock(ctx); err != nil {
		return policyrev.Candidate{}, err
	}
	defer c.unlock()
	if c.base == nil || c.base.Head.Revision != head.Revision {
		held := int64(0)
		if c.base != nil {
			held = c.base.Head.Revision
		}
		return policyrev.Candidate{}, fmt.Errorf("%w: this process serves revision %d and the change is proposed over %d", policyrev.ErrConfiguration, held, head.Revision)
	}
	// Whether the revision has converted is base's own (Set.converted): a process whose reading of
	// the store's conversion record is not the head's computes another identity, which the
	// cross-check below catches.
	set := *c.base
	set.policies = policies
	candidate, cedar, err := revisionCandidate(c.inputs.Load(), &set)
	if err != nil {
		return policyrev.Candidate{}, err
	}
	// The head alone gives the identity this change must leave, so a candidate whose own load
	// read another listing or another configuration is caught here rather than committed. cedar
	// is the member that candidate wrote, so both sides are weighed on one statement of it.
	stored, err := policyChangeCandidate(head, cedar)
	if err != nil {
		return policyrev.Candidate{}, err
	}
	if stored.SnapshotDigest != candidate.SnapshotDigest {
		return policyrev.Candidate{}, fmt.Errorf("%w: this process's listing or configuration is not revision %d's", policyrev.ErrConfiguration, head.Revision)
	}
	candidate.Base = head.Revision
	return candidate, nil
}

// revisionCandidate is the candidate a commit of set under in names, and the cedar member it wrote:
// the snapshot digest over in's generation, profile file and configuration digest, set's observed
// sources and its policy rows, and the snapshot those make of set (Profiles.apply, serveFromRows).
// set.policies is the rows the revision will hold: the head's, or the ones the load's own conversion
// leaves, so the identity it commits and the set it publishes are of the same rows.
//
// While this deployment has not converted, that member is "" — the identity and the snapshot a
// process with no policy store writes, which is what the build before the conversion commits for
// the same state. An empty snapshot's digest is not empty (cedarpolicy's hash of the empty rows),
// so filling it would give the unconverted store an identity of its own: the two builds of one
// roll would then each find the other's head and commit over it, at every reload, for ever. The
// conversion itself is what starts filling it.
//
// It is the one place that decides it. candidateOf, recordedAt, the reread and
// PolicyChangeCandidate all build through here, and the fact is the set's own
// (Set.Unconverted), read from the set this revision publishes.
func revisionCandidate(in *inputs, set *Set) (policyrev.Candidate, string, error) {
	effective := in.profiles.apply(set, in.configuration.Prefix, in.configuration.UppercaseNamesOff)
	cedar := ""
	if set.policies != nil {
		effective = serveFromRows(set, effective, in.profiles, set.policies, in.configuration.Prefix, in.judge, set.converted)
		if !effective.Unconverted() {
			cedar = set.policies.Digest()
		}
	}
	digest, err := revisionIdentity{strconv.FormatInt(in.profiles.Generation(), 10), in.profiles.FileDigest(), in.configurationDigest, set.observed, cedar}.digest()
	if err != nil {
		return policyrev.Candidate{}, "", err
	}
	fields := make(map[string]policyrev.Fields, len(effective.Secrets))
	for name, secret := range effective.Secrets {
		fields[name] = policyrev.Fields{Owner: secret.Owner, Tier: secret.Tier, Requesters: secret.Requesters, MaxGrant: secret.MaxGrant.String(), Judge: secret.Judge}
	}
	kinds := make([]proxyrules.Kind, len(effective.Kinds()))
	for i, kind := range effective.Kinds() {
		kinds[i] = kind.CanonicalScope()
	}
	slices.SortFunc(kinds, func(a, b proxyrules.Kind) int { return strings.Compare(a.Name, b.Name) })
	snapshot, err := json.Marshal(revisionSnapshot{Sources: set.observed, Descriptor: in.descriptor, Kinds: kinds, Secrets: effective.Secrets, Refused: effective.Refused, Pending: effective.Pending, Audited: fields, Cedar: cedar})
	if err != nil {
		return policyrev.Candidate{}, "", err
	}
	return policyrev.Candidate{SnapshotDigest: digest, ProfileGeneration: in.profiles.Generation(), ProfileFileDigest: in.profiles.FileDigest(), ConfigurationDigest: in.configurationDigest, DescriptorVersion: in.descriptorVersion, Snapshot: snapshot}, cedar, nil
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

// projectsIn is the project that head's snapshot serves each name with, "" for a name of none.
func projectsIn(head policyrev.Head) (map[string]string, error) {
	var snapshot struct {
		Secrets map[string]struct{ Project string } `json:"secrets"`
	}
	if err := json.Unmarshal(head.Snapshot, &snapshot); err != nil {
		return nil, err
	}
	projects := make(map[string]string, len(snapshot.Secrets))
	for name, secret := range snapshot.Secrets {
		projects[name] = secret.Project
	}
	return projects, nil
}

// ProjectOf is the project name belongs to, "" for none: the committed head's where the set was captured
// with that head's projects (Current.AtHeadProjects), and else the set's own. A name the head does not
// serve keeps the set's own, so its rows stay hidden from whom they were hidden from.
func (s *Set) ProjectOf(name string) string {
	if project, served := s.headProjects[name]; served {
		return project
	}
	return s.Secrets[name].Project
}

// ProjectsRevision is the revision ProjectOf answers from.
func (s *Set) ProjectsRevision() int64 {
	if s.headProjects != nil {
		return s.projectsRevision
	}
	return s.Head.Revision
}

func sameSource(a, b *sourceMetadata) bool { return reflect.DeepEqual(a, b) }

// sameConfiguration reports whether head names the generation, profile file and configuration
// this process serves under now (Current.inputs), a head of no revision included. The caller
// holds mu.
func (c *Current) sameConfiguration(head policyrev.Head) bool { return c.inputs.Load().of(head) }

// reaches reports whether a full load of this process can commit over head or adopt it: an empty
// head, or a head of this process's own generation, profile file and configuration. It is true of a head
// of a lower generation too, over which no load commits: an activation alone raises the generation, so a
// load there answers policyrev.ErrActivationRequired. A head of a higher generation,
// or of the same generation with another file or configuration digest, is one no load of this
// process's profile file and configuration reaches (policyrev.ErrConfiguration). It reads the
// inputs this process serves under now, which a process that has adopted its candidate reaches
// the candidate's generation by (SelectPrepared). Their digest is of the descriptor version of the
// revision this process holds (inputs.over), which over an unconverted head of its own generation is
// that head's own: a pod of this build reaches the head the build before it wrote, and both serve it.
func (c *Current) reaches(head policyrev.Head) bool {
	in := c.inputs.Load()
	return head.Revision == 0 || head.Admits(in.profiles.Generation(), in.profiles.FileDigest(), in.configurationDigest)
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
// listing at start, commits under in. A load whose List the store did not hold is full: its commit
// confirms or commits the head and validates it at start. A load whose List the store answered from its
// last result (listAnswer.held) is not, since that answer is no listing of the store as it is now:
// it may commit a difference its describes read fresh, and validates nothing.
func (c *Current) candidateOf(in *inputs, set *Set, base int64, start time.Time, full bool) (policyrev.Candidate, error) {
	candidate, _, err := revisionCandidate(in, set)
	if err != nil {
		return policyrev.Candidate{}, err
	}
	candidate.Base, candidate.Full = base, full
	if full {
		candidate.Started = start
	}
	return candidate, nil
}
