package issues

import (
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/httpanswer"
)

const (
	IssueReadAtCutReadBound = issueReadAtCutStatementTimeout + httpanswer.OwnBoundMargin
	priorityReadBound       = priorityReadStatementTimeout + httpanswer.OwnBoundMargin

	IssueReadReadBound     = 90 * time.Second
	IssueTimelineReadBound = 20 * time.Second
)

func (s *Server) IssueStreamReadBound() time.Duration {
	return s.IssueStreamBound() + IssueListRollbackBound + httpanswer.OwnBoundMargin
}
