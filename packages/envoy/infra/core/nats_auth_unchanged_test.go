package core_test

import (
	"strings"
	"testing"
)

// hubHeader is the header the hub-shaped goldens were rendered with.
var hubHeader = []string{"Rendered by envoy-infra from hub-shaped placeholder inputs.", "Public keys only."}

// requireSameText fails the test unless got is want byte for byte, naming the first line that
// differs (1-based) with both texts' line there, so a failure says where the rendering moved.
func requireSameText(t *testing.T, want, got string) {
	t.Helper()
	if got == want {
		return
	}
	wantLines, gotLines := strings.SplitAfter(want, "\n"), strings.SplitAfter(got, "\n")
	for i := range max(len(wantLines), len(gotLines)) {
		var w, g string
		if i < len(wantLines) {
			w = wantLines[i]
		}
		if i < len(gotLines) {
			g = gotLines[i]
		}
		if w != g {
			t.Fatalf("the rendered text differs from the golden first at line %d:\n  golden:   %q\n  rendered: %q", i+1, w, g)
		}
	}
}

// TestAuthorizationWithNoPrivateProjectRendersAsBefore (c-hub-config-unchanged, R9): an
// authorization with no callout and no private projects renders exactly the text the writer at
// this change's merge base (cybermonklabs/legion 545b211633) rendered for the same users,
// authorization-before.golden, which was written once by running that commit's Render on
// hubShaped() and is never regenerated.
//
// Negative control: make render write the callout block whatever Callout holds (drop its
// `a.Callout != nil` guard, rendering an empty AuthCallout when it is nil). This test then fails at
// line 14, the rendered `  auth_callout {` where the golden closes the authorization block with `}`.
func TestAuthorizationWithNoPrivateProjectRendersAsBefore(t *testing.T) {
	t.Parallel()
	text, err := hubShaped().Render(hubHeader)
	if err != nil {
		t.Fatalf("render: %v", err)
	}
	requireSameText(t, golden(t, "authorization-before.golden"), text)
}
