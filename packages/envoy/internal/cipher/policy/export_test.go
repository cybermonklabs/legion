package policy

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
)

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

// RevisionDigestForTest exposes the complete raw-metadata identity to input-inventory tests.
func RevisionDigestForTest(loader Loader, set *Set) (string, error) {
	descriptor, digest, err := loader.Configuration.Descriptor()
	if err != nil {
		return "", err
	}
	candidate, err := revisionCandidate(loader, set, descriptor, digest)
	return candidate.SnapshotDigest, err
}

// SetPublicationConfigurationForTest isolates each immutable-identity preflight without
// bypassing startup's conflict check in production. The fixture models an already-running pod
// with a different immutable image/file; no revision or published snapshot is changed here.
func SetPublicationConfigurationForTest(c *Current, profiles Profiles, configuration Configuration) error {
	descriptor, digest, err := configuration.Descriptor()
	if err != nil {
		return err
	}
	c.mu <- struct{}{}
	defer c.unlock()
	c.loader.Profiles, c.loader.Configuration = profiles, configuration
	c.descriptor, c.configurationDigest = descriptor, digest
	return nil
}
