package policyrev

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"
)

// AppConversionName is the name of the conversion that moves the GitHub Apps, the row
// policy_conversions holds once it has committed. A process tells from it that the policy store
// decides those Apps, even where it has not read the rows yet.
const AppConversionName = "github-apps"

var (
	ErrHeadMoved     = errors.New("the policy head moved while the load was running")
	ErrConfiguration = errors.New("the policy generation or configuration conflicts with the committed head")
	ErrIncomplete    = errors.New("only a complete full policy load can activate a higher profile generation")
	// ErrConversionRows refuses a conversion whose rows the store read back otherwise than its
	// candidate prepared them (Candidate.Persisted). A process that prepared it would decide by other
	// rows than one that starts later and reads them.
	ErrConversionRows = errors.New("the policy store holds other rows than the conversion prepared")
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
	// ErrCheckedHead refuses an activation that converts the policy store where its request does not
	// name the committed head: it names none, or another one than the head is. The comparison that a
	// conversion rests on was then made over other rules than the ones it would replace.
	ErrCheckedHead = errors.New("the activation request does not name the committed head as the one its conversion was checked over")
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
//
// CheckedHead is named where the candidate converts the policy store, and left out of a request for
// any other. The candidate can be prepared again over a later head and keep its identity, so the
// request alone says over which head the conversion was checked. A conversion that is checked again
// over a later head can keep its ID.
type ActivationRequest struct {
	Version             int             `json:"request_version"`
	ID                  string          `json:"request_id"`
	ProfileGeneration   string          `json:"generation"`
	ProfileFileDigest   string          `json:"profile_file_digest"`
	ConfigurationDigest string          `json:"configuration_digest"`
	CheckedHead         CheckedHead     `json:"checked_head,omitzero"`
	Addresses           []string        `json:"addresses"`
	Apply               ActivationApply `json:"apply"`
}

// CheckedHead is the committed head that the check of a conversion read, by the two members of the
// head's identity (policy.HeadIdentity) that tell one head of a database from every other. The zero
// value names none.
type CheckedHead struct {
	Revision       int64  `json:"revision,string"`
	SnapshotDigest string `json:"snapshot_digest"`
}

func (h CheckedHead) String() string {
	if h == (CheckedHead{}) {
		return "no head"
	}
	return fmt.Sprintf("revision %d (snapshot %s)", h.Revision, h.SnapshotDigest)
}

// checkAgain is what an operator does after ErrCheckedHead.
const checkAgain = "check the conversion again, then ask again with checked_head holding the revision and the snapshot_digest that envoy-broker policy-head prints for the head that check read"

// RequireCheckedHead refuses, with ErrCheckedHead, a request that names no checked head for a
// candidate that converts.
func (r ActivationRequest) RequireCheckedHead(candidate Candidate) error {
	if candidate.Conversion == nil || r.CheckedHead != (CheckedHead{}) {
		return nil
	}
	return fmt.Errorf("%w: the candidate makes the %s conversion and the request holds no checked_head; %s", ErrCheckedHead, candidate.Conversion.Name, checkAgain)
}

// CheckedOver refuses, with ErrCheckedHead, a request that names another checked head than head. A
// request that names none passes, which is right only for a candidate that does not convert
// (RequireCheckedHead). Revisions only rise, so a request refused here is refused for good.
func (r ActivationRequest) CheckedOver(head Head) error {
	if r.CheckedHead == (CheckedHead{}) || r.CheckedHead == head.Checked() {
		return nil
	}
	return fmt.Errorf("%w: it was checked over %s and the head is %s; %s", ErrCheckedHead, r.CheckedHead, head.Checked(), checkAgain)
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

// Checked is h as the request of a conversion checked over it names it.
func (h Head) Checked() CheckedHead {
	return CheckedHead{Revision: h.Revision, SnapshotDigest: h.SnapshotDigest}
}

func (h Head) Admits(generation int64, file, configuration string) bool {
	return generation > h.ProfileGeneration || generation == h.ProfileGeneration && file == h.ProfileFileDigest && configuration == h.ConfigurationDigest
}

// Fields are the five effective authorization fields audited for a served name. They are
// stored inside the snapshot's audited member, so an older head is never reinterpreted with a
// later binary's profiles. MaxGrant is a Go duration, with 0s meaning no cap; Judge is seconds.
type Fields struct {
	// The owner tag the name was served under, a person's email, group:<email>, a service's name
	// or shared.
	Owner string `json:"owner"`
	// The tier the name was served at, agent or human.
	Tier string `json:"tier"`
	// The requesters the name admitted, as the tag wrote them; empty admits every principal the
	// other fields admit.
	Requesters string `json:"requesters"`
	// The longest grant the name allowed, a Go duration such as 30m; 0s is no cap of its own.
	MaxGrant string `json:"max-grant"`
	// The seconds the model judge could grant the name for; 0 is a name no judge decides.
	Judge uint32 `json:"judge"`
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
	Conversion          *PolicyChange
	// Persisted checks the rows the store holds at revision once it has written Conversion, read back
	// in the same transaction, and answers ErrConversionRows where they are not the rows this
	// candidate's identity covers. The store commits no conversion without it.
	Persisted func(revision int64, rows Rows) error
}

// CredentialRow is one credential as Cipher's policy store holds it: the name its policies are
// written against, the stored secret it is served from, and the facts a policy may read of it.
type CredentialRow struct {
	// The name a grant, a profile and a Cedar policy call this credential by, which is also its
	// Credential entity id.
	Name string `json:"name"`
	// Where the secret store holds this credential's secret. It is an address, never a value: no
	// release, key or token is held here or anywhere else in the policy store.
	StoreID string `json:"store_id"`
	// What a policy may read of this credential, which the entity builder copies onto every
	// profile of it as well.
	Attributes CredentialAttributes `json:"attributes"`
}

// CredentialAttributes are the facts a Cedar policy may test of a credential. Each one is a fact
// about the secret, never a part of it.
type CredentialAttributes struct {
	// The secret's type, such as github-app or github-app-kms.
	Kind string `json:"kind"`
	// Who administers this credential and whom a change of it waits for: a person's email, or
	// group:<email> for a group whose members each count as that owner.
	Owner string `json:"owner"`
	// The tier the credential is served at, agent or human. A human-tier credential is granted
	// only where a person or the model judge decided it.
	Tier string `json:"tier"`
	// Whether every grant of this credential waits for a person, whatever else admits it.
	Admin bool `json:"admin"`
	// The Dispatch project key the credential belongs to, and empty for a credential of no
	// project. A policy reads the project's own state through projectState.
	Project string `json:"project"`
	// The channels of the credential's project, where it has them, which refuse a requester that
	// lists private work outside the proxy; empty for a credential with none.
	ProjectChannels string `json:"project_channels"`
	// Whether the broker's proxy serves this credential's requests, rather than the caller
	// holding the released value.
	Proxied bool `json:"proxied"`
	// The GitHub accounts a token of this credential may be minted for, lowercase and sorted.
	Accounts []string `json:"accounts"`
	// The GitHub App this credential's stored value names, by the App id GitHub gave it. It is a
	// public identifier of the App, not a credential of it.
	AppID string `json:"app_id"`
	// The tags the conversion carried over, by tag name: type, proxy, proxy-narrowed,
	// default-grant, superseded-by and guidance, each with the value its tag held when the
	// credential moved into the policy store. Nothing writes them again, and a policy reads the
	// named attributes above rather than these.
	Legacy map[string]string `json:"legacy"`
}

// ProfileRow is one profile of a credential: a narrowed way to ask for it, which a grant names
// and a policy decides on its own.
type ProfileRow struct {
	// The name a grant and a Cedar policy call this profile by, which is also its Profile entity
	// id.
	Name string `json:"name"`
	// The credential this profile is served from, by that credential's name.
	Credential string `json:"credential"`
	// What a token of this profile may reach: the accounts, repositories and permissions it is
	// minted with, and whether it releases a token or the App itself.
	GitHub json.RawMessage `json:"github"`
	// The requests this profile allows through the proxy, narrowing the rules of the kind it is
	// served behind; null leaves that kind's own rules unchanged.
	Allow json.RawMessage `json:"allow"`
	// The name of the kind this profile is served behind, which decides the hosts and routes its
	// requests may reach. A profile of a credential whose proxy tag names a kind carries that
	// kind's name, and an App-operations binding profile, which serves no grant, carries none.
	ProxyKind string `json:"proxy_kind"`
	// The rules of a kind this profile alone has, written whole, where the conversion moved them
	// out of a profiles-file block rather than naming a shared kind. Absent where the profile has
	// none; the store never holds the JSON value null here.
	PrivateKind json.RawMessage `json:"private_kind,omitempty"`
	// The tier this profile is served at, where it differs from its credential's; absent where it
	// inherits the credential's.
	Tier string `json:"tier,omitempty"`
	// The GitHub App the App-operations route signs as for the caller this profile was made for.
	// Only such a binding profile carries it, it serves no grant, and the App id is public.
	BindingAppID string `json:"binding_app_id,omitempty"`
	// ConvertedDigest is the profile's fingerprint before the conversion, exactly as the profiles
	// file served it (policy.Secret.ProfileDigest), and ConvertedContent the hash of every
	// effective input that fingerprint reads, as the conversion computed it
	// (policy.ProfileContent). A profile whose inputs still hash to ConvertedContent is served
	// with ConvertedDigest, so an equivalent conversion ends none of its live grants; a row that
	// differs from the one the conversion wrote, and a profile a person writes after it, which
	// carries neither value, is fingerprinted from its own inputs, so a real change still ends the
	// grants decided under what it replaced. The two are written together, by the conversion alone,
	// and no path lets a person set either.
	//
	// Neither is a credential or derived from one: both are hashes of the profile's own
	// authorization inputs. They are the store's own bookkeeping, and an exported policy file
	// carries neither.
	ConvertedDigest  string `json:"converted_digest,omitempty"`
	ConvertedContent string `json:"converted_content,omitempty"`
}

// PolicyRow is one Cedar policy as the store holds it, with the scope the write path derived
// from its text.
type PolicyRow struct {
	// The policy's id, which its author chose and no change may alter, and which a refusal names
	// as one of the policies that decided it.
	ID string `json:"id"`
	// What the policy does, permit or forbid.
	Effect string `json:"effect"`
	// The credentials this policy's resource scope covered when it was written, by name; a policy
	// whose scope names none covered every one there was. Whose approval a change of the policy
	// waits for is read from its text and the credentials of each revision, and not from this list.
	Credentials []string `json:"credentials"`
	// The policy itself, in Cedar, as its author wrote it and without an id annotation of its
	// own.
	Text string `json:"text"`
}

// RowKey names one row of the policy store, which a change removes.
type RowKey struct {
	// Which table the row is in: credential, profile or policy.
	Item string `json:"item"`
	// The row's own key: a credential's or profile's name, or a policy's id.
	Key string `json:"key"`
}

// Rows is the policy store's content at one revision, each list sorted by key.
type Rows struct {
	// Every credential the store holds at that revision.
	Credentials []CredentialRow `json:"credentials"`
	// Every profile the store holds at that revision.
	Profiles []ProfileRow `json:"profiles"`
	// Every Cedar policy the store holds at that revision.
	Policies []PolicyRow `json:"policies"`
}

// PolicyChange is one change of the policy store: what a person proposes, or what a conversion
// writes.
type PolicyChange struct {
	// The conversion's name, such as github-apps; empty for a person's own change.
	Name string `json:"name"`
	// Who proposed it: a person's login, or broker:conversion for a conversion.
	Author string `json:"author"`
	// How it arrived: page, command, api, file, or conversion.
	Via string `json:"via"`
	// The rows it writes, each replacing the row of that key.
	Put Rows `json:"put"`
	// The rows it takes away.
	Removed []RowKey `json:"removed"`
	// Expected is a conversion's count of the decisions its comparison found stricter than before,
	// for the line the load logs once it has committed. It is no part of the change: it is never
	// stored or sent.
	Expected ExpectedDifferences `json:"-"`
}

// ExpectedDifferences counts the two kinds of decision a conversion may make stricter, each by
// itself. A comparison that finds any other change of access converts nothing.
type ExpectedDifferences struct {
	// SharedApprovalByOwner is the decisions on a shared GitHub App that anybody could approve and
	// that now wait for the App's owner in the approved owner table.
	SharedApprovalByOwner int
	// InvalidRecordedRequest is the recorded requests that are no valid GitHub request and are now
	// refused.
	InvalidRecordedRequest int
}
