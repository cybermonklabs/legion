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
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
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
	goingGrantSourceLost      = "SOURCE_LOST"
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
	case goingGrantSourceLost:
		return "SOURCE_LOST: the person this run acts for can no longer see something it read"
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

func (s *server) gateSignedRunGrant(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		actor, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		grant, named := s.goingGrantOf(r, actor, human)
		if !named || grant.kind == goingGrantToken {
			s.refuseCaller(w, r, route.Caller)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), runGrantKey{}, grant)))
	}
}

type runGrantKey struct{}

var errNoRunGrant = errors.New("api: a command-bar route was reached with no grant its caller rule built")

func grantedRun(r *http.Request) (goingGrant, error) {
	grant, ok := r.Context().Value(runGrantKey{}).(goingGrant)
	if !ok {
		return goingGrant{}, errNoRunGrant
	}
	return grant, nil
}

func (s *server) goingGrantCaller(ctx context.Context, run string, budgetEnds time.Time) (resolvedCaller, error) {
	return s.goingGrantCallerChecked(ctx, s.deps.Store.Pool, run, budgetEnds, false, refreshGoingMembership)
}

func (s *server) goingGrantCallerOn(ctx context.Context, q queryer, run string, budgetEnds time.Time, hold bool) (resolvedCaller, error) {
	return s.goingGrantCallerChecked(ctx, q, run, budgetEnds, hold, currentGoingMembership)
}

func (s *server) goingGrantCallerChecked(ctx context.Context, q queryer, run string, budgetEnds time.Time, hold bool, check goingMembershipCheck) (resolvedCaller, error) {
	grant, err := readGoingGrant(ctx, q, run, hold)
	if err != nil {
		return resolvedCaller{}, err
	}
	switch grant.kind {
	case goingGrantSignIn:
		if err := s.goingSignInStands(ctx, q, grant, hold, check); err != nil {
			return resolvedCaller{}, err
		}
	case goingGrantIAP:
		if !time.Now().Before(budgetEnds) {
			return resolvedCaller{}, goingGrantEnded{Reason: goingGrantSignInExpired}
		}
		if err := s.goingMembershipStands(ctx, q, grant.login, check); err != nil {
			return resolvedCaller{}, err
		}
	case goingGrantToken:
		return s.goingTokenCaller(ctx, q, grant, run, goingShareLock(hold))
	}
	person := model.Actor{Kind: "user", ID: grant.login, Credential: personCredential, Proven: true}
	return goingBarCaller(person, true, run), nil
}

func readGoingGrant(ctx context.Context, q queryer, run string, hold bool) (goingGrant, error) {
	var grant goingGrant
	if err := q.QueryRow(ctx, `
		select kind, login, generation, expires_at, token_id::text
		from going_run_grants
		where run_id = $1::uuid
	`+goingShareLock(hold), run).Scan(&grant.kind, &grant.login, &grant.generation, &grant.expires, &grant.token); err != nil {
		return goingGrant{}, fmt.Errorf("read the run's grant: %w", err)
	}
	switch grant.kind {
	case goingGrantSignIn, goingGrantIAP, goingGrantToken, goingGrantHeader:
		return grant, nil
	}
	return goingGrant{}, fmt.Errorf("the run's grant is of kind %q, which this server does not read", grant.kind)
}

func goingShareLock(hold bool) string {
	if hold {
		return " for share"
	}
	return ""
}

func (s *server) goingSignInStands(ctx context.Context, q queryer, grant goingGrant, hold bool, check goingMembershipCheck) error {
	people, cookies := s.deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Sessions == nil || grant.generation == nil || grant.expires == nil {
		return goingGrantEnded{Reason: goingGrantSessionEnded}
	}
	if err := goingSignInCurrent(ctx, q, people.Sessions, grant); err != nil {
		return err
	}
	if people.Membership == nil {
		return nil
	}
	if err := s.goingMembershipStands(ctx, q, grant.login, check); err != nil {
		return err
	}
	if hold {
		return goingSignInCurrent(ctx, q, people.Sessions, grant)
	}
	return nil
}

func goingSignInCurrent(ctx context.Context, q queryer, sessions auth.SessionStore, grant goingGrant) error {
	read := sessions.CurrentSessionGeneration
	if postgres, ok := sessions.(*peoplestore.PgSessionStore); ok && q != nil {
		read = func(ctx context.Context, login string) (int64, bool, error) {
			return postgres.CurrentSessionGenerationOn(ctx, q, login)
		}
	}
	generation, found, err := read(ctx, grant.login)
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

type goingMembershipCheck func(*identity.Membership, context.Context, queryer, string) error

func (s *server) goingMembershipStands(ctx context.Context, q queryer, login string, check goingMembershipCheck) error {
	people, cookies := s.deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Membership == nil {
		return nil
	}
	err := check(people.Membership, ctx, q, login)
	switch {
	case errors.Is(err, identity.ErrSignInReplaced):
		return identity.ErrSignInUnavailable
	case errors.Is(err, identity.ErrNoIdentity):
		return goingGrantEnded{Reason: goingGrantMembershipEnded}
	default:
		return err
	}
}

func refreshGoingMembership(membership *identity.Membership, ctx context.Context, _ queryer, login string) error {
	_, err := membership.Confirm(ctx, login)
	return err
}

func currentGoingMembership(membership *identity.Membership, ctx context.Context, q queryer, login string) error {
	read := membership.People.Membership
	if postgres, ok := membership.People.(*peoplestore.PgPeopleStore); ok && q != nil {
		read = func(ctx context.Context, login string) (auth.PersonMembership, bool, error) {
			return postgres.MembershipOn(ctx, q, login)
		}
	}
	return membership.ConfirmCurrent(ctx, login, read)
}
func (s *server) goingTokenCaller(ctx context.Context, q queryer, grant goingGrant, run, lock string) (resolvedCaller, error) {
	if grant.token == nil {
		return resolvedCaller{}, goingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	var owner, name string
	var scopes, projects []string
	var revokedAt *time.Time
	var expired bool
	err := q.QueryRow(ctx, `
		with current_token as materialized (
			select owner, name, scopes, projects, revoked_at, expires_at
			from agent_tokens
			where id = $1::uuid`+lock+`
		)
		select owner, name, scopes, projects, revoked_at, expires_at <= clock_timestamp()
		from current_token
	`, *grant.token).Scan(&owner, &name, &scopes, &projects, &revokedAt, &expired)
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
		Credential: &model.Credential{Scopes: scopes, Projects: projects, TokenID: *grant.token, TokenName: name},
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
