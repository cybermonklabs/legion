package issuekit

import (
	"errors"
)

var ErrIssueStatePlanMoved = errors.New("the atomic issue-state plan needs different locks")
