package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	goingGrantSignIn = "sign_in"
	goingGrantIAP    = "iap"
	goingGrantToken  = "token"
	goingGrantHeader = "header"
)

const (
	goingGrantSessionEnded    = "SESSION_ENDED"
	goingGrantSignInExpired   = "SIGN_IN_EXPIRED"
	goingGrantTokenRevoked    = "TOKEN_REVOKED"
	goingGrantTokenExpired    = "TOKEN_EXPIRED"
	goingGrantMembershipEnded = "MEMBERSHIP_ENDED"
)

type goingGrantEnded struct {
	Reason string
}

func (e goingGrantEnded) Error() string {
	switch e.Reason {
	case goingGrantSessionEnded:
		return "SESSION_ENDED: the person this run acts for signed out"
	case goingGrantSignInExpired:
		return "SIGN_IN_EXPIRED: the sign-in this run acts with has expired"
	case goingGrantTokenRevoked:
		return "TOKEN_REVOKED: the agent token this run acts with was revoked"
	case goingGrantTokenExpired:
		return "TOKEN_EXPIRED: the agent token this run acts with has expired"
	case goingGrantMembershipEnded:
		return "MEMBERSHIP_ENDED: the person this run acts for may no longer use Dispatch"
	}
	return e.Reason + ": this run's grant no longer names its person"
}

type goingGrant struct {
	kind       string
	login      string
	generation *int64
	expires    *time.Time
	token      *string
}

// goingGrantOf is the grant of a command-bar run that actor's credential makes on r, and false
// where no grant names it: the command bar's own run, a broker-issued token, or a sign-in of an
// identity the grant cannot hold.
func (s *server) goingGrantOf(r *http.Request, actor model.Actor, human bool) (goingGrant, bool) {
	if actor.Act != nil && actor.Act.Agent == model.ActAgentCommandBar {
		return goingGrant{}, false
	}
	if !human {
		if actor.Credential == nil || actor.Credential.TokenID == "" || actor.Owner == nil {
			return goingGrant{}, false
		}
		token := actor.Credential.TokenID
		return goingGrant{kind: goingGrantToken, login: model.CanonicalLogin(*actor.Owner), token: &token}, true
	}
	login := model.CanonicalLogin(actor.ID)
	switch people := s.deps.Identity.(type) {
	case identity.CookieIdentity:
		session, signed := auth.SessionFromRequest(r, people.SigningKey)
		if !signed || model.CanonicalLogin(session.Login) != login {
			return goingGrant{}, false
		}
		return goingGrant{kind: goingGrantSignIn, login: login, generation: &session.Generation, expires: &session.Expires}, true
	case identity.IAPIdentity:
		return goingGrant{kind: goingGrantIAP, login: login}, true
	case identity.HeaderIdentity:
		return goingGrant{kind: goingGrantHeader, login: login}, true
	}
	return goingGrant{}, false
}

// gateRunGrant is callerPersonalCredential's late part (gateCallerRuleLate): it builds the grant of
// the caller the route's caller gate admitted once (goingGrantOf) and hands it to the handler
// (grantedRun), refusing, in the order the run's create made them, a credential no grant names 403
// RUN_NEEDS_PERSON_CREDENTIAL and then one that holds no person 403 OAUTH_SCOPE_REQUIRED under the
// person scope's challenge. The handler reads the grant the gate built and decides it no second
// time, so a sign-in that ends between the two cannot answer a refusal under the request's key.
func (s *server) gateRunGrant(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	return func(w http.ResponseWriter, r *http.Request) {
		actor, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		grant, named := s.goingGrantOf(r, actor, human)
		if !named {
			s.refuseCaller(w, r, rule)
			return
		}
		if !actor.Credential.Holds(model.ScopePerson) {
			refuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
				"this request's credential does not hold the %s scope, which this route requires", model.ScopePerson))
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), runGrantKey{}, grant)))
	}
}

// runGrantKey carries the grant gateRunGrant built to the run's create.
type runGrantKey struct{}

// errNoRunGrant is the server's own fault: a run's create reached with no grant its route's caller
// rule built, as on a route mounted without that rule.
var errNoRunGrant = errors.New("api: a command-bar run's create was reached with no grant its caller rule built")

// grantedRun is the grant r's route's caller rule built (gateRunGrant), and errNoRunGrant for a
// request that carries none.
func grantedRun(r *http.Request) (goingGrant, error) {
	grant, ok := r.Context().Value(runGrantKey{}).(goingGrant)
	if !ok {
		return goingGrant{}, errNoRunGrant
	}
	return grant, nil
}

func (s *server) goingGrantCallerOn(ctx context.Context, q queryer, run string, budgetEnds time.Time, hold bool) (resolvedCaller, error) {
	lock := ""
	if hold {
		lock = " for share"
	}
	var grant goingGrant
	if err := q.QueryRow(ctx, `
		select kind, login, generation, expires_at, token_id::text
		from going_run_grants
		where run_id = $1::uuid
	`+lock, run).Scan(&grant.kind, &grant.login, &grant.generation, &grant.expires, &grant.token); err != nil {
		return resolvedCaller{}, fmt.Errorf("read the run's grant: %w", err)
	}
	switch grant.kind {
	case goingGrantSignIn:
		if err := s.goingSignInStands(ctx, grant, hold); err != nil {
			return resolvedCaller{}, err
		}
	case goingGrantIAP:
		if !time.Now().Before(budgetEnds) {
			return resolvedCaller{}, goingGrantEnded{Reason: goingGrantSignInExpired}
		}
		if err := s.goingMembershipStands(ctx, grant.login); err != nil {
			return resolvedCaller{}, err
		}
	case goingGrantToken:
		return s.goingTokenCaller(ctx, q, grant, run, lock)
	case goingGrantHeader:
	default:
		return resolvedCaller{}, fmt.Errorf("the run's grant is of kind %q, which this server does not read", grant.kind)
	}
	person := model.Actor{Kind: "user", ID: grant.login, Credential: personCredential, Proven: true}
	return goingBarCaller(person, true, run), nil
}

func (s *server) goingSignInStands(ctx context.Context, grant goingGrant, hold bool) error {
	people, cookies := s.deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Sessions == nil || grant.generation == nil || grant.expires == nil {
		return goingGrantEnded{Reason: goingGrantSessionEnded}
	}
	if err := goingSignInCurrent(ctx, people.Sessions, grant); err != nil {
		return err
	}
	if people.Membership == nil {
		return nil
	}
	if err := s.goingMembershipStands(ctx, grant.login); err != nil {
		return err
	}
	if hold {
		return goingSignInCurrent(ctx, people.Sessions, grant)
	}
	return nil
}

func goingSignInCurrent(ctx context.Context, sessions auth.SessionStore, grant goingGrant) error {
	generation, found, err := sessions.CurrentSessionGeneration(ctx, grant.login)
	if err != nil {
		return fmt.Errorf("read the generation of the person's sign-ins: %w", err)
	}
	if !found || generation != *grant.generation {
		return goingGrantEnded{Reason: goingGrantSessionEnded}
	}
	if !time.Now().Before(*grant.expires) {
		return goingGrantEnded{Reason: goingGrantSignInExpired}
	}
	return nil
}

func (s *server) goingMembershipStands(ctx context.Context, login string) error {
	people, cookies := s.deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Membership == nil {
		return nil
	}
	_, err := people.Membership.Confirm(ctx, login)
	if errors.Is(err, identity.ErrNoIdentity) {
		return goingGrantEnded{Reason: goingGrantMembershipEnded}
	}
	return err
}

func (s *server) goingTokenCaller(ctx context.Context, q queryer, grant goingGrant, run, lock string) (resolvedCaller, error) {
	if grant.token == nil {
		return resolvedCaller{}, goingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	var owner, name string
	var scopes []string
	var revokedAt *time.Time
	var expired bool
	err := q.QueryRow(ctx, `
		with current_token as materialized (
			select owner, name, scopes, revoked_at, expires_at
			from agent_tokens
			where id = $1::uuid`+lock+`
		)
		select owner, name, scopes, revoked_at, expires_at <= clock_timestamp()
		from current_token
	`, *grant.token).Scan(&owner, &name, &scopes, &revokedAt, &expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return resolvedCaller{}, goingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	if err != nil {
		return resolvedCaller{}, fmt.Errorf("read the run's agent token: %w", err)
	}
	if revokedAt != nil || model.CanonicalLogin(owner) != grant.login {
		return resolvedCaller{}, goingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	if expired {
		return resolvedCaller{}, goingGrantEnded{Reason: goingGrantTokenExpired}
	}
	person := model.Actor{
		Kind:       "user",
		ID:         grant.login,
		Credential: &model.Credential{Scopes: scopes, TokenID: *grant.token, TokenName: name},
		Proven:     true,
	}
	return goingBarCaller(person, true, run), nil
}

func goingBarCaller(actor model.Actor, human bool, run string) resolvedCaller {
	actor.Act = goingBarAct(actor.Credential, run)
	return resolvedCaller{actor: actor, human: human}
}

func goingBarAct(credential *model.Credential, run string) *model.ActorAct {
	act := &model.ActorAct{Agent: model.ActAgentCommandBar, Run: run}
	if credential != nil {
		act.TokenID, act.TokenName, act.Scopes = credential.TokenID, credential.TokenName, actScopes(credential)
	}
	return act
}
