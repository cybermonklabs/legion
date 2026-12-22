package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

// The kinds of grant, as going_run_grants.kind holds them.
const (
	// goingGrantSignIn is a sign-in cookie (identity.CookieIdentity).
	goingGrantSignIn = "sign_in"
	// goingGrantIAP is a sign-in through Identity-Aware Proxy (identity.IAPIdentity).
	goingGrantIAP = "iap"
	// goingGrantToken is a personal agent token.
	goingGrantToken = "token"
	// goingGrantHeader is the header identity of a test server or a local deployment
	// (identity.HeaderIdentity).
	goingGrantHeader = "header"
)

// Why a run's grant no longer names its person (goingGrantEnded.Reason): the reason its run stops
// with.
const (
	// goingGrantSessionEnded is a sign-in whose person signed out, which moved the generation of
	// their sign-ins, or one the deployment can no longer check.
	goingGrantSessionEnded = "SESSION_ENDED"
	// goingGrantSignInExpired is a sign-in past its cookie's expiry, or a sign-in through IAP
	// past the end of its run's working budget.
	goingGrantSignInExpired = "SIGN_IN_EXPIRED"
	// goingGrantTokenRevoked is a personal token revoked, or no longer its person's.
	goingGrantTokenRevoked = "TOKEN_REVOKED"
	goingGrantTokenExpired = "TOKEN_EXPIRED"
	// goingGrantMembershipEnded is a person the deployment's membership check no longer admits.
	goingGrantMembershipEnded = "MEMBERSHIP_ENDED"
)

// goingGrantEnded refuses a call of a run whose grant no longer names its person, and Reason says
// why.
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
	return s.goingGrantFor(r, actor, human)
}

func (s *server) goingGrantFor(r *http.Request, actor model.Actor, human bool) (goingGrant, error) {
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
	case identity.IAPIdentity:
		return goingGrant{kind: goingGrantIAP, login: login}, nil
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
	return s.goingGrantCallerChecked(ctx, s.deps.Store.Pool, run, budgetEnds, false, refreshGoingMembership)
}

// Reads on a caller's connection never renew or end a membership. hold also
// locks the grant and token rows until the caller's transaction commits.
func (s *server) goingGrantCallerOn(ctx context.Context, q queryer, run string, budgetEnds time.Time, hold bool) (resolvedCaller, error) {
	return s.goingGrantCallerChecked(ctx, q, run, budgetEnds, hold, currentGoingMembership)
}

func (s *server) goingGrantCallerChecked(ctx context.Context, q queryer, run string, budgetEnds time.Time, hold bool, check goingMembershipCheck) (resolvedCaller, error) {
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
		return s.goingTokenCaller(ctx, q, grant, run, lock)
	case goingGrantHeader:
	default:
		return resolvedCaller{}, fmt.Errorf("the run's grant is of kind %q, which this server does not read", grant.kind)
	}
	// A person's own sign-in holds every scope, as optionalActor resolves a browser's.
	person := model.Actor{Kind: "user", ID: grant.login, Credential: personCredential, Proven: true}
	caller := goingBarCaller(person, true, run)
	caller.goingGrantKind = grant.kind
	return caller, nil
}

func (c resolvedCaller) hasGoingSignIn() bool {
	return c.goingGrantKind == goingGrantSignIn || c.goingGrantKind == goingGrantIAP
}

// holdPlannerSignIn serializes storing a typed result with cookie sign-out.
// Call after checking the grant and visibility in the same transaction, so
// revocation need not wait for either of those reads.
func holdPlannerSignIn(ctx context.Context, q queryer, run string, caller resolvedCaller) *agentwire.Error {
	if !caller.hasGoingSignIn() {
		return goingAgentRefusal(agentwire.CodeGrantEnded, "typed planning needs a live sign-in")
	}
	if caller.goingGrantKind != goingGrantSignIn {
		return nil
	}
	var matches bool
	var expires *time.Time
	err := q.QueryRow(ctx, `
		select coalesce(g.generation = s.generation, false), g.expires_at
		from going_run_grants g join user_sessions s on s.login = g.login
		where g.run_id = $1::uuid and g.kind = 'sign_in' and g.login = $2
		for share of s`, run, caller.actor.ID).Scan(&matches, &expires)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !matches:
		ended := goingGrantEnded{Reason: goingGrantSessionEnded}
		return &agentwire.Error{Code: agentwire.CodeGrantEnded, Reason: ended.Reason, Message: ended.Error()}
	case err != nil:
		return goingAgentFailed(agentwire.CallCall, err)
	case expires == nil || !time.Now().Before(*expires):
		ended := goingGrantEnded{Reason: goingGrantSignInExpired}
		return &agentwire.Error{Code: agentwire.CodeGrantEnded, Reason: ended.Reason, Message: ended.Error()}
	default:
		return nil
	}
}

// goingSignInStands checks a sign-in grant as CookieIdentity checks the cookie it was made from:
// the generation of the person's sign-ins is still the grant's, the cookie's expiry is ahead, and
// the membership check passes (goingMembershipStands). A deployment that no longer names its
// people by a session cookie checks no cookie, so the sign-in has ended there.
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
		// Membership may block. Neither the earlier generation read nor the
		// locked grant row proves that the cookie is still live now.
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

// goingMembershipStands checks that login may still use Dispatch. Only admission
// may renew a confirmation; a command already admitted must find it still current.
// A deployment without cookie membership has nothing to check here.
func (s *server) goingMembershipStands(ctx context.Context, q queryer, login string, check goingMembershipCheck) error {
	people, cookies := s.deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Membership == nil {
		return nil
	}
	err := check(people.Membership, ctx, q, login)
	if errors.Is(err, identity.ErrNoIdentity) {
		return goingGrantEnded{Reason: goingGrantMembershipEnded}
	}
	return err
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

// goingTokenCaller is the caller of a token grant while the token is unexpired,
// unrevoked and still the grant's person's: the person, with the token's credential and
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

// goingReadCaller presents a live browser grant as the browser for read
// visibility. A command-bar attribution is not a project-scoped credential.
// The server assigns personCredential only to non-token grants; keep the
// attribution on personal tokens so their project scope is never broadened.
func goingReadCaller(caller resolvedCaller) resolvedCaller {
	if caller.actor.Credential == personCredential {
		caller.actor.Act = nil
	}
	return caller
}

func goingBarAct(credential *model.Credential, run string) *model.ActorAct {
	act := &model.ActorAct{Agent: model.ActAgentCommandBar, Run: run}
	if credential != nil {
		act.TokenID, act.TokenName, act.Scopes = credential.TokenID, credential.TokenName, actScopes(credential)
	}
	return act
}
