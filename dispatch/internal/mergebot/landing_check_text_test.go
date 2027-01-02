package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/mergebot"
)

const causeMarker = "CAUSE-MARKER-dial tcp 10.0.0.7:5432"

type notSentWithCause struct{ *landingGitHub }

func (g notSentWithCause) MergeStack(_ context.Context, _ string, top int, head, _ string, _ bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("merge-async #%d %s", top, head)
	return "", &mergebot.MergeNotSent{Reason: causeMarker}
}

// TestALandingFailurePostsTheFactAndLogsItsCause plants a cause that holds a marker in each failure
// whose error reached the merge-bot check run. The check runs of the pull requests are public: each
// names the member and the fact, and the cause is in the server log alone.
func TestALandingFailurePostsTheFactAndLogsItsCause(t *testing.T) {
	for _, row := range []struct {
		name, fact string
		start      func(t *testing.T) (*stagingRig, *landingGitHub)
	}{
		{"a member's issue facts are unreadable", "member #2 issue facts are unreadable", func(t *testing.T) (*stagingRig, *landingGitHub) {
			r, g, _ := newIssueLandingRig(t, 3)
			var firstMerged atomic.Bool
			r.b.Results = func(_ context.Context, _, _, _, _ string, number int) (mergebot.IssueResults, error) {
				if number == 2 && firstMerged.Load() {
					return mergebot.IssueResults{}, errors.New(causeMarker)
				}
				return acceptedIssueResults(), nil
			}
			g.onMerge = func() { firstMerged.Store(true) }
			return r, g
		}},
		{"a stack merge call did not reach GitHub", "the merge call of #3 did not reach GitHub", func(t *testing.T) (*stagingRig, *landingGitHub) {
			r, g := newLandingRig(t, 2, 3)
			r.b.Writes = notSentWithCause{g}
			return r, g
		}},
		{"a stack merge has no recorded request", "the stack merge of #3 has no recorded request", func(t *testing.T) (*stagingRig, *landingGitHub) {
			r, g := newLandingRig(t, 2, 3)
			r.b.Writes = stackOutcomeUnknown{g}
			holdNewStagings(r)
			return r, g
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g := row.start(t)
			var posted []githubapp.CheckRunPost
			g.onPost = func(post githubapp.CheckRunPost) { posted = append(posted, post) }
			r.landSteps(t, g, 2)
			g.mu.Lock()
			posts := slices.Clone(posted)
			g.mu.Unlock()
			named := false
			for _, post := range posts {
				if strings.Contains(post.Title+post.Summary, causeMarker) {
					t.Fatalf("the merge-bot check run on %s shows the cause: %q / %q", post.HeadSHA, post.Title, post.Summary)
				}
				named = named || post.Conclusion == "failure" && strings.Contains(post.Title, row.fact)
			}
			if !named || landed(t, r) || landingFailure(t, r) == "" {
				t.Fatalf("no merge-bot failure names %q: posts=%+v staging=%+v calls=%v", row.fact, posts, r.first(t), g.calls)
			}
			if !strings.Contains(r.logs.String(), causeMarker) {
				t.Fatalf("the server log lacks the cause of %q; logs=%s", row.fact, r.logs.String())
			}
		})
	}
}

type stackOutcomeUnknown struct{ *landingGitHub }

func (g stackOutcomeUnknown) MergeStack(_ context.Context, _ string, top int, head, _ string, _ bool) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.record("merge-async #%d %s", top, head)
	return "", errors.New(causeMarker)
}
