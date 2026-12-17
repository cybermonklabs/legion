package workflow

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// settlementMessage is the message a settlement of pr tells the role holder token. A non-empty
// body reports new observations; otherwise the body is settledChecks' sentence and that nothing
// moved on it. Its fields always record the whole settled head (settledViewOf): the pull request,
// the checked head, each check as name=word in name order, and each commit status as context=state
// in context order. The outbox publishes only the body; the fields retain that head's snapshot
// for readers of the queued row (record.RoleMessage).
func settlementMessage(token string, pr record.PullRequest, body string) record.RoleMessage {
	view := settledViewOf(pr)
	if body == "" {
		body = fmt.Sprintf("Pull request %s: %s. Nothing moved on it: decide whether to re-run the checks, wait for them, or fix the code.", prName(pr.Repo, pr.Number), view.line())
	}
	names := make([]string, 0, len(view.shown))
	for name := range view.shown {
		names = append(names, name)
	}
	slices.Sort(names)
	var checks []string
	for _, name := range names {
		checks = append(checks, name+"="+view.shown[name])
	}
	var contexts []string
	for _, status := range keptStatuses(pr, pr.CheckedHead) {
		contexts = append(contexts, status.Context+"="+string(status.State))
	}
	return record.RoleMessage{Role: token,
		Body:        body,
		PullRequest: pr.Number, Head: pr.CheckedHead, Checks: checks, Statuses: contexts}
}
