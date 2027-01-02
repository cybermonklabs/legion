package going

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
)

// WithClaimHolders runs write until it has what it reads from outside its transaction, the holders of claims and the previews of
// documents: it gets them between two tries, while no transaction is open. After three tries the answer is contended.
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
		for _, render := range pending.previews {
			render(ctx)
		}
	}
	var zero T
	return zero, contended
}
