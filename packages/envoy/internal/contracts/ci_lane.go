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

// GithubWorkflowJob and GithubWorkflowRun are the GitHub events the CI lane carries.
const (
	GithubWorkflowJob = "workflow_job"
	GithubWorkflowRun = "workflow_run"
)

// IsCILaneEvent reports whether event is one the CI lane carries: GithubWorkflowJob or
// GithubWorkflowRun.
func IsCILaneEvent(event string) bool {
	return event == GithubWorkflowJob || event == GithubWorkflowRun
}

// githubWorkflowJobEvent is a workflow_job delivery as the CI lane reads it: the action and the
// repository (GithubEventFields), and the job's id, run, run attempt, name, status and head commit.
// No envelope mapper maps the event, so DecodeGithubEvent decodes it into this struct itself; the
// CI lane carries the body whole and reads these fields only for its summary and its marker.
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

// ciLaneObject is what the CI lane reads of a decoded CI-lane delivery: its action and repository,
// the job's or the run's id, the attempt of its run, its head commit, and the summary of its
// envelope.
type ciLaneObject struct {
	action     string
	repository GithubRepository
	id         string
	runAttempt string
	headSHA    string
	summary    string
}

// ciLaneObjectOf is what the CI lane reads of body, a delivery DecodeGithubEvent decoded: a
// workflow_run as its mapper's declaration decodes it (workflowRunEvent), or a workflow_job
// (githubWorkflowJobEvent). A body that is neither reads as an empty workflow_job, which names no
// repository, object or action.
func ciLaneObjectOf(body GithubEvent) ciLaneObject {
	switch e := body.(type) {
	case *workflowRunEvent:
		if e != nil {
			return workflowRunObject(e)
		}
	case *githubWorkflowJobEvent:
		if e != nil {
			return workflowJobObject(e)
		}
	}
	return workflowJobObject(&githubWorkflowJobEvent{})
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
	object := ciLaneObjectOf(input.Body)
	item := githubCIEnvelope(input, object, object.summary)
	item.Payload = string(raw)
	return item
}

// GithubCIMarker is the payload of a marker envelope (GithubCIMarkerEnvelope): the delivery it
// stands for, named without its body. BodyOmitted says why the body is left out; a reader that
// needs a fact of the body reads the named object from GitHub once. RunAttempt is the attempt of
// the run, or of the job's run, that the delivery belongs to: GitHub's read of a run answers its
// latest attempt, so a reader that keys a run by its repository, id and attempt reads the attempt
// here.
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
// payload is a GithubCIMarker naming the delivery, the repository, the job or the run, its run's
// attempt and its head commit, with bodyBytes, the size of the body GitHub sent, and reason, why
// the body is left out.
func GithubCIMarkerEnvelope(input GithubEnvelopeInput, bodyBytes int, reason string) Envelope {
	object := ciLaneObjectOf(input.Body)
	owner, repo := object.repository.names()
	marker := GithubCIMarker{
		BodyOmitted: reason,
		BodyBytes:   bodyBytes,
		Event:       input.Event,
		Action:      object.action,
		Delivery:    input.Delivery,
		Repository:  owner + "/" + repo,
		ObjectID:    object.id,
		RunAttempt:  object.runAttempt,
		HeadSHA:     object.headSHA,
	}
	// A struct of strings and an int always encodes.
	payload, _ := json.Marshal(marker)
	item := githubCIEnvelope(input, object, fmt.Sprintf("%s %s %s/%s: body left out, %d bytes, %s", input.Event, marker.Action, owner, repo, bodyBytes, reason))
	item.Payload = string(payload)
	return item
}

func githubCIEnvelope(input GithubEnvelopeInput, object ciLaneObject, summary string) Envelope {
	owner, repo := object.repository.names()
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

func workflowJobObject(job *githubWorkflowJobEvent) ciLaneObject {
	owner, repo := job.Repository.names()
	w := job.WorkflowJob
	status := w.Status
	if w.Conclusion != "" {
		status += "/" + w.Conclusion
	}
	return ciLaneObject{
		action: job.Action, repository: job.Repository, id: w.ID.Text(), runAttempt: w.RunAttempt.Text(), headSHA: w.HeadSHA,
		summary: fmt.Sprintf("workflow_job %s %s/%s: %s run %s %s",
			job.Action, owner, repo, first(w.Name, 90), w.RunID.Text(), status),
	}
}

func workflowRunObject(run *workflowRunEvent) ciLaneObject {
	owner, repo := run.Repository.names()
	w := run.WorkflowRun
	status := w.Status
	if w.Conclusion != "" {
		status += "/" + w.Conclusion
	}
	return ciLaneObject{
		action: run.Action, repository: run.Repository, id: w.ID.Text(), runAttempt: w.RunAttempt.Text(), headSHA: w.HeadSHA,
		summary: fmt.Sprintf("workflow_run %s %s/%s: %s run %s attempt %s %s %s",
			run.Action, owner, repo, first(w.Name, 90), w.ID.Text(), w.RunAttempt.Text(), w.Event, status),
	}
}
