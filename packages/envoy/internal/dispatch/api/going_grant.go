package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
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
	goingGrantScopeLost       = "TOKEN_SCOPE_LOST"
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
	case goingGrantScopeLost:
		return "TOKEN_SCOPE_LOST: the run's token no longer holds the person scope"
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
	readOnly   bool
	assertion  string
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
		return goingGrant{kind: goingGrantToken, login: model.CanonicalLogin(*actor.Owner), token: &token, readOnly: actor.Credential.ReadOnly}, true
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
		return goingGrant{kind: goingGrantIAP, login: login, assertion: r.Header.Get(identity.IAPAssertionHeader)}, true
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
func holdPlannerSignIn(ctx context.Context, tx pgx.Tx, run string, caller resolvedCaller) (*time.Time, *agentwire.Error) {
	if !caller.hasGoingSignIn() {
		return nil, goingAgentRefusal(agentwire.CodeGrantEnded, "typed planning needs a live sign-in")
	}
	return holdGoingCookie(ctx, tx, run)
}

func holdGoingCookie(ctx context.Context, tx pgx.Tx, run string) (*time.Time, *agentwire.Error) {
	var matches *bool
	var expires *time.Time
	batch := store.NewWriteBatch(ctx)
	batch.QueueLockWait("hold the command worker's cookie session", `
		select coalesce(g.generation = (
			select generation from user_sessions where login = g.login for share
		), false), g.expires_at
		from going_run_grants g where g.run_id = $1::uuid and g.kind = 'sign_in'
	`, run).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&matches, &expires); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	if err := batch.Send(ctx, tx); err != nil {
		return nil, goingAgentFailed(agentwire.CallCall, err)
	}
	if matches == nil {
		return nil, nil
	}
	if !*matches {
		ended := goingGrantEnded{Reason: goingGrantSessionEnded}
		return nil, &agentwire.Error{Code: agentwire.CodeGrantEnded, Reason: ended.Reason, Message: ended.Error()}
	}
	return expires, goingCookieExpiry(expires)
}

func goingCookieExpiry(expires *time.Time) *agentwire.Error {
	if expires == nil || !time.Now().Before(*expires) {
		ended := goingGrantEnded{Reason: goingGrantSignInExpired}
		return &agentwire.Error{Code: agentwire.CodeGrantEnded, Reason: ended.Reason, Message: ended.Error()}
	}
	return nil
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
func (s *server) goingTokenCaller(ctx context.Context, q queryer, grant goingGrant, run, lock string) (resolvedCaller, error) {
	if grant.token == nil {
		return resolvedCaller{}, goingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	var owner, name string
	var scopes, projects []string
	var expires time.Time
	var revokedAt *time.Time
	var expired bool
	err := q.QueryRow(ctx, `
		with current_token as materialized (
			select owner, name, scopes, projects, revoked_at, expires_at
			from agent_tokens
			where id = $1::uuid`+lock+`
		)
		select owner, name, scopes, projects, revoked_at, expires_at, expires_at <= clock_timestamp()
		from current_token
	`, *grant.token).Scan(&owner, &name, &scopes, &projects, &revokedAt, &expires, &expired)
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
		Kind: "user",
		ID:   grant.login,
		Credential: &model.Credential{
			Scopes: scopes, Projects: projects, TokenID: *grant.token, TokenName: name, TokenExpiresAt: expires,
		},
		Proven: true,
	}
	if !person.Credential.Holds(model.ScopePerson) {
		return resolvedCaller{}, goingGrantEnded{Reason: goingGrantScopeLost}
	}
	return goingBarCaller(person, true, run), nil
}

func goingBarCaller(actor model.Actor, human bool, run string) resolvedCaller {
	actor.Act = goingBarAct(actor.Credential, run)
	return resolvedCaller{actor: actor, human: human}
}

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

func (a *AgentListener) publicationContext(ctx context.Context, run string) context.Context {
	ctx = a.storeContext(ctx)
	if a.private == nil {
		return ctx
	}
	return goingrun.WithPublicationCheck(ctx, func(ctx context.Context, tx pgx.Tx) (func(context.Context, pgx.Tx) error, error) {
		deadline, err := goingrun.WorkBudgetDeadline(ctx, tx, run)
		if err != nil {
			return nil, err
		}
		return func(ctx context.Context, tx pgx.Tx) error {
			return a.markDeniedPublication(checkWorkerGrantDeadline(ctx, tx, run, deadline))
		}, nil
	})
}

func checkWorkerGrantDeadline(ctx context.Context, tx pgx.Tx, run string, workDeadline time.Time) error {
	var reason *string
	if err := tx.QueryRow(ctx, `
		select case
			when g.kind = 'sign_in' and g.expires_at <= clock_timestamp() then $2::text
			when g.kind = 'iap' and $4::timestamptz <= clock_timestamp() then $2::text
			when g.kind = 'token' and token.expires_at <= clock_timestamp() then $3::text
		end
		from going_run_grants g left join agent_tokens token on token.id = g.token_id
		where g.run_id = $1::uuid
	`, run, goingGrantSignInExpired, goingGrantTokenExpired, workDeadline).Scan(&reason); err != nil {
		return err
	}
	if reason == nil {
		return nil
	}
	ended := goingGrantEnded{Reason: *reason}
	return &agentwire.Error{Code: agentwire.CodeGrantEnded, Reason: ended.Reason, Message: ended.Error()}
}
