package going

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

var issueRowLiveColumns = issuekit.IssueRowColumns("i.parent_key", refs.IssuePriorityColumns, false)
