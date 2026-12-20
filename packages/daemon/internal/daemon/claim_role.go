package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// planRoleReader is the daemon's one read of a role an owner's plan defines: the role named role
// of the plan in force of issue (record.Store.PlanRoleOf, at the issue's current generation), and
// whether that plan defines one. The store kept the role when the version that defines it was
// taken, so a launch never waits on Dispatch.
type planRoleReader func(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error)

// of is read's answer for role on issue where a plan can define the role, and no role where none
// can: a role of Legion's, which no plan takes, a claim of no issue, and a nil read, which reads
// nothing. It is the one guard of every read of a role of a plan (resolveClaimRole, roleBackends,
// stallBackstopOf, readPodPlanRoles).
func (read planRoleReader) of(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
	if read == nil || issue == "" || stepplan.IsLegionName(string(role)) {
		return record.PlanRole{}, false, nil
	}
	return read(ctx, issue, role)
}

// planRoleIn is the reader for a caller that already holds tx, a transaction of the daemon's
// store: the role is read through tx, since the pool refuses a caller that holds a connection a
// second one of its own (poolguard.ErrNestedAcquire). The state's snapshot is such a caller
// (stateNoPluginInstall).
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

// planRoleOf is planRoleIn in a transaction of its own on st, as the supervisor's predicates read
// a record (launchVariants). No store, a supervisor a test builds without one, gives the nil
// reader, which reads no plan (planRoleReader.of).
func planRoleOf(st *store.Store) planRoleReader {
	if st == nil {
		return nil
	}
	return planRoleOnPool(st.Pool())
}

// planRoleOnPool reads through the caller's pool, in a read-only transaction of its own.
// The outbox uses its pool rather than opening a second store connection.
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

// claimRepositoriesOf is the daemon's one read of the repositories it records for a claim
// (appauth.ClaimRepositories), each role's gh bundle names beside the repository it is built for:
// claimRepositoriesOnPool on st's pool. No store gives the nil reader, which records none.
func claimRepositoriesOf(st *store.Store, project string) appauth.ClaimRepositories {
	if st == nil {
		return nil
	}
	return claimRepositoriesOnPool(st.Pool(), project)
}

// claimRepositoriesOnPool is claimRepositoriesOf's read, in a read-only transaction of its own on
// pool: the repositories of the claim's issues (claimIssues), of each of their recorded pull
// requests (record.Store.PullRequestSetsOf), which can be of another repository than the issue's
// own where the issue links one, and of each issue of project they are blocked by
// (claimBlockers). project is the Dispatch project whose live records an architect's tree is read
// from.
func claimRepositoriesOnPool(pool *store.Pool, project string) appauth.ClaimRepositories {
	records := record.NewStore()
	return func(ctx context.Context, issue string, role claim.Role) (named []ghrepo.Repository, err error) {
		err = store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			issues, err := claimIssues(ctx, tx, records, project, issue, role)
			if err != nil {
				return err
			}
			keys := make([]string, 0, len(issues))
			for _, one := range issues {
				keys = append(keys, one.Key)
			}
			sets, err := records.PullRequestSetsOf(ctx, tx, keys)
			if err != nil {
				return fmt.Errorf("read the pull requests of %s: %w", strings.Join(keys, ", "), err)
			}
			blockers, err := claimBlockers(ctx, tx, records, project, keys)
			if err != nil {
				return err
			}
			named, err = claimRepositoriesFrom(append(issues, blockers...), sets)
			return err
		})
		return named, err
	}
}

// claimIssues is the records a claim of role on issue works: the issue's own, and for the
// architect, which works its tree, every live record of project in the issue's tree beside it.
// An issue the store holds no record of works none.
func claimIssues(ctx context.Context, tx pgx.Tx, records record.Store, project, issue string, role claim.Role) ([]record.Issue, error) {
	own, err := records.Issue(ctx, tx, issue)
	if err != nil {
		return nil, fmt.Errorf("read the record of %s: %w", issue, err)
	}
	if own == nil {
		return nil, nil
	}
	worked := []record.Issue{*own}
	if role != claim.RoleArchitect {
		return worked, nil
	}
	live, err := records.LiveIssues(ctx, tx, project)
	if err != nil {
		return nil, fmt.Errorf("read the live records of the tree of %s: %w", issue, err)
	}
	for _, one := range live {
		if one.Tree == own.Tree && one.Key != own.Key {
			worked = append(worked, one)
		}
	}
	return worked, nil
}

// claimBlockers is the record of each issue of project that one of keys is blocked by, as the
// daemon's copy of Dispatch holds the links (record.DispatchIssueRow.Blockers), of any status: a
// role reads the work its issue waits on, a finished blocker's merged change among it, in that
// blocker's repository. A blocker of another project is left out, as is one the daemon holds no
// record of: the secrets broker refuses a token that names a repository no issue of the
// requesting project resolves to, and the daemon knows an issue's repository only from its record.
// An issue that one of keys blocks, or that is related to it in any other way, is no blocker.
func claimBlockers(ctx context.Context, tx pgx.Tx, records record.Store, project string, keys []string) ([]record.Issue, error) {
	mirrored, err := records.DispatchIssuesOf(ctx, tx, keys)
	if err != nil {
		return nil, fmt.Errorf("read what %s wait on: %w", strings.Join(keys, ", "), err)
	}
	var blockedBy []string
	for _, row := range mirrored {
		// The read also answers the rows of the blockers themselves, whose own links are no
		// claim's.
		if slices.Contains(keys, row.Key) {
			blockedBy = append(blockedBy, row.Blockers...)
		}
	}
	blockers, err := records.IssuesOf(ctx, tx, project, blockedBy)
	if err != nil {
		return nil, fmt.Errorf("read the records of the issues %s wait on: %w", strings.Join(keys, ", "), err)
	}
	return blockers, nil
}

// claimRepositoriesFrom is the repository each of issues keeps GitHub's spelling of
// (record.Issue.GitHubRepo, none where a record keeps none) and the repository of each of its
// pull requests in sets, by issue key, in that order. A spelling that is no <owner>/<name> refuses
// the read, naming the issue, as repositoriesOf refuses it.
func claimRepositoriesFrom(issues []record.Issue, sets map[string][]record.PullRequest) ([]ghrepo.Repository, error) {
	var named []ghrepo.Repository
	for _, issue := range issues {
		spellings := make([]string, 0, 1+len(sets[issue.Key]))
		if issue.GitHubRepo != "" {
			spellings = append(spellings, issue.GitHubRepo)
		}
		for _, pull := range sets[issue.Key] {
			spellings = append(spellings, pull.Repo)
		}
		for _, spelling := range spellings {
			repo, err := ghrepo.Parse("a repository the record of "+issue.Key+" names", spelling)
			if err != nil {
				return nil, err
			}
			named = append(named, repo)
		}
	}
	return named, nil
}

// claimRole is what a claim's role is on its issue, resolved once (resolveClaimRole) for
// everything a launch derives from it: its type, its model and its harness (def), whose
// definition the name takes (source: Legion's, the issue's plan's or the deployment's, by
// stepplan.SourceOf), the plan's prompt for a role of the plan (a role of the deployment runs the
// daemon's copy of its prompt file, config.RolePromptCopy), the App it acts as
// (appauth.AppRoleFor), and commits, whether the role commits in its phase
// (stepplan.Deployment.CommitsInPhase), by the role of the name the plan in force of the issue
// defines, else the deployment's, else Legion's: a review role commits nothing in its phase, is
// given the commits it reviews (specs.reviewCommits) and, on the daemon's host, its review
// environment (specs.reviewerEnvironment). A role nobody defines resolves with source SourceNone
// and no App, and its launch is refused (specs.rolePromptPaths).
type claimRole struct {
	def     stepplan.RoleDef
	source  stepplan.Source
	prompt  string
	app     appauth.AppRole
	commits bool
}

// resolveClaimRole is the one resolution of a claim's role on its issue, which the launch, its git
// identity and its addressing read. The plan is read once, through read, and only for a role that
// is none of Legion's on a claim of an issue; a nil read reads none. Whose definition the name
// takes is stepplan.RoleOf's, with the deployment's role of the name from roleOf
// (config.Config.RoleOf; nil knows none), built as the deployment builds it (config.Role.Def), on
// the harness backendFor names; a role of a plan runs on Oh My Pi whatever backendFor says of its
// name.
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

// roleApps is what every reader of a claim's App asks (appauth.RoleApps): deployed, the App of each
// role the deployment defines (deploymentApps), and read, the reader of a role of a plan, read for
// the role's type (planRoleReader.of, so a nil read reads none), so a role of an issue's plan acts
// as the App of its type. The boot builds it once, over the store it opened (run's claimApps), and
// hands it to the workflow (workflowRuntime.roleApps, set once openWorkflow returns), whose
// identities read it, and to the runtime it builds (openSupervision), whose gh credential and each
// walk's memo of bundles read it; a launch builds it from the same parts for its role identities
// (specs.roleIdentities).
func roleApps(deployed appauth.DeploymentApps, read planRoleReader) appauth.RoleApps {
	return appauth.RoleApps{Deployed: deployed, Plan: func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		defined, found, err := read.of(ctx, issue, role)
		if err != nil {
			return appauth.Planned{}, err
		}
		return appauth.Planned{Defines: found, Type: defined.Type}, nil
	}}
}

// roleCommits is the daemon's one reader of whether a role commits in its phase on an issue, and so
// of whether it reviews a recorded head (stepplan.RoleCommits): d's policy over the deployment's
// roles (config.Config.Deployment) with the role of the name the plan in force of the issue
// defines, read through read (planRoleReader.of: no read for a role of Legion's, a claim of no
// issue, or a nil read), whose type decides over d's role of the name, as the plan decides every
// other part of the role (resolveClaimRole). A plan's role of type review is then a review role as
// the deployment's is, and a plan's role of any other type commits in its phase. The boot builds
// one over its reader of the store (openSupervision) and shares it: each claim's machine
// (supervise.Deps.RoleCommits), which hands the runtime its answer in the spec of each launch
// (runtime.SpawnSpec.PhaseCommits), and the outbox's held messages, read once for each attempt
// (mergeForwardMessage, conflictRoleMessage, heldMessage.reviews). The launch and the pod-update
// walk read the plan's role once of their own (resolveClaimRole, supervision.readPodPlanRoles) and
// ask d's rule of it (stepplan.Deployment.CommitsInPhase).
func roleCommits(d stepplan.Deployment, read planRoleReader) stepplan.RoleCommits {
	return d.CommitsOf(func(ctx context.Context, issue string, role claim.Role) (stepplan.PlanRole, bool, error) {
		row, found, err := read.of(ctx, issue, role)
		return row.PlanRole(), found, err
	})
}

// roleBackend is the harness role runs on for a claim of issue (roleBackends).
type roleBackend func(ctx context.Context, issue string, role claim.Role) (runtime.Backend, error)

// roleBackends is the harness a role runs on for a claim of issue, for the readers that hold no
// resolution of the claim's role: the rule of a claim no install can move (noPluginInstall) and
// the compaction route (api.Options.Backend). A role the plan in force of issue defines runs on Oh
// My Pi, as every role of a plan does (stepplan.RoleOf), even where the deployment took its name
// and worker_backends puts the deployment's role on another harness. Every other role runs on the
// harness worker_backends names (backendFor, config.Config.BackendFor). So the plan is read only
// where it can change the answer: for a role backendFor puts on another harness than Oh My Pi,
// that is none of Legion's, on a claim of an issue; a nil read reads none. A read of the plan that
// fails is the error.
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
