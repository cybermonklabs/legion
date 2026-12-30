package enroll

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/legionclaim"
)

var (
	ErrGitHubRoleStepInvalid = errors.New("invalid GitHub role step")
	ErrGitHubRoleStepChanged = errors.New("the previous GitHub role step does not match")
)

type GitHubRoleStep struct {
	Step         string `json:"step"`
	PreviousStep string `json:"previous_step"`
	Role         string `json:"role"`
	AppID        int64  `json:"app_id,omitempty"`
	Active       bool   `json:"active"`
}

type gitHubRoleStepQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

// ReadGitHubRoleStep treats a successor written by an older broker as unpinned.
func ReadGitHubRoleStep(ctx context.Context, q gitHubRoleStepQuerier, enrollmentID string) (GitHubRoleStep, error) {
	var state GitHubRoleStep
	err := q.QueryRow(ctx, `select step, role, active, case when app_id_step=step then app_id else 0 end
		from github_role_steps where enrollment_id=$1`, enrollmentID).
		Scan(&state.Step, &state.Role, &state.Active, &state.AppID)
	return state, err
}

// SetGitHubRoleStep records a daemon's assignment, not a role claimed by a session.
// Match the previous step on starts and the exact current step on ends.
func (s *Service) SetGitHubRoleStep(ctx context.Context, cred Credential, id string, in GitHubRoleStep) error {
	if !validGitHubStep(in.Step) || (in.PreviousStep != "" && !validGitHubStep(in.PreviousStep)) ||
		in.AppID < 0 || (in.Active && !validGitHubRole(in.Role)) ||
		(!in.Active && (in.Role != "" || in.PreviousStep != "" || in.AppID != 0)) {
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
		if _, err := tx.Exec(ctx, `insert into github_role_step_ends (enrollment_id, step) values ($1,$2) on conflict do nothing`, id, in.Step); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update github_role_steps set active=false where enrollment_id=$1 and step=$2 and active`, id, in.Step); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	current, err := ReadGitHubRoleStep(ctx, tx, id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if current.Step == in.Step {
		if current.Active && current.Role == in.Role && current.AppID == in.AppID {
			return tx.Commit(ctx)
		}
		return ErrGitHubRoleStepChanged
	}
	if current.Step != in.PreviousStep {
		return ErrGitHubRoleStepChanged
	}
	var ended bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from github_role_step_ends where enrollment_id=$1 and step=$2)`, id, in.Step).Scan(&ended); err != nil {
		return err
	}
	if ended {
		return ErrGitHubRoleStepChanged
	}
	if current.Step != "" {
		if _, err := tx.Exec(ctx, `insert into github_role_step_ends (enrollment_id, step) values ($1,$2) on conflict do nothing`, id, current.Step); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `insert into github_role_steps (enrollment_id, step, role, active, app_id, app_id_step) values ($1,$2,$3,true,$4,$2)
		on conflict (enrollment_id) do update set step=excluded.step, role=excluded.role, active=true,
		app_id=excluded.app_id, app_id_step=excluded.app_id_step`, id, in.Step, in.Role, in.AppID); err != nil {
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
	state, err := ReadGitHubRoleStep(ctx, tx, id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return GitHubRoleStep{}, err
	}
	return state, tx.Commit(ctx)
}

func (s *Service) lockGitHubRoleEnrollment(ctx context.Context, tx pgx.Tx, cred Credential, id string) error {
	var launcherSubject, launcherService, enrolledSubject *string
	var kind string
	var live bool
	err := tx.QueryRow(ctx, `select c.subject, c.service, e.subject, e.kind,
		e.revoked_at is null and enrollment_lease_live(e.lease_expires_at)
		from enrollments e join launcher_credentials c on c.id=e.launcher_credential_id
		where e.id=$1 and e.kind in ('pod','tmux') and nullif(e.claim,'') is not null for update of e`, id).
		Scan(&launcherSubject, &launcherService, &enrolledSubject, &kind, &live)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotLive
	}
	if err != nil {
		return err
	}
	if kind == "tmux" {
		if !s.ownsTmuxLaunch(cred, enrolledSubject) {
			return ErrNotEnrollingCredential
		}
	} else if enrolledSubject == nil || ownPod(cred, *enrolledSubject) || !s.sameLauncher(cred, launcherSubject, launcherService, enrolledSubject) {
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
	return role == "controller" || legionclaim.IsRole(role)
}
