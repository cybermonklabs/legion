package oauth

import (
	"context"
	"net/url"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func (p *Provider) memberWord(ctx context.Context, form url.Values, decided oauthwire.Claims, keyHolder string) (string, error) {
	values, asked := form[oauthwire.FormMember]
	_, listed := p.exchange.Registry.Policy().Listed(keyHolder)
	switch {
	case !asked:
		return "", nil
	case len(values) != 1 || values[0] != "true":
		return "", oauth2.ErrInvalidRequest.WithHintf("Send %s=true exactly once to ask for the word member of the token's rights.", oauthwire.FormMember)
	case decided.BindingID != "":
		return "", nil
	case decided.HeldFor != "" || keyHolder != "" && !listed:
		return "", nil
	case decided.Person == "":
		return string(rights.MemberFull), nil
	case p.exchange.Member == nil:
		return "", nil
	}
	read, cancel := projectaccess.ReadContext(ctx, readLimit(p.exchange.DispatchReadLimit), exchangeReadReserve)
	member, err := p.exchange.Member(read, decided.Person)
	cancel()
	if err != nil {
		return "", kindRefusal(oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked whether the token's person sees every public project; try again."), err)
	}
	return string(member), nil
}
