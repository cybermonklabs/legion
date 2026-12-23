package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The kinds of grant, as going_run_grants.kind holds them.
const (
	// goingGrantSignIn is a sign-in cookie (identity.CookieIdentity).
	goingGrantSignIn = "sign_in"
	// goingGrantIAP is read only: earlier builds stored it for Identity-Aware Proxy sign-ins.
	goingGrantIAP = "iap"
	// goingGrantToken is a personal agent token.
	goingGrantToken = "token"
	// goingGrantHeader is the header identity of a test server or a local deployment
	// (identity.HeaderIdentity).
	goingGrantHeader = "header"
)

// Why a stored grant cannot authorize a call (goingGrantEnded.Reason).
const (
	// goingGrantSessionEnded is a sign-in whose person signed out, which moved the generation of
	// their sign-ins, or one the deployment can no longer check.
	goingGrantSessionEnded = "SESSION_ENDED"
	// goingGrantSignInExpired covers an expired cookie or an IAP grant past its run's budget.
	goingGrantSignInExpired = "SIGN_IN_EXPIRED"
	// goingGrantTokenRevoked is a personal token revoked, or no longer its person's.
	goingGrantTokenRevoked = "TOKEN_REVOKED"
	goingGrantTokenExpired = "TOKEN_EXPIRED"
	// goingGrantMembershipEnded is a person the deployment's membership check no longer admits.
	goingGrantMembershipEnded = "MEMBERSHIP_ENDED"
	goingGrantMembershipHeld  = "MEMBERSHIP_HELD"
)

// goingGrantEnded refuses a call without deleting or changing the stored grant.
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
	case goingGrantMembershipHeld:
		return "MEMBERSHIP_HELD: the person this run acts for is held by Dispatch"
	}
	return e.Reason + ": this run's grant no longer names its person"
}

// goingGrant is one run's grant as its row of going_run_grants holds it: its kind, the person's
// canonical login, for a sign-in the generation of the person's sign-ins and the cookie's expiry,
// and for a personal token the token's agent_tokens row. It holds no cookie, assertion, token or
// hash of one.
type goingGrant struct {
	kind       string
	login      string
	generation *int64
	expires    *time.Time
	token      *string
}

func (s *server) goingGrantOf(r *http.Request) (goingGrant, error) {
	actor, human, err := s.optionalActor(r)
	if err != nil {
		return goingGrant{}, err
	}
	if actor.Act != nil && actor.Act.Agent == model.ActAgentCommandBar {
		return goingGrant{}, errRunNeedsPersonCredential()
	}
	if !human {
		if actor.Credential == nil || actor.Credential.TokenID == "" || actor.Owner == nil {
			return goingGrant{}, errRunNeedsPersonCredential()
		}
		token := actor.Credential.TokenID
		return goingGrant{kind: goingGrantToken, login: model.CanonicalLogin(*actor.Owner), token: &token}, nil
	}
	login := model.CanonicalLogin(actor.ID)
	switch people := s.deps.Identity.(type) {
	case identity.CookieIdentity:
		session, signed := auth.SessionFromRequest(r, people.SigningKey)
		if !signed || model.CanonicalLogin(session.Login) != login {
			return goingGrant{}, errRunNeedsPersonCredential()
		}
		return goingGrant{kind: goingGrantSignIn, login: login, generation: &session.Generation, expires: &session.Expires}, nil
	case identity.HeaderIdentity:
		return goingGrant{kind: goingGrantHeader, login: login}, nil
	}
	return goingGrant{}, errRunNeedsPersonCredential()
}

func errRunNeedsPersonCredential() *apiError {
	return errorf(apicode.RunNeedsPersonCredential,
		"start a run with your own sign-in or personal agent token")
}

// Recheck the grant when the agent calls Dispatch, not just when a person creates
// the run. The stored grant contains no credential that can outlive revocation.
func (s *server) goingGrantCaller(ctx context.Context, run string, budgetEnds time.Time) (resolvedCaller, error) {
	return s.goingGrantCallerOn(ctx, s.deps.Store.Pool, run, budgetEnds, false)
}

// A storing call holds the grant and token rows until its proposal commits.
// Ordinary calls use the same resolver without row locks.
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
		if err := s.goingSignInStands(ctx, q, grant, hold); err != nil {
			return resolvedCaller{}, err
		}
	case goingGrantIAP:
		if !time.Now().Before(budgetEnds) {
			return resolvedCaller{}, goingGrantEnded{Reason: goingGrantSignInExpired}
		}
		if err := s.goingHoldStands(ctx, q, grant.login); err != nil {
			return resolvedCaller{}, err
		}
		if err := s.goingMembershipStands(ctx, grant.login); err != nil {
			return resolvedCaller{}, err
		}
	case goingGrantToken:
		return s.goingTokenCaller(ctx, q, grant, run, lock)
	case goingGrantHeader:
		if err := s.goingHoldStands(ctx, q, grant.login); err != nil {
			return resolvedCaller{}, err
		}
	default:
		return resolvedCaller{}, fmt.Errorf("the run's grant is of kind %q, which this server does not read", grant.kind)
	}
	// A person's own sign-in holds every scope, as optionalActor resolves a browser's.
	person := model.Actor{Kind: "user", ID: grant.login, Credential: personCredential, Proven: true}
	return goingBarCaller(person, true, run), nil
}

// goingSignInStands checks the cookie's generation and expiry before it checks
// the person's hold and membership. A deployment without session cookies
// cannot check the grant.
func (s *server) goingSignInStands(ctx context.Context, q queryer, grant goingGrant, hold bool) error {
	people, cookies := s.deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Sessions == nil || grant.generation == nil || grant.expires == nil {
		return goingGrantEnded{Reason: goingGrantSessionEnded}
	}
	if err := goingSignInCurrent(ctx, people.Sessions, grant); err != nil {
		return err
	}
	if err := s.goingHoldStands(ctx, q, grant.login); err != nil {
		return err
	}
	if people.Membership == nil {
		return nil
	}
	if err := s.goingMembershipStands(ctx, grant.login); err != nil {
		return err
	}
	if hold {
		// Membership may block. Neither the earlier generation read nor the
		// locked grant row proves that the cookie is still live now.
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

// goingMembershipStands checks that login may still use Dispatch, with the check the deployment's
// cookie identity makes of each request (identity.Membership.Confirm): a membership that ended is
// goingGrantMembershipEnded, and one the sign-in issuer could not confirm now is Confirm's own
// error, matching identity.ErrSignInUnavailable. The local dev sign-in and header identity
// keep no membership to check.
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

// goingHoldStands checks the same hold for every stored grant. The worker has
// no presenting credential to drive the ordinary request's hold check.
func (s *server) goingHoldStands(ctx context.Context, q queryer, login string) error {
	if !s.holdsPeople() {
		return nil
	}
	facts, err := personRowFactsOn(ctx, q, login)
	if err != nil {
		return identityUnavailable(err)
	}
	standing, err := s.personHold(ctx, login, facts)
	if err != nil {
		return err
	}
	if standing.Held {
		return goingGrantEnded{Reason: goingGrantMembershipHeld}
	}
	return nil
}

// goingTokenCaller resolves an unexpired, unrevoked token grant whose owner is
// not held: the person, with the token's credential and
// scopes its row holds now, which the route's scope gate reads - and an act naming the token. So
// each change of the run is the person's own, as every route records a person, and its history
// names the token and the command bar; a route the token's scopes do not open refuses the call as
// it refuses the token's own request.
func (s *server) goingTokenCaller(ctx context.Context, q queryer, grant goingGrant, run, lock string) (resolvedCaller, error) {
	if grant.token == nil {
		return resolvedCaller{}, goingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	var owner, name string
	var scopes []string
	var revokedAt *time.Time
	var expired bool
	// Read the clock after locking the token, so a wait cannot extend its lifetime.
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
		// The grant goes with its token's row, so this is a row deleted since the grant was read.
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
	if err := s.goingHoldStands(ctx, q, grant.login); err != nil {
		return resolvedCaller{}, err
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
