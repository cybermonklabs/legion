package intake

import (
	"encoding/json"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// StopReachedEventType is the Dispatch event that tells this daemon a stop of another project's
// issue reached one of its own. Dispatch writes it on the **recipient's** issue, so its key is of
// this daemon's project and it arrives on the local path rather than through the foreign-issue
// reader, which is a ranking watch and must not decide whether a stop is delivered.
//
// The literal is spelled here because the daemon cannot import the producer's constant:
// `contracts.DispatchIssueStopped` lives under `github.com/cybermonklabs/legion/packages/envoy/internal`, which Go's
// internal rule closes to code outside `packages/envoy`. `issueEventTypes` spells its types the same way, and the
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
// `by` and `by_seq` are both absent where Dispatch does not show this daemon the stopped issue; the
// fact then names record.HiddenAncestor at the notice's own sequence. One of them alone, or an empty
// one, has no safe default. `by_seq` is the shape that most needs saying so — a missing number
// decodes as 0, and the recipient's fence keys on `by_seq` being newer than the one it holds, so a
// zero would read as "already seen" against a second zero and drop the stop.
func decodeStopReached(event dispatchEvent) (Fact, error) {
	var payload struct {
		By    string `json:"by"`
		BySeq int64  `json:"by_seq"`
		Cause string `json:"cause"`
	}
	var source struct {
		By    json.RawMessage `json:"by"`
		BySeq json.RawMessage `json:"by_seq"`
	}
	err := json.Unmarshal(event.Payload, &payload)
	if err == nil {
		err = json.Unmarshal(event.Payload, &source)
	}
	if err != nil {
		return nil, fmt.Errorf("decode Dispatch stop payload of %s: %w", event.IssueKey, err)
	}
	if source.By == nil && source.BySeq == nil {
		payload.By, payload.BySeq = record.HiddenAncestor, event.Seq
	} else if !claim.IsIssueKey(payload.By) {
		return nil, fmt.Errorf("the stop reaching %s names no issue it is the stop of: by %q", event.IssueKey, payload.By)
	}
	cause, named := stopReachedCauses[payload.Cause]
	if !named {
		return nil, fmt.Errorf("the stop of %s reaching %s names the cause %q, which no producer sends",
			payload.By, event.IssueKey, payload.Cause)
	}
	if payload.BySeq <= 0 {
		return nil, fmt.Errorf("the stop of %s reaching %s carries the source sequence %d: "+
			"the fence orders stops by it, and a missing one reads as a stop already seen", payload.By, event.IssueKey, payload.BySeq)
	}
	return StopReached{Issue: event.IssueKey, By: payload.By, Cause: cause, BySeq: payload.BySeq, Seq: event.Seq}, nil
}
