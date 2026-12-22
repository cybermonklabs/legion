package enroll

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"
)

var (
	ErrGitHubRoleStepInvalid = errors.New("invalid GitHub role step")
	ErrGitHubRoleStepChanged = errors.New("the previous GitHub role step does not match")
)

type GitHubRoleStep struct {
	Step         string `json:"step"`
	PreviousStep string `json:"previous_step"`
	Role         string `json:"role"`
	Active       bool   `json:"active"`
}

// SetGitHubRoleStep records a daemon's assignment, not a role claimed by a session.
// Match the previous step on starts and the exact current step on ends.
func (s *Service) SetGitHubRoleStep(ctx context.Context, cred Credential, id string, in GitHubRoleStep) error {
	if !validGitHubStep(in.Step) || (in.PreviousStep != "" && !validGitHubStep(in.PreviousStep)) ||
		(in.Active && !validGitHubRole(in.Role)) || (!in.Active && (in.Role != "" || in.PreviousStep != "")) {
		return ErrGitHubRoleStepInvalid
	}
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)

	if err := s.lockGitHubRoleEnrollment(ctx, tx, cred, id); err != nil {
		return err
	}

	if !in.Active {
		if _, err := tx.Exec(ctx, `update github_role_steps set active=false where enrollment_id=$1 and step=$2 and active`, id, in.Step); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	var currentStep, currentRole string
	var active bool
	err = tx.QueryRow(ctx, `select step, role, active from github_role_steps where enrollment_id=$1`, id).
		Scan(&currentStep, &currentRole, &active)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if currentStep == in.Step {
		if active && currentRole == in.Role {
			return tx.Commit(ctx)
		}
		return ErrGitHubRoleStepChanged
	}
	if currentStep != in.PreviousStep {
		return ErrGitHubRoleStepChanged
	}
	if _, err := tx.Exec(ctx, `insert into github_role_steps (enrollment_id, step, role, active) values ($1,$2,$3,true)
		on conflict (enrollment_id) do update set step=excluded.step, role=excluded.role, active=true`, id, in.Step, in.Role); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// GitHubRoleStepState recovers the predecessor from Cipher after a daemon restart.
func (s *Service) GitHubRoleStepState(ctx context.Context, cred Credential, id string) (GitHubRoleStep, error) {
	tx, err := s.Store.Pool.Begin(ctx)
	if err != nil {
		return GitHubRoleStep{}, err
	}
	defer tx.Rollback(ctx)
	if err := s.lockGitHubRoleEnrollment(ctx, tx, cred, id); err != nil {
		return GitHubRoleStep{}, err
	}
	var state GitHubRoleStep
	err = tx.QueryRow(ctx, `select step, role, active from github_role_steps where enrollment_id=$1`, id).
		Scan(&state.Step, &state.Role, &state.Active)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return GitHubRoleStep{}, err
	}
	return state, tx.Commit(ctx)
}

func (s *Service) lockGitHubRoleEnrollment(ctx context.Context, tx pgx.Tx, cred Credential, id string) error {
	var launcherSubject, launcherService, podAccount *string
	var live bool
	err := tx.QueryRow(ctx, `select c.subject, c.service, e.subject,
		e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
		from enrollments e join launcher_credentials c on c.id=e.launcher_credential_id
		where e.id=$1 and e.kind='pod' and nullif(e.claim,'') is not null for update of e`, id).
		Scan(&launcherSubject, &launcherService, &podAccount, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotLive
	}
	if err != nil {
		return err
	}
	if podAccount == nil || ownPod(cred, *podAccount) || !s.sameLauncher(cred, launcherSubject, launcherService, podAccount) {
		return ErrNotEnrollingCredential
	}
	if !live {
		return ErrNotLive
	}
	return nil
}

func validGitHubStep(s string) bool {
	return len(s) > 0 && len(s) <= 255 && !strings.ContainsAny(s, "\x00\r\n")
}

func validGitHubRole(role string) bool {
	switch role {
	case "architect", "controller", "implementer", "merger", "planner", "reviewer", "tester":
		return true
	default:
		return false
	}
}
