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

// ResultEntry lists one GitHub workflow of one repository whose runs, on each ref RefPattern
// matches, may write the results of their project's spec checks and nothing else. Every field is
// required. The token a run is minted holds the OAuth scope oauthwire.ScopeResults and the
// project scope exchange.ProjectScopeResults, acts for Person, writes under
// ResultSession(Repository, Workflow), and carries the run (exchange.Claims.CI). A resource
// server accepts such a token only where it asks to, and Dispatch serves it on the routes its
// results list names and nowhere else.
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
