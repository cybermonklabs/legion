package going

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/issuekit"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
)

var issueRowLiveColumns = issuekit.IssueRowColumns("i.parent_key", refs.IssuePriorityColumns, false)
