package contracts

import "fmt"

// CITopicPrefix begins every subject of the CI lane, notifications.ci.<owner>.<repo>.<kind>. The
// hub's CI events stream captures these subjects alone (topology.CIEventsStream), and the
// notification stream none of them, so no session's consumer is handed one and no session wakes
// on one.
const CITopicPrefix = "notifications.ci."

// GithubWorkflowJob is the GitHub event the CI lane carries: each action of each job of each
// workflow run, of every repository whose webhook delivers it.
const GithubWorkflowJob = "workflow_job"

// GithubCISubject is the CI-lane subject of an event of kind from the repository owner/repo, each
// of the two made one subject token as the GitHub lane makes them (SanitizeSubjectSegment).
func GithubCISubject(owner, repo, kind string) string {
	return CITopicPrefix + SanitizeSubjectSegment(owner) + "." + SanitizeSubjectSegment(repo) + "." + kind
}

// GithubWorkflowJobEnvelope is the CI-lane envelope of one workflow_job delivery: raw is the body
// as GitHub sent it, whose signature the webhook route checked over these bytes, and input.Body
// is the same body decoded. The payload is raw whole, so a reader of the stream reads every field
// GitHub sent; the summary names the action, the repository, the job and its status. The dedupe
// key is the GitHub lane's, github.<delivery>, which the CI lane publishes as its message id.
func GithubWorkflowJobEnvelope(input GithubEnvelopeInput, raw []byte) Envelope {
	owner, repo := githubRepo(input.Body)
	status := nestedString(input.Body, "workflow_job", "status")
	if conclusion := nestedString(input.Body, "workflow_job", "conclusion"); conclusion != "" {
		status += "/" + conclusion
	}
	return Envelope{
		EventID:       input.EventID,
		Source:        "github",
		SourceEventID: input.Delivery,
		Topic:         GithubCISubject(owner, repo, GithubWorkflowJob),
		DedupeKey:     "github." + input.Delivery,
		IssuedAt:      NowMillis(),
		PayloadSummary: OneLineSummary(fmt.Sprintf("workflow_job %s %s/%s: %s run %s %s",
			stringValue(input.Body["action"]), owner, repo,
			first(nestedString(input.Body, "workflow_job", "name"), 90),
			nestedNumberString(input.Body, "workflow_job", "run_id"), status)),
		Payload: string(raw),
		TraceID: input.TraceID,
	}
}
