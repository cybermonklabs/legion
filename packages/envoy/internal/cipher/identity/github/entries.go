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
