package issuekit

import (
	"context"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func lockProjectStatusControllerMatch(ctx context.Context, q core.Queryer, writer core.IssueWriter, project string) (bool, error) {
	return core.ProjectControllerMatches(ctx, q, writer, project, core.ControllerStatusSessionSelect+` for share`)
}
