package daemon

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func openOn(number int, branch, head string) record.PullRequest {
	return record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-1", Repo: "acme/widgets", Number: number, Branch: branch, HeadSHA: head, Failing: []string{}}
}
