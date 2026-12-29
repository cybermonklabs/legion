package policyrev

import (
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

var (
	ErrHeadMoved         = errors.New("the policy head moved while the load was running")
	ErrConfiguration     = errors.New("the policy generation or configuration conflicts with the committed head")
	ErrIncomplete        = errors.New("only a complete full policy load can activate a higher profile generation")
	ErrActivationWaiting = errors.New("the activation of a higher profile generation waits for a process of it at every serving address")
)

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
}

type CredentialRow struct {
	Name       string               `json:"name"`
	StoreID    string               `json:"store_id"`
	Attributes CredentialAttributes `json:"attributes"`
}

type CredentialAttributes struct {
	Kind            string            `json:"kind"`
	Owner           string            `json:"owner"`
	Tier            string            `json:"tier"`
	Admin           bool              `json:"admin"`
	Project         string            `json:"project"`
	ProjectChannels string            `json:"project_channels"`
	Proxied         bool              `json:"proxied"`
	Accounts        []string          `json:"accounts"` // lowercase GitHub logins, sorted
	AppID           string            `json:"app_id"`
	Legacy          map[string]string `json:"legacy"` // type, proxy, proxy-narrowed, default-grant, superseded-by, guidance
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
	// (policy.ProfileContent). While the row's inputs still hash to ConvertedContent, its
	// fingerprint is ConvertedDigest (policy.ProfileFingerprint), so an equivalent conversion ends
	// none of its live grants. Otherwise it is fingerprinted from its own inputs, so a real change
	// still ends the grants decided under what it replaced. The conversion writes the two together.
	//
	// Neither is a credential or derived from one: both are hashes of the profile's own
	// authorization inputs.
	ConvertedDigest  string `json:"converted_digest,omitempty"`
	ConvertedContent string `json:"converted_content,omitempty"`
}

type PolicyRow struct {
	ID          string   `json:"id"`
	Effect      string   `json:"effect"`
	Credentials []string `json:"credentials"`
	Text        string   `json:"text"` // the Cedar text, with no @id annotation
}

type RowKey struct {
	Item string `json:"item"` // credential, profile or policy
	Key  string `json:"key"`
}

// Rows is the policy store's content at one revision, each list sorted by key.
type Rows struct {
	Credentials []CredentialRow `json:"credentials"`
	Profiles    []ProfileRow    `json:"profiles"`
	Policies    []PolicyRow     `json:"policies"`
}

type PolicyChange struct {
	Name    string   `json:"name"` // set for a conversion, empty for a person's change
	Author  string   `json:"author"`
	Via     string   `json:"via"`
	Put     Rows     `json:"put"`
	Removed []RowKey `json:"removed"`
}
