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
	// OneLiveTokenTags is the one-live-token tag of each stored secret the snapshot lists, by the
	// name the policy serves it under, nil for one that carries none. The commit records which of
	// them changed, which ends the grants decided before the change.
	OneLiveTokenTags map[string]*string
}
