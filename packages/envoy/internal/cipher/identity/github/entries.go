package github

import "github.com/sjawhar/envoy/internal/cipher/exchange"

type WorkflowEntry struct {
	Repository string
	Workflow   string
	Ref        string
	Project    string
	Person     string
	Job        exchange.JobProjects
	Session    string
}

// DeployEntry grants a recorder job, in one GitHub workflow on one ref, a token that records
// deploys and nothing else (BROKER_EXCHANGE_DEPLOY_WORKFLOWS). The signed repository name and ID,
// caller path and ref, and recorder path at that same ref must all match. The recorder is a
// reusable workflow that the caller calls, or TopLevelRecorder for a job written in the caller
// itself, whose job_workflow_ref is its workflow_ref. Where Environments is not empty, the run's
// environment claim must be present and equal one of them exactly, and each of them must be
// reserved for the recorder job; a TopLevelRecorder entry must list at least one, since the
// environment is what tells its deploying job from the workflow's other jobs. Where Events is
// not empty, the run's event_name claim must be present and equal one of them exactly.
// The token names the caller, <Repository>/<Workflow>@<Ref>, as its service, no person and no
// project, holds the OAuth scope and project scope deploys, and writes under Session. Dispatch
// serves it only on POST /api/v2/deploys, GET /api/v1/whoami and GET /api/v2/me.
//
// Neither path may be listed for another kind of token, at any ref. Multiple deploy callers
// may share the same recorder, but a recorder may not also be a caller.
type DeployEntry struct {
	// Repository is <owner>/<name>, the repository the run belongs to.
	Repository string
	// RepositoryID is the canonical positive decimal string in the signed repository_id claim.
	RepositoryID string
	// Workflow is the caller workflow's literal path inside the repository, compared exactly.
	Workflow string
	// Ref is the git ref the run is on, compared exactly.
	Ref string
	// Recorder is the reusable workflow's literal path inside the same repository, at Ref, or
	// TopLevelRecorder.
	Recorder string
	// Session is the session every token minted for this workflow carries, so each record names
	// one writer.
	Session      string
	Environments []string
	Events       []string
}

// TopLevelRecorder is the recorder of a DeployEntry whose job is written in the caller workflow
// itself.
const TopLevelRecorder = "-"

type ResultEntry struct {
	Repository  string
	Workflow    string
	WorkflowRef string
	RefPattern  string
	Project     string
	Person      string
}

func resultJob(entry ResultEntry) string {
	return entry.Repository + "/" + entry.Workflow + "@" + entry.WorkflowRef
}
