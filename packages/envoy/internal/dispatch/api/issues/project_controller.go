package issues

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func readProjectP0ControllerMatch(ctx context.Context, q core.Queryer, project, session string) (bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	return core.QueryProjectControllerMatch(ctx, q, core.ControllerP0SessionSelect, project, session)
}
