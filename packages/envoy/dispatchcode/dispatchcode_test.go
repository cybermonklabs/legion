package dispatchcode

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func TestKnownNamesEachCodeDispatchDeclares(t *testing.T) {
	t.Parallel()
	codes := apicode.All()
	if len(codes) == 0 {
		t.Fatal("apicode.All() declares no code, so no name below is checked")
	}
	declared := map[string]bool{}
	for _, code := range codes {
		for _, name := range []string{code.Name(), code.V1Name()} {
			if name == "" {
				continue
			}
			declared[name] = true
			if !Known(name) {
				t.Errorf("Known(%q) = false for a code apicode declares", name)
			}
		}
	}
	for _, name := range []string{"", "MADE_UP_REFUSAL_7QX2", "made-up refusal", strings.ToLower(codes[0].Name()) + "_made_up"} {
		if declared[name] {
			t.Fatalf("the made-up name %q is a declared code; choose another", name)
		}
		if Known(name) {
			t.Errorf("Known(%q) = true for a name apicode does not declare", name)
		}
	}
}
