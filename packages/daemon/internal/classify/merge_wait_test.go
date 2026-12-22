package classify

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A reader reads GitHub again for `unknown`, for an answer whose `mergeable` is null whatever the
// merge state beside it, and for a `blocked` answer missing a part of what the round decides it on;
// it stops at every other answer. `dirty` with `mergeable` null is no conflict GitHub computed: a
// deferred technical read at a conflicting head ends only on the conflict a read confirms
// (CoreDeletions gap 9), so the readers read it again rather than leave the head on it.
func TestAReaderReadsAgainOnlyForAnAnswerTheRoundCannotDecideOn(t *testing.T) {
	none := 0
	complete := func(change func(*record.PullRequest)) record.PullRequest {
		pr := record.PullRequest{MergeState: record.MergeStateBlocked, Mergeability: record.MergeabilityMergeable,
			ReviewsRequested: &none, HeadChecks: record.HeadChecksConcluded}
		change(&pr)
		return pr
	}
	for _, tc := range []struct {
		name   string
		answer record.PullRequest
		want   bool
	}{
		{"blocked and whole", complete(func(*record.PullRequest) {}), false},
		{"blocked with a check running", complete(func(pr *record.PullRequest) { pr.HeadChecks = record.HeadChecksRunning }), false},
		{"unknown", complete(func(pr *record.PullRequest) { pr.MergeState = record.MergeStateUnknown }), true},
		{"blocked with mergeable null", complete(func(pr *record.PullRequest) { pr.Mergeability = record.MergeabilityUnknown }), true},
		{"blocked with no rollup", complete(func(pr *record.PullRequest) { pr.HeadChecks = record.HeadChecksUnread }), true},
		{"blocked with no count", complete(func(pr *record.PullRequest) { pr.ReviewsRequested = nil }), true},
		{"behind with no count", complete(func(pr *record.PullRequest) {
			pr.MergeState, pr.ReviewsRequested = record.MergeStateBehind, nil
		}), false},
		{"dirty with mergeable null", complete(func(pr *record.PullRequest) {
			pr.MergeState, pr.Mergeability = record.MergeStateDirty, record.MergeabilityUnknown
		}), true},
		{"behind with mergeable null", complete(func(pr *record.PullRequest) {
			pr.MergeState, pr.Mergeability = record.MergeStateBehind, record.MergeabilityUnknown
		}), true},
		{"clean with mergeable null", complete(func(pr *record.PullRequest) {
			pr.MergeState, pr.Mergeability = record.MergeStateClean, record.MergeabilityUnknown
		}), true},
		{"dirty and CONFLICTING", complete(func(pr *record.PullRequest) {
			pr.MergeState, pr.Mergeability = record.MergeStateDirty, record.MergeabilityConflicting
		}), false},
	} {
		if got := MergeAnswerIncomplete(tc.answer); got != tc.want {
			t.Errorf("%s: MergeAnswerIncomplete = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// A push to no commit (GitHub's zero commit of either length: 40 zeros, or 64 in a SHA-256
// repository) is GitHub's deletion of the branch. It names no code, so it is never on its way
// (CodeOnItsWay), whether the record holds the pull request open or merged, and the path does not
// run through it to a push that makes the branch again. A release before the deletion guard stored
// the deletion as it stored any push. With nothing else on its way, an approval of the head stands
// (ApprovalStands). A real push from the head is on its way in either state, beside a deletion or
// not. A merged record holds one only where its merge did not name the head, and that push can be
// the code that merged. While a push is on its way no approval stands.
func TestAPushToNoCommitIsNeverCodeOnItsWay(t *testing.T) {
	const head = "h2"
	deletion := record.ClassifiedPush{SHA: strings.Repeat("0", 40), Before: head, Sender: "author"}
	sha256Deletion := record.ClassifiedPush{SHA: strings.Repeat("0", 64), Before: head, Sender: "author"}
	madeAgain := record.ClassifiedPush{SHA: "h4", Before: strings.Repeat("0", 40), Sender: "author"}
	push := record.ClassifiedPush{SHA: "h3", Before: head, Sender: "author"}
	for _, tc := range []struct {
		name     string
		state    record.PullRequestState
		pushes   []record.ClassifiedPush
		onItsWay bool
	}{
		{"an open pull request holding the deletion of its branch", record.PullRequestOpen, []record.ClassifiedPush{deletion}, false},
		{"a merged pull request holding the deletion of its branch", record.PullRequestMerged, []record.ClassifiedPush{deletion}, false},
		{"an open pull request holding a SHA-256 repository's deletion of its branch", record.PullRequestOpen, []record.ClassifiedPush{sha256Deletion}, false},
		{"a merged pull request holding a SHA-256 repository's deletion of its branch", record.PullRequestMerged, []record.ClassifiedPush{sha256Deletion}, false},
		{"a merged pull request holding its branch's deletion and the branch made again", record.PullRequestMerged,
			[]record.ClassifiedPush{deletion, madeAgain}, false},
		{"an open pull request holding a push from its head", record.PullRequestOpen, []record.ClassifiedPush{push}, true},
		{"a merged pull request at a head its merge did not name, holding a push from it", record.PullRequestMerged,
			[]record.ClassifiedPush{push}, true},
		{"a merged pull request holding the deletion of its branch and a push from its head", record.PullRequestMerged,
			[]record.ClassifiedPush{deletion, push}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := record.PullRequest{Issue: "LEGION-208", Number: 42, HeadSHA: head, State: tc.state, Pushes: tc.pushes}
			if got := CodeOnItsWay(pr); got != tc.onItsWay {
				t.Fatalf("CodeOnItsWay = %v, want %v", got, tc.onItsWay)
			}
			if got := ApprovalStands(pr, head); got != !tc.onItsWay {
				t.Fatalf("ApprovalStands of the head = %v, want %v", got, !tc.onItsWay)
			}
		})
	}
}
