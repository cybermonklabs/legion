package cievidence_test

import (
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
	requireLossless(t, cievidence.HeadSubject, "envoy.ci.revisions.")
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
	if got := cievidence.AskKey(cievidence.Head{Owner: "sjawhar", Repo: ".github", SHA: "abc"}); got != "ci.ask.sjawhar.=github.abc" {
		t.Errorf("the key of sjawhar/.github@abc is %q, want ci.ask.sjawhar.=github.abc", got)
	}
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
