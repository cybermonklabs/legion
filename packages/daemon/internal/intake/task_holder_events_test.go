package intake

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
)

func TestDispatchWakesTheHolderOfATaskAtEachEventTheDaemonRereadsAnIssueFor(t *testing.T) {
	t.Parallel()
	type event struct{ kind, payload string }
	events := []event{
		{"issue.updated", `{"changed":["status"],"status":"todo"}`},
		{"issue.updated", `{"changed":["status"],"status":"backlog"}`},
		{"issue.updated", `{"changed":["status"],"status":"in_progress"}`},
		{"issue.updated", `{"changed":["blocked_by"]}`},
		{"issue.updated", `{"changed":["labels"],"legion_label_change":"removed"}`},
		{"issue.updated", `{"changed":["labels"],"legion_label_change":"added"}`},
		{"issue.updated", `{"changed":[],"status":"backlog","status_rights":true}`},
		{"issue.updated", `{"changed":[],"status":"backlog","status_rights":false}`},
		{"issue.updated", `{"changed":["title"],"status":"backlog"}`},
	}
	for _, kind := range slices.Concat(dispatchFactTypes, []string{report.TaskChangedEvent, report.TaskGitHubReadinessChangedEvent,
		"issue.pull_request_attribution_changed", "plan.recorded"}) {
		if kind != "issue.updated" {
			events = append(events, event{kind, `{}`})
		}
	}
	var wakeAlone []string
	for _, event := range events {
		subject := "notifications.dispatch.issue.TT.TT-1." + event.kind
		hint, err := dispatchIssueEventHint("TT", subject, subject, "TT-1", 7001,
			fmt.Appendf(nil, `{"id":7001,"seq":3,"issue_key":"TT-1","type":%q,"payload":%s}`, event.kind, event.payload))
		if err != nil {
			t.Fatalf("read the %s event %s: %v", event.kind, event.payload, err)
		}
		var update report.IssueUpdate
		if err := json.Unmarshal([]byte(event.payload), &update); err != nil {
			t.Fatal(err)
		}
		rereads, wakes := hint.Reload || hint.Lifecycle, report.ChangesIssueTasks(event.kind, update)
		if rereads && !wakes {
			t.Errorf("the daemon rereads an issue at the %s event %s, and Dispatch does not wake the holder of its task in another project", event.kind, event.payload)
		}
		if wakes && !rereads {
			wakeAlone = append(wakeAlone, strings.TrimSuffix(event.kind+" "+event.payload, " {}"))
		}
	}
	want := []string{
		"artifact.approved", "artifact.changes_requested", "issue.closed", StopReachedEventType,
		`issue.updated {"changed":["blocked_by"]}`, `issue.updated {"changed":["status"],"status":"in_progress"}`,
		"plan.recorded", report.Event,
	}
	slices.Sort(wakeAlone)
	slices.Sort(want)
	if !slices.Equal(wakeAlone, want) {
		t.Errorf("Dispatch wakes the holder at %q, where the daemon reads the event's own fact and not the whole issue; want %q", wakeAlone, want)
	}
}
