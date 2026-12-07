package proxyrules

import (
	"slices"
	"testing"
)

// TestEachConfinedRouteHasItsSpelling holds ConfinedRouteSpellings to the table it reads: one
// route of each kind is spelled as its host, "/" and its path's words, each kind answers one
// spelling for each of its routes, none twice, and a kind that is none of TargetKinds answers none.
func TestEachConfinedRouteHasItsSpelling(t *testing.T) {
	t.Parallel()
	for kind, spelling := range map[string]string{
		TargetGitHubRepository:   "api.github.com/repos/{}/{}",
		TargetAzureResourceGroup: "login.microsoftonline.com/{}/oauth2/v2.0/token",
		TargetGoogleProject:      "bigquery.googleapis.com/bigquery/v2/projects/{}",
		TargetTailscaleDevice:    "api.tailscale.com/api/v2/device/{}/routes",
	} {
		spellings := ConfinedRouteSpellings(kind)
		if !slices.Contains(spellings, spelling) {
			t.Errorf("%s spells its routes %q, with no %q", kind, spellings, spelling)
		}
		if len(spellings) != len(confinedRoutes[kind]) || len(slices.Compact(slices.Sorted(slices.Values(spellings)))) != len(spellings) {
			t.Errorf("%s has %d routes and %d distinct spellings", kind, len(confinedRoutes[kind]), len(slices.Compact(slices.Sorted(slices.Values(spellings)))))
		}
	}
	if spellings := ConfinedRouteSpellings("github"); spellings != nil {
		t.Errorf("a kind that is none spells %q", spellings)
	}
}
