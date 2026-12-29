package record

import (
	"fmt"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

type TaskPullDequeued struct {
	Event int64 `json:"event"`
	report.PullRequestDequeued
}

func (TaskPullDequeued) OutboxKind() OutboxKind { return OutboxKindTaskPullDequeued }

func (p TaskPullDequeued) Message(issue string) string {
	return fmt.Sprintf("%s: pull request %s#%d left the merge queue at head %s."+
		" This message does not give the reason for the removal."+
		" Read the pull request and its removals on GitHub. Then act on what you read.", issue, p.Repository, p.Number, p.Head)
}
