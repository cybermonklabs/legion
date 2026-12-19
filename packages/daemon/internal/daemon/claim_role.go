package daemon

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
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
// nothing. It is the one guard of every read of a role of a plan (resolveClaimRole,
// readPodPlanRoles).
func (read planRoleReader) of(ctx context.Context, issue string, role claim.Role) (record.PlanRole, bool, error) {
	if read == nil || issue == "" || stepplan.IsLegionName(string(role)) {
		return record.PlanRole{}, false, nil
	}
	return read(ctx, issue, role)
}

// planRoleOf is planRoleOnPool over st's pool, as the supervisor's predicates read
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

// claimRepositoriesOf is the daemon's one read of the repositories it records for a claim
// (appauth.ClaimRepositories), each role's gh bundle names beside the repository it is built for,
// in a read-only transaction of its own on st: the repositories of the claim's issues
// (claimIssues) and of each of their recorded pull requests (record.Store.PullRequestSetsOf),
// which can be of another repository than the issue's own where the issue links one. project is
// the Dispatch project whose live records an architect's tree is read from. No store gives the nil
// reader, which records none.
func claimRepositoriesOf(st *store.Store, project string) appauth.ClaimRepositories {
	if st == nil {
		return nil
	}
	pool, records := st.Pool(), record.NewStore()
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
			named, err = claimRepositoriesFrom(issues, sets)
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
// definition the name takes (source: Legion's or the issue's plan's, by stepplan.SourceOf), the
// plan's prompt for a role of the plan, the App it acts as (appauth.AppRoleFor), and commits,
// whether the role commits in its phase (stepplan.Deployment.CommitsInPhase), by the role of the
// name the plan in force of the issue defines, else Legion's: a review role commits nothing in its
// phase, is given the commits it reviews (specs.reviewCommits) and, on the daemon's host, its
// review environment (specs.reviewerEnvironment). A role nobody defines resolves with source
// SourceNone and no App, and its launch is refused (specs.rolePromptPaths).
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
// takes is stepplan.RoleOf's, on the harness backendFor names; a role of a plan runs on Oh My Pi
// whatever backendFor says of its name.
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

// roleApps is what every reader of a claim's App asks (appauth.RoleApps): read, the reader of a
// role of a plan, read for the role's type (planRoleReader.of, so a nil read reads none), so a role
// of an issue's plan acts as the App of its type. The boot builds it once, over the store it opened
// (run's claimApps), and hands it to the workflow (workflowRuntime.roleApps, set once openWorkflow
// returns), whose identities read it, and to the runtime it builds (openSupervision), whose gh
// credential and each walk's memo of bundles read it; a launch builds it from the same parts for
// its role identities (specs.roleIdentities).
func roleApps(read planRoleReader) appauth.RoleApps {
	return appauth.RoleApps{Plan: func(ctx context.Context, issue string, role claim.Role) (appauth.Planned, error) {
		defined, found, err := read.of(ctx, issue, role)
		if err != nil {
			return appauth.Planned{}, err
		}
		return appauth.Planned{Defines: found, Type: defined.Type}, nil
	}}
}

// roleCommits is the daemon's one reader of whether a role commits in its phase on an issue, and so
// of whether it reviews a recorded head (stepplan.RoleCommits): d's policy over Legion's roles
// (config.Config.Deployment) with the role of the name the plan in force of the issue defines, read
// through read (planRoleReader.of: no read for a role of Legion's, a claim of no issue, or a nil
// read), as the plan decides every other part of the role (resolveClaimRole). A plan's role of
// type review is then a review role, and a plan's role of any other type commits in its phase. The
// boot builds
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
