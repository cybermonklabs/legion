package cievidence_test

import (
	"go/types"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cievidence"
)

// gitHubNames are GitHub owners, repository names and SHAs that the spellings must keep apart:
// names with a dot first, last, twice in a row or alone, and the names a dot would collide with
// were it written '_' or dropped.
var gitHubNames = struct{ owners, repos, shas []string }{
	owners: []string{"cybermonklabs", "sjawhar", "a-b", "A1"},
	repos:  []string{"legion", "foo.bar", "foo_bar", "foobar", "foo-bar", ".github", "trailing.", "a..b", "a.b.", ".", "...", "x"},
	shas:   []string{testHead.SHA, strings.Repeat("0", 40)},
}

// requireLossless holds spell, each head's key or subject, to prefix and tokens of the head's own
// parts: each part one token, read back by the dot spelled '=', and no two heads one spelling.
func requireLossless(t *testing.T, spell func(cievidence.Head) string, prefix string) {
	t.Helper()
	spelledBy := map[string]cievidence.Head{}
	for _, owner := range gitHubNames.owners {
		for _, repo := range gitHubNames.repos {
			for _, sha := range gitHubNames.shas {
				head := cievidence.Head{Owner: owner, Repo: repo, SHA: sha}
				spelled := spell(head)
				if earlier, ok := spelledBy[spelled]; ok {
					t.Errorf("%s and %s are both spelled %q", earlier, head, spelled)
				}
				spelledBy[spelled] = head
				rest, ok := strings.CutPrefix(spelled, prefix)
				tokens := strings.Split(rest, ".")
				if !ok || len(tokens) != 3 {
					t.Errorf("%s is spelled %q, want %s and three tokens", head, spelled, prefix)
					continue
				}
				for i, part := range []string{owner, repo, sha} {
					if tokens[i] == "" || strings.ReplaceAll(tokens[i], "=", ".") != part {
						t.Errorf("%s is spelled %q, whose token %q does not read back as %q", head, spelled, tokens[i], part)
					}
				}
			}
		}
	}
}

// TestAHeadsSubjectIsLosslessForEachGitHubName holds each head's subject on the revisions stream
// to one token for each of its owner, repository and SHA, read back whole, so two heads never
// share a subject: a dot of a name is written '=', where GitHub's own subjects write it '_' and
// would make foo.bar and foo_bar one subject.
func TestAHeadsSubjectIsLosslessForEachGitHubName(t *testing.T) {
	requireLossless(t, cievidence.HeadSubject, cievidence.RevisionsSubjectPrefix)
	if got := cievidence.HeadSubject(cievidence.Head{Owner: "sjawhar", Repo: ".github", SHA: "abc"}); got != "envoy.ci.revisions.sjawhar.=github.abc" {
		t.Errorf("the subject of sjawhar/.github@abc is %q, want envoy.ci.revisions.sjawhar.=github.abc", got)
	}
}

// natsKey is what a JetStream KV key may hold, and how it may not begin or end.
var natsKey = regexp.MustCompile(`^[-/_=a-zA-Z0-9]+(\.[-/_=a-zA-Z0-9]+)*$`)

// TestAnAskKeyIsLosslessForEachGitHubName holds each head's read request key to the same
// spelling, a valid KV key apart from every key of a pull request's record, and the segment
// spelling to the one the CI store's keys have always had, so no key the store holds moves.
func TestAnAskKeyIsLosslessForEachGitHubName(t *testing.T) {
	requireLossless(t, cievidence.AskKey, "ci.ask.")
	for _, owner := range gitHubNames.owners {
		for _, repo := range gitHubNames.repos {
			key := cievidence.AskKey(cievidence.Head{Owner: owner, Repo: repo, SHA: testHead.SHA})
			if !natsKey.MatchString(key) {
				t.Errorf("%q is no valid KV key", key)
			}
			if tokens := strings.Count(key, ".") + 1; tokens != 5 {
				t.Errorf("%q has %d tokens, want 5: a pull request's record has 4 (cistore.Key)", key, tokens)
			}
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

// TestTheNamesAreTheSpecs holds each name the contract gives to its value: the store, the stream,
// its subjects, a head's subject, a read request's key and Dispatch's durable; and internal/bus's
// name of the store to taking its value from the contract's.
func TestTheNamesAreTheSpecs(t *testing.T) {
	for _, tc := range []struct{ name, got, want string }{
		{"the store", cievidence.BucketName, "envoy_ci_state"},
		{"the stream", cievidence.RevisionsStream, "ENVOY_CI_REVISIONS"},
		{"the subjects' prefix", cievidence.RevisionsSubjectPrefix, "envoy.ci.revisions."},
		{"the stream's subjects", cievidence.RevisionsSubjects, "envoy.ci.revisions.>"},
		{"a head's subject", cievidence.HeadSubject(testHead), "envoy.ci.revisions.cybermonklabs.legion." + testHead.SHA},
		{"a read request's key", cievidence.AskKey(testHead), "ci.ask.cybermonklabs.legion." + testHead.SHA},
		{"Dispatch's durable", cievidence.DispatchDurable, "dispatch-ci-revisions"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s is %q, want %q", tc.name, tc.got, tc.want)
		}
	}

	value := constValue(parseFile(t, filepath.Join(moduleRoot, "internal/bus/stream.go")), "CIStateBucket")
	if !isSelector(value, "cievidence", "BucketName") {
		t.Errorf("bus.CIStateBucket is %s, want cievidence.BucketName: the contract is the one source of the store's name", types.ExprString(value))
	}
}
