package going

import (
	"context"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
)

func WithClaimHolders[T any](
	ctx context.Context,
	s *core.Server,
	write func(context.Context, map[string]PlanHolder) (T, error),
	contended error,
) (T, error) {
	holders := make(map[string]PlanHolder)
	for attempt := range 3 {
		result, err := write(ctx, holders)
		var pending PlanClaimsUnjudged
		if !errors.As(err, &pending) {
			return result, err
		}
		if attempt == 2 {
			break
		}
		for _, claim := range pending.Claims {
			live, err := issuekit.Of(s).FetchHolderLiveness(ctx, s.Database(), claim.holder, claim.viewer)
			holders[claim.issue] = PlanHolder{judged: issuekit.Judgement{Holder: &claim.holder, Live: live}, err: err}
			if err != nil {
				break
			}
		}
	}
	var zero T
	return zero, contended
}
