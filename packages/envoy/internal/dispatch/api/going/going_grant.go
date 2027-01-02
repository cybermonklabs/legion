package going

import (
	"errors"

	"net/http"

	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"slices"
	"strings"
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
	goingGrantSourceLost      = "SOURCE_LOST"
	goingGrantScopeMissing    = "SCOPE_MISSING"
)

func goingGrantEndCodes() []string {
	var codes []string
	for _, code := range contracts.GoingGrantEndCodes {
		codes = append(codes, code)
		if code != goingGrantScopeMissing {
			continue
		}
		for _, scope := range model.Scopes {
			codes = append(codes, code+":"+scope)
		}
	}
	return codes
}

func goingScopeEnded(answer agentwire.CallAnswer) *apirefusal.AgentRefusal {
	if answer.Challenge == nil {
		return nil
	}
	reason := goingGrantScopeMissing
	challenge, _ := strings.CutPrefix(*answer.Challenge, `Bearer error="insufficient_scope", scope="`)
	if scope := strings.TrimSuffix(challenge, `"`); slices.Contains(model.Scopes, scope) {
		reason += ":" + scope
	}
	return apirefusal.AgentError(apicode.AgentGrantEnded, GoingGrantEnded{Reason: reason}.Error(), reason)
}

type GoingGrantEnded struct {
	Reason string
}

func (e GoingGrantEnded) Error() string {
	if scope, missing := strings.CutPrefix(e.Reason, goingGrantScopeMissing+":"); missing {
		return goingGrantScopeMissing + ": the agent token this run acts with does not hold the scope " + scope +
			"; give the token that scope, or Continue with your sign-in to go on"
	}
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
	case goingGrantScopeMissing:
		return "SCOPE_MISSING: the agent token this run acts with does not hold a scope this needs; " +
			"give the token that scope, or Continue with your sign-in to go on"
	}
	return e.Reason + ": this run's grant no longer names its person"
}

func (s *Server) goingGrantCaller(ctx context.Context, run string, leaseEnds time.Time) (core.ResolvedCaller, error) {
	return s.goingGrantCallerChecked(ctx, s.Deps.Store.Pool, run, leaseEnds, false, refreshGoingMembership)
}

func (s *Server) GoingGrantCallerOn(ctx context.Context, q core.Queryer, run string, leaseEnds time.Time, hold bool) (core.ResolvedCaller, error) {
	return s.goingGrantCallerChecked(ctx, q, run, leaseEnds, hold, CurrentGoingMembership)
}

func (s *Server) goingGrantCallerChecked(ctx context.Context, q core.Queryer, run string, leaseEnds time.Time, hold bool, check goingMembershipCheck) (core.ResolvedCaller, error) {
	grant, err := ReadGoingGrant(ctx, q, run, hold)
	if err != nil {
		return core.ResolvedCaller{}, err
	}
	switch grant.Kind {
	case core.GoingGrantSignIn:
		if err := s.GoingSignInStands(ctx, q, grant, hold, check); err != nil {
			return core.ResolvedCaller{}, err
		}
	case core.GoingGrantIAP:
		if !time.Now().Before(leaseEnds) {
			return core.ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantSignInExpired}
		}
		if err := s.goingMembershipStands(ctx, q, grant.Login, check); err != nil {
			return core.ResolvedCaller{}, err
		}
	case core.GoingGrantToken:
		return s.goingTokenCaller(ctx, q, grant, run, goingShareLock(hold))
	}
	person := model.Actor{Kind: "user", ID: grant.Login, Credential: core.PersonCredential, Proven: true}
	return GoingBarCaller(person, true, run), nil
}

func ReadGoingGrant(ctx context.Context, q core.Queryer, run string, hold bool) (core.GoingGrant, error) {
	var grant core.GoingGrant
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsGoingRunGrant, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
			select kind, login, generation, expires_at, token_id::text
			from going_run_grants
			where run_id = $1::uuid
		`+goingShareLock(hold), run).Scan(&grant.Kind, &grant.Login, &grant.Generation, &grant.Expires, &grant.Token)
	}); err != nil {
		return core.GoingGrant{}, fmt.Errorf("read the run's grant: %w", err)
	}
	switch grant.Kind {
	case core.GoingGrantSignIn, core.GoingGrantIAP, core.GoingGrantToken, core.GoingGrantHeader:
		return grant, nil
	}
	return core.GoingGrant{}, fmt.Errorf("the run's grant is of kind %q, which this server does not read", grant.Kind)
}

func goingShareLock(hold bool) string {
	if hold {
		return " for share"
	}
	return ""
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
func (s *Server) goingTokenCaller(ctx context.Context, q core.Queryer, grant core.GoingGrant, run, lock string) (core.ResolvedCaller, error) {
	if grant.Token == nil {
		return core.ResolvedCaller{}, GoingGrantEnded{Reason: goingGrantTokenRevoked}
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
	return GoingBarCaller(person, true, run), nil
}

func GoingBarCaller(actor model.Actor, human bool, run string) core.ResolvedCaller {
	actor.Act = goingBarAct(actor.Credential, run)
	return core.ResolvedCaller{Actor: actor, Human: human}
}

func goingBarAct(credential *model.Credential, run string) *model.ActorAct {
	act := &model.ActorAct{Agent: model.ActAgentCommandBar, Run: run}
	if credential != nil {
		act.TokenID, act.TokenName, act.Scopes = credential.TokenID, credential.TokenName, core.ActScopes(credential)
	}
	return act
}
