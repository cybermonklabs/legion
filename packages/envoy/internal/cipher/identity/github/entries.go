package github

import "github.com/sjawhar/envoy/internal/cipher/exchange"

// WorkflowEntry lists one GitHub workflow of one repository on one ref, and what a run of it may
// write. Repository, Workflow and Ref are required, and so are Project and Person, or Job in
// their place: nothing is wildcarded by leaving a field out, so an entry that names no ref
// matches no run rather than every one of them. Session is not required.
type WorkflowEntry struct {
	// Repository is <owner>/<name>, the repository the run belongs to.
	Repository string
	// Workflow is the workflow file's path inside the repository, such as
	// .github/workflows/release.yaml, compared exactly.
	Workflow string
	// Ref is the git ref the run is on, such as refs/heads/main, compared exactly.
	Ref string
	// Project is the one project key the minted token names.
	Project string
	// Person is who the run acts for.
	Person string
	// Job, when set, is the job list of an entry that names no person and no project: its runs'
	// tokens name the workflow, <Repository>/<Workflow>@<Ref>, as their service and carry the
	// list (BROKER_EXCHANGE_JOB_WORKFLOWS).
	Job exchange.JobProjects
	// Session, when set, is the session name every token minted for this workflow carries, as
	// the kubernetes provider's AccountEntry.Session is for an account.
	Session string
}

// DeployEntry lists one GitHub workflow of one repository on one ref whose jobs in the listed
// GitHub environments may record deploys and nothing else (BROKER_EXCHANGE_DEPLOY_WORKFLOWS).
// Every field is required. A run is the entry's only where its repository, workflow path and ref
// are the entry's, its job is written in that workflow (job_workflow_ref equals workflow_ref), and
// its token's environment claim, the GitHub environment its job names, is one of Environments,
// compared exactly. The token a run is minted names the workflow, <Repository>/<Workflow>@<Ref>,
// as its service, no person and no project, holds the OAuth scope oauthwire.ScopeDeploys and the
// project scope exchange.ProjectScopeDeploys, and writes under Session. Dispatch serves it on the
// routes its deploys list names and on its caller-introspection routes, and on no other route.
//
// It is a list of its own for the reason ResultEntry is one: a broker of a build that predates
// it reads none of its entries and mints such a run nothing, where an environment added to a
// BROKER_EXCHANGE_JOB_WORKFLOWS entry would be read by such a build as a token that writes every
// public project. A workflow is listed one way, never two (New).
type DeployEntry struct {
	// Repository is <owner>/<name>, the repository the run belongs to.
	Repository string
	// Workflow is the workflow file's path inside the repository, compared exactly.
	Workflow string
	// Ref is the git ref the run is on, compared exactly.
	Ref string
	// Environments are the GitHub environments whose jobs get the token, each a name of letters,
	// digits, '.', '_' and '-' (deployEnvironmentPattern), each once. GitHub's token names no job,
	// so the environment is the narrowest part of a run an entry can name.
	Environments []string
	// Session is the session every token minted for this workflow carries, so each record names
	// one writer.
	Session string
}

// ResultEntry lists one GitHub workflow of one repository, at one ref, whose jobs, in runs
// on each ref RefPattern matches, may write results and nothing else: the results of their
// project's spec checks (POST /api/v1/projects/{key}/results), and the result of a check of an
// issue that CI proves and whose ci_check names the run's check run (POST
// /api/v1/issues/{key}/results). Every field is required. The token a run is minted holds the
// OAuth scope oauthwire.ScopeResults and the project scope exchange.ProjectScopeResults, acts for
// Person, writes under ResultSession(Repository, Workflow), and carries the run (exchange.Claims.CI).
// A resource server accepts such a token only where it asks to, and Dispatch serves it on the
// routes its results list names and nowhere else.
//
// It is a list of its own, BROKER_EXCHANGE_RESULT_WORKFLOWS, for the reason the kubernetes
// provider's read entries are one: a broker of a build that predates it reads none of its entries
// and mints such a run nothing, where the same entry in BROKER_EXCHANGE_WORKFLOWS would read as a
// token that writes its project. A workflow is listed one way or the other, never both (New).
type ResultEntry struct {
	// Repository is the repository the run belongs to, as WorkflowEntry.Repository is.
	Repository string
	// Workflow is the workflow file's path inside the repository, compared exactly, as
	// WorkflowEntry.Workflow is: .github/workflows/ci-results.yaml, for one.
	Workflow string
	// WorkflowRef is the ref the entry takes Workflow at: a branch's ref spelled out whole,
	// refs/heads/<name>, with no wildcard (CheckWorkflowRef). It must be the repository's default
	// branch, whose copy of the workflow a push to another branch cannot change. A run is the
	// entry's only where its job is written in that copy, its job_workflow_ref exactly
	// <Repository>/<Workflow>@<WorkflowRef>, so the copy on the run's own branch, which whoever
	// pushes that branch may edit, is never the entry's workflow. A workflow on the branch reaches
	// it as a reusable workflow, uses: <Repository>/<Workflow>@<the default branch's name>.
	WorkflowRef string
	// RefPattern is the refs whose runs the entry takes, as path.Match reads a pattern, with a
	// "*" matching one segment of the ref and never a "/": refs/heads/* is every branch with no
	// "/" in its name and refs/heads/*/* every branch with one. Its first two segments are
	// literal (CheckRefPattern), so one entry never reaches branches and tags at once. Two
	// entries of one workflow may name two patterns, and a run whose ref both match is refused
	// (exchange.ErrTwoEntries).
	RefPattern string
	// Project is the one project key whose results the minted token may write.
	Project string
	// Person is who the run acts for.
	Person string
}

// resultJob is the job_workflow_ref of a job a result entry takes: its workflow's path at the
// ref it takes it at, under its repository.
func resultJob(entry ResultEntry) string {
	return entry.Repository + "/" + entry.Workflow + "@" + entry.WorkflowRef
}
