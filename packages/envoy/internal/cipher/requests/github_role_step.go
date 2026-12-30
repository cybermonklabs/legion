package requests

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

var ErrGitHubRoleStepRequired = errors.New("the enrolling daemon has not authorized this GitHub role step")

// ErrGitHubSessionProfileAbsent means Cipher serves the live role no GitHub session, so its worker
// keeps the GitHub route it had without one: no profile names the role, or the role's profile is
// served from a GitHub App key, whose release and first call would each ask GitHub for the App's
// installations or a token. A role's session serves only a github-installations secret's tokens,
// which a minter outside Cipher has already asked GitHub for.
var ErrGitHubSessionProfileAbsent = errors.New("the active role has no GitHub session profile")

type roleStepQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// The request's step is valid only on the enrollment the daemon activated.
const githubRoleStepMatches = `(r.github_role_step is null or coalesce(
	gs.active and gs.step=r.github_role_step and r.enrollment_id=g.enrollment_id, false))`

func activeGitHubRoleStep(ctx context.Context, q roleStepQuerier, enrollmentID string) (step, role string, err error) {
	err = q.QueryRow(ctx, `select step, role from github_role_steps where enrollment_id=$1 and active`, enrollmentID).Scan(&step, &role)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrGitHubRoleStepRequired
	}
	return
}

func (m *Machine) resolveGitHubSessionNames(ctx context.Context, set *policy.Set, enr enrollmentRow, names, target []string, narrowed bool) ([]string, string, error) {
	if slices.Contains(names, policy.GitHubSessionCapability) {
		if (enr.Kind != "pod" && enr.Kind != "tmux") || len(names) != 1 || len(target) != 0 || narrowed {
			return nil, "", ErrGitHubRoleStepRequired
		}
		step, role, err := activeGitHubRoleStep(ctx, m.Store.Pool, enr.ID)
		if err != nil {
			return nil, "", err
		}
		name := set.GitHubRoleProfile(role)
		if name == "" {
			return nil, "", ErrGitHubSessionProfileAbsent
		}
		if policy.ActsAsGitHubApp(set.Secrets[name].Type()) {
			return nil, "", fmt.Errorf("%w: %s is served from a GitHub App key, and a role's session serves only %s tokens", ErrGitHubSessionProfileAbsent, name, policy.TypeGitHubInstallations)
		}
		if !isGitHubSessionProfile(set, name) {
			return nil, "", ErrGitHubRoleStepRequired
		}
		return []string{name}, step, nil
	}
	if enr.Kind == "tmux" {
		return nil, "", ErrGitHubRoleStepRequired
	}
	for _, name := range names {
		if set.SessionPrincipal(name) != nil {
			return nil, "", ErrGitHubRoleStepRequired
		}
	}
	return names, "", nil
}

func isGitHubSessionProfile(set *policy.Set, name string) bool {
	s := set.Secrets[name]
	return s.Profile != nil && s.Profile.SessionPrincipal != nil && s.Profile.GitHub != nil &&
		s.Proxy != "" && s.Type() == policy.TypeGitHubInstallations &&
		s.Profile.GitHub.Value == "installations" && s.Profile.GitHub.Repositories == nil
}

// checkGitHubSessionPrincipal runs under the policy fence and the enrollment's share lock.
func checkGitHubSessionPrincipal(ctx context.Context, tx *fencedTx, set *policy.Set, enrollmentID, name, step string) error {
	if !isGitHubSessionProfile(set, name) {
		return ErrGitHubRoleStepRequired
	}
	currentStep, currentRole, err := activeGitHubRoleStep(ctx, tx, enrollmentID)
	if err != nil {
		return err
	}
	if step == "" || currentStep != step || set.GitHubRoleProfile(currentRole) != name {
		return ErrGitHubRoleStepRequired
	}
	return nil
}

func sessionGrantNeedsCheck(set *policy.Set, granted []requestedSecret) bool {
	return slices.ContainsFunc(granted, func(g requestedSecret) bool {
		return g.kind != nil && g.kind.SessionBound || set.SessionPrincipal(g.name) != nil
	})
}

func checkGitHubSessionGrant(ctx context.Context, tx *fencedTx, set *policy.Set, enrollmentID, requestID string, granted []requestedSecret) error {
	if len(granted) != 1 {
		return ErrGrantNotLive
	}
	g := granted[0]
	if g.kind == nil || !g.kind.SessionBound || g.gitHubAppField || set.Secrets[g.name].ProfileDigest != g.profileDigest ||
		kindLost(set.ProxyRules(), g.name, g.kind) != nil {
		return ErrGrantNotLive
	}
	if err := lockLiveEnrollment(ctx, tx, enrollmentID); errors.Is(err, pgx.ErrNoRows) {
		return ErrGrantNotLive
	} else if err != nil {
		return err
	}
	var step string
	if err := tx.QueryRow(ctx, `select coalesce(github_role_step, '') from requests where id=$1 and enrollment_id=$2`, requestID, enrollmentID).Scan(&step); errors.Is(err, pgx.ErrNoRows) {
		return ErrGrantNotLive
	} else if err != nil {
		return err
	}
	if err := checkGitHubSessionPrincipal(ctx, tx, set, enrollmentID, g.name, step); errors.Is(err, ErrGitHubRoleStepRequired) {
		return ErrGrantNotLive
	} else {
		return err
	}
}
