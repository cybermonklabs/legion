package core

import (
	"context"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func (s *Server) ActingPerson(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	actor, ok := s.ActingPersonWithCredential(w, r)
	actor.Credential = nil // Writers record a person, not the credential used to resolve them.
	return actor, ok
}

func (s *Server) ActingPersonWithCredential(w http.ResponseWriter, r *http.Request) (model.Actor, bool) {
	person, err := s.PersonOf(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
	}
	return person, err == nil
}

func (s *Server) ActingPersonFrom(r *http.Request, actor model.Actor) (model.Actor, error) {
	sent := RequestSessionSent(r)
	if actor.Credential.TokenID != "" || actor.Credential.Session != "" {
		apiform.WarnLoneCR(r.Context(), "session", sent)
	}
	person, err := ActingPersonOf(r.Context(), s.Database(), actor, sent)
	if err != nil {
		return model.Actor{}, err
	}
	if named := strings.TrimSpace(sent); person.Act != nil && named != "" {
		if err := s.ActThroughSession(r, named); err != nil {
			return model.Actor{}, err
		}
	}
	if GoingMutation(r.Context()) != nil && actor.Act != nil && actor.Act.Agent == model.ActAgentCommandBar {
		person.Act = actor.Act
	}
	person.Credential = actor.Credential
	return person, nil
}

func ActingPersonOf(ctx context.Context, q Queryer, actor model.Actor, sent string) (model.Actor, error) {
	session := actor.Credential.Session
	if actor.Credential.TokenID != "" || session != "" {
		named := strings.TrimSpace(sent)
		if named != "" {
			if session != "" && named != session {
				return model.Actor{}, AnotherSessionError()
			}
			if session == "" {
				person, _ := apiform.PersonLogin(actor)
				if err := refuseSessionOfAnotherPerson(ctx, q, &person, named); err != nil {
					return model.Actor{}, err
				}
			}
			session = named
		}
	}
	return personActor(actor, session), nil
}

// AnotherSessionError refuses a request whose session parameter names a session other than the one
// its credential acts for.
func AnotherSessionError() *apicode.Refused {
	return Errorf(apicode.ActorSessionMismatch,
		"this request's credential acts for a session of its own, and its session parameter names another session; GET /api/v1/whoami names the credential's session")
}

// PersonOf is the person whom the request's admitted caller acts for, with the credential that proved them, or the
// error that refuses the request, which ActingPersonWithCredential writes.
func (s *Server) PersonOf(r *http.Request) (model.Actor, error) {
	actor, _, ok := AdmittedCallerOf(r)
	if !ok {
		return model.Actor{}, ErrNoAdmittedCaller
	}
	if err := RouteScopeRefusal(actor.Credential, routing.Scopes{model.ScopePerson}); err != nil {
		return model.Actor{}, err
	}
	return s.ActingPersonFrom(r, actor)
}

// personActor is the actor of the person caller's credential acts for, as actingPerson answers
// it: the cookie caller's own login, else the owner the credential names, in its canonical form,
// with an act naming the credential that acted where that credential names an agent (a personal
// token, or a broker-issued token's session), session the session the act records. The credential
// holds the person scope, so it is not nil.
func personActor(caller model.Actor, session string) model.Actor {
	credential := caller.Credential
	person := caller.ID
	if caller.Owner != nil {
		person = *caller.Owner
	}
	var act *model.ActorAct
	if credential.TokenID != "" || credential.Session != "" {
		act = &model.ActorAct{
			Session: session,
			// Only the session the credential itself proved; one a personal token's `?session=`
			// names is the caller's word.
			SessionProven: session != "" && session == credential.Session,
			TokenID:       credential.TokenID,
			TokenName:     credential.TokenName,
			Scopes:        ActScopes(credential),
		}
	}
	// Proven: every credential that holds the person scope proves its person - the cookie its
	// login, a personal or broker-issued token the owner it names.
	return model.Actor{Kind: "user", ID: model.CanonicalLogin(person), Act: act, Proven: true}
}

func (s *Server) ActSessionFromBody(w http.ResponseWriter, r *http.Request, actor model.Actor, supplied *model.Actor) (model.Actor, bool) {
	acting, session, err := apiform.ActingSession(r.Context(), actor, supplied, MayNameSessionIn(s.Database()))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false
	}
	if session != "" {
		if err := s.ActThroughSession(r, session); err != nil {
			s.WriteHandlerError(w, r, err)
			return model.Actor{}, false
		}
	}
	return acting, true
}

func MayNameSessionIn(q Queryer) func(ctx context.Context, person model.Actor, session string) error {
	return func(ctx context.Context, person model.Actor, session string) error {
		return PathSessionPersonRefusal(ctx, q, person, session)
	}
}

func (s *Server) CallerHoldsScope(r *http.Request, scope string) bool {
	actor, _, ok := AdmittedCallerOf(r)
	return ok && actor.Credential.Holds(scope)
}

func (s *Server) SettingsWriter(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	if s.CallerHoldsScope(r, model.ScopePerson) {
		return s.ActingPerson(w, r)
	}
	if !ActorNamesWriter(supplied) {
		sent := RequestSessionSent(r)
		apiform.WarnLoneCR(r.Context(), "session", sent)
		if session := strings.TrimSpace(sent); session != "" {
			supplied = &model.Actor{Kind: "session", ID: session}
		}
	}
	return s.RequireActor(w, r, supplied)
}
