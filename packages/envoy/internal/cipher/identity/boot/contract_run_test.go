package boot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
)

// TestEachKindIsRegisteredOnceInRankOrder: the kinds of a build are in rank order, each once, so
// a reader of subjects asks them in one order whatever the build.
func TestEachKindIsRegisteredOnceInRankOrder(t *testing.T) {
	kinds := boot.Kinds()
	seen := map[string]bool{}
	for _, kind := range kinds {
		if seen[string(kind)] {
			t.Errorf("boot.Kinds() = %v names %s twice", kinds, kind)
		}
		seen[string(kind)] = true
	}
	order := map[string]int{"kubernetes": 0, "google": 1, "github": 2}
	for i := 1; i < len(kinds); i++ {
		if order[string(kinds[i-1])] > order[string(kinds[i])] {
			t.Errorf("boot.Kinds() = %v, want rank order kubernetes, google, github", kinds)
		}
	}
}
