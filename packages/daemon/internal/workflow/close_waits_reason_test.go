package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// The close-waits notice of an issue whose work ended with no merge says that no pull request
// merged and names none; its control, a merged issue's notice, names its merge.
func TestTheCloseWaitsWordsOfAnIssueWithNoMergeSayNoPullRequestMerged(t *testing.T) {
	t.Parallel()
	unmerged := record.Issue{Key: "LEGION-208"}
	if got := closeWaitsReason(unmerged, "", record.CloseWait{}); !strings.Contains(got, "no pull request merged") || strings.Contains(got, "Pull request ") {
		t.Fatalf("the close-waits words of an issue with no merge = %q, want them to say that no pull request merged and name none", got)
	}
	merged := record.Issue{Key: "LEGION-208", Merge: record.Merge{Repo: "acme/widgets", Number: 7}}
	if got := closeWaitsReason(merged, "", record.CloseWait{}); strings.Contains(got, "no pull request merged") || !strings.Contains(got, "acme/widgets#7") {
		t.Fatalf("control: the close-waits words of a merged issue = %q, want them to name acme/widgets#7", got)
	}
}
