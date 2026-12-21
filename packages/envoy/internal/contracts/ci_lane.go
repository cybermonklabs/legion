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

// GithubCISubject is the CI-lane subject of an event of kind from the repository owner/repo, each
// of the two made one subject token as the GitHub lane makes them (SanitizeSubjectSegment).
func GithubCISubject(owner, repo, kind string) string {
	return CITopicPrefix + SanitizeSubjectSegment(owner) + "." + SanitizeSubjectSegment(repo) + "." + kind
}

// GithubCIEnvelope is the CI-lane envelope of one delivery of input.Event, a CI-lane event
// (IsCILaneEvent): raw is the body as GitHub sent it, whose signature the webhook route checked
// over these bytes, and input.Body is the same body decoded. The payload is raw whole, so a reader
// of the stream reads every field GitHub sent; the summary names the action, the repository, the
// job or the run, and its status. The dedupe key is the GitHub lane's, github.<delivery>.
func GithubCIEnvelope(input GithubEnvelopeInput, raw []byte) Envelope {
	owner, repo := githubRepo(input.Body)
	item := githubCIEnvelope(input, GithubCISubject(owner, repo, input.Event), githubCISummary(input.Event, stringValue(input.Body["action"]), input.Body))
	item.Payload = string(raw)
	return item
}

// GithubCIMarkerEnvelope is the CI-lane envelope that stands for a delivery of a CI-lane event
// whose envelope (GithubCIEnvelope) the hub cannot take whole: on the same subject and key, its
// payload is a GithubCIMarker naming the delivery, the repository, the job or the run, its run's
// attempt and its head commit, with bodyBytes, the size of the body GitHub sent, and reason, why
// the body is left out.
func GithubCIMarkerEnvelope(input GithubEnvelopeInput, bodyBytes int, reason string) Envelope {
	owner, repo := githubRepo(input.Body)
	return githubCIMarkerEnvelope(input, GithubCISubject(owner, repo, input.Event), stringValue(input.Body["action"]), bodyBytes, reason)
}
