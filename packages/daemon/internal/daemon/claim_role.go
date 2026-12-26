package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type planRoleReader func(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error)

func (read planRoleReader) of(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
	if read == nil || issue == "" || stepplan.IsLegionName(string(role)) {
		return record.PlanRole{}, false, nil
	}
	return read(ctx, issue, role)
}

func planRoleOf(st *store.Store) planRoleReader {
	if st == nil {
		return nil
	}
	return planRoleOnPool(st.Pool())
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
		defined, found, err := read.of(ctx, issue, role)
		if err != nil {
			return appauth.Planned{}, err
		}
		return appauth.Planned{Defines: found, Type: defined.Type}, nil
	}}
}

func roleCommits(d stepplan.Deployment, read planRoleReader) stepplan.RoleCommits {
	return d.CommitsOf(func(ctx context.Context, issue string, role claim.Role) (stepplan.PlanRole, bool, error) {
		row, found, err := read.of(ctx, issue, role)
		return row.PlanRole(), found, err
	})
}

func branchPreparationOf(st *store.Store) runtime.BranchPreparation {
	records := record.NewStore()
	return func(ctx context.Context, issue string, role claim.Role, token claim.Token) (branch string, err error) {
		err = store.TransactWith(ctx, st.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
			held, err := records.Issue(ctx, tx, issue)
			if err != nil || held == nil {
				return err
			}
			run, found, err := records.RunOfClaim(ctx, tx, issue, held.Generation, token)
			if err != nil || !found || run.Role != role || run.Mark != record.RunOpen || run.Ref.Kind() != record.PlaceStep {
				return err
			}
			planned, err := records.Plan(ctx, tx, issue, held.Generation)
			if err != nil {
				return err
			}
			branch, err = preparationOfRun(ctx, tx, records, planned, run)
			return err
		})
		return branch, err
	}
}

func preparationOfRun(ctx context.Context, tx pgx.Tx, records record.Store, planned *record.StoredPlan, run record.Run) (string, error) {
	if planned == nil || run.Ref.Kind() != record.PlaceStep {
		return "", nil
	}
	task := run.Ref.Task().String()
	row, ok := planned.TaskOf(task)
	if !ok || planned.Implements(task) {
		return "", nil
	}
	place := record.TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()}
	given, _, err := record.ResolvePreparation(ctx, tx, records, planned, run.Ref.Task(), place, run.Entry.GivenPull)
	if err != nil {
		return "", err
	}
	preparesAt := planned.PreparesAt(task, place, given)
	if run.Mark == record.RunOpen {
		preparesAt = planned.PreparesStartedStepAt(task, place, given)
	}
	if preparesAt != place.Position {
		return "", nil
	}
	return row.BranchOf(run.Ref.Issue()), nil
}
