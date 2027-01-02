package model

import (
	"cmp"
	"encoding/json"

	"github.com/cybermonklabs/legion/internal/contracts"
)

// SecondIssue is the key of the issue that an event tells its owner of, and whether it tells of one: a
// child, or the issue that recorded a result for a check of the owner. Step, plan, milestone and
// check-in reminder events name their issue there. An event that does not decode may tell of one, so it does,
// with the key that its stored JSON holds in the member where its type names that issue.
func SecondIssue(event Event) (key string, told bool) {
	switch payload := DecodedEventPayload(event).(type) {
	case ChildEventPayload:
		return payload.ChildKey, true
	case ChildStatusEventPayload:
		return payload.ChildKey, true
	case CheckResultEventPayload:
		return payload.Issue, true
	case CheckResultRetractedEventPayload:
		return payload.Issue, true
	case CheckStateChangedEventPayload:
		return payload.Issue, true
	case StepRecordedEventPayload:
		return payload.Issue, true
	case PlanRecordedEventPayload:
		return payload.Issue, true
	case MilestoneRecordedEventPayload:
		return payload.Issue, true
	case CheckInRemindedPayload:
		return payload.Issue, true
	case UndecodedEventPayload:
		field := cmp.Or(contracts.DispatchSecondIssueField(event.Type), "issue")
		_ = json.Unmarshal(StoredPayloadMembers(payload)[field], &key)
		return key, true
	default:
		return "", false
	}
}
