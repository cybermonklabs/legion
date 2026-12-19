package contracts

import (
	"encoding/json"
	"fmt"
)

// CITopicPrefix begins every subject of the CI lane, notifications.ci.<owner>.<repo>.<kind>. The
// hub's CI events stream captures these subjects alone (topology.CIEventsStream), and the
// notification stream none of them, so no session's consumer is handed one and no session wakes
// on one.
const CITopicPrefix = "notifications.ci."

// GithubWorkflowJob, GithubWorkflowRun and GithubCheckRun are the GitHub events the CI lane carries.
const (
	GithubWorkflowJob = "workflow_job"
	GithubWorkflowRun = "workflow_run"
	GithubCheckRun    = "check_run"
)

// IsCILaneEvent reports whether event is one the CI lane carries: GithubWorkflowJob,
// GithubWorkflowRun or GithubCheckRun.
func IsCILaneEvent(event string) bool {
	return event == GithubWorkflowJob || event == GithubWorkflowRun || event == GithubCheckRun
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
// job, the run or the check run, and its status. The dedupe key is the GitHub lane's,
// github.<delivery>.
func GithubCIEnvelope(input GithubEnvelopeInput, raw []byte) Envelope {
	summary := workflowJobSummary
	switch input.Event {
	case GithubWorkflowRun:
		summary = workflowRunSummary
	case GithubCheckRun:
		summary = checkRunSummary
	}
	item := githubCIEnvelope(input, summary(input.Body))
	item.Payload = string(raw)
	return item
}

// GithubCIMarker is the payload of a marker envelope (GithubCIMarkerEnvelope): the delivery it
// stands for, named without its body. BodyOmitted says why the body is left out; a reader that
// needs a fact of the body reads the named object from GitHub once. ObjectID is the job's, the
// run's or the check run's id. RunAttempt is the attempt of the run, or of the job's run, that the
// delivery belongs to: GitHub's read of a run answers its latest attempt, so a reader that keys a
// run by its repository, id and attempt reads the attempt here. A check run's body names no
// attempt, so its marker's RunAttempt is empty.
type GithubCIMarker struct {
	BodyOmitted string `json:"body_omitted"`
	BodyBytes   int    `json:"body_bytes"`
	Event       string `json:"event"`
	Action      string `json:"action"`
	Delivery    string `json:"delivery"`
	Repository  string `json:"repository"`
	ObjectID    string `json:"object_id"`
	RunAttempt  string `json:"run_attempt"`
	HeadSHA     string `json:"head_sha"`
}

// GithubCIMarkerEnvelope is the CI-lane envelope that stands for a delivery of a CI-lane event
// whose envelope (GithubCIEnvelope) the hub cannot take whole: on the same subject and key, its
// payload is a GithubCIMarker naming the delivery, the repository, the job, the run or the check
// run, its run's attempt and its head commit, with bodyBytes, the size of the body GitHub sent, and
// reason, why the body is left out.
func GithubCIMarkerEnvelope(input GithubEnvelopeInput, bodyBytes int, reason string) Envelope {
	owner, repo := githubRepo(input.Body)
	marker := GithubCIMarker{
		BodyOmitted: reason,
		BodyBytes:   bodyBytes,
		Event:       input.Event,
		Action:      stringValue(input.Body["action"]),
		Delivery:    input.Delivery,
		Repository:  owner + "/" + repo,
		ObjectID:    nestedNumberString(input.Body, input.Event, "id"),
		RunAttempt:  nestedNumberString(input.Body, input.Event, "run_attempt"),
		HeadSHA:     nestedString(input.Body, input.Event, "head_sha"),
	}
	// A struct of strings and an int always encodes.
	payload, _ := json.Marshal(marker)
	item := githubCIEnvelope(input, fmt.Sprintf("%s %s %s/%s: body left out, %d bytes, %s", input.Event, marker.Action, owner, repo, bodyBytes, reason))
	item.Payload = string(payload)
	return item
}

func githubCIEnvelope(input GithubEnvelopeInput, summary string) Envelope {
	owner, repo := githubRepo(input.Body)
	return Envelope{
		EventID:        input.EventID,
		Source:         "github",
		SourceEventID:  input.Delivery,
		Topic:          GithubCISubject(owner, repo, input.Event),
		DedupeKey:      "github." + input.Delivery,
		IssuedAt:       NowMillis(),
		PayloadSummary: OneLineSummary(summary),
		TraceID:        input.TraceID,
	}
}

func workflowJobSummary(body map[string]any) string {
	owner, repo := githubRepo(body)
	status := nestedString(body, "workflow_job", "status")
	if conclusion := nestedString(body, "workflow_job", "conclusion"); conclusion != "" {
		status += "/" + conclusion
	}
	return fmt.Sprintf("workflow_job %s %s/%s: %s run %s %s",
		stringValue(body["action"]), owner, repo,
		first(nestedString(body, "workflow_job", "name"), 90),
		nestedNumberString(body, "workflow_job", "run_id"), status)
}

func workflowRunSummary(body map[string]any) string {
	owner, repo := githubRepo(body)
	status := nestedString(body, "workflow_run", "status")
	if conclusion := nestedString(body, "workflow_run", "conclusion"); conclusion != "" {
		status += "/" + conclusion
	}
	return fmt.Sprintf("workflow_run %s %s/%s: %s run %s attempt %s %s %s",
		stringValue(body["action"]), owner, repo,
		first(nestedString(body, "workflow_run", "name"), 90),
		nestedNumberString(body, "workflow_run", "id"),
		nestedNumberString(body, "workflow_run", "run_attempt"),
		nestedString(body, "workflow_run", "event"), status)
}

func checkRunSummary(body map[string]any) string {
	owner, repo := githubRepo(body)
	status := nestedString(body, GithubCheckRun, "status")
	if conclusion := nestedString(body, GithubCheckRun, "conclusion"); conclusion != "" {
		status += "/" + conclusion
	}
	return fmt.Sprintf("check_run %s %s/%s: %s check run %s %s",
		stringValue(body["action"]), owner, repo,
		first(nestedString(body, GithubCheckRun, "name"), 90),
		nestedNumberString(body, GithubCheckRun, "id"), status)
}
