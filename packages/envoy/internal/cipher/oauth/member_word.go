package oauth

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/url"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/login/people/rights"
)

func (p *Provider) memberWord(ctx context.Context, form url.Values, decided oauthwire.Claims, keyHolder string) (string, error) {
	values, asked := form[oauthwire.FormMember]
	person := cmp.Or(decided.Person, decided.HeldFor)
	switch {
	case !asked:
		return "", nil
	case len(values) != 1 || values[0] != "true":
		return "", oauth2.ErrInvalidRequest.WithHintf("Send %s=true exactly once to ask for the word member of the token's rights.", oauthwire.FormMember)
	case decided.BindingID != "":
		logNoWord(ctx, decided.Session, "it is an actor's token, whose renewal cannot ask for the word")
		return "", nil
	case person == "":
		if keyHolder != "" {
			set, err := p.policySet(ctx)
			if err != nil {
				return "", err
			}
			if listing, listed := p.exchange.Registry.Policy().Listed(keyHolder); !listed || !machineListed(set, listing) {
				logNoWord(ctx, decided.Session, "the name of the session belongs to a machine that no exchange entry lists, so nobody can tell whom it acts for")
				return "", nil
			}
		}
		return string(rights.MemberFull), nil
	}
	memberOf := p.exchange.Member
	if under := p.exchange.MemberUnder; under != nil {
		access, _, err := p.dispatch(ctx)
		if err != nil {
			return "", err
		}
		memberOf = under(access)
	}
	if memberOf == nil {
		logNoWord(ctx, decided.Session, "this broker has neither Dispatch to ask for the member kind of a person nor a Workspace domain to go by (BROKER_PROJECT_ACCESS_URL, BROKER_SIGNIN_DOMAIN)")
		return "", nil
	}
	read, cancel := projectaccess.ReadContext(ctx, readLimit(p.exchange.DispatchReadLimit), exchangeReadReserve)
	member, err := memberOf(read, person)
	cancel()
	switch {
	case err == nil:
		return string(member), nil
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		return "", refusedByDispatch(err)
	case errors.Is(err, projectaccess.ErrUnknownMemberKind):
		return "", unknownMemberKind(err)
	default:
		return "", unreadKind(oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked whether the token's person sees every public project; try again."), err)
	}
}

func logNoWord(ctx context.Context, session, reason string) {
	slog.InfoContext(ctx, "broker: a token request asked for the word member and gets none, so its session counts as limited",
		"session", session, "reason", reason)
}
