package entitlement_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/entitlement"
)

// TestEachKindNamesItself: a verdict's kind prints as its name in a log line or a failure, and a
// kind no constant names prints as its number.
func TestEachKindNamesItself(t *testing.T) {
	t.Parallel()
	for kind, want := range map[entitlement.Kind]string{
		entitlement.Entitled:    "Entitled",
		entitlement.NotEntitled: "NotEntitled",
		entitlement.Unknown:     "Unknown",
		entitlement.Kind(7):     "Kind(7)",
	} {
		if got := kind.String(); got != want {
			t.Errorf("Kind(%d).String() = %q, want %q", int(kind), got, want)
		}
	}
}
