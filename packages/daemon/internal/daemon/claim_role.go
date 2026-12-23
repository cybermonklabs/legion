package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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

func planRoleIn(tx pgx.Tx) planRoleReader {
	records := record.NewStore()
	return func(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
		defined, found, err := records.PlanRoleOf(ctx, tx, issue, string(role))
		if err != nil {
			return record.PlanRole{}, false, fmt.Errorf("the role %s of the plan of %s: %w", role, issue, err)
		}
		return defined, found, nil
	}
}

func planRoleOf(st *store.Store) planRoleReader {
	if st == nil {
		return nil
	}
	return planRoleOnPool(st.Pool())
}

func planRoleOnPool(pool *store.Pool) planRoleReader {
	return func(ctx context.Context, issue string, role claim.Role) (defined record.PlanRole, found bool, err error) {
		err = store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			defined, found, err = planRoleIn(tx)(ctx, issue, role)
			return err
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

func resolveClaimRole(ctx context.Context, read planRoleReader, roleOf func(claim.Role) (config.Role, bool),
	backendFor func(claim.Role) runtime.Backend, issue string, role claim.Role) (claimRole, error) {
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
	var d stepplan.Deployment
	var apps appauth.DeploymentApps
	if roleOf != nil {
		if deployed, defined := roleOf(role); defined {
			d.Roles = map[string]stepplan.RoleDef{string(role): deployed.Def(backend)}
			apps = deploymentApps([]config.Role{deployed})
		}
	}
	resolved := claimRole{commits: d.CommitsInPhase(role, planned)}
	resolved.def, resolved.source = stepplan.RoleOf(string(role), planned, d)
	if resolved.source == stepplan.SourcePlan {
		resolved.prompt = planned.Prompt
	} else {
		resolved.def.Backend = string(backend)
	}
	if resolved.source != stepplan.SourceNone {
		app, err := appauth.AppRoleFor(role, apps, appauth.Planned{Defines: resolved.source == stepplan.SourcePlan, Type: resolved.def.Type})
		if err != nil {
			return claimRole{}, err
		}
		resolved.app = app
	}
	return resolved, nil
}

func roleApps(deployed appauth.DeploymentApps, read planRoleReader) appauth.RoleApps {
	return appauth.RoleApps{Deployed: deployed, Plan: func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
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

type roleBackend func(ctx context.Context, issue string, role claim.Role) (runtime.Backend, error)

func roleBackends(backendFor func(claim.Role) runtime.Backend, read planRoleReader) roleBackend {
	return func(ctx context.Context, issue string, role claim.Role) (runtime.Backend, error) {
		backend := backendFor(role)
		if runtime.Of(backend) == runtime.BackendOmp {
			return backend, nil
		}
		_, found, err := read.of(ctx, issue, role)
		if err != nil {
			return "", fmt.Errorf("the harness of %s on %s: %w", role, issue, err)
		}
		if stepplan.Overrides(string(role), found) {
			return runtime.BackendOmp, nil
		}
		return backend, nil
	}
}
