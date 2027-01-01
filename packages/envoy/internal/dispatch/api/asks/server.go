package asks

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func ActSessionOf(ctx context.Context, q core.Queryer, actor model.Actor, supplied *model.Actor) (model.Actor, error) {
	acting, _, err := apiform.ActingSession(apiform.WithLoneCRs(ctx, func(string) {}), actor, supplied, core.MayNameSessionIn(q))
	return acting, err
}

// RefuseUnchangedActSession is the refusal of apiform.UnchangedActingSession for a check, which reads
// through q.
func RefuseUnchangedActSession(ctx context.Context, q core.Queryer, actor model.Actor, supplied *model.Actor) error {
	_, err := apiform.UnchangedActingSession(ctx, actor, supplied, core.MayNameSessionIn(q))
	return err
}
