package cievidence_test

import (
	"go/types"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
)

// gitHubNames are GitHub owners, repository names and SHAs that the spelling must keep apart:
// names with a dot first, last, twice in a row or alone, and the names a dot would collide with
// were it written '_' or dropped.
var gitHubNames = struct{ owners, repos, shas []string }{
	owners: []string{"cybermonklabs", "sjawhar", "a-b", "A1"},
	repos:  []string{"legion", "foo.bar", "foo_bar", "foobar", "foo-bar", ".github", "trailing.", "a..b", "a.b.", ".", "...", "x"},
	shas:   []string{testHead.SHA, strings.Repeat("0", 40)},
}

// natsKey is what a JetStream KV key may hold, and how it may not begin or end.
var natsKey = regexp.MustCompile(`^[-/_=a-zA-Z0-9]+(\.[-/_=a-zA-Z0-9]+)*$`)

// TestASegmentIsLosslessForEachGitHubName holds Segment, the spelling of one part of a key or a
// subject, to one valid KV token for each GitHub owner, repository name and SHA, read back whole,
// so two names never share a spelling: a dot of a name is written '=', where GitHub's own subjects
// write it '_' and would make foo.bar and foo_bar one token. It holds the spelling to the one the
// CI store's keys have always had, so no key the store holds moves.
func TestASegmentIsLosslessForEachGitHubName(t *testing.T) {
	spelledBy := map[string]string{}
	for _, name := range slices.Concat(gitHubNames.owners, gitHubNames.repos, gitHubNames.shas) {
		spelled := cievidence.Segment(name)
		if earlier, ok := spelledBy[spelled]; ok && earlier != name {
			t.Errorf("%q and %q are both spelled %q", earlier, name, spelled)
		}
		spelledBy[spelled] = name
		if strings.Contains(spelled, ".") || !natsKey.MatchString(spelled) || strings.ReplaceAll(spelled, "=", ".") != name {
			t.Errorf("%q is spelled %q, which is not one KV token that reads back as %q", name, spelled, name)
		}
	}
	for segment, want := range map[string]string{
		"legion": "legion", "foo.bar": "foo=bar", ".github": "=github", "a..b": "a==b", "trailing.": "trailing=",
		"a*b": "a_b", "a>b": "a_b", "a b": "a_b", "a/b": "a_b",
	} {
		if got := cievidence.Segment(segment); got != want {
			t.Errorf("Segment(%q) = %q, want %q, the CI store's spelling", segment, got, want)
		}
	}
}

// TestTheNamesAreTheSpecs holds the store's name to its value, and internal/bus's name of the
// store to taking its value from the contract's.
func TestTheNamesAreTheSpecs(t *testing.T) {
	for _, tc := range []struct{ got, want string }{
		{cievidence.BucketName, "envoy_ci_state"},
		{cievidence.EvidenceBucketName, "envoy_ci_evidence"},
		{cievidence.RevisionsStream, "ENVOY_CI_REVISIONS"},
		{cievidence.RevisionsSubjectPrefix, "envoy.ci.revisions."},
		{cievidence.RevisionsSubjects, "envoy.ci.revisions.>"},
		{cievidence.DispatchDurable, "dispatch-ci-revisions"},
		{cievidence.HeadSubject(testHead), "envoy.ci.revisions.cybermonklabs.legion." + testHead.SHA},
		{cievidence.AskKey(testHead), "ci.ask.cybermonklabs.legion." + testHead.SHA},
	} {
		if tc.got != tc.want {
			t.Errorf("contract name %q, want %q", tc.got, tc.want)
		}
	}

	value := constValue(parseFile(t, filepath.Join(moduleRoot, "internal/bus/stream.go")), "CIStateBucket")
	if !isSelector(value, "cievidence", "BucketName") {
		t.Errorf("bus.CIStateBucket is %s, want cievidence.BucketName: the contract is the one source of the store's name", types.ExprString(value))
	}
}
