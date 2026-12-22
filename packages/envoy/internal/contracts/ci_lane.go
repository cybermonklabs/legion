package contracts

// CITopicPrefix begins every subject of the CI lane, notifications.ci.<owner>.<repo>.<kind>. The
// hub's CI events stream captures these subjects alone (topology.CIEventsStream), and the
// notification stream none of them, so no session's consumer is handed one and no session wakes
// on one.
const CITopicPrefix = "notifications.ci."

// IsCILaneEvent reports whether event is one the CI lane carries: GithubWorkflowJob or
// GithubWorkflowRun.
func IsCILaneEvent(event string) bool {
	return event == GithubWorkflowJob || event == GithubWorkflowRun
}

// githubWorkflowJobEvent is a workflow_job delivery as the CI lane reads it: the action and the
// repository (GithubEventFields), and the job's id, run, run attempt, name, status and head commit.
// No envelope mapper maps the event, so DecodeGithubEvent decodes it into this struct itself; the
// CI lane and the delivery's copy carry the body whole and read these fields only for their
// summaries and markers (githubCIDeliveryOf).
type githubWorkflowJobEvent struct {
	GithubEventFields
	WorkflowJob struct {
		ID         GithubNumber `json:"id"`
		RunID      GithubNumber `json:"run_id"`
		RunAttempt GithubNumber `json:"run_attempt"`
		Name       string       `json:"name"`
		Status     string       `json:"status"`
		Conclusion string       `json:"conclusion"`
		HeadSHA    string       `json:"head_sha"`
	} `json:"workflow_job"`
}

// GithubCISubject is the CI-lane subject of an event of kind from the repository owner/repo, each
// of the two made one subject token as the GitHub lane makes them (SanitizeSubjectSegment).
func GithubCISubject(owner, repo, kind string) string {
	return CITopicPrefix + SanitizeSubjectSegment(owner) + "." + SanitizeSubjectSegment(repo) + "." + kind
}

// GithubCIEnvelope is the CI-lane envelope of one delivery of input.Event, a CI-lane event
// (IsCILaneEvent): raw is the body as GitHub sent it, whose signature the webhook route checked
// over these bytes, and input.Body is the same body decoded (DecodeGithubEvent). The payload is raw
// whole, so a reader of the stream reads every field GitHub sent; the summary names the action,
// the repository, the job or the run, and its status. The dedupe key is the GitHub lane's,
// github.<delivery>.
func GithubCIEnvelope(input GithubEnvelopeInput, raw []byte) Envelope {
	d := githubCIDeliveryOf(input.Body)
	owner, repo := d.repository.names()
	item := githubCIEnvelope(input, GithubCISubject(owner, repo, input.Event), d.summary(input.Event, d.action))
	item.Payload = string(raw)
	return item
}

// GithubCIMarkerEnvelope is the CI-lane envelope that stands for a delivery of a CI-lane event
// whose envelope (GithubCIEnvelope) the hub cannot take whole: on the same subject and key, its
// payload is a GithubCIMarker naming the delivery, the repository, the job or the run, its run's
// attempt and its head commit, with bodyBytes, the size of the body GitHub sent, and reason, why
// the body is left out.
func GithubCIMarkerEnvelope(input GithubEnvelopeInput, bodyBytes int, reason string) Envelope {
	d := githubCIDeliveryOf(input.Body)
	owner, repo := d.repository.names()
	return githubCIMarkerEnvelope(input, d, GithubCISubject(owner, repo, input.Event), d.action, bodyBytes, reason)
}
