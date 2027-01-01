package going

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// CredentialStandsOn judges the credential of r as its next request would find it, for a write that
// holds its locks and is about to commit on tx. Every read of the database is a statement of tx: a
// second connection, taken while this one is held, could wait on a pool that such writes fill.
// A write that waits for a lock reads committed, so tx sees an end that another transaction stored
// during the wait. A tx of one snapshot, as a page's continuation opens, stores nothing that a
// person wrote. An end that tx stored itself passes: a token can revoke itself. A question that
// leaves the process has CommitAnswerBound, since the locks are held meanwhile, and none answered is
// an outage.
//
// A membership confirmation that lapsed during the wait ends no sign-in: the next request renews it.
// The shared agent token, a trusted header and a sign-in of another kind have no end to find. A
// hosted job's Actions token is judged by hosted CI admission alone (core.HostedCITokenStands).
func (s *Server) CredentialStandsOn(ctx context.Context, tx pgx.Tx, r *http.Request) error {
	defer core.AuthTimeOf(r.Context()).Span()()
	defer accesslog.KeepCaller(r.Context())()
	asking, cancel := s.Clock().WithTimeout(ctx, core.CommitAnswerBound)
	defer cancel()
	if _, hosted := core.HostedCICallerOf(r.Context()); hosted {
		return core.HostedCITokenStands(asking, &s.Deps, r)
	}
	presented, token := core.PresentedCredential(&s.Deps, r)
	switch presented {
	case core.CredentialBrokerToken:
		return s.BrokerCallerStands(ctx, asking, tx, r)
	case core.CredentialPersonalToken:
		return core.PersonalTokenStands(ctx, tx, token)
	case core.CredentialServiceToken:
		_, _, err := s.ServiceTokenActor(r.WithContext(asking), token)
		return err
	case core.CredentialSignIn:
		switch people := s.Deps.Identity.(type) {
		case identity.CookieIdentity:
			return s.cookieStands(ctx, tx, people, r)
		case identity.IAPIdentity:
			return people.Stands(r.WithContext(asking))
		}
	}
	return nil
}

func (s *Server) cookieStands(ctx context.Context, tx pgx.Tx, people identity.CookieIdentity, r *http.Request) error {
	session, signed := auth.SessionFromRequest(r, people.SigningKey)
	if !signed {
		return identity.ErrNoIdentity
	}
	grant := core.GoingGrant{Kind: core.GoingGrantSignIn, Login: session.Login, Generation: &session.Generation, Expires: &session.Expires}
	err := s.GoingSignInStands(ctx, tx, grant, false, membershipNotEnded)
	if _, ended := errors.AsType[GoingGrantEnded](err); ended {
		return identity.ErrNoIdentity
	}
	return err
}

func membershipNotEnded(membership *identity.Membership, ctx context.Context, q core.Queryer, login string) error {
	err := CurrentGoingMembership(membership, ctx, q, login)
	if errors.Is(err, identity.ErrSignInUnavailable) {
		return nil
	}
	return err
}
