package contracts

import "fmt"

// CITopicPrefix begins every subject of the CI lane, notifications.ci.<owner>.<repo>.<kind>. The
// hub's CI events stream captures these subjects alone (topology.CIEventsStream), and the
// notification stream none of them, so no session's consumer is handed one and no session wakes
// on one.
const CITopicPrefix = "notifications.ci."

// GithubWorkflowJob is delivered only to the isolated CI stream.
const GithubWorkflowJob = "workflow_job"

// GithubCISubject is the CI-lane subject of an event of kind from the repository owner/repo, each
// of the two made one subject token as the GitHub lane makes them (SanitizeSubjectSegment).
func GithubCISubject(owner, repo, kind string) string {
	return CITopicPrefix + SanitizeSubjectSegment(owner) + "." + SanitizeSubjectSegment(repo) + "." + kind
}

// GithubCIEnvelope retains the original bytes of a verified delivery. In
// particular, identifiers in the raw JSON never pass through float64.
func GithubCIEnvelope(input GithubEnvelopeInput, raw []byte) Envelope {
	owner, repo := githubRepo(input.Body)
	kind := input.Event
	status := nestedString(input.Body, kind, "status")
	if conclusion := nestedString(input.Body, kind, "conclusion"); conclusion != "" {
		status += "/" + conclusion
	}
	idField := "id"
	if kind == GithubWorkflowJob {
		idField = "run_id"
	}
	return Envelope{
		EventID:       input.EventID,
		Source:        "github",
		SourceEventID: input.Delivery,
		Topic:         GithubCISubject(owner, repo, kind),
		DedupeKey:     "github." + input.Delivery,
		IssuedAt:      NowMillis(),
		PayloadSummary: OneLineSummary(fmt.Sprintf("%s %s %s/%s: %s run %s %s",
			kind, stringValue(input.Body["action"]), owner, repo,
			first(nestedString(input.Body, kind, "name"), 90),
			nestedNumberString(input.Body, kind, idField), status)),
		Payload: string(raw),
		TraceID: input.TraceID,
	}
}
