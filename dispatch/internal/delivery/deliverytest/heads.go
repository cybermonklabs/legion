package deliverytest

import (
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/delivery"
)

// OpenHead is the head of an open pull request that was just read, attributed to issue by its branch,
// or to none where issue is empty.
func OpenHead(repo string, number int, issue string) delivery.PullRequestHead {
	read := time.Now()
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: fmt.Sprintf("%040x", number), HeadRef: "legion/work", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), CheckedAt: &read,
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource, head.AttributionReason = &issue, "branch", "the head branch legion/work"
	}
	return head
}
