package issues

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/httpanswer"
)

const (
	IssueReadAtCutReadBound = issueReadAtCutStatementTimeout + httpanswer.OwnBoundMargin
	priorityReadBound       = priorityReadStatementTimeout + httpanswer.OwnBoundMargin

	issueReadReadBound         = 90 * time.Second
	issueListingAtCutReadBound = 77 * time.Second

	checkResultsReadBound = 208 * time.Second
)

func (s *Server) IssueStreamReadBound() time.Duration {
	return s.IssueStreamBound() + IssueListRollbackBound + httpanswer.OwnBoundMargin
}
