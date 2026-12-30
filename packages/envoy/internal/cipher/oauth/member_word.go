package oauth

import (
	"context"
	"errors"
	"net/url"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func (p *Provider) memberWord(ctx context.Context, form url.Values, decided oauthwire.Claims, keyHolder string) (string, error) {
	values, asked := form[oauthwire.FormMember]
	holder, listed := p.exchange.Registry.Policy().Listed(keyHolder)
	switch {
	case !asked:
		return "", nil
	case len(values) != 1 || values[0] != "true":
		return "", oauth2.ErrInvalidRequest.WithHintf("Send %s=true exactly once to ask for the word member of the token's rights.", oauthwire.FormMember)
	case decided.BindingID != "":
		return "", nil
	case keyHolder != "" && (!listed || holder.Person != ""):
		return "", nil
	case decided.Person == "":
		return string(rights.MemberFull), nil
	case p.exchange.Projects == nil:
		return "", nil
	}
	read, cancel := projectaccess.ReadContext(ctx, readLimit(p.exchange.DispatchReadLimit), exchangeReadReserve)
	kind, err := p.exchange.Projects.MemberKind(read, decided.Person)
	cancel()
	var member rights.Member
	if err == nil {
		member, err = projectaccess.ClassifyMember(kind, decided.Person, p.exchange.WorkspaceDomains)
	}
	switch {
	case err == nil:
		return string(member), nil
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		return "", refusedByDispatch(err)
	case errors.Is(err, projectaccess.ErrUnknownMemberKind):
		return "", unknownMemberKind(err)
	default:
		return "", oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked whether the token's person sees every public project; try again.").WithWrap(err).WithDebugError(err)
	}
}
