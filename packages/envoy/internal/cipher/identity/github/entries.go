package github

import "github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"

type WorkflowEntry struct {
	Repository string
	Workflow   string
	Ref        string
	Project    string
	Person     string
	Job        exchange.JobProjects
	Session    string
}

// DeployEntry grants a reusable recorder, called by one GitHub workflow on one ref, a token
// that records deploys and nothing else (BROKER_EXCHANGE_DEPLOY_WORKFLOWS). The signed repository
// name and ID, caller path and ref, and recorder path at that same ref must all match.
// The token names the caller, <Repository>/<Workflow>@<Ref>, as its service, no person and no
// project, holds the OAuth scope and project scope deploys, and writes under Session. Dispatch
// serves it only on POST /api/v1/deploys, POST /api/v2/deploys, GET /api/v1/whoami and GET /api/v2/me.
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
	// Recorder is the reusable workflow's literal path inside the same repository, at Ref.
	Recorder string
	// Session is the session every token minted for this workflow carries, so each record names
	// one writer.
	Session string
}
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
