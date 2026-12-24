package oauth

import (
	"context"
	"net/http"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/handler/rfc9449"
)

type exchangeProofContextKey struct{}

type exchangeProof struct {
	request      *http.Request
	method       string
	target       string
	raw          string
	requireNonce bool
	proof        *oauth2.DPoPProof
	err          error
	replay       deferredReplay
}

// deferredReplay lets the library's strategy judge a proof when the request arrives while holding
// its replay write back for the binding phase, which runs only once a grant handler has accepted
// the request: a request the grant refuses writes no replay record.
type deferredReplay struct {
	rfc9449.Storage
	write func(context.Context) (used bool, err error)
}

func (d *deferredReplay) CheckAndSetDPoPProofUsed(_ context.Context, jti, jkt, nonce, htm, htu string, expires time.Time) (bool, error) {
	d.write = func(ctx context.Context) (bool, error) {
		return d.Storage.CheckAndSetDPoPProofUsed(ctx, jti, jkt, nonce, htm, htu, expires)
	}
	return false, nil
}

type exchangeProofStrategy struct {
	*rfc9449.DefaultStrategy
}

func (s *exchangeProofStrategy) ValidateDPoPProof(ctx context.Context, method, target, raw string, requireNonce bool) (*oauth2.DPoPProof, error) {
	checked, _ := ctx.Value(exchangeProofContextKey{}).(*exchangeProof)
	request, _ := ctx.Value(oauth2.RequestContextKey).(*http.Request)
	if checked == nil || checked.request != request || checked.method != method || checked.target != target || checked.raw != raw || checked.requireNonce != requireNonce {
		return s.DefaultStrategy.ValidateDPoPProof(ctx, method, target, raw, requireNonce)
	}
	if checked.err != nil {
		return nil, checked.err
	}
	// The answers rfc9449.DefaultStrategy.ValidateDPoPProof gives a replay write that failed and a
	// proof already used.
	used, err := checked.replay.write(ctx)
	if err != nil {
		return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if used {
		return nil, oauth2.ErrInvalidDPoPProof.WithHint("The DPoP proof has already been used.")
	}
	return checked.proof, nil
}

// checkExchangeProof judges a token exchange's DPoP proof as the library's strategy does, against
// the time the request arrived rather than the time the grant's issuer key reads end.
func (p *Provider) checkExchangeProof(ctx context.Context, r *http.Request) context.Context {
	proofs := r.Header.Values("DPoP")
	if len(proofs) != 1 || proofs[0] == "" {
		return ctx
	}
	checked := &exchangeProof{
		request: r, method: r.Method, target: oauth2.RequestURL(r), raw: proofs[0], requireNonce: p.holderNonce,
		replay: deferredReplay{Storage: p.holderProofs.Store},
	}
	atArrival := rfc9449.NewDefaultStrategy(p.holderProofs.Config, &checked.replay)
	checked.proof, checked.err = atArrival.ValidateDPoPProof(ctx, checked.method, checked.target, checked.raw, checked.requireNonce)
	return context.WithValue(ctx, exchangeProofContextKey{}, checked)
}
