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

// memberWord is the word member for the rights of a token whose request asks for it, and "" where the
// request does not ask or nobody can tell. A person without an answer about them gets a refusal and no
// word: without one, each outage of Dispatch would take the public projects from colleagues.
//
// The word grants nothing by itself: the sign-in compares it with what the list of access leaves of
// Dispatch's answer, and does not compare it at all for a token without a person. So a machine that
// writes with keyHolder's enrolled key has none unless keyHolder is a listed program: the session is
// then a person's, or a person's machine's, and the introspection does not name that person. An actor
// has none because its renewal has no form to ask in, and its context id would change there.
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
