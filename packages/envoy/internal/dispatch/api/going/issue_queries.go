package going

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

var issueRowLiveColumns = issuekit.IssueRowColumns("i.parent_key", refs.IssuePriorityColumns, false)
