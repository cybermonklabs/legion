package core

import (
	"context"

	"fmt"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	GoingGrantSignIn = "sign_in"
	GoingGrantIAP    = "iap"
	GoingGrantToken  = "token"
	GoingGrantHeader = "header"
)

const (
	GoingGrantMembershipHeld = "MEMBERSHIP_HELD"
)

type GoingGrant struct {
	Kind       string     `json:"-" dispatch:"private"`
	Login      string     `json:"-" dispatch:"private"`
	Generation *int64     `json:"-" dispatch:"private"`
	Expires    *time.Time `json:"-" dispatch:"private"`
	Token      *string    `json:"-" dispatch:"private"`
}

func (s *Server) GoingGrantOf(r *http.Request, actor model.Actor, human bool) (GoingGrant, bool) {
	if actor.Act != nil && actor.Act.Agent == model.ActAgentCommandBar {
		return GoingGrant{}, false
	}
	if !human {
		if actor.Credential == nil || actor.Credential.TokenID == "" || actor.Owner == nil {
			return GoingGrant{}, false
		}
		token := actor.Credential.TokenID
		return GoingGrant{Kind: GoingGrantToken, Login: model.CanonicalLogin(*actor.Owner), Token: &token}, true
	}
	login := model.CanonicalLogin(actor.ID)
	switch people := s.Deps.Identity.(type) {
	case identity.CookieIdentity:
		session, signed := auth.SessionFromRequest(r, people.SigningKey)
		if !signed || model.CanonicalLogin(session.Login) != login {
			return GoingGrant{}, false
		}
		return GoingGrant{Kind: GoingGrantSignIn, Login: login, Generation: &session.Generation, Expires: &session.Expires}, true
	case identity.HeaderIdentity:
		return GoingGrant{Kind: GoingGrantHeader, Login: login}, true
	}
	return GoingGrant{}, false
}

func (s *Server) gateRunGrant(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	return func(w http.ResponseWriter, r *http.Request) {
		actor, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		grant, named := s.GoingGrantOf(r, actor, human)
		if !named {
			s.RefuseCaller(w, r, rule)
			return
		}
		if !actor.Credential.Holds(model.ScopePerson) {
			RefuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
				"this request's credential does not hold the %s scope, which this route requires", model.ScopePerson))
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), RunGrantKey{}, grant)))
	}
}

func (s *Server) SignedRunGrant(w http.ResponseWriter, r *http.Request, rule routing.Caller) (GoingGrant, bool) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return GoingGrant{}, false
	}
	grant, named := s.GoingGrantOf(r, actor, human)
	if !named || grant.Kind == GoingGrantToken {
		s.RefuseCaller(w, r, rule)
		return GoingGrant{}, false
	}
	return grant, true
}

func (s *Server) gateSignedRunGrant(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		grant, ok := s.SignedRunGrant(w, r, route.Caller)
		if !ok {
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), RunGrantKey{}, grant)))
	}
}

type RunGrantKey struct{}

type GoingHoldCheck func(*Server, context.Context, Queryer, string) (bool, error)

func RefreshedGoingHold(s *Server, ctx context.Context, q Queryer, login string) (bool, error) {
	facts, err := personRowFactsOn(ctx, q, login)
	if err != nil {
		return false, IdentityUnavailable(err)
	}
	standing, err := s.PersonHold(ctx, login, facts)
	return standing.Held, err
}

func CurrentGoingHold(_ *Server, ctx context.Context, q Queryer, login string) (bool, error) {
	var facts identity.RowFacts
	var canRefresh bool
	if err := q.QueryRow(ctx, `select `+personRowHoldColumns+`,
		coalesce(asked.read_at - people.confirmed_at, interval '0'), asked.read_at,
		coalesce(people.sub, '') <> ''
		from (values (statement_timestamp())) as asked(read_at)
		left join people on people.email = $1`, login).
		Scan(&facts.Held, &facts.EarlierAccount, &facts.TokenStored, &facts.ConfirmedAge, &facts.ReadAt, &canRefresh); err != nil {
		return false, IdentityUnavailable(fmt.Errorf("read the people row of a credential's person: %w", err))
	}
	return identity.DecideFromRowWithoutRefresh(facts, canRefresh).Held, nil
}

func ConfirmGoingMembership(membership *identity.Membership, ctx context.Context, _ Queryer, login string) error {
	_, err := membership.Confirm(ctx, login)
	return err
}
