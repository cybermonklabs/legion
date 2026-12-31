package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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
			decoded, err := decodeMessage(envelope.Topic, "CAPTURE", data, nil)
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

func TestAReasonedCloseAndItsSupplementAreOneDaemonStatusMove(t *testing.T) {
	t.Parallel()
	const name = "issue-state-reason-events.json"
	events, others := capturedIssueEvents(t, name)
	if len(events) != 2 || others != 0 {
		t.Fatalf("%s holds %d issue events and %d other events, want just the close and its supplement", name, len(events), others)
	}
	closed, supplement := events[0], events[1]
	if closed.typ != "issue.closed" || supplement.typ != "issue.updated" {
		t.Fatalf("%s holds %s then %s, want issue.closed then issue.updated", name, closed.typ, supplement.typ)
	}
	if closed.key == "" || supplement.key != closed.key || closed.seq <= 0 || supplement.seq <= closed.seq {
		t.Fatalf("the close names %s at %d and its supplement names %s at %d, want the same issue at distinct increasing sequences",
			closed.key, closed.seq, supplement.key, supplement.seq)
	}
	if !supplement.hasChanged || supplement.changed == nil || len(supplement.changed) != 0 {
		t.Errorf("the supplement has changed %v (present %t), want an explicit empty array", supplement.changed, supplement.hasChanged)
	}

	project, _, _ := strings.Cut(closed.key, "-")
	raws := []json.RawMessage{closed.raw, supplement.raw}
	var snapshots [2]struct {
		Project string `json:"project"`
		Payload struct {
			Project  string          `json:"project"`
			LastSeq  int64           `json:"last_seq"`
			Reason   string          `json:"reason"`
			ClosedAt *time.Time      `json:"closed_at"`
			WriteID  json.RawMessage `json:"write_id"`
		} `json:"payload"`
	}
	var issues [2]DispatchIssue
	for i, event := range events {
		if err := json.Unmarshal(event.raw, &snapshots[i]); err != nil {
			t.Fatalf("read the snapshot of %s at %d: %v", event.typ, event.seq, err)
		}
		snapshot := snapshots[i]
		if snapshot.Project != project || snapshot.Payload.Project != project || snapshot.Payload.LastSeq != event.seq || event.status != "done" {
			t.Fatalf("%s at %d has project %q, payload project %q, last_seq %d and status %q, want %s, %s, %d and done",
				event.typ, event.seq, snapshot.Project, snapshot.Payload.Project, snapshot.Payload.LastSeq, event.status, project, project, event.seq)
		}
		if strings.TrimSpace(snapshot.Payload.Reason) == "" || snapshot.Payload.ClosedAt == nil || snapshot.Payload.ClosedAt.IsZero() {
			t.Fatalf("%s at %d has reason %q and closed_at %v, want a reason and a final close time",
				event.typ, event.seq, snapshot.Payload.Reason, snapshot.Payload.ClosedAt)
		}

		fact, _, err := DecodeDispatchEvent(project, event.key, event.raw)
		if err != nil {
			t.Fatalf("decode %s at %d: %v", event.typ, event.seq, err)
		}
		issue, ok := fact.(DispatchIssue)
		if !ok {
			t.Fatalf("%s at %d decodes to %#v, want an issue fact", event.typ, event.seq, fact)
		}
		if issue.Key != closed.key || issue.Seq != event.seq || issue.Type != event.typ || issue.Status != "done" {
			t.Errorf("%s at %d decodes to key %s, sequence %d, type %s and status %s, want %s, %d, %s and done",
				event.typ, event.seq, issue.Key, issue.Seq, issue.Type, issue.Status, closed.key, event.seq, event.typ)
		}
		wantMove := i == 0
		if issue.StatusChanged != wantMove {
			t.Errorf("%s at %d has StatusChanged %t, want %t: only the close moves the status", event.typ, event.seq, issue.StatusChanged, wantMove)
		}
		change, err := StatusChangeOf(event.raw)
		if err != nil {
			t.Fatalf("classify %s at %d: %v", event.typ, event.seq, err)
		}
		if change.Seq != event.seq || change.Changed != wantMove || change.DaemonActor {
			t.Errorf("%s at %d reads %+v, want Changed %t at its own sequence by an actor other than the daemon",
				event.typ, event.seq, change, wantMove)
		}
		if i == 1 && snapshot.Payload.WriteID != nil {
			t.Errorf("the supplement has payload write_id %s, want no second write identity", snapshot.Payload.WriteID)
		}
		issues[i] = issue
	}
	if snapshots[0].Payload.Reason != snapshots[1].Payload.Reason ||
		!snapshots[0].Payload.ClosedAt.Equal(*snapshots[1].Payload.ClosedAt) {
		t.Errorf("the close and supplement disagree on their reason or final closed_at: %+v, %+v", snapshots[0].Payload, snapshots[1].Payload)
	}
	for i := range issues {
		issues[i].Seq = 0
		issues[i].Type = ""
		issues[i].StatusChanged = false
	}
	if !reflect.DeepEqual(issues[0], issues[1]) {
		t.Errorf("the close and supplement decode to different issue snapshots apart from event metadata:\nclose %+v\nsupplement %+v", issues[0], issues[1])
	}

	for _, page := range []struct {
		name     string
		events   []json.RawMessage
		wantMove bool
	}{
		{"the close", raws[:1], true},
		{"the close and its supplement", raws, true},
		{"the supplement alone", raws[1:], false},
	} {
		t.Run(page.name, func(t *testing.T) {
			newest, err := NewestStatusChangeUpTo(page.events, supplement.seq)
			if err != nil {
				t.Fatalf("read the newest status change: %v", err)
			}
			if !page.wantMove {
				if newest != nil {
					t.Errorf("NewestStatusChangeUpTo = %+v, want no move from the supplement", newest)
				}
			} else if newest == nil || newest.Seq != closed.seq || !newest.Changed || newest.DaemonActor || newest.Status != "done" {
				t.Errorf("NewestStatusChangeUpTo = %+v, want the close at %d to done", newest, closed.seq)
			}
		})
	}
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
			next:    TaskIssueLifecycle{RemovedLabel: true, Actor: "user:operator"}},
		{name: "unlabeled metadata edit", actor: `{"kind":"user","id":"operator"}`,
			payload: `{"key":"LEGION-1","status":"in_progress","labels":[],"changed":["labels"]}`},
		{name: "controller resumes", actor: `{"kind":"session","id":"controller"}`,
			payload: `{"key":"LEGION-1","status":"todo","changed":["status"],"status_role":"controller"}`,
			next:    TaskIssueLifecycle{Resumed: true, Actor: "controller"}},
		// Dispatch decides who may park an issue, so a session's park it accepted stops work too (R36),
		// and keeps the session's name for the resume rules (R35).
		{name: "a session's accepted park", actor: `{"kind":"session","id":"worker"}`,
			payload: `{"key":"LEGION-1","status":"backlog","changed":["status"]}`,
			next:    TaskIssueLifecycle{Parked: true, Actor: "session:worker"}},
		{name: "a session's todo resumes only its own stop", actor: `{"kind":"session","id":"worker"}`,
			payload: `{"key":"LEGION-1","status":"todo","changed":["status"]}`,
			next:    TaskIssueLifecycle{SessionResume: true, Actor: "session:worker"}},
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

func TestTaskIssueHintNamesAParentChange(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	for _, row := range []struct {
		name, kind, status, changed string
		parentChanged, priority     bool
	}{
		{"parent only", "issue.updated", "todo", `["parent"]`, true, false},
		{"parent and priority", "issue.updated", "todo", `["parent","priority"]`, true, true},
		{"close and detach", "issue.closed", "done", `["status","closed_at","parent"]`, true, false},
		{"parent unchanged", "issue.updated", "todo", `["title"]`, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			topic := "notifications.dispatch.issue." + issue + "." + row.kind
			raw, err := json.Marshal(envoyEnvelope{
				EventID: "dispatch-21", Source: "dispatch", SourceEventID: "21", Topic: topic,
				DedupeKey: "dispatch-21", IssuedAt: 1, PayloadSummary: issue, TraceID: "test-trace",
				Payload: `{"id":21,"seq":3,"type":"` + row.kind + `","issue_key":"` + issue +
					`","payload":{"key":"` + issue + `","status":"` + row.status + `","changed":` + row.changed + `}}`,
			})
			if err != nil {
				t.Fatal(err)
			}
			message := &fakeDelivery{unexpectedMessage: unexpectedMessage{t: t}, subject: topic, data: raw}
			hint, ours, err := taskIssueHint("LEGION", message, nil)
			want := IssueHint{Issue: issue, Revision: 3, Event: 21, Kind: row.kind, ParentChanged: row.parentChanged, Priority: row.priority}
			if !ours || err != nil || hint != want {
				t.Fatalf("hint = %+v, ours = %t, error = %v; want %+v, ours = true, no error", hint, ours, err, want)
			}
		})
	}
}

func TestTaskIssueHintMarksOnlyAMoveToAnAcceptedStatus(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-1"
	for _, row := range []struct {
		name, kind, status, changed string
		accepted, lifecycle         bool
	}{
		{"a move to retro", "issue.updated", "retro", `["status"]`, true, false},
		{"a move to done", "issue.updated", "done", `["status"]`, true, false},
		{"a title edit of an issue in retro", "issue.updated", "retro", `["title"]`, false, false},
		{"a move to in_progress", "issue.updated", "in_progress", `["status"]`, false, false},
		{"a move to todo", "issue.updated", "todo", `["status"]`, false, true},
		{"a close", "issue.closed", "done", `["status","closed_at"]`, false, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			topic := "notifications.dispatch.issue." + issue + "." + row.kind
			raw, err := json.Marshal(envoyEnvelope{
				EventID: "dispatch-21", Source: "dispatch", SourceEventID: "21", Topic: topic,
				DedupeKey: "dispatch-21", IssuedAt: 1, PayloadSummary: issue, TraceID: "test-trace",
				Payload: `{"id":21,"seq":3,"type":"` + row.kind + `","issue_key":"` + issue +
					`","payload":{"key":"` + issue + `","status":"` + row.status + `","changed":` + row.changed + `}}`,
			})
			if err != nil {
				t.Fatal(err)
			}
			message := &fakeDelivery{unexpectedMessage: unexpectedMessage{t: t}, subject: topic, data: raw}
			hint, ours, err := taskIssueHint("LEGION", message, nil)
			want := IssueHint{Issue: issue, Revision: 3, Event: 21, Kind: row.kind, Accepted: row.accepted, Lifecycle: row.lifecycle}
			if !ours || err != nil || hint != want {
				t.Fatalf("hint = %+v, ours = %t, error = %v; want %+v, ours = true, no error", hint, ours, err, want)
			}
		})
	}
}

func TestTaskStatusMovedAfterSeesOnlyAStatusChangePastTheMove(t *testing.T) {
	t.Parallel()
	const issue = "ACME-1"
	event := func(seq int64, typ, payload string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"seq":%d,"type":%q,"issue_key":"ACME-1","actor":{"kind":"user","id":"smoke"},"payload":%s}`,
			100+seq, seq, typ, payload))
	}
	title := event(6, "issue.updated", `{"key":"ACME-1","status":"retro","changed":["title"]}`)
	back := event(6, "issue.updated", `{"key":"ACME-1","status":"in_progress","changed":["status"]}`)
	again := event(7, "issue.updated", `{"key":"ACME-1","status":"retro","changed":["status"]}`)
	closed := event(6, "issue.closed", `{"key":"ACME-1","status":"done","changed":["status","closed_at"]}`)
	result := event(6, "result.recorded", `{"verdict":"pass","result_id":"r1","check_block_id":"k1"}`)
	for _, row := range []struct {
		name    string
		events  []json.RawMessage
		through int64
		moved   bool
		wantErr string
	}{
		{name: "nothing past the move", through: 5},
		{name: "a title edit", events: []json.RawMessage{title}, through: 6},
		{name: "a result", events: []json.RawMessage{result}, through: 6},
		{name: "a move back", events: []json.RawMessage{back}, through: 6, moved: true},
		{name: "a move back and a later move to the same status", events: []json.RawMessage{back, again}, through: 7, moved: true},
		{name: "a close", events: []json.RawMessage{closed}, through: 6, moved: true},
		{name: "a gap in the history", events: []json.RawMessage{again}, through: 7, wantErr: "unavailable at revision 6"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
				if key != issue || after != 5 {
					t.Fatalf("read %s after %d, want %s after 5", key, after, issue)
				}
				return dispatch.EventPage{Events: row.events, Last: row.through}, nil
			}
			moved, err := TaskStatusMovedAfter(t.Context(), read, issue, 5, row.through)
			if row.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), row.wantErr) {
					t.Fatalf("TaskStatusMovedAfter = %t, %v; want an error with %q", moved, err, row.wantErr)
				}
				return
			}
			if err != nil || moved != row.moved {
				t.Fatalf("TaskStatusMovedAfter = %t, %v; want %t, no error", moved, err, row.moved)
			}
		})
	}
}
