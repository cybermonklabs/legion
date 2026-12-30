package requests

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

var ErrGitHubRoleStepRequired = errors.New("the enrolling daemon has not authorized this GitHub role step")

// ErrGitHubSessionProfileAbsent leaves the worker on its owner credential route when
// Cipher has no role profile backed by stored tokens of the daemon's App.
var ErrGitHubSessionProfileAbsent = errors.New("the active role has no GitHub session profile")

var errGitHubSessionAppChanged = fmt.Errorf("%w: %w", ErrGrantNotLive, ErrGitHubSessionProfileAbsent)

// The request's step is valid only on the enrollment the daemon activated.
const githubRoleStepMatches = `(r.github_role_step is null or coalesce(
	gs.active and gs.step=r.github_role_step and r.enrollment_id=g.enrollment_id, false))`

func activeGitHubRoleStep(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, enrollmentID string) (enroll.GitHubRoleStep, error) {
	state, err := enroll.ReadGitHubRoleStep(ctx, q, enrollmentID)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !state.Active {
		return enroll.GitHubRoleStep{}, ErrGitHubRoleStepRequired
	}
	return state, err
}

func (m *Machine) resolveGitHubSessionNames(ctx context.Context, set *policy.Set, enr enrollmentRow, names, target []string, narrowed bool) ([]string, string, error) {
	if slices.Contains(names, policy.GitHubSessionCapability) {
		if (enr.Kind != "pod" && enr.Kind != "tmux") || len(names) != 1 || len(target) != 0 || narrowed {
			return nil, "", ErrGitHubRoleStepRequired
		}
		state, err := activeGitHubRoleStep(ctx, m.Store.Pool, enr.ID)
		if err != nil {
			return nil, "", err
		}
		name := set.GitHubRoleProfile(state.Role)
		if name == "" {
			return nil, "", ErrGitHubSessionProfileAbsent
		}
		served := set.Secrets[name]
		if policy.ActsAsGitHubApp(served.Type()) {
			return nil, "", fmt.Errorf("%w: %s is served from a GitHub App key, and a role's session serves only %s tokens", ErrGitHubSessionProfileAbsent, name, policy.TypeGitHubInstallations)
		}
		if !isGitHubSessionProfile(served) {
			return nil, "", ErrGitHubRoleStepRequired
		}
		if state.AppID == 0 || served.GitHubInstallationsAppID != state.AppID {
			return nil, "", ErrGitHubSessionProfileAbsent
		}
		_, source, _, err := policy.ParseTypeSource(served.Source)
		if err != nil {
			return nil, "", err
		}
		value, err := m.Secrets.Read(ctx, source, secretstore.ReadOptions{})
		if errors.Is(err, secretstore.ErrNotFound) {
			return nil, "", ErrGitHubSessionProfileAbsent
		}
		if err != nil {
			return nil, "", err
		}
		if !storedGitHubAppMatches(value, state.AppID) {
			return nil, "", ErrGitHubSessionProfileAbsent
		}
		return []string{name}, state.Step, nil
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

func isGitHubSessionProfile(s policy.Secret) bool {
	return s.Profile != nil && s.Profile.SessionPrincipal != nil && s.Profile.GitHub != nil &&
		s.Proxy != "" && s.Type() == policy.TypeGitHubInstallations &&
		s.Profile.GitHub.Value == "installations" && s.Profile.GitHub.Repositories == nil
}

func storedGitHubAppMatches(value string, appID int64) bool {
	parsed, err := secrets.ParseValue(policy.TypeGitHubInstallations, value)
	return err == nil && parsed.GitHubInstallations.AppID == appID
}

// checkGitHubSessionPrincipal runs under the policy fence and the enrollment's share lock.
func checkGitHubSessionPrincipal(ctx context.Context, tx *fencedTx, set *policy.Set, enrollmentID, name, step string) error {
	served := set.Secrets[name]
	if !isGitHubSessionProfile(served) {
		return ErrGitHubRoleStepRequired
	}
	current, err := activeGitHubRoleStep(ctx, tx, enrollmentID)
	if err != nil {
		return err
	}
	if step == "" || current.Step != step || set.GitHubRoleProfile(current.Role) != name {
		return ErrGitHubRoleStepRequired
	}
	if current.AppID == 0 || served.GitHubInstallationsAppID != current.AppID {
		return ErrGitHubSessionProfileAbsent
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
	switch err := checkGitHubSessionPrincipal(ctx, tx, set, enrollmentID, g.name, step); {
	case errors.Is(err, ErrGitHubRoleStepRequired):
		return ErrGrantNotLive
	case errors.Is(err, ErrGitHubSessionProfileAbsent):
		return errGitHubSessionAppChanged
	default:
		return err
	}
}
