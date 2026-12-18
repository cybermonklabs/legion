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

// GithubWorkflowJob is the GitHub event the CI lane carries.
const GithubWorkflowJob = "workflow_job"

// githubWorkflowJobEvent is a workflow_job delivery as the CI lane reads it: the action and the
// repository (GithubEventFields), and the job's id, run, name, status and head commit. No envelope
// mapper maps the event, so DecodeGithubEvent decodes it into this struct itself; the CI lane
// carries the body whole and reads these fields only for its summary and its marker.
type githubWorkflowJobEvent struct {
	GithubEventFields
	WorkflowJob struct {
		ID         GithubNumber `json:"id"`
		RunID      GithubNumber `json:"run_id"`
		Name       string       `json:"name"`
		Status     string       `json:"status"`
		Conclusion string       `json:"conclusion"`
		HeadSHA    string       `json:"head_sha"`
	} `json:"workflow_job"`
}

// workflowJobOf is body as a decoded workflow_job delivery, and an empty one for a body that is
// none, which names no repository, job or action.
func workflowJobOf(body GithubEvent) *githubWorkflowJobEvent {
	if job, ok := body.(*githubWorkflowJobEvent); ok && job != nil {
		return job
	}
	return &githubWorkflowJobEvent{}
}

// GithubCISubject is the CI-lane subject of an event of kind from the repository owner/repo, each
// of the two made one subject token as the GitHub lane makes them (SanitizeSubjectSegment).
func GithubCISubject(owner, repo, kind string) string {
	return CITopicPrefix + SanitizeSubjectSegment(owner) + "." + SanitizeSubjectSegment(repo) + "." + kind
}

// GithubWorkflowJobEnvelope is the CI-lane envelope of one workflow_job delivery: raw is the body
// as GitHub sent it, whose signature the webhook route checked over these bytes, and input.Body
// is the same body decoded (DecodeGithubEvent). The payload is raw whole, so a reader of the
// stream reads every field GitHub sent; the summary names the action, the repository, the job,
// its run and its status. The dedupe key is the GitHub lane's, github.<delivery>.
func GithubWorkflowJobEnvelope(input GithubEnvelopeInput, raw []byte) Envelope {
	job := workflowJobOf(input.Body)
	item := githubCIEnvelope(input, job, workflowJobSummary(job))
	item.Payload = string(raw)
	return item
}

// GithubCIMarker is the payload of a marker envelope (GithubCIMarkerEnvelope): the delivery it
// stands for, named without its body. BodyOmitted says why the body is left out; a reader that
// needs a fact of the body reads the named object from GitHub once.
type GithubCIMarker struct {
	BodyOmitted string `json:"body_omitted"`
	BodyBytes   int    `json:"body_bytes"`
	Event       string `json:"event"`
	Action      string `json:"action"`
	Delivery    string `json:"delivery"`
	Repository  string `json:"repository"`
	ObjectID    string `json:"object_id"`
	HeadSHA     string `json:"head_sha"`
}

// GithubCIMarkerEnvelope is the CI-lane envelope that stands for a workflow_job delivery whose
// envelope (GithubWorkflowJobEnvelope) the hub cannot take whole: on the same subject and key, its
// payload is a GithubCIMarker naming the delivery, the repository, the job and its head commit,
// with bodyBytes, the size of the body GitHub sent, and reason, why the body is left out.
func GithubCIMarkerEnvelope(input GithubEnvelopeInput, bodyBytes int, reason string) Envelope {
	job := workflowJobOf(input.Body)
	owner, repo := job.Repository.names()
	marker := GithubCIMarker{
		BodyOmitted: reason,
		BodyBytes:   bodyBytes,
		Event:       input.Event,
		Action:      job.Action,
		Delivery:    input.Delivery,
		Repository:  owner + "/" + repo,
		ObjectID:    job.WorkflowJob.ID.Text(),
		HeadSHA:     job.WorkflowJob.HeadSHA,
	}
	// A struct of strings and an int always encodes.
	payload, _ := json.Marshal(marker)
	item := githubCIEnvelope(input, job, fmt.Sprintf("workflow_job %s %s/%s: body left out, %d bytes, %s", marker.Action, owner, repo, bodyBytes, reason))
	item.Payload = string(payload)
	return item
}

func githubCIEnvelope(input GithubEnvelopeInput, job *githubWorkflowJobEvent, summary string) Envelope {
	owner, repo := job.Repository.names()
	return Envelope{
		EventID:        input.EventID,
		Source:         "github",
		SourceEventID:  input.Delivery,
		Topic:          GithubCISubject(owner, repo, GithubWorkflowJob),
		DedupeKey:      "github." + input.Delivery,
		IssuedAt:       NowMillis(),
		PayloadSummary: OneLineSummary(summary),
		TraceID:        input.TraceID,
	}
}

func workflowJobSummary(job *githubWorkflowJobEvent) string {
	owner, repo := job.Repository.names()
	status := job.WorkflowJob.Status
	if conclusion := job.WorkflowJob.Conclusion; conclusion != "" {
		status += "/" + conclusion
	}
	return fmt.Sprintf("workflow_job %s %s/%s: %s run %s %s",
		job.Action, owner, repo, first(job.WorkflowJob.Name, 90), job.WorkflowJob.RunID.Text(), status)
}
