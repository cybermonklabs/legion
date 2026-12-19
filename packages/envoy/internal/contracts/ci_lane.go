package contracts

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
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

// GithubCISubject is the CI-lane subject of an event of kind from the repository owner/repo, each
// of the two made one subject token as the GitHub lane makes them (SanitizeSubjectSegment).
func GithubCISubject(owner, repo, kind string) string {
	return CITopicPrefix + SanitizeSubjectSegment(owner) + "." + SanitizeSubjectSegment(repo) + "." + kind
}

// ciRepublishInfix joins a CI-lane envelope's source_event_id and a stream sequence in the
// message id of the webhook listener's republish (CIRepublishMsgID).
const ciRepublishInfix = ".republish."

// CIRepublishMsgID is the Nats-Msg-Id the webhook listener publishes a CI-lane envelope under again
// when the CI events stream answered its publish under sourceEventID, the envelope's
// source_event_id, as a duplicate of a copy that is not the listener's own, the copy at stream
// sequence seq: <sourceEventID>.republish.<seq>, seq written in decimal. The stream also counts, in
// its duplicate window, the copies the server stores from a direct get or a pull delivery, which
// keep the headers their requester wrote, so a user can plant a delivery's id there before the
// listener publishes it; the republish stores the envelope under an id that copy does not hold. A
// republish the stream answers as a duplicate again is published under the envelope's own
// source_event_id and the new copy's sequence, never under an id of a republish.
// ParseCIRepublishMsgID is its inverse.
func CIRepublishMsgID(sourceEventID string, seq uint64) string {
	return sourceEventID + ciRepublishInfix + strconv.FormatUint(seq, 10)
}

// ParseCIRepublishMsgID is CIRepublishMsgID's inverse: it reads msgID as
// <source_event_id>.republish.<seq> and answers the source_event_id and the sequence, splitting
// msgID at its last ".republish.". It refuses (ok false) a msgID with no ".republish.", nothing
// before it, or after it anything but a stream sequence as CIRepublishMsgID writes one: a decimal
// number above zero, with no sign, no leading zero and nothing after it.
func ParseCIRepublishMsgID(msgID string) (sourceEventID string, seq uint64, ok bool) {
	at := strings.LastIndex(msgID, ciRepublishInfix)
	if at <= 0 {
		return "", 0, false
	}
	written := msgID[at+len(ciRepublishInfix):]
	seq, err := strconv.ParseUint(written, 10, 64)
	if err != nil || seq == 0 || strconv.FormatUint(seq, 10) != written {
		return "", 0, false
	}
	return msgID[:at], seq, true
}

// CIMsgIDMatches reports whether msgID, the Nats-Msg-Id header of a message stored on the CI lane,
// names the envelope the message carries, whose source_event_id is sourceEventID: a reader applies
// a message only where it does. It holds where sourceEventID is not empty and msgID is
// sourceEventID, the id every lane publish carries, or a republish id ParseCIRepublishMsgID reads as
// sourceEventID's. A message stored with no Nats-Msg-Id fails it, as the copy of a direct get asked
// for with no headers, a stream snapshot's chunk and a JetStream API answer are each stored.
func CIMsgIDMatches(msgID, sourceEventID string) bool {
	if sourceEventID == "" {
		return false
	}
	if msgID == sourceEventID {
		return true
	}
	of, _, ok := ParseCIRepublishMsgID(msgID)
	return ok && of == sourceEventID
}

// GithubCIEnvelope is the CI-lane envelope of one delivery of input.Event, a CI-lane event
// (IsCILaneEvent): raw is the body as GitHub sent it, whose signature the webhook route checked
// over these bytes, and input.Body is the same body decoded. The payload is raw whole, so a reader
// of the stream reads every field GitHub sent; the summary names the action, the repository, the
// job or the run, and its status. The dedupe key is the GitHub lane's, github.<delivery>.
func GithubCIEnvelope(input GithubEnvelopeInput, raw []byte) Envelope {
	summary := workflowJobSummary
	if input.Event == GithubWorkflowRun {
		summary = workflowRunSummary
	}
	item := githubCIEnvelope(input, summary(input.Body))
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
