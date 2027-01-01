package core

import (
	"context"

	"fmt"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

const (
	GoingGrantSignIn = "sign_in"
	GoingGrantIAP    = "iap"
	GoingGrantToken  = "token"
	GoingGrantHeader = "header"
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
	case identity.IAPIdentity:
		return GoingGrant{Kind: GoingGrantIAP, Login: login}, true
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
