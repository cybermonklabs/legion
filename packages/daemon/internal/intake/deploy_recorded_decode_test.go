package intake

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

var deployRecordedPayload = map[string]any{"repo": "acme/widgets", "program": "widgets-api",
	"commit": strings.Repeat("b", 40), "deployed_at": "2027-01-02T10:00:00+01:00", "source": "route"}

var deployRecordedFact = DispatchDeployRecorded{Key: "LEGION-7", Seq: 12, Repo: "acme/widgets", Program: "widgets-api",
	Commit: strings.Repeat("b", 40), DeployedAt: time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)}

func deployEventOf(t *testing.T, issue string, payload map[string]any) []byte {
	t.Helper()
	event := dispatchEventJSON(t, DeployRecordedEventType, map[string]any{"kind": "system", "id": "deploy-fan-out"}, payload)
	var fields map[string]any
	if err := json.Unmarshal(event, &fields); err != nil {
		t.Fatal(err)
	}
	fields["issue_key"] = issue
	edited, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return edited
}

func storedDeployEvent(event []byte) taskIssueEventReader {
	return func(context.Context, string, int64) (json.RawMessage, bool, error) { return event, true, nil }
}

var deployHint = IssueHint{Issue: "LEGION-7", Revision: 12, Event: 40, Kind: DeployRecordedEventType}

func TestADeployRecordedEventIsAFactOfItsIssue(t *testing.T) {
	t.Parallel()
	system := map[string]any{"kind": "system", "id": "deploy-fan-out"}
	if live := decodeEvent(t, DeployRecordedEventType, system, deployRecordedPayload); !reflect.DeepEqual(live.Fact, deployRecordedFact) || len(live.Unread) != 0 {
		t.Errorf("the notification decoded to %#v, unread %q; want %#v", live.Fact, live.Unread, deployRecordedFact)
	}
	if logged := decodeLoggedEvent(t, DeployRecordedEventType, system, deployRecordedPayload); !reflect.DeepEqual(logged.Fact, deployRecordedFact) {
		t.Errorf("the event read from the log decoded to %#v, want %#v", logged.Fact, deployRecordedFact)
	}
	hint, err := dispatchIssueEventHint("LEGION", "notifications.dispatch.issue.LEGION-7."+DeployRecordedEventType, "", "LEGION-7", 40,
		deployEventOf(t, "LEGION-7", deployRecordedPayload))
	if err != nil || hint != deployHint {
		t.Fatalf("the issue worker's hint = %+v, %v; want %+v", hint, err, deployHint)
	}
	fact, err := ReadTaskIssueFact(t.Context(), storedDeployEvent(deployEventOf(t, "LEGION-7", deployRecordedPayload)), hint)
	if err != nil || !reflect.DeepEqual(fact, deployRecordedFact) {
		t.Errorf("the issue worker read the stored event as %#v, %v; want %#v", fact, err, deployRecordedFact)
	}
}

func TestADeployRecordedEventOfAnotherIssueIsRefused(t *testing.T) {
	t.Parallel()
	other := deployEventOf(t, "LEGION-8", deployRecordedPayload)
	subject := "notifications.dispatch.issue.LEGION-7." + DeployRecordedEventType
	if decoded, err := decodeMessage(subject, "LEGION", envelopeJSON(t, "dispatch-40", "dispatch", string(other)), nil); err == nil ||
		!strings.Contains(err.Error(), "disagrees") {
		t.Errorf("the notification on LEGION-7's topic of LEGION-8's event decoded to %#v, %v; want a refusal that names the disagreement", decoded.Fact, err)
	}
	if hint, err := dispatchIssueEventHint("LEGION", subject, "", "LEGION-7", 40, other); err == nil {
		t.Errorf("the issue worker took LEGION-8's event on LEGION-7's topic as %+v, want a refusal", hint)
	}
	if fact, err := ReadTaskIssueFact(t.Context(), storedDeployEvent(other), deployHint); err == nil {
		t.Errorf("the issue worker read LEGION-8's stored event for LEGION-7's hint as %#v, want a refusal", fact)
	}
}

func TestADeployRecordedEventWithoutItsDeployIsNoFact(t *testing.T) {
	t.Parallel()
	system := map[string]any{"kind": "system", "id": "deploy-fan-out"}
	for _, field := range []string{"repo", "program", "commit", "deployed_at"} {
		payload := map[string]any{}
		for key, value := range deployRecordedPayload {
			if key != field {
				payload[key] = value
			}
		}
		if decoded := decodeEvent(t, DeployRecordedEventType, system, payload); decoded.Fact != nil || len(decoded.Unread) != 1 {
			t.Errorf("a deploy.recorded with no %s decoded to %#v, unread %q; want no fact and one unread note", field, decoded.Fact, decoded.Unread)
		}
	}
}
