package policy

import (
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

func SetNow(c *Current, now func() time.Time) {
	c.mu <- struct{}{}
	defer c.unlock()
	c.now = now
}

// ForgetLegacyTypeTagLines forgets every secret id this process has written LegacyTypeTagMessage
// for, so a test that counts those lines counts its own whatever ran before it in the process.
func ForgetLegacyTypeTagLines() { legacyTypesLogged.Clear() }

func NewSetWithGroups(secrets map[string]Secret, groups record.Directory) *Set {
	set := NewSet(secrets)
	set.groups = groups
	return set
}

func GrantAndType(s *Secret, tags map[string]string, typeOf func() string) (secretType, reason string) {
	return grantAndType(s, tags, typeOf)
}
