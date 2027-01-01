package issuekit

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var IssuePriorityFields = fmt.Sprintf("priority, the issue's own, null where it sets none; resolved_priority, the priority it works at: its own, else that of the nearest issue above it on its parent chain that has one, in any project and within %d links, else null; and priority_from, the key of the issue resolved_priority comes from, null where it is the issue's own or there is none. resolved_priority and priority_from are always present, null included", core.ParentDepthCap)
