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
// the run. The stored grant contains no credential that can outlive revocation. This check
// confirms the person's membership, which can refresh their sign-in with the issuer over HTTP,
// so it runs with no transaction open; goingGrantCallerHeld rechecks inside one.
func (s *server) goingGrantCaller(ctx context.Context, run string, budgetEnds time.Time) (resolvedCaller, error) {
	q := s.deps.Store.Pool
	grant, err := readGoingGrant(ctx, q, run, "")
	if err != nil {
		return resolvedCaller{}, err
	}
	switch grant.kind {
	case goingGrantSignIn:
		if err := s.goingSignInStands(ctx, grant); err != nil {
			return resolvedCaller{}, err
		}
	case goingGrantIAP:
		if err := goingIAPBudgetStands(budgetEnds); err != nil {
			return resolvedCaller{}, err
		}
		if err := s.goingMembershipStands(ctx, grant.login); err != nil {
			return resolvedCaller{}, err
		}
	}
	return s.goingGrantPerson(ctx, q, grant, run, "")
}

// goingGrantCallerHeld is goingGrantCaller inside a storing call's write transaction, q: it holds
// the grant and token rows until the proposal commits, and leaves Postgres for nothing. The call
// confirmed the person's membership before its transaction (goingGrantCaller), so here it reads
// again, through q, only the rows that confirmation rested on (goingMembershipRecorded) and the
// generation of the person's sign-ins.
func (s *server) goingGrantCallerHeld(ctx context.Context, q queryer, run string, budgetEnds time.Time) (resolvedCaller, error) {
	const lock = " for share"
	grant, err := readGoingGrant(ctx, q, run, lock)
	if err != nil {
		return resolvedCaller{}, err
	}
	switch grant.kind {
	case goingGrantSignIn:
		if err := s.goingSignInRecorded(ctx, q, grant); err != nil {
			return resolvedCaller{}, err
		}
	case goingGrantIAP:
		if err := goingIAPBudgetStands(budgetEnds); err != nil {
			return resolvedCaller{}, err
		}
		if err := s.goingMembershipRecorded(ctx, q, grant.login); err != nil {
			return resolvedCaller{}, err
		}
	}
	return s.goingGrantPerson(ctx, q, grant, run, lock)
}

// readGoingGrant reads run's grant through q, under lock where lock names one.
func readGoingGrant(ctx context.Context, q queryer, run, lock string) (goingGrant, error) {
	var grant goingGrant
	if err := q.QueryRow(ctx, `
		select kind, login, generation, expires_at, token_id::text
		from going_run_grants
		where run_id = $1::uuid
	`+lock, run).Scan(&grant.kind, &grant.login, &grant.generation, &grant.expires, &grant.token); err != nil {
		return goingGrant{}, fmt.Errorf("read the run's grant: %w", err)
	}
	return grant, nil
}

// goingIAPBudgetStands holds an IAP grant to the run's budget, the one deadline it carries.
func goingIAPBudgetStands(budgetEnds time.Time) error {
	if !time.Now().Before(budgetEnds) {
		return goingGrantEnded{Reason: goingGrantSignInExpired}
	}
	return nil
}

// goingGrantPerson is the caller of a grant whose sign-in stands: the person, or the caller of a
// token grant (goingTokenCaller), its token row read under lock.
func (s *server) goingGrantPerson(ctx context.Context, q queryer, grant goingGrant, run, lock string) (resolvedCaller, error) {
	switch grant.kind {
	case goingGrantSignIn, goingGrantIAP, goingGrantHeader:
	case goingGrantToken:
		return s.goingTokenCaller(ctx, q, grant, run, lock)
	default:
		return resolvedCaller{}, fmt.Errorf("the run's grant is of kind %q, which this server does not read", grant.kind)
	}
	// A person's own sign-in holds every scope, as optionalActor resolves a browser's.
	person := model.Actor{Kind: "user", ID: grant.login, Credential: personCredential, Proven: true}
	return goingBarCaller(person, true, run), nil
}

// goingSignInStands checks a sign-in grant as CookieIdentity checks the cookie it was made from:
// the generation of the person's sign-ins is still the grant's, the cookie's expiry is ahead, and
// the membership check passes (goingMembershipStands). A deployment that no longer names its
// people by a session cookie checks no cookie, so the sign-in has ended there.
func (s *server) goingSignInStands(ctx context.Context, grant goingGrant) error {
	people, cookies := s.deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Sessions == nil || grant.generation == nil || grant.expires == nil {
		return goingGrantEnded{Reason: goingGrantSessionEnded}
	}
	generation, found, err := people.Sessions.CurrentSessionGeneration(ctx, grant.login)
	if err != nil {
		return fmt.Errorf("read the generation of the person's sign-ins: %w", err)
	}
	if err := goingSignInCurrent(grant, generation, found); err != nil {
		return err
	}
	return s.goingMembershipStands(ctx, grant.login)
}

// goingSignInRecorded is goingSignInStands inside a write transaction, q: the membership as its
// rows record it (goingMembershipRecorded), then the generation of the person's sign-ins read
// through q.
func (s *server) goingSignInRecorded(ctx context.Context, q queryer, grant goingGrant) error {
	people, cookies := s.deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Sessions == nil || grant.generation == nil || grant.expires == nil {
		return goingGrantEnded{Reason: goingGrantSessionEnded}
	}
	if err := s.goingMembershipRecorded(ctx, q, grant.login); err != nil {
		return err
	}
	var generation int64
	err := q.QueryRow(ctx, `select generation from user_sessions where login = $1`, grant.login).Scan(&generation)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("read the generation of the person's sign-ins: %w", err)
	}
	return goingSignInCurrent(grant, generation, err == nil)
}

// goingSignInCurrent judges a sign-in grant by the generation of the person's sign-ins as read
// (found is false where they hold none) and by the cookie's expiry.
func goingSignInCurrent(grant goingGrant, generation int64, found bool) error {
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
// error, matching identity.ErrSignInUnavailable. A deployment that keeps no membership - the local
// dev sign-in, the header identity, and IAP, which decides each request from its own assertion -
// has nothing to check.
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

// goingMembershipRecorded is goingMembershipStands inside a write transaction, which may not
// leave Postgres: no confirmation, which can refresh the sign-in with the issuer over HTTP, but
// a read through q of the person's row that the confirmation before the transaction rested on
// (identity.Membership.Confirm). A row with no refresh token, as the end of a sign-in leaves it,
// or no row is goingGrantMembershipEnded; a confirmation older than identity.MembershipMaxAge is
// identity.ErrSignInUnavailable, as Confirm answers one it could not renew, so the next call
// confirms it again before its transaction.
func (s *server) goingMembershipRecorded(ctx context.Context, q queryer, login string) error {
	if s.beforeGoingMembershipRecheck != nil {
		s.beforeGoingMembershipRecheck(ctx, login)
	}
	people, cookies := s.deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Membership == nil {
		return nil
	}
	var held, fresh bool
	err := q.QueryRow(ctx, `
		select refresh_token is not null, coalesce(now() - confirmed_at < make_interval(secs => $2), false)
		from people where email = $1
	`, login, identity.MembershipMaxAge.Seconds()).Scan(&held, &fresh)
	switch {
	case errors.Is(err, pgx.ErrNoRows), err == nil && !held:
		return goingGrantEnded{Reason: goingGrantMembershipEnded}
	case err != nil:
		return fmt.Errorf("read the person's membership: %w", err)
	case !fresh:
		return fmt.Errorf("%w: the confirmation of the person's membership lapsed during the call", identity.ErrSignInUnavailable)
	}
	return nil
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

func goingBarAct(credential *model.Credential, run string) *model.ActorAct {
	act := &model.ActorAct{Agent: model.ActAgentCommandBar, Run: run}
	if credential != nil {
		act.TokenID, act.TokenName, act.Scopes = credential.TokenID, credential.TokenName, actScopes(credential)
	}
	return act
}
