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
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// goingGrantCheck is where a call checks its run's grant (goingGrantCaller): q reads the grant's
// and the token's rows and the generation of the person's sign-ins, and the membership check the
// call names reads the membership (goingMembershipCheck). With no transaction open, held is false
// and the check locks nothing. Inside a storing call's write transaction, held is true: the check
// reads the grant's and the token's rows for share, so they stand until the commit, and reads the
// generation of the person's sign-ins again after the membership check.
type goingGrantCheck struct {
	q    queryer
	held bool
}

// lock is the row lock the check reads the grant's and the token's rows under.
func (c goingGrantCheck) lock() string {
	if c.held {
		return " for share"
	}
	return ""
}

// goingMembershipCheck checks that login may still use Dispatch, as the deployment's cookie
// identity checks each request: a membership that ended is goingGrantMembershipEnded, and one the
// sign-in issuer could not confirm now is an error matching identity.ErrSignInUnavailable.
// goingMembershipConfirmed is the check with no transaction open, and goingMembershipRecorded the
// one inside a write transaction, q. Each call site names its check as an argument, not a field of
// goingGrantCheck, so the external-call guard (TestNoCallLeavesPostgresInsideAWriteTransaction)
// sees which check each transaction runs.
type goingMembershipCheck func(ctx context.Context, q queryer, login string) error

// goingGrantCaller rechecks run's grant, where check says, when the agent calls Dispatch, not
// just when a person creates the run: the stored grant contains no credential that can outlive
// revocation.
func (s *server) goingGrantCaller(
	ctx context.Context, check goingGrantCheck, membership goingMembershipCheck, run string, budgetEnds time.Time,
) (resolvedCaller, error) {
	var grant goingGrant
	if err := check.q.QueryRow(ctx, `
		select kind, login, generation, expires_at, token_id::text
		from going_run_grants
		where run_id = $1::uuid
	`+check.lock(), run).Scan(&grant.kind, &grant.login, &grant.generation, &grant.expires, &grant.token); err != nil {
		return resolvedCaller{}, fmt.Errorf("read the run's grant: %w", err)
	}
	switch grant.kind {
	case goingGrantSignIn:
		if err := s.goingSignInStands(ctx, check, membership, grant); err != nil {
			return resolvedCaller{}, err
		}
	case goingGrantIAP:
		if !time.Now().Before(budgetEnds) {
			return resolvedCaller{}, goingGrantEnded{Reason: goingGrantSignInExpired}
		}
		if err := membership(ctx, check.q, grant.login); err != nil {
			return resolvedCaller{}, err
		}
	case goingGrantToken:
		return s.goingTokenCaller(ctx, check, grant, run)
	case goingGrantHeader:
	default:
		return resolvedCaller{}, fmt.Errorf("the run's grant is of kind %q, which this server does not read", grant.kind)
	}
	// A person's own sign-in holds every scope, as optionalActor resolves a browser's.
	person := model.Actor{Kind: "user", ID: grant.login, Credential: personCredential, Proven: true}
	return goingBarCaller(person, true, run), nil
}

// goingSignInStands checks a sign-in grant as CookieIdentity checks the cookie it was made from:
// the generation of the person's sign-ins is still the grant's, the cookie's expiry is ahead, and
// the membership check passes. The generation is read first, so a sign-out, which moves it and
// ends the membership too, ends the run as a sign-out. A deployment that no longer names its
// people by a session cookie checks no cookie, so the sign-in has ended there.
func (s *server) goingSignInStands(ctx context.Context, check goingGrantCheck, membership goingMembershipCheck, grant goingGrant) error {
	people, cookies := s.deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Sessions == nil || grant.generation == nil || grant.expires == nil {
		return goingGrantEnded{Reason: goingGrantSessionEnded}
	}
	if err := goingSignInCurrent(ctx, check.q, grant); err != nil {
		return err
	}
	if people.Membership == nil {
		return nil
	}
	if err := membership(ctx, check.q, grant.login); err != nil {
		return err
	}
	if check.held {
		// The transaction locks no row of the person's, so the generation is read again, last,
		// as close to the commit as the check comes.
		return goingSignInCurrent(ctx, check.q, grant)
	}
	return nil
}

// goingSignInCurrent judges a sign-in grant by the generation of the person's sign-ins as q reads
// it and by the cookie's expiry.
func goingSignInCurrent(ctx context.Context, q queryer, grant goingGrant) error {
	generation, found, err := peoplestore.SessionGenerationOn(ctx, q, grant.login)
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

// goingMembership is the membership the deployment's cookie identity keeps, nil for a deployment
// that keeps none - the local dev sign-in, the header identity, and IAP, which decides each request
// from its own assertion - and so has no membership to check.
func (s *server) goingMembership() *identity.Membership {
	people, cookies := s.deps.Identity.(identity.CookieIdentity)
	if !cookies {
		return nil
	}
	return people.Membership
}

// goingMembershipConfirmed is the membership check with no transaction open: identity's
// Membership.Confirm, which reads through the people store's own pool and may refresh the
// person's sign-in with the issuer over HTTP.
func (s *server) goingMembershipConfirmed(ctx context.Context, _ queryer, login string) error {
	membership := s.goingMembership()
	if membership == nil {
		return nil
	}
	_, err := membership.Confirm(ctx, login)
	if errors.Is(err, identity.ErrNoIdentity) {
		return goingGrantEnded{Reason: goingGrantMembershipEnded}
	}
	return err
}

// goingRecordedPeople is a people store that reads a membership through a caller's transaction,
// as peoplestore.PgPeopleStore does.
type goingRecordedPeople interface {
	MembershipOn(ctx context.Context, q store.Queryer, email string) (auth.PersonMembership, bool, error)
}

// goingMembershipRecorded is the membership check inside a write transaction, q, which may not
// leave Postgres: no confirmation, which can refresh the sign-in with the issuer over HTTP, but the
// person's membership as q reads it from their people store, judged as Membership.Confirm judges it
// before it would refresh. No row, or no refresh token that opens, as the end of a sign-in or a
// sign-in under a signing key this deployment does not hold leaves it, is goingGrantMembershipEnded,
// as Confirm answers it; a confirmation that no longer stands (identity.ConfirmationStands) is
// identity.ErrSignInUnavailable, as Confirm answers one it could not renew, so the next call
// confirms it again before its transaction.
func (s *server) goingMembershipRecorded(ctx context.Context, q queryer, login string) error {
	membership := s.goingMembership()
	if membership == nil {
		return nil
	}
	if s.beforeGoingMembershipRecheck != nil {
		s.beforeGoingMembershipRecheck(ctx, login)
	}
	people, recorded := membership.People.(goingRecordedPeople)
	if !recorded {
		return errors.New("the people store cannot read a membership inside a transaction")
	}
	person, found, err := people.MembershipOn(ctx, q, login)
	switch {
	case err != nil:
		return err
	case !found || person.RefreshToken == "":
		return goingGrantEnded{Reason: goingGrantMembershipEnded}
	case !identity.ConfirmationStands(person):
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
func (s *server) goingTokenCaller(ctx context.Context, check goingGrantCheck, grant goingGrant, run string) (resolvedCaller, error) {
	if grant.token == nil {
		return resolvedCaller{}, goingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	var owner, name string
	var scopes []string
	var revokedAt *time.Time
	var expired bool
	// Read the clock after locking the token, so a wait cannot extend its lifetime.
	err := check.q.QueryRow(ctx, `
		with current_token as materialized (
			select owner, name, scopes, revoked_at, expires_at
			from agent_tokens
			where id = $1::uuid`+check.lock()+`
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
