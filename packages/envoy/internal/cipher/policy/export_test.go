package policy

import (
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// CandidateLook is how often a held candidate looks at whether it must be prepared again.
const CandidateLook = candidateLook

// SetNow makes now the clock c dates its rereads by and expires them against.
func SetNow(c *Current, now func() time.Time) {
	c.mu <- struct{}{}
	defer c.unlock()
	c.now = now
}

// LoaderOn is loader weighing each secret's wait for its value at now (pendingAt), as the loader
// of a Current weighs it at the Current's clock, for a test that loads outside a Current.
func LoaderOn(loader Loader, now func() time.Time) Loader {
	loader.now = now
	return loader
}

// ForgetLegacyTypeTagLines forgets every secret id this process has written LegacyTypeTagMessage
// for, so a test that counts those lines counts its own whatever ran before it in the process.
func ForgetLegacyTypeTagLines() { legacyTypesLogged.Clear() }

// NewSetWithGroups is NewSet carrying groups as its group reader, as a set Current publishes
// carries the loader's, for a test that decides on a set it built itself.
func NewSetWithGroups(secrets map[string]Secret, groups record.Directory) *Set {
	set := NewSet(secrets)
	set.groups = groups
	return set
}

// GrantAndType is grantAndType, the one reader of a secret's max-grant, default-grant and type
// tags, for a test of the reader itself.
func GrantAndType(s *Secret, tags map[string]string, typeOf func() string) (secretType, reason string) {
	return grantAndType(s, tags, typeOf)
}

// RevisionDigestForTest is the snapshot digest of set by loader, at the descriptor version of the
// revision set was published at, and at an unconverted one's for a set no revision holds.
func RevisionDigestForTest(loader Loader, set *Set) (string, error) {
	unversioned, err := newInputs(loader)
	if err != nil {
		return "", err
	}
	in, err := unversioned.at(CandidateDescriptorVersion(set.Head.DescriptorVersion, set.converted))
	if err != nil {
		return "", err
	}
	plain := *set
	plain.policies = nil
	candidate, _, err := revisionCandidate(in, &plain)
	return candidate.SnapshotDigest, err
}

// SetPublicationConfigurationForTest isolates each immutable-identity preflight without
// bypassing startup's conflict check in production. The fixture models an already-running pod
// with a different immutable image/file; no revision or published snapshot is changed here. The
// pod's descriptor version stays its own, so what differs is what the caller changed.
func SetPublicationConfigurationForTest(c *Current, profiles Profiles, configuration Configuration) error {
	unversioned, err := newInputs(Loader{Profiles: profiles, Configuration: configuration, Store: c.inputs.Load().store})
	if err != nil {
		return err
	}
	c.mu <- struct{}{}
	defer c.unlock()
	in, err := unversioned.at(c.inputs.Load().descriptorVersion)
	if err != nil {
		return err
	}
	c.inputs.Store(in)
	return nil
}

// PolicyChangeCandidateForTest is policyChangeCandidate, the identity a change of the policy
// store alone leaves, for a rig that commits such a change with no Current of its own.
// The broker builds a change's candidate through Current.PolicyChangeCandidate, whose cross-check
// is the only caller of it outside this file.
func PolicyChangeCandidateForTest(head policyrev.Head, cedarDigest string) (policyrev.Candidate, error) {
	return policyChangeCandidate(head, cedarDigest)
}
