package policy

import (
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/store"
)

// HeadIdentity is the nine-member identity_version 1 object. Bigints are exact decimal strings;
// the validation members are both null without an observation matching this revision. This is
// the object logged on adoption and printed by policy-head, not a digest recomputed by its reader.
type HeadIdentity struct {
	IdentityVersion     int     `json:"identity_version"`
	Revision            string  `json:"revision"`
	SnapshotDigest      string  `json:"snapshot_digest"`
	ProfileGeneration   string  `json:"profile_generation"`
	ProfileFileDigest   string  `json:"profile_file_digest"`
	ConfigurationDigest string  `json:"configuration_digest"`
	DescriptorVersion   int     `json:"descriptor_version"`
	ValidatedRevision   *string `json:"validated_revision"`
	ValidatedAt         *string `json:"validated_at"`
}

// NewHeadIdentity copies the stored identity, freezing the validation pair at this read. A later
// validation of the same revision must not rewrite an adoption line.
func NewHeadIdentity(head store.PolicyHead) HeadIdentity {
	identity := HeadIdentity{IdentityVersion: 1, Revision: head.RevisionString(), SnapshotDigest: head.SnapshotDigest,
		ProfileGeneration: strconv.FormatInt(head.ProfileGeneration, 10), ProfileFileDigest: head.ProfileFileDigest,
		ConfigurationDigest: head.ConfigurationDigest, DescriptorVersion: head.DescriptorVersion}
	if head.Revision != 0 && head.ValidatedRevision == head.Revision && !head.ValidatedAt.IsZero() {
		revision, at := head.RevisionString(), head.ValidatedAt.UTC().Format(time.RFC3339Nano)
		identity.ValidatedRevision, identity.ValidatedAt = &revision, &at
	}
	return identity
}

// Canonical is the shared RFC 8785 serialization, with exactly this type's nine members.
func (identity HeadIdentity) Canonical() ([]byte, error) { return CanonicalJSON(identity) }
