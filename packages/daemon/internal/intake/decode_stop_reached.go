package intake

import (
	"encoding/json"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// StopReachedEventType is the Dispatch event that tells this daemon a stop of another project's
// issue reached one of its own. Dispatch writes it on the **recipient's** issue, so its key is of
// this daemon's project and it arrives on the local path rather than through the foreign-issue
// reader, which is a ranking watch and must not decide whether a stop is delivered.
//
// The literal is spelled here because the daemon cannot import the producer's constant:
// `contracts.DispatchIssueStopped` lives under `github.com/sjawhar/envoy/internal`, which Go's
// internal rule closes to this module. `issueEventTypes` spells its types the same way, and the
// two are kept equal by the composed proof that drives a real Dispatch, not by the compiler.
const StopReachedEventType = "issue.stopped"

// stopReachedCauses maps the causes the producer sends to the recorded cause. `ancestor` is
// deliberately absent: the producer sends the **originating** cause, because the handler picks the
// status it records from it, and a reached descendant of an unlabelled root must not record a
// backlog move. A payload naming it is a producer defect, so it is refused rather than mapped.
var stopReachedCauses = map[string]record.StopCause{
	"backlog":       record.StopBacklog,
	"label_removed": record.StopLabelRemoved,
	"cancelled":     record.StopCancelled,
}

// decodeStopReached builds the fact the cross-project stop handler takes. Every refusal here is an
// error rather than a silent skip: a dropped stop leaves an issue running that a person stopped.
func decodeStopReached(event dispatchEvent) (Fact, error) {
	var payload struct {
		By    string `json:"by"`
		BySeq int64  `json:"by_seq"`
		Cause string `json:"cause"`
	}
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return nil, fmt.Errorf("decode Dispatch stop payload of %s: %w", event.IssueKey, err)
	}
	stop := StopReached{Issue: event.IssueKey, By: payload.By, BySeq: payload.BySeq, Seq: event.Seq}
	if payload.By == "" && payload.BySeq == 0 {
		stop.By, stop.BySeq = event.IssueKey, event.Seq
	}
	if !claim.IsIssueKey(stop.By) {
		return nil, fmt.Errorf("the stop reaching %s names no issue it is the stop of: by %q", stop.Issue, stop.By)
	}
	cause, named := stopReachedCauses[payload.Cause]
	if !named {
		return nil, fmt.Errorf("the stop of %s reaching %s names the cause %q, which no producer sends",
			stop.Source(), stop.Issue, payload.Cause)
	}
	stop.Cause = cause
	if stop.BySeq <= 0 {
		return nil, fmt.Errorf("the stop of %s reaching %s carries the source sequence %d: "+
			"the fence orders stops by it, and a missing one reads as a stop already seen", stop.Source(), stop.Issue, stop.BySeq)
	}
	return stop, nil
}
