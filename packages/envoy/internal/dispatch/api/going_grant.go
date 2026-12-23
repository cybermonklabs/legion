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

type goingGrantCheck struct {
	q    queryer
	held bool
}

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
	person := model.Actor{Kind: "user", ID: grant.login, Credential: personCredential, Proven: true}
	return goingBarCaller(person, true, run), nil
}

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

type goingRecordedPeople interface {
	MembershipOn(ctx context.Context, q store.Queryer, email string) (auth.PersonMembership, bool, error)
}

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

func (s *server) goingTokenCaller(ctx context.Context, check goingGrantCheck, grant goingGrant, run string) (resolvedCaller, error) {
	if grant.token == nil {
		return resolvedCaller{}, goingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	var owner, name string
	var scopes []string
	var revokedAt *time.Time
	var expired bool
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
