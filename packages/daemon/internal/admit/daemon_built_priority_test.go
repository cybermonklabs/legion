package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A fact built from what Dispatch sent replaces the stored priority, null included; a fact the
// daemon builds from its own record keeps it. The daemon-built path of admission these tests read
// is the held summary a newer event refreshes.

// A held, unrecorded key's summary is what release applies, and a newer event that creates no
// record refreshes it (refreshHeldSummary): the summary takes that event's priority, a newer event
// with none takes none, and an event at or behind the held summary's own sequence changes nothing.
func TestAHeldSummaryTakesANewerEventsPriorityAndKeepsItsOwnAgainstAnOlderOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		event intake.DispatchIssue
		want  record.Priority
	}{
		{name: "a newer event's P0", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 7, Priority: record.P0}, want: record.P0},
		{name: "a newer event with no priority", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 7}, want: record.NoPriority},
		{name: "an older event's P0", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 4, Priority: record.P0}, want: record.P2},
		{name: "an event at the held sequence", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 5, Priority: record.P0}, want: record.P2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admission := New(record.NewStore(), nil, 1, testProject, nil)
			admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-1": {Key: "LEGION-1", Status: "todo", Seq: 5, Priority: record.P2}}, 10)
			admission.refreshHeldSummary(tc.event)
			held, ok := stillHeld(admission)["LEGION-1"]
			if !ok {
				t.Fatal("LEGION-1 is no longer held, want it held: a refresh never releases a hold")
			}
			if held.Priority != tc.want {
				t.Errorf("the held summary after the event at sequence %d carrying %v holds %v, want %v", tc.event.Seq, tc.event.Priority, held.Priority, tc.want)
			}
		})
	}
}

// The daemon-built path of admission keeps the resolved priority, with its source, for an issue
// whose own priority is null, and a newer event's resolved priority replaces the held summary's,
// a present null included (C1 of dispatch://INFRA-5636).
func TestTheDaemonBuiltPathOfAdmissionKeepsAnInheritedPriority(t *testing.T) {
	t.Parallel()
	inherited := record.Resolved{Priority: record.P0, From: "OTHER-7", Known: true}
	for _, tc := range []struct {
		name  string
		event intake.DispatchIssue
		want  record.Resolved
	}{
		{name: "a newer event's resolved P1", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 7,
			Resolved: record.Resolved{Priority: record.P1, From: "OTHER-8", Known: true}}, want: record.Resolved{Priority: record.P1, From: "OTHER-8", Known: true}},
		{name: "a newer event's present null", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 7,
			Resolved: record.Resolved{Known: true}}, want: record.Resolved{Known: true}},
		{name: "an older event's resolved P1", event: intake.DispatchIssue{Key: "LEGION-1", Status: "backlog", Seq: 4,
			Resolved: record.Resolved{Priority: record.P1, Known: true}}, want: inherited},
	} {
		t.Run("a held summary: "+tc.name, func(t *testing.T) {
			admission := New(record.NewStore(), nil, 1, testProject, nil)
			admission.holdDeferred(map[string]intake.DispatchIssue{"LEGION-1": {Key: "LEGION-1", Status: "todo", Seq: 5, Resolved: inherited}}, 10)
			admission.refreshHeldSummary(tc.event)
			held, ok := stillHeld(admission)["LEGION-1"]
			if !ok {
				t.Fatal("LEGION-1 is no longer held, want it held: a refresh never releases a hold")
			}
			if held.Resolved != tc.want {
				t.Errorf("the held summary after the event at sequence %d holds %+v, want %+v", tc.event.Seq, held.Resolved, tc.want)
			}
		})
	}
}
