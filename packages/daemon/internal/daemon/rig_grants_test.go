package daemon

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testenvoy"
)

const (
	rigGrantsSourceEnv   = "LIVE_RIG_GRANTS"
	rigGrantsRevisionEnv = "LEGION_E2E_RIG_GRANTS_REVISION"
)

var rigGrantsFullRevision = regexp.MustCompile(`^[0-9a-f]{40}$`)

// rigGrantsWant names the revision the rig's grants must have been rendered at, and what that revision is:
// the release production renders its users with, unless LIVE_RIG_GRANTS=checkout. Then
// scripts/e2e/lib/live-rig.sh rendered the checkout's own grants, for a candidate whose Dispatch needs
// rights no released envoy-infra grants yet, and named their revision in LEGION_E2E_RIG_GRANTS_REVISION.
// readRigGrants holds the rig's grants to it.
func rigGrantsWant(getenv func(string) string) (revision, release string, err error) {
	switch source := getenv(rigGrantsSourceEnv); source {
	case "", "pinned":
		return testenvoy.PinnedGrantsRevision, testenvoy.PinnedGrantsRelease, nil
	case "checkout":
		revision = getenv(rigGrantsRevisionEnv)
		if !rigGrantsFullRevision.MatchString(revision) {
			return "", "", fmt.Errorf("%s=checkout names no full grants revision in %s (%q)", rigGrantsSourceEnv, rigGrantsRevisionEnv, revision)
		}
		return revision, "the checkout's own grants", nil
	default:
		return "", "", fmt.Errorf("%s is %q, not pinned or checkout", rigGrantsSourceEnv, source)
	}
}

func TestRigGrantsWantReadsLiveRigGrants(t *testing.T) {
	checkout := strings.Repeat("c0ffee", 6) + "c0ff"
	for _, tc := range []struct {
		name, source, revision string
		want, release, err     string
	}{
		{name: "unset", want: testenvoy.PinnedGrantsRevision, release: testenvoy.PinnedGrantsRelease},
		{name: "pinned", source: "pinned", revision: checkout, want: testenvoy.PinnedGrantsRevision, release: testenvoy.PinnedGrantsRelease},
		{name: "checkout", source: "checkout", revision: checkout, want: checkout, release: "the checkout's own grants"},
		{name: "checkout without a revision", source: "checkout", err: `LIVE_RIG_GRANTS=checkout names no full grants revision in LEGION_E2E_RIG_GRANTS_REVISION ("")`},
		{name: "checkout with a short revision", source: "checkout", revision: "c0ffee", err: `LIVE_RIG_GRANTS=checkout names no full grants revision in LEGION_E2E_RIG_GRANTS_REVISION ("c0ffee")`},
		{name: "another source", source: "release", revision: checkout, err: `LIVE_RIG_GRANTS is "release", not pinned or checkout`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{rigGrantsSourceEnv: tc.source, rigGrantsRevisionEnv: tc.revision}
			revision, release, err := rigGrantsWant(func(name string) string { return env[name] })
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("rigGrantsWant = %q, %q, %v; want the error %q", revision, release, err, tc.err)
				}
				return
			}
			if err != nil || revision != tc.want || release != tc.release {
				t.Fatalf("rigGrantsWant = %q, %q, %v; want %q, %q", revision, release, err, tc.want, tc.release)
			}
		})
	}
}
