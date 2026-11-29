package policy

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// SetNow makes now the clock c dates its rereads by and expires them against.
func SetNow(c *Current, now func() time.Time) {
	c.mu <- struct{}{}
	defer c.unlock()
	c.now = now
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

// RefuseDuplicatesForTest turns the loader's refusal of a name more than one secret holds
// (ReasonNameDuplicated) on or off for the rest of t, so a test can show what the refusal
// prevents: with it off, the loader serves one of the two, which is the fault it exists to stop.
func RefuseDuplicatesForTest(t *testing.T, on bool) {
	was := refuseDuplicates
	refuseDuplicates = on
	t.Cleanup(func() { refuseDuplicates = was })
}
