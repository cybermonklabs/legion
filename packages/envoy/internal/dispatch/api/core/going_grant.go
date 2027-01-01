package core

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
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

const (
	GoingGrantSignIn = "sign_in"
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
	goingGrantMembershipHeld  = "MEMBERSHIP_HELD"
)

type GoingGrantEnded struct {
	Reason string
}

func (e GoingGrantEnded) Error() string {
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
		return GoingGrant{Kind: goingGrantToken, Login: model.CanonicalLogin(*actor.Owner), Token: &token}, true
	}
	login := model.CanonicalLogin(actor.ID)
	switch people := s.Deps.Identity.(type) {
	case identity.CookieIdentity:
		session, signed := auth.SessionFromRequest(r, people.SigningKey)
		if !signed || model.CanonicalLogin(session.Login) != login {
			return GoingGrant{}, false
		}
		return GoingGrant{Kind: GoingGrantSignIn, Login: login, Generation: &session.Generation, Expires: &session.Expires}, true
	case identity.HeaderIdentity:
		return GoingGrant{Kind: goingGrantHeader, Login: login}, true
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

func (s *Server) SignedRunGrant(w http.ResponseWriter, r *http.Request, rule CallerRule) (GoingGrant, bool) {
	actor, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return GoingGrant{}, false
	}
	grant, named := s.GoingGrantOf(r, actor, human)
	if !named || grant.Kind == goingGrantToken {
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

func (s *Server) goingGrantCaller(ctx context.Context, run string, budgetEnds time.Time) (ResolvedCaller, error) {
	return s.goingGrantCallerChecked(ctx, s.Deps.Store.Pool, run, budgetEnds, false, refreshedGoingHold, confirmGoingMembership)
}

func (s *Server) GoingGrantCallerOn(ctx context.Context, q Queryer, run string, budgetEnds time.Time, hold bool) (ResolvedCaller, error) {
	return s.goingGrantCallerChecked(ctx, q, run, budgetEnds, hold, CurrentGoingHold, CurrentGoingMembership)
}

func (s *Server) goingGrantCallerChecked(ctx context.Context, q Queryer, run string, budgetEnds time.Time, hold bool, held goingHoldCheck, confirm goingMembershipCheck) (ResolvedCaller, error) {
	lock := ""
	if hold {
		lock = " for share"
	}
	var grant GoingGrant
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsGoingRunGrant, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select kind, login, generation, expires_at, token_id::text
			from going_run_grants
			where run_id = $1::uuid
		`+lock, run).Scan(&grant.Kind, &grant.Login, &grant.Generation, &grant.Expires, &grant.Token)
	}); err != nil {
		return ResolvedCaller{}, fmt.Errorf("read the run's grant: %w", err)
	}
	switch grant.Kind {
	case GoingGrantSignIn:
		if err := s.GoingSignInStands(ctx, q, grant, hold, held, confirm); err != nil {
			return ResolvedCaller{}, err
		}
	// Only stored grants use the Identity-Aware Proxy kind.
	case goingGrantIAP:
		if !time.Now().Before(budgetEnds) {
			return ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantSignInExpired}
		}
		if err := s.goingHoldStands(ctx, q, grant.Login, held); err != nil {
			return ResolvedCaller{}, err
		}
		if err := s.goingMembershipStands(ctx, q, grant.Login, confirm); err != nil {
			return ResolvedCaller{}, err
		}
	case goingGrantToken:
		return s.goingTokenCaller(ctx, q, grant, run, lock, held)
	case goingGrantHeader:
		if err := s.goingHoldStands(ctx, q, grant.Login, held); err != nil {
			return ResolvedCaller{}, err
		}
	default:
		return ResolvedCaller{}, fmt.Errorf("the run's grant is of kind %q, which this Server does not read", grant.Kind)
	}
	person := model.Actor{Kind: "user", ID: grant.Login, Credential: personCredential, Proven: true}
	return GoingBarCaller(person, true, run), nil
}

func (s *Server) GoingSignInStands(ctx context.Context, q Queryer, grant GoingGrant, hold bool, held goingHoldCheck, confirm goingMembershipCheck) error {
	people, cookies := s.Deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Sessions == nil || grant.Generation == nil || grant.Expires == nil {
		return GoingGrantEnded{Reason: goingGrantSessionEnded}
	}
	if err := goingSignInCurrent(ctx, q, people.Sessions, grant); err != nil {
		return err
	}
	if err := s.goingHoldStands(ctx, q, grant.Login, held); err != nil {
		return err
	}
	if people.Membership == nil {
		return nil
	}
	if err := s.goingMembershipStands(ctx, q, grant.Login, confirm); err != nil {
		return err
	}
	if hold {
		return goingSignInCurrent(ctx, q, people.Sessions, grant)
	}
	return nil
}

func goingSignInCurrent(ctx context.Context, q Queryer, sessions auth.SessionStore, grant GoingGrant) error {
	read := sessions.CurrentSessionGeneration
	if postgres, ok := sessions.(*peoplestore.PgSessionStore); ok && q != nil {
		read = func(ctx context.Context, login string) (int64, bool, error) {
			return postgres.CurrentSessionGenerationOn(ctx, q, login)
		}
	}
	generation, found, err := read(ctx, grant.Login)
	if err != nil {
		return fmt.Errorf("read the generation of the person's sign-ins: %w", err)
	}
	if !found || generation != *grant.Generation {
		return GoingGrantEnded{Reason: goingGrantSessionEnded}
	}
	if !time.Now().Before(*grant.Expires) {
		return GoingGrantEnded{Reason: goingGrantSignInExpired}
	}
	return nil
}

type goingMembershipCheck func(*identity.Membership, context.Context, Queryer, string) error
type goingHoldCheck func(*Server, context.Context, Queryer, string) (bool, error)

func (s *Server) goingMembershipStands(ctx context.Context, q Queryer, login string, check goingMembershipCheck) error {
	people, cookies := s.Deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Membership == nil {
		return nil
	}
	err := check(people.Membership, ctx, q, login)
	switch {
	case errors.Is(err, identity.ErrSignInReplaced):
		return identity.ErrSignInUnavailable
	case errors.Is(err, identity.ErrNoIdentity):
		return GoingGrantEnded{Reason: goingGrantMembershipEnded}
	default:
		return err
	}
}

func (s *Server) goingHoldStands(ctx context.Context, q Queryer, login string, check goingHoldCheck) error {
	if !s.HoldsPeople() {
		return nil
	}
	held, err := check(s, ctx, q, login)
	if err != nil {
		return err
	}
	if held {
		return GoingGrantEnded{Reason: goingGrantMembershipHeld}
	}
	return nil
}

func refreshedGoingHold(s *Server, ctx context.Context, q Queryer, login string) (bool, error) {
	facts, err := personRowFactsOn(ctx, q, login)
	if err != nil {
		return false, IdentityUnavailable(err)
	}
	standing, err := s.PersonHold(ctx, login, facts)
	return standing.Held, err
}

func CurrentGoingHold(_ *Server, ctx context.Context, q Queryer, login string) (bool, error) {
	var facts identity.RowFacts
	var canRefresh bool
	if err := q.QueryRow(ctx, `select `+personRowHoldColumns+`,
		coalesce(asked.read_at - people.confirmed_at, interval '0'), asked.read_at,
		coalesce(people.sub, '') <> ''
		from (values (statement_timestamp())) as asked(read_at)
		left join people on people.email = $1`, login).
		Scan(&facts.Held, &facts.EarlierAccount, &facts.TokenStored, &facts.ConfirmedAge, &facts.ReadAt, &canRefresh); err != nil {
		return false, IdentityUnavailable(fmt.Errorf("read the people row of a credential's person: %w", err))
	}
	return identity.DecideFromRowWithoutRefresh(facts, canRefresh).Held, nil
}

func confirmGoingMembership(membership *identity.Membership, ctx context.Context, _ Queryer, login string) error {
	_, err := membership.Confirm(ctx, login)
	return err
}

func CurrentGoingMembership(membership *identity.Membership, ctx context.Context, q Queryer, login string) error {
	read := membership.People.Membership
	if postgres, ok := membership.People.(*peoplestore.PgPeopleStore); ok && q != nil {
		read = func(ctx context.Context, login string) (auth.PersonMembership, bool, error) {
			return postgres.MembershipOn(ctx, q, login)
		}
	}
	return membership.ConfirmCurrent(ctx, login, read)
}
func (s *Server) goingTokenCaller(ctx context.Context, q Queryer, grant GoingGrant, run, lock string, check goingHoldCheck) (ResolvedCaller, error) {
	if grant.Token == nil {
		return ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	token := identity.KeptToken{ID: *grant.Token}
	err := store.AsOwnerIn(ctx, q, store.OwnerReadsGoingRunGrant, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			with current_token as materialized (
				select owner, name, scopes, projects, revoked_at, expires_at
				from agent_tokens
				where id = $1::uuid`+lock+`
			)
			select owner, name, scopes, projects, revoked_at is not null, expires_at, expires_at <= clock_timestamp()
			from current_token
		`, token.ID).Scan(&token.Owner, &token.Name, &token.Scopes, &token.Projects, &token.Revoked, &token.ExpiresAt, &token.Expired)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	if err != nil {
		return ResolvedCaller{}, fmt.Errorf("read the run's agent token: %w", err)
	}
	if token.Revoked || model.CanonicalLogin(token.Owner) != grant.Login {
		return ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	if token.Expired {
		return ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantTokenExpired}
	}
	if err := s.goingHoldStands(ctx, q, grant.Login, check); err != nil {
		return ResolvedCaller{}, err
	}
	person := model.Actor{Kind: "user", ID: grant.Login, Credential: personalTokenCredential(token), Proven: true}
	return GoingBarCaller(person, true, run), nil
}

func GoingBarCaller(actor model.Actor, human bool, run string) ResolvedCaller {
	actor.Act = goingBarAct(actor.Credential, run)
	return ResolvedCaller{Actor: actor, Human: human}
}

func goingBarAct(credential *model.Credential, run string) *model.ActorAct {
	act := &model.ActorAct{Agent: model.ActAgentCommandBar, Run: run}
	if credential != nil {
		act.TokenID, act.TokenName, act.Scopes = credential.TokenID, credential.TokenName, actScopes(credential)
	}
	return act
}
