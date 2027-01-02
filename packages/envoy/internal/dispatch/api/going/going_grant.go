package going

import (
	"errors"

	"net/http"

	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"time"
)

var errNoRunGrant = errors.New("api: a command-bar route was reached with no grant its caller rule built")

func grantedRun(r *http.Request) (core.GoingGrant, error) {
	grant, ok := r.Context().Value(core.RunGrantKey{}).(core.GoingGrant)
	if !ok {
		return core.GoingGrant{}, errNoRunGrant
	}
	return grant, nil
}

const (
	goingGrantSessionEnded    = "SESSION_ENDED"
	goingGrantSignInExpired   = "SIGN_IN_EXPIRED"
	goingGrantTokenRevoked    = "TOKEN_REVOKED"
	goingGrantTokenExpired    = "TOKEN_EXPIRED"
	goingGrantMembershipEnded = "MEMBERSHIP_ENDED"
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
	}
	return e.Reason + ": this run's grant no longer names its person"
}

func (s *Server) goingGrantCaller(ctx context.Context, run string, budgetEnds time.Time) (core.ResolvedCaller, error) {
	return s.goingGrantCallerChecked(ctx, s.Deps.Store.Pool, run, budgetEnds, false, refreshGoingMembership)
}

func (s *Server) GoingGrantCallerOn(ctx context.Context, q core.Queryer, run string, budgetEnds time.Time, hold bool) (core.ResolvedCaller, error) {
	return s.goingGrantCallerChecked(ctx, q, run, budgetEnds, hold, CurrentGoingMembership)
}

func (s *Server) goingGrantCallerChecked(ctx context.Context, q core.Queryer, run string, budgetEnds time.Time, hold bool, check goingMembershipCheck) (core.ResolvedCaller, error) {
	lock := ""
	if hold {
		lock = " for share"
	}
	var grant core.GoingGrant
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsGoingRunGrant, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select kind, login, generation, expires_at, token_id::text
			from going_run_grants
			where run_id = $1::uuid
		`+lock, run).Scan(&grant.Kind, &grant.Login, &grant.Generation, &grant.Expires, &grant.Token)
	}); err != nil {
		return core.ResolvedCaller{}, fmt.Errorf("read the run's grant: %w", err)
	}
	return s.grantCaller(ctx, q, store.OwnerReadsGoingRunGrant, grant, model.ActAgentCommandBar, run, budgetEnds, hold, check, lock)
}

// RunGrantCaller resolves the grant of another feature's run, which that feature keeps, with every
// check the grant of a command-bar run gets at each of its calls (goingGrantCallerChecked): a sign-in
// that still stands at its generation and expiry, a membership that still stands, an IAP sign-in
// only until budgetEnds, and an agent token its person still owns that is neither revoked nor
// expired, read under rule. The caller acts as agent in run (RunCaller).
func (s *Server) RunGrantCaller(ctx context.Context, q core.Queryer, rule ownerrule.Rule, grant core.GoingGrant, agent, run string, budgetEnds time.Time) (core.ResolvedCaller, error) {
	return s.grantCaller(ctx, q, rule, grant, agent, run, budgetEnds, false, CurrentGoingMembership, "")
}

func (s *Server) grantCaller(ctx context.Context, q core.Queryer, rule ownerrule.Rule, grant core.GoingGrant, agent, run string, budgetEnds time.Time, hold bool, check goingMembershipCheck, lock string) (core.ResolvedCaller, error) {
	switch grant.Kind {
	case core.GoingGrantSignIn:
		if err := s.GoingSignInStands(ctx, q, grant, hold, check); err != nil {
			return core.ResolvedCaller{}, err
		}
	case core.GoingGrantIAP:
		if !time.Now().Before(budgetEnds) {
			return core.ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantSignInExpired}
		}
		if err := s.goingMembershipStands(ctx, q, grant.Login, check); err != nil {
			return core.ResolvedCaller{}, err
		}
	case core.GoingGrantToken:
		return s.goingTokenCaller(ctx, q, rule, grant, agent, run, lock)
	case core.GoingGrantHeader:
	default:
		return core.ResolvedCaller{}, fmt.Errorf("the run's grant is of kind %q, which this server does not read", grant.Kind)
	}
	person := model.Actor{Kind: "user", ID: grant.Login, Credential: core.PersonCredential, Proven: true}
	return RunCaller(person, true, agent, run), nil
}

func (s *Server) GoingSignInStands(ctx context.Context, q core.Queryer, grant core.GoingGrant, hold bool, check goingMembershipCheck) error {
	people, cookies := s.Deps.Identity.(identity.CookieIdentity)
	if !cookies || people.Sessions == nil || grant.Generation == nil || grant.Expires == nil {
		return GoingGrantEnded{Reason: goingGrantSessionEnded}
	}
	if err := goingSignInCurrent(ctx, q, people.Sessions, grant); err != nil {
		return err
	}
	if people.Membership == nil {
		return nil
	}
	if err := s.goingMembershipStands(ctx, q, grant.Login, check); err != nil {
		return err
	}
	if hold {
		return goingSignInCurrent(ctx, q, people.Sessions, grant)
	}
	return nil
}

func goingSignInCurrent(ctx context.Context, q core.Queryer, sessions auth.SessionStore, grant core.GoingGrant) error {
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

type goingMembershipCheck func(*identity.Membership, context.Context, core.Queryer, string) error

func (s *Server) goingMembershipStands(ctx context.Context, q core.Queryer, login string, check goingMembershipCheck) error {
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

func refreshGoingMembership(membership *identity.Membership, ctx context.Context, _ core.Queryer, login string) error {
	_, err := membership.Confirm(ctx, login)
	return err
}

func CurrentGoingMembership(membership *identity.Membership, ctx context.Context, q core.Queryer, login string) error {
	read := membership.People.Membership
	if postgres, ok := membership.People.(*peoplestore.PgPeopleStore); ok && q != nil {
		read = func(ctx context.Context, login string) (auth.PersonMembership, bool, error) {
			return postgres.MembershipOn(ctx, q, login)
		}
	}
	return membership.ConfirmCurrent(ctx, login, read)
}
func (s *Server) goingTokenCaller(ctx context.Context, q core.Queryer, rule ownerrule.Rule, grant core.GoingGrant, agent, run, lock string) (core.ResolvedCaller, error) {
	if grant.Token == nil {
		return core.ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	token := identity.KeptToken{ID: *grant.Token}
	err := store.AsOwnerIn(ctx, q, rule, func(q store.Queryer) error {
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
		return core.ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	if err != nil {
		return core.ResolvedCaller{}, fmt.Errorf("read the run's agent token: %w", err)
	}
	if token.Revoked || model.CanonicalLogin(token.Owner) != grant.Login {
		return core.ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantTokenRevoked}
	}
	if token.Expired {
		return core.ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantTokenExpired}
	}
	person := model.Actor{Kind: "user", ID: grant.Login, Credential: core.PersonalTokenCredential(token), Proven: true}
	return RunCaller(person, true, agent, run), nil
}

func GoingBarCaller(actor model.Actor, human bool, run string) core.ResolvedCaller {
	return RunCaller(actor, human, model.ActAgentCommandBar, run)
}

// RunCaller is actor acting as agent in run, with its credential's token and scopes on the act.
func RunCaller(actor model.Actor, human bool, agent, run string) core.ResolvedCaller {
	actor.Act = runAct(actor.Credential, agent, run)
	return core.ResolvedCaller{Actor: actor, Human: human}
}

func runAct(credential *model.Credential, agent, run string) *model.ActorAct {
	act := &model.ActorAct{Agent: agent, Run: run}
	if credential != nil {
		act.TokenID, act.TokenName, act.Scopes = credential.TokenID, credential.TokenName, core.ActScopes(credential)
	}
	return act
}
