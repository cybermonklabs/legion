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

type ProfileRow struct {
	Name         string          `json:"name"`
	Credential   string          `json:"credential"`
	GitHub       json.RawMessage `json:"github"` // encoded policy.GitHubBlock, without importing policy
	Allow        json.RawMessage `json:"allow"`  // null if the profile leaves the kind's rules unchanged
	ProxyKind    string          `json:"proxy_kind"`
	PrivateKind  json.RawMessage `json:"private_kind,omitempty"` // the rules of a kind only this profile has; read through Kind
	Tier         string          `json:"tier,omitempty"`         // empty inherits the credential's tier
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
