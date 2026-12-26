package intake

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

const scratchStatusWalk = "scratch-status-walk.json"

type capturedIssueEvent struct {
	raw        json.RawMessage
	key        string
	typ        string
	seq        int64
	actorKind  string
	status     string
	changed    []string
	hasChanged bool
}

func capturedIssueEvents(t *testing.T, name string) ([]capturedIssueEvent, int) {
	t.Helper()
	var events []capturedIssueEvent
	others := 0
	for _, raw := range readDispatchEvents(t, name) {
		var event struct {
			IssueKey string `json:"issue_key"`
			Type     string `json:"type"`
			Seq      int64  `json:"seq"`
			Actor    struct {
				Kind string `json:"kind"`
			} `json:"actor"`
			Payload map[string]json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatalf("decode an event of %s: %v", name, err)
		}
		if event.Type != "issue.created" && event.Type != "issue.updated" && event.Type != "issue.closed" {
			others++
			continue
		}
		captured := capturedIssueEvent{raw: raw, key: event.IssueKey, typ: event.Type, seq: event.Seq, actorKind: event.Actor.Kind}
		if status, ok := event.Payload["status"]; ok {
			if err := json.Unmarshal(status, &captured.status); err != nil {
				t.Fatalf("decode the status of event %d of %s: %v", event.Seq, name, err)
			}
		}
		if changed, ok := event.Payload["changed"]; ok {
			captured.hasChanged = true
			if err := json.Unmarshal(changed, &captured.changed); err != nil {
				t.Fatalf("decode the changed list of event %d of %s: %v", event.Seq, name, err)
			}
		}
		events = append(events, captured)
	}
	return events, others
}

func (e capturedIssueEvent) movedStatus() bool {
	return e.typ == "issue.closed" || e.typ == "issue.updated" && slices.Contains(e.changed, "status")
}

func TestADispatchIssueSaysWhetherItsEventChangedTheStatus(t *testing.T) {
	t.Parallel()
	events, _ := capturedIssueEvents(t, scratchStatusWalk)
	seen := map[string]bool{}
	for _, event := range events {
		project, _, _ := strings.Cut(event.key, "-")
		fact, _, err := DecodeDispatchEvent(project, event.key, event.raw)
		if err != nil {
			t.Fatalf("decode event %d (%s): %v", event.seq, event.typ, err)
		}
		issue, ok := fact.(DispatchIssue)
		if !ok {
			t.Fatalf("event %d (%s) decodes to %#v, want an issue fact", event.seq, event.typ, fact)
		}
		change, err := StatusChangeOf(event.raw)
		if err != nil {
			t.Fatalf("read event %d (%s): %v", event.seq, event.typ, err)
		}
		if issue.StatusChanged != change.Changed || change.Seq != event.seq {
			t.Fatalf("event %d (%s by %s, changed %v) decodes with StatusChanged %t, and StatusChangeOf reads %+v: want one answer",
				event.seq, event.typ, event.actorKind, event.changed, issue.StatusChanged, change)
		}
		if want := event.movedStatus(); issue.StatusChanged != want {
			t.Fatalf("event %d (%s by %s, changed %v) decodes with StatusChanged %t, want %t", event.seq, event.typ, event.actorKind, event.changed, issue.StatusChanged, want)
		}
		switch {
		case event.typ == "issue.created":
			seen["a creation"] = true
		case event.typ == "issue.closed":
			seen["a close"] = true
		case slices.Contains(event.changed, "title") && !event.movedStatus():
			seen["a rename"] = true
		case event.typ == "issue.updated" && event.hasChanged && !slices.Contains(event.changed, "status"):
			seen["a write of the status the issue shows, with a changed list that names no status"] = true
		case event.movedStatus() && event.actorKind == "user":
			seen["a person's status change"] = true
		case event.movedStatus() && event.actorKind == "session":
			seen["a session's status change"] = true
		}
	}
	for _, want := range []string{"a creation", "a rename", "a write of the status the issue shows, with a changed list that names no status",
		"a person's status change", "a session's status change", "a close"} {
		if !seen[want] {
			t.Errorf("the captured walk %s holds no issue event of the case %q; the capture no longer covers it", scratchStatusWalk, want)
		}
	}

	t.Run("a listing, a detail read and a route's own write", func(t *testing.T) {
		read := dispatch.Issue{Key: "ACME-1", Status: "retro", Title: "ACME-1", Rank: "A", HandedOver: true, LastSeq: 9, ResolvedRepo: "acme/widgets"}
		closed := dispatch.Issue{Key: "ACME-1", Status: "done", Title: "ACME-1", Rank: "A", LastSeq: 10}
		for _, tc := range []struct {
			name string
			fact DispatchIssue
		}{
			{"a listing", ListedIssue(dispatch.IssueSummary{Key: "ACME-1", Status: "retro", Title: "ACME-1", Rank: "A", LastSeq: 9})},
			{"a detail read", ObservedIssue(read)},
			{"a route's own write", OwnStatusWrite(read, "", "")},
			{"a route's own close", OwnStatusWrite(closed, "", "")},
		} {
			if tc.fact.StatusChanged {
				t.Errorf("%s says StatusChanged, want false: it carries no changed list", tc.name)
			}
		}
	})

	t.Run("an event of a Dispatch that sent no changed list", func(t *testing.T) {
		for file, want := range map[string]bool{"issue-updated.json": false, "issue-created.json": false, "issue-closed.json": true} {
			data, err := os.ReadFile("testdata/dispatch/" + file)
			if err != nil {
				t.Fatalf("read the captured %s: %v", file, err)
			}
			var envelope struct {
				Topic   string `json:"topic"`
				Payload string `json:"payload"`
			}
			if err := json.Unmarshal(data, &envelope); err != nil {
				t.Fatalf("decode the captured %s: %v", file, err)
			}
			if strings.Contains(envelope.Payload, `"changed"`) {
				t.Fatalf("the captured %s carries a changed list, want one from before Dispatch sent it", file)
			}
			decoded, err := decodeMessage(envelope.Topic, "CAPTURE", capturedRepositories, nil, data, nil)
			if err != nil {
				t.Fatalf("decode %s: %v", file, err)
			}
			issue, ok := decoded.Fact.(DispatchIssue)
			if !ok {
				t.Fatalf("%s decodes to %#v, want an issue fact", file, decoded.Fact)
			}
			change, err := StatusChangeOf(json.RawMessage(envelope.Payload))
			if err != nil {
				t.Fatalf("read %s: %v", file, err)
			}
			if issue.StatusChanged != want || change.Changed != want {
				t.Errorf("%s decodes with StatusChanged %t and StatusChangeOf reads Changed %t, want %t", file, issue.StatusChanged, change.Changed, want)
			}
		}
	})
}

func TestTheNewestStatusChangeNamesItsStatusAndItsActorsKind(t *testing.T) {
	t.Parallel()
	raw := readDispatchEvents(t, scratchStatusWalk)
	events, _ := capturedIssueEvents(t, scratchStatusWalk)
	statusAt := make(map[int64]string)
	for event, err := range walkIssueEvents(raw) {
		if err != nil {
			t.Fatalf("read the captured status walk: %v", err)
		}
		statusAt[event.Seq] = event.Status
	}
	var sessionRetro int64
	for _, event := range events {
		if event.movedStatus() && event.actorKind == "session" && event.status == "retro" {
			sessionRetro = event.seq
			break
		}
	}
	if sessionRetro == 0 {
		t.Fatalf("the captured walk %s holds no session's move to retro", scratchStatusWalk)
	}
	seqOf := func(event json.RawMessage) int64 {
		var envelope struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(event, &envelope); err != nil {
			t.Fatalf("decode an event's sequence: %v", err)
		}
		return envelope.Seq
	}
	ended := map[string]bool{}
	for end := range raw {
		var page []json.RawMessage
		for _, event := range raw[:end+1] {
			if seqOf(event) > sessionRetro {
				page = append(page, event)
			}
		}
		var want *capturedIssueEvent
		for i := range events {
			if events[i].seq > sessionRetro && events[i].seq <= seqOf(raw[end]) && events[i].movedStatus() {
				want = &events[i]
			}
		}
		got, err := NewestStatusChange(page, seqOf(raw[end]))
		if err != nil {
			t.Fatalf("the page after %d through %d: %v", sessionRetro, seqOf(raw[end]), err)
		}
		switch {
		case want == nil && got != nil:
			t.Fatalf("the page after %d through %d answers %+v, want nil: it moved no status", sessionRetro, seqOf(raw[end]), got)
		case want == nil:
			continue
		case got == nil || got.Seq != want.seq || !got.Changed || statusAt[got.Seq] != want.status || got.Actor.Kind != want.actorKind:
			t.Fatalf("the page after %d through %d answers %+v, want the move at %d to %s by a %s", sessionRetro, seqOf(raw[end]), got, want.seq, want.status, want.actorKind)
		}
		if seqOf(raw[end]) == want.seq {
			ended[want.actorKind+" "+want.status] = true
		}
	}
	for _, want := range []string{"user in_progress", "session retro", "user retro", "user done"} {
		if !ended[want] {
			t.Errorf("no page of the captured walk after the session's retro ends on a %s's move to %s", strings.Fields(want)[0], strings.Fields(want)[1])
		}
	}
	if got, err := NewestStatusChange(nil, sessionRetro); err != nil || got != nil {
		t.Fatalf("an empty page answers %+v, %v; want nil", got, err)
	}
}

func TestTaskIssueLifecycleUsesOnlyTheMatchingDispatchReceipt(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	for _, row := range []struct {
		name, actor, payload string
		next                 TaskIssueLifecycle
		refused              bool
	}{
		{name: "label removed", actor: `{"kind":"user","id":"operator"}`,
			payload: `{"key":"LEGION-1","status":"in_progress","changed":["labels"],"legion_label_change":"removed"}`,
			next:    TaskIssueLifecycle{RemovedLabel: true}},
		{name: "unlabeled metadata edit", actor: `{"kind":"user","id":"operator"}`,
			payload: `{"key":"LEGION-1","status":"in_progress","labels":[],"changed":["labels"]}`},
		{name: "controller resumes", actor: `{"kind":"session","id":"controller"}`,
			payload: `{"key":"LEGION-1","status":"todo","changed":["status"],"status_role":"controller"}`,
			next:    TaskIssueLifecycle{Resumed: true}},
		{name: "unqualified session parks", actor: `{"kind":"session","id":"worker"}`,
			payload: `{"key":"LEGION-1","status":"backlog","changed":["status"]}`},
		{name: "the parent status rule repaired the issue", actor: `{"kind":"system","id":"parent-status-rule"}`,
			payload: `{"key":"LEGION-1","status":"in_progress","changed":["status"]}`,
			next:    TaskIssueLifecycle{ParentStatusRepair: true}},
		{name: "a session named like the parent status rule", actor: `{"kind":"session","id":"parent-status-rule"}`,
			payload: `{"key":"LEGION-1","status":"in_progress","changed":["status"]}`},
		{name: "the parent status rule changed no status", actor: `{"kind":"system","id":"parent-status-rule"}`,
			payload: `{"key":"LEGION-1","status":"in_progress","changed":["labels"]}`},
		{name: "payload names another issue", actor: `{"kind":"user","id":"operator"}`,
			payload: `{"key":"LEGION-2","status":"backlog","changed":["status"]}`,
			refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			event := json.RawMessage(`{"id":21,"seq":3,"type":"issue.updated","issue_key":"LEGION-1","actor":` + row.actor + `,"payload":` + row.payload + `}`)
			read := func(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
				if key != issue || id != 21 {
					t.Fatalf("read %s event %d, want %s event 21", key, id, issue)
				}
				return event, true, nil
			}
			got, _, err := ReadTaskIssueLifecycle(t.Context(), read, IssueHint{Issue: issue, Revision: 3, Event: 21, Kind: "issue.updated", Lifecycle: true})
			if got != row.next || (err != nil) != row.refused {
				t.Fatalf("receipt gave %+v, %v, want %+v and refused=%t", got, err, row.next, row.refused)
			}
		})
	}
}

func TestLatestParentStatusRepairStopsAtTheListedRevision(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	events := []json.RawMessage{
		json.RawMessage(`{"id":21,"seq":3,"type":"issue.updated","issue_key":"LEGION-1","actor":{"kind":"system","id":"parent-status-rule"},"payload":{"key":"LEGION-1","status":"in_progress","changed":["status"]}}`),
		json.RawMessage(`{"id":22,"seq":4,"type":"issue.updated","issue_key":"LEGION-1","actor":{"kind":"user","id":"operator"},"payload":{"key":"LEGION-1","status":"in_progress","changed":["labels"]}}`),
		json.RawMessage(`{"id":23,"seq":5,"type":"issue.updated","issue_key":"LEGION-1","actor":{"kind":"user","id":"operator"},"payload":{"key":"LEGION-1","status":"todo","changed":["status"]}}`),
	}
	read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
		if key != issue || after != 2 {
			t.Fatalf("read %s after %d, want %s after 2", key, after, issue)
		}
		return dispatch.EventPage{Events: events, Last: 5}, nil
	}
	fact, id, err := ReadLatestParentStatusRepair(t.Context(), read, issue, 2, 4)
	if err != nil || id != 21 || fact.Key != issue || fact.Seq != 3 || fact.Status != "in_progress" {
		t.Fatalf("the listing at revision 4 gives event %d, fact %+v, %v, want the repair at revision 3", id, fact, err)
	}
	if _, id, err = ReadLatestParentStatusRepair(t.Context(), read, issue, 2, 5); err != nil || id != 0 {
		t.Fatalf("the listing after the person's newer move gave event %d, %v, want no repair", id, err)
	}
	short := func(context.Context, string, int64) (dispatch.EventPage, error) {
		return dispatch.EventPage{Events: events[:1], Last: 3}, nil
	}
	if _, id, err = ReadLatestParentStatusRepair(t.Context(), short, issue, 2, 4); err == nil || id != 0 {
		t.Fatalf("the short history gave event %d, %v, want an unavailable observation", id, err)
	}
	t.Run("the parent repair remains visible across a hidden child event", func(t *testing.T) {
		scoped := func(context.Context, string, int64) (dispatch.EventPage, error) {
			return dispatch.EventPage{Events: events[:1], Last: 3, OwnIssueThrough: 4}, nil
		}
		fact, id, err := ReadLatestParentStatusRepair(t.Context(), scoped, issue, 1, 4)
		if err != nil || id != 21 || fact.Seq != 3 || fact.Status != "in_progress" {
			t.Fatalf("the scoped read through the repair gave event %d, fact %+v, %v", id, fact, err)
		}
	})
}
