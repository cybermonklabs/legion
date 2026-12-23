// Package policyrev holds the committed policy revision's types: the head and its identity, the
// candidate a complete load commits, the five audited fields of each served name, and the
// refusals of a commit. internal/cipher/store reads and commits them on Postgres, and
// internal/cipher/policy builds and adopts them through the narrow interface it declares
// (policy.Revisions).
//
// It is a leaf on purpose: the standard library and nothing else. The agent-secrets client
// (cmd/cipher) links internal/cipher/policy, and a database import here would carry the
// broker's store, pgx and OAuth packages into a binary that has no reason to hold them.
package policyrev

import (
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

var (
	// ErrHeadMoved is a refused publication, not a metadata-store failure: the head moved while
	// the load was running. No candidate state or validation stamp was committed.
	ErrHeadMoved = errors.New("the policy head moved while the load was running")
	// ErrConfiguration is a candidate of a lower profile generation than the head's, or of the
	// head's generation with another profile-file or configuration digest.
	ErrConfiguration = errors.New("the policy generation or configuration conflicts with the committed head")
	// ErrIncomplete is a partial reread's candidate that would activate a higher profile
	// generation, or the first revision, which only a complete full load may.
	ErrIncomplete = errors.New("only a complete full policy load can activate a higher profile generation")
	// ErrActivationWaiting is a complete load's candidate of a higher profile generation than the
	// head's whose commit waits: an address callers reach, of those the store records, has no live
	// process of the candidate's generation, profile file and configuration that can serve, and a
	// head of that generation would leave every process still serving there able to decide
	// nothing. Nothing was committed.
	ErrActivationWaiting = errors.New("the activation of a higher profile generation waits for a process of it at every serving address")
)

// Head is the stored identity and snapshot, not a reconstruction using this binary's
// defaults. Revision zero means that no head exists. The validation pair may describe an earlier
// revision after a partial reread; it is usable only when ValidatedRevision equals Revision.
// A head read never refreshes that observation.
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

// RevisionString is the exact base-10 revision used in JSON audit fields.
func (h Head) RevisionString() string { return strconv.FormatInt(h.Revision, 10) }

// Admits reports whether a process of profile generation, profile-file digest file and
// configuration digest configuration can reach h: h is of a lower generation, which that
// process's complete load activates, or of that process's own generation, file and
// configuration. A head of a higher generation, or of the same generation with another file or
// configuration digest, is one no load of that process's immutable profile file and
// configuration reaches (ErrConfiguration). It reads no revision: an empty head's zero
// generation and empty digests are compared as any other's.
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

// Candidate is one complete configured observation. Base is the head read before listing
// for a full load, or the published revision on which a partial reread was built. Started belongs
// only to Full: the instant immediately before that load began listing, never its completion.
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

type ProfileRow struct {
	Name         string          `json:"name"`
	Credential   string          `json:"credential"`
	GitHub       json.RawMessage `json:"github"` // encoded policy.GitHubBlock, without importing policy
	Allow        json.RawMessage `json:"allow"`  // null if the profile leaves the kind's rules unchanged
	ProxyKind    string          `json:"proxy_kind"`
	BindingAppID string          `json:"binding_app_id,omitempty"`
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
