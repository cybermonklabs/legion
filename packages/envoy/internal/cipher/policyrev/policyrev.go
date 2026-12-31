package policyrev

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	ErrHeadMoved     = errors.New("the policy head moved while the load was running")
	ErrConfiguration = errors.New("the policy generation or configuration conflicts with the committed head")
	ErrIncomplete    = errors.New("only a complete full policy load can activate a higher profile generation")
	// ErrActivationRequired refuses a commit that would raise the profile generation over the
	// head's outside an activation (Store.ActivatePolicy): a boot's first load, a refresh, a
	// reread and a maintenance path all commit through CommitPolicyRevision, and none of them may
	// move the generation. A database with no head at all (Head.Revision zero) is the one
	// exception, since a deployment's first complete load has no activation to go through.
	ErrActivationRequired = errors.New("a profile generation higher than the committed head's activates only through an authorized activation request")
	// ErrActivationRequest refuses an activation whose request does not name the candidate the
	// process prepared: another generation, another profile file or another configuration.
	ErrActivationRequest = errors.New("the activation request does not name the candidate this process prepared")
	// ErrActivationAddresses refuses an activation whose request does not name exactly the
	// addresses the database records, the empty inventory included. The request carries the
	// complete expected set, so a cluster that records no address, an address the request does
	// not name, and two deployments that rendered one origin are each refused rather than
	// silently activated over an inventory nobody checked.
	ErrActivationAddresses = errors.New("the activation request does not name the addresses this database records")
	// ErrActivationIncomplete refuses an activation while a registered process does not hold the exact
	// candidate, a draining or silent one included, while no process serves at an address the request
	// names, and while a process is writing its row.
	ErrActivationIncomplete = errors.New("a process at an address the activation request names is not ready to serve the candidate")
	// ErrActivationSuperseded refuses a request older than the committed policy, and one that
	// conflicts with an activation already committed: another request of the same generation, or
	// a request of a generation an activation has already passed.
	ErrActivationSuperseded = errors.New("the activation request is older than the committed policy or conflicts with an activation already committed")
	// ErrActivationStale refuses an activation whose candidate's full validation is older than
	// the bound an approval or a release is held to, so no operation decides under a head whose
	// validation this activation made too old to use. The process prepares the candidate again
	// and the activation follows.
	ErrActivationStale = errors.New("the candidate's full validation is older than the bound an activation is held to")
	// ErrCandidateAccess refuses a process that was given the committed policy as its candidate
	// and was not started with the access settings that the activation of that policy bound at its
	// address: it would allow what the activated settings no longer do.
	ErrCandidateAccess = errors.New("this process was given the committed policy as its candidate, with other access settings than the activation of that policy bound at its address")
)

// ValidationLimit is how old the shared full-validation observation of the committed head may
// be before an approval or a release refuses it (requests.PolicyAgeLimit, which is this), and
// the same bound an activation holds its candidate's validation to: an activation that stamped
// an older validation would commit a head that the operations it must serve already refuse. A
// candidate past it is prepared again, and the activation follows.
const ValidationLimit = 600 * time.Second

// ActivationRequestVersion is the version of the activation request this binary reads. The apply
// renders the request and the broker reads it; a request of another version is no request this
// binary may act on, and the process prepares and serves without activating.
const ActivationRequestVersion = 1

// ActivationApply is the apply that asked for an activation, recorded in the receipt so a rollout
// can be traced back to the change that asked for it. The broker checks none of it: it is
// evidence, not authority. The authority is that the request reached the process through the
// deployment's own trust boundary.
type ActivationApply struct {
	Repository  string `json:"repository"`
	Commit      string `json:"commit"`
	WorkflowRun string `json:"workflow_run"`
	Attempt     string `json:"attempt"`
}

// ActivationRequest is one authorized request to activate a prepared candidate: the identity of
// the candidate, the complete set of addresses that must hold it, and the apply that asked. ID is
// the request's name, which the apply derives from the candidate's identity alone, so a repeated
// or retried apply renders the same request and finds the receipt of the activation that already
// committed rather than committing a second one. Generations are decimal strings, as the head's
// identity writes them (policy.HeadIdentity), so a reader that holds numbers in a float does not
// round one.
type ActivationRequest struct {
	Version             int             `json:"request_version"`
	ID                  string          `json:"request_id"`
	ProfileGeneration   string          `json:"generation"`
	ProfileFileDigest   string          `json:"profile_file_digest"`
	ConfigurationDigest string          `json:"configuration_digest"`
	Addresses           []string        `json:"addresses"`
	Apply               ActivationApply `json:"apply"`
}

// Generation is the request's profile generation, and an error where it is no decimal integer
// above zero: generation zero is the generation of a deployment with no profiles file, which no
// activation raises to.
func (r ActivationRequest) Generation() (int64, error) {
	generation, err := strconv.ParseInt(r.ProfileGeneration, 10, 64)
	if err != nil || generation <= 0 {
		return 0, fmt.Errorf("%w: its generation %q is no whole number above zero", ErrActivationRequest, r.ProfileGeneration)
	}
	return generation, nil
}

// Names reports whether r names the identity of candidate: its generation, profile-file digest
// and configuration digest. The snapshot digest is not in a request: the apply knows the inputs,
// not the listing of the secret store the processes loaded over them, and the processes agree on
// that listing among themselves (Store.ActivatePolicy).
func (r ActivationRequest) Names(candidate Candidate) bool {
	generation, err := r.Generation()
	return err == nil && generation == candidate.ProfileGeneration &&
		r.ProfileFileDigest == candidate.ProfileFileDigest && r.ConfigurationDigest == candidate.ConfigurationDigest
}

// ActivationProcess is one process the activation bound: the process that held the candidate, the
// pod it runs in, the address it serves, and the snapshot digest and the digest of its access
// settings that its row carried at the commit. The receipt records every one of them, so the
// evidence an activation rested on is readable afterwards and is not re-derived from rows that have
// since changed. Pod is for joining the process to its logs; the process identity is what the
// activation bound. A later process that is given the policy as its candidate has to match the
// access digest of its address (ErrCandidateAccess).
type ActivationProcess struct {
	Process        string `json:"process"`
	Pod            string `json:"pod"`
	Serves         string `json:"serves"`
	SnapshotDigest string `json:"snapshot_digest"`
	AccessDigest   string `json:"access_digest"`
}

// ActivationReceipt is the record one committed activation left: its request, the revision it
// committed, the snapshot that revision holds, the processes it bound and when it committed. An
// identical request after it answers this receipt and commits nothing more, which is how an
// activation whose answer was lost resumes as the success it already was.
type ActivationReceipt struct {
	Request        ActivationRequest   `json:"request"`
	SnapshotDigest string              `json:"snapshot_digest"`
	Revision       int64               `json:"revision"`
	Processes      []ActivationProcess `json:"processes"`
	CommittedAt    time.Time           `json:"committed_at"`
}

// CheckRequest checks the target of a validated request against the receipt read for its ID.
// The request's generation is canonical decimal, and the receipt stores its addresses in sorted
// order. A later apply can ask for the same activation and receive the original provenance.
func (r ActivationReceipt) CheckRequest(request ActivationRequest) error {
	held := r.Request
	addresses := slices.Sorted(slices.Values(request.Addresses))
	if held.ProfileGeneration == request.ProfileGeneration && held.ProfileFileDigest == request.ProfileFileDigest &&
		held.ConfigurationDigest == request.ConfigurationDigest && slices.Equal(held.Addresses, addresses) {
		return nil
	}
	return fmt.Errorf("%w: request %s committed revision %d, generation %s (file %s, configuration %s) at %s, and this one names generation %s (file %s, configuration %s) at %s",
		ErrActivationRequest, held.ID, r.Revision, held.ProfileGeneration, held.ProfileFileDigest,
		held.ConfigurationDigest, strings.Join(held.Addresses, ", "), request.ProfileGeneration, request.ProfileFileDigest,
		request.ConfigurationDigest, strings.Join(addresses, ", "))
}

// Exactly reports whether h is a head of exactly this identity: the same generation, profile file
// and configuration. Admits is true for a generation above the head's, which is what lets a
// process prepare one; a process selects a set to serve by this, which admits nothing it does not
// hold.
func (h Head) Exactly(generation int64, file, configuration string) bool {
	return h.Revision != 0 && generation == h.ProfileGeneration && file == h.ProfileFileDigest && configuration == h.ConfigurationDigest
}

type Head struct {
	Revision            int64
	SnapshotDigest      string
	ProfileGeneration   int64
	ProfileFileDigest   string
	ConfigurationDigest string
	DescriptorVersion   int
	ValidatedRevision   int64
	ValidatedAt         time.Time
	Snapshot            json.RawMessage
}

func (h Head) RevisionString() string { return strconv.FormatInt(h.Revision, 10) }

func (h Head) Admits(generation int64, file, configuration string) bool {
	return generation > h.ProfileGeneration || generation == h.ProfileGeneration && file == h.ProfileFileDigest && configuration == h.ConfigurationDigest
}

// Fields are the five effective authorization fields audited for a served name. They are
// stored inside the snapshot's audited member, so an older head is never reinterpreted with a
// later binary's profiles. MaxGrant is a Go duration, with 0s meaning no cap; Judge is seconds.
type Fields struct {
	Owner      string `json:"owner"`
	Tier       string `json:"tier"`
	Requesters string `json:"requesters"`
	MaxGrant   string `json:"max-grant"`
	Judge      uint32 `json:"judge"`
}

type Candidate struct {
	Base                int64
	SnapshotDigest      string
	ProfileGeneration   int64
	ProfileFileDigest   string
	ConfigurationDigest string
	DescriptorVersion   int
	Snapshot            json.RawMessage
	Full                bool
	Started             time.Time
	// OneLiveTokenTags is the one-live-token tag of each stored secret the snapshot lists, by the
	// name the policy serves it under, nil for one that carries none. The commit records which of
	// them changed, which ends the grants decided before the change.
	OneLiveTokenTags map[string]*string
}
