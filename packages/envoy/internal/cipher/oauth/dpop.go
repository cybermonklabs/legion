package oauth

import (
	"context"
	"net/http"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/handler/rfc9449"
)

type exchangeProofContextKey struct{}

type exchangeProofResult struct {
	request      *http.Request
	method       string
	target       string
	raw          string
	requireNonce bool
	proof        *oauth2.DPoPProof
	err          error
}

type exchangeProofStrategy struct {
	*rfc9449.DefaultStrategy
}

func (s *exchangeProofStrategy) ValidateDPoPProof(ctx context.Context, method, target, raw string, requireNonce bool) (*oauth2.DPoPProof, error) {
	result, _ := ctx.Value(exchangeProofContextKey{}).(*exchangeProofResult)
	request, _ := ctx.Value(oauth2.RequestContextKey).(*http.Request)
	if result != nil && result.request == request && result.method == method && result.target == target && result.raw == raw && result.requireNonce == requireNonce {
		return result.proof, result.err
	}
	return s.DefaultStrategy.ValidateDPoPProof(ctx, method, target, raw, requireNonce)
}

func (p *Provider) exchangeProofContext(r *http.Request) context.Context {
	proofs := r.Header.Values("DPoP")
	if len(proofs) != 1 || proofs[0] == "" {
		return r.Context()
	}
	result := &exchangeProofResult{
		request: r, method: r.Method, target: oauth2.RequestURL(r), raw: proofs[0], requireNonce: p.holderNonce,
	}
	result.proof, result.err = p.holderProofs.ValidateDPoPProof(r.Context(), result.method, result.target, result.raw, result.requireNonce)
	return context.WithValue(r.Context(), exchangeProofContextKey{}, result)
}
