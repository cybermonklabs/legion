package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type planRoleReader func(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error)

func (read planRoleReader) of(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
	if issue == "" || stepplan.IsLegionName(string(role)) {
		return record.PlanRole{}, false, nil
	}
	if definition, ok := api.OperatorRepositoryRole(ctx, issue, role); ok {
		return repositoryPlanRole(issue, definition), true, nil
	}
	if read == nil {
		return record.PlanRole{}, false, nil
	}
	return read(ctx, issue, role)
}

func repositoryPlanRole(issue string, definition stepplan.PlanRole) record.PlanRole {
	return record.PlanRole{Issue: issue, Role: definition.Name, Type: definition.Type, Model: definition.Model, Prompt: definition.Prompt}
}

func (read planRoleReader) withRepositoryRoles(project string, deployment stepplan.Deployment,
	roles func(context.Context, string, []string) ([]stepplan.PlanRole, map[string]stepplan.Refusal, error)) planRoleReader {
	return func(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
		stored, found, err := read.of(ctx, issue, role)
		if found || err != nil || !claim.KeyOfProject(project, issue) || !claim.IsPlanRoleName(role) {
			return stored, found, err
		}
		definitions, refusals, err := roles(ctx, issue, []string{string(role)})
		if err != nil {
			return record.PlanRole{}, false, err
		}
		if refusal, found := refusals[string(role)]; found {
			return record.PlanRole{}, false, fmt.Errorf("repository role %s of %s: %s", role, issue, refusal.Reason)
		}
		for _, definition := range definitions {
			if definition.Name != string(role) {
				continue
			}
			if !deployment.Lists(definition.Model) {
				return record.PlanRole{}, false, fmt.Errorf("repository role %s of %s requests an unavailable model %q", role, issue, definition.Model)
			}
			return repositoryPlanRole(issue, definition), true, nil
		}
		return record.PlanRole{}, false, nil
	}
}

func planRoleOf(st *store.Store) planRoleReader {
	if st == nil {
		return nil
	}
	return planRoleOnPool(st.Pool())
}

func (read planRoleReader) withOpenPlans(st *store.Store) planRoleReader {
	if st == nil {
		return read
	}
	return func(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
		known, found, err := read.of(ctx, issue, role)
		if found || err != nil {
			return known, found, err
		}
		planned, found := st.PlannedRoleOf(issue, role)
		if !found {
			return record.PlanRole{}, false, nil
		}
		return record.PlanRole{Issue: issue, Role: string(role), Type: stepplan.Type(planned.Type), Model: planned.Model, Prompt: planned.Prompt}, true, nil
	}
}

func planRoleOnPool(pool *store.Pool) planRoleReader {
	records := record.NewStore()
	return func(ctx context.Context, issue string, role claim.Role) (defined record.PlanRole, found bool, err error) {
		err = store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			if defined, found, err = records.PlanRoleOf(ctx, tx, issue, string(role)); err != nil {
				return fmt.Errorf("the role %s of the plan of %s: %w", role, issue, err)
			}
			return nil
		})
		return defined, found, err
	}
}

type claimRole struct {
	def     stepplan.RoleDef
	source  stepplan.Source
	prompt  string
	app     appauth.AppRole
	commits bool
	// servesAs is runtime.SpawnSpec.ServesAs.
	servesAs   claim.Role
	typeServes claim.Role
}

func resolveClaimRole(ctx context.Context, read planRoleReader, backendFor func(claim.Role) runtime.Backend,
	issue string, role claim.Role) (claimRole, error) {
	var planned *stepplan.PlanRole
	row, found, err := read.of(ctx, issue, role)
	if err != nil {
		return claimRole{}, err
	}
	if found {
		defined := row.PlanRole()
		planned = &defined
	}
	backend := runtime.BackendOmp
	if backendFor != nil {
		backend = backendFor(role)
	}
	legion := stepplan.Deployment{Roles: stepplan.BuiltinRoles()}
	resolved := claimRole{commits: legion.CommitsInPhase(role, planned)}
	resolved.def, resolved.source = stepplan.RoleOf(string(role), planned, legion)
	if resolved.source == stepplan.SourcePlan {
		resolved.prompt = planned.Prompt
	} else {
		resolved.def.Backend = string(backend)
	}
	if resolved.source != stepplan.SourceNone {
		app, err := appauth.AppRoleFor(role, appauth.Planned{Defines: resolved.source == stepplan.SourcePlan, Type: resolved.def.Type})
		if err != nil {
			return claimRole{}, err
		}
		resolved.app = app
	}
	return resolved, nil
}

func roleApps(read planRoleReader) appauth.RoleApps {
	return appauth.RoleApps{Plan: func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		if task, exact := taskLaunchFrom(ctx); exact && cmp.Or(task.WorkerIssue, task.Snapshot.Issue) == issue {
			if task.generatedRetro(role) {
				return appauth.Planned{Defines: true, Type: stepplan.TypeReview}, nil
			}
			d := task.Definition
			if d.Role == string(role) && d.RolePrompt != nil {
				return appauth.Planned{Defines: true, Type: stepplan.Type(d.Type)}, nil
			}
			if d.Role == string(role) && task.Outside && task.usesRepositoryRole(role) {
				if selected := task.RepositoryRole; selected != nil && selected.Name == string(role) {
					return appauth.Planned{Defines: true, Type: selected.Type}, nil
				}
				return appauth.Planned{}, nil
			}
		}
		if role == claim.RoleRetro {
			return appauth.Planned{Defines: true, Type: stepplan.TypeReview}, nil
		}
		defined, found, err := read.of(ctx, issue, role)
		if err != nil {
			return appauth.Planned{}, err
		}
		return appauth.Planned{Defines: found, Type: defined.Type}, nil
	}}
}

// gitHubLeaseRole is the Cipher GitHub lease role that the supervisor takes for a role from lease and err,
// the answer of appauth.LeaseRoleFor. A role whose type names no lease (appauth.ErrUnknownRoleType), such as
// a type that a deployment defines, takes supervise.NoGitHubRoleStep: its worker gets no role step and keeps
// the owner route, which gives it main's credential, the App key's App or the token_command's refusal.
func gitHubLeaseRole(lease string, err error) (string, error) {
	if errors.Is(err, appauth.ErrUnknownRoleType) {
		return supervise.NoGitHubRoleStep, nil
	}
	return lease, err
}

// gitHubLeaseRoleOf is supervise.Deps.GitHubLeaseRole for apps (gitHubLeaseRole).
func gitHubLeaseRoleOf(apps appauth.RoleApps) func(context.Context, string, claim.Role) (string, error) {
	return func(ctx context.Context, issue string, role claim.Role) (string, error) {
		return gitHubLeaseRole(apps.LeaseRole(ctx, issue, role))
	}
}

func roleCommits(d stepplan.Deployment, read planRoleReader) stepplan.RoleCommits {
	return d.CommitsOf(func(ctx context.Context, issue string, role claim.Role) (stepplan.PlanRole, bool, error) {
		row, found, err := read.of(ctx, issue, role)
		return row.PlanRole(), found, err
	})
}
