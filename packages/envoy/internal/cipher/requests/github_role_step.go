package requests

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/policy"
)

const githubSessionCapability = "GITHUB_SESSION"
const githubRoleProfilePrefix = "AIRLOCK_GITHUB_LEGION_"

var ErrGitHubRoleStepRequired = errors.New("the enrolling daemon has not authorized this GitHub role step")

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

func githubRoleProfile(role string) string {
	return githubRoleProfilePrefix + strings.ToUpper(role)
}

func (m *Machine) resolveGitHubSessionNames(ctx context.Context, enrollmentID string, names []string, target []string, narrowed bool) ([]string, string, error) {
	// A session can ask only for the capability; it cannot choose any role profile, even its own.
	if slices.ContainsFunc(names, func(name string) bool { return strings.HasPrefix(name, githubRoleProfilePrefix) }) {
		return nil, "", ErrGitHubRoleStepRequired
	}
	if !slices.Contains(names, githubSessionCapability) {
		return names, "", nil
	}
	if len(names) != 1 || len(target) != 0 || narrowed {
		return nil, "", ErrGitHubRoleStepRequired
	}
	step, role, err := activeGitHubRoleStep(ctx, m.Store.Pool, enrollmentID)
	if err != nil {
		return nil, "", err
	}
	return []string{githubRoleProfile(role)}, step, nil
}

func isGitHubRoleProfile(set *policy.Set, name string) bool {
	s, ok := set.Secrets[name]
	if !ok || s.Profile == nil || s.Profile.GitHub == nil || s.Proxy == "" {
		return false
	}
	block := s.Profile.GitHub
	return (s.Type() == policy.TypeGitHubApp || s.Type() == policy.TypeGitHubAppKMS) &&
		block.Value == "installations" && block.Repositories == nil
}
