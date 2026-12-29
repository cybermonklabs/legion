package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// Dispatch can cover a child event's sequence without returning the event to this reader.

const hiddenGapIssue = "ACME-2"

// hiddenGapEvent is one stored event of the issue under test, at seq, with id 100+seq.
func hiddenGapEvent(seq int64, kind, actor, payload string) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"id":%d,"seq":%d,"type":%q,"issue_key":%q,"created_at":"2026-12-10T12:%02d:00Z","actor":%s,"payload":%s}`,
		100+seq, seq, kind, hiddenGapIssue, seq, actor, payload))
}

const (
	hiddenGapPerson = `{"kind":"user","id":"person"}`
	hiddenGapDaemon = `{"kind":"session","id":"legion-daemon:ACME"}`
	hiddenGapCommit = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
)

// hiddenGapChild is the child event at seq 3: a status move of a child in a project the reader
// may or may not see. Each reader ignores it when it is shown.
func hiddenGapChild() json.RawMessage {
	return hiddenGapEvent(3, "child.status", hiddenGapPerson, `{"child_key":"PRIV-7","from":"todo","to":"in_progress"}`)
}

func hiddenGapTitle(seq int64, status, parent string) json.RawMessage {
	payload := `{"key":"ACME-2","title":"edited","status":"` + status + `","labels":["legion"],"changed":["title"]}`
	if parent != "" {
		payload = `{"key":"ACME-2","parent":"` + parent + `","title":"edited","status":"` + status + `","labels":["legion"],"changed":["title"]}`
	}
	return hiddenGapEvent(seq, "issue.updated", hiddenGapPerson, payload)
}

func hiddenGapSeq(t *testing.T, raw json.RawMessage) int64 {
	t.Helper()
	var head struct {
		Seq int64 `json:"seq"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		t.Fatalf("decode a test event: %v", err)
	}
	return head.Seq
}

// hiddenGapEdited rewrites one field of a stored event.
func hiddenGapEdited(t *testing.T, raw json.RawMessage, field string, value any) json.RawMessage {
	t.Helper()
	var event map[string]any
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatalf("decode a test event: %v", err)
	}
	event[field] = value
	edited, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encode a test event: %v", err)
	}
	return edited
}

func hiddenGapPages(t *testing.T, log []json.RawMessage, size int, hideChild bool) func(context.Context, string, int64) (dispatch.EventPage, error) {
	return func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
		if key != hiddenGapIssue {
			t.Errorf("read the history of %s, want %s", key, hiddenGapIssue)
			return dispatch.EventPage{}, fmt.Errorf("read of %s", key)
		}
		page := dispatch.EventPage{Last: after}
		covered := after
		for _, raw := range log {
			seq := hiddenGapSeq(t, raw)
			if seq <= after {
				continue
			}
			if hideChild {
				if seq != covered+1 || covered-after == int64(size) {
					break
				}
				covered = seq
				if seq == 3 {
					continue
				}
			} else if len(page.Events) == size {
				break
			}
			page.Events, page.Last = append(page.Events, raw), seq
		}
		page.More = len(page.Events) == size
		if hideChild {
			page.CoveredThrough = &covered
		}
		return page, nil
	}
}

type hiddenGapReader struct {
	name string
	// events are the reader's events at seq 1, 2 and 4 (and 5); seq 3 is the child event.
	events func() []json.RawMessage
	// through is the bound of the read that reaches the event at 4 (and 5).
	through int64
	read    func(t *testing.T, pages func(context.Context, string, int64) (dispatch.EventPage, error), after, through int64) (string, error)
	// found is the reader's answer when it reads the event at 4; before is its answer when it
	// reads only through 3.
	found, before string
}

func hiddenGapReaders() []hiddenGapReader {
	stop := func() json.RawMessage {
		return hiddenGapEvent(4, StopReachedEventType, `{"kind":"user","id":"smoke"}`, `{"by":"OTHER-1","by_seq":14,"cause":"backlog"}`)
	}
	rootClose := func() json.RawMessage {
		return hiddenGapEvent(4, "issue.closed", hiddenGapDaemon,
			`{"key":"ACME-2","status":"done","closed_at":"2026-12-10T12:04:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}`)
	}
	superseded := func(start bool) func(*testing.T, func(context.Context, string, int64) (dispatch.EventPage, error), int64, int64) (string, error) {
		return func(t *testing.T, pages func(context.Context, string, int64) (dispatch.EventPage, error), after, through int64) (string, error) {
			read := TaskAdmissionSuperseded
			if start {
				read = TaskRootStartSuperseded
			}
			got, err := read(t.Context(), pages, hiddenGapIssue, after, through)
			return fmt.Sprintf("superseded=%t", got), err
		}
	}
	return []hiddenGapReader{
		{
			name: "ReadTaskMissedStops",
			events: func() []json.RawMessage {
				return []json.RawMessage{hiddenGapTitle(1, "in_progress", ""), hiddenGapTitle(2, "in_progress", ""), stop()}
			},
			through: 4,
			read: func(t *testing.T, pages func(context.Context, string, int64) (dispatch.EventPage, error), after, through int64) (string, error) {
				missed, err := ReadTaskMissedStops(t.Context(), pages, hiddenGapIssue, after, through)
				var got []string
				for _, event := range missed {
					switch {
					case event.Notice != nil:
						got = append(got, fmt.Sprintf("notice %d at %d by %s/%d", event.Notice.Event, event.Notice.Fact.Seq, event.Notice.Fact.By, event.Notice.Fact.BySeq))
					case event.Lifecycle != nil:
						got = append(got, fmt.Sprintf("lifecycle %d at %d", event.Lifecycle.Hint.Event, event.Lifecycle.Hint.Revision))
					}
				}
				return "[" + strings.Join(got, ", ") + "]", err
			},
			found: "[notice 104 at 4 by OTHER-1/14]", before: "[]",
		},
		{
			name: "ReadUnobservedTaskClose",
			events: func() []json.RawMessage {
				return []json.RawMessage{hiddenGapTitle(1, "in_progress", ""), hiddenGapTitle(2, "in_progress", ""), rootClose()}
			},
			through: 4,
			read: func(t *testing.T, pages func(context.Context, string, int64) (dispatch.EventPage, error), after, through int64) (string, error) {
				closed, err := ReadUnobservedTaskClose(t.Context(), pages, hiddenGapIssue, after, through)
				return fmt.Sprintf("verified close %d", closed.Event), err
			},
			found: "verified close 104", before: "verified close 0",
		},
		{
			name: "TaskAdmissionSuperseded",
			events: func() []json.RawMessage {
				return []json.RawMessage{hiddenGapTitle(1, "todo", ""), hiddenGapTitle(2, "todo", ""), rootClose()}
			},
			through: 4, read: superseded(false), found: "superseded=true", before: "superseded=false",
		},
		{
			name: "TaskRootStartSuperseded",
			events: func() []json.RawMessage {
				return []json.RawMessage{hiddenGapTitle(1, "todo", ""), hiddenGapTitle(2, "todo", ""), rootClose()}
			},
			through: 4, read: superseded(true), found: "superseded=true", before: "superseded=false",
		},
		{
			// ReadTaskChildReopen reads the child's verified closed period with readClosedPeriod.
			name: "TaskChildReopen.readClosedPeriod",
			events: func() []json.RawMessage {
				return []json.RawMessage{
					hiddenGapEvent(1, "issue.closed", hiddenGapDaemon,
						`{"key":"ACME-2","parent":"ACME-1","status":"done","closed_at":"2026-12-10T12:01:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}`),
					hiddenGapTitle(2, "done", "ACME-1"),
					hiddenGapEvent(4, "result.recorded", hiddenGapPerson,
						`{"verdict":"fail","result_id":"`+cifiResultID+`","check_block_id":"doc","commit_sha":"`+hiddenGapCommit+`","check_issue":"ACME-2","issue":"ACME-2"}`),
					hiddenGapEvent(5, "issue.updated", hiddenGapPerson,
						`{"key":"ACME-2","parent":"ACME-1","status":"todo","labels":["legion"],"changed":["status","closed_at"]}`),
				}
			},
			through: 5,
			read: func(t *testing.T, pages func(context.Context, string, int64) (dispatch.EventPage, error), after, through int64) (string, error) {
				reopen := &TaskChildReopen{Hint: IssueHint{Issue: hiddenGapIssue, Event: 105, Revision: 5, Kind: "issue.updated", Lifecycle: true},
					Issue: DispatchIssue{Key: hiddenGapIssue, Parent: "ACME-1"}, project: "ACME", tree: "ACME-1", generation: 3, through: through}
				boundary, err := reopen.readClosedPeriod(t.Context(), pages, after)
				var failures []string
				for _, failure := range reopen.Failures {
					failures = append(failures, failure.result.ResultID)
				}
				return fmt.Sprintf("boundary=%t failures=%v", boundary, failures), err
			},
			found: "boundary=true failures=[" + cifiResultID + "]", before: "boundary=true failures=[]",
		},
	}
}

// Each history reader must reach the same decision when Dispatch covers the child's
// stored revision and omits its event.
func TestIssueHistoryReadersReadPastAHiddenChildEvent(t *testing.T) {
	const refused = "Dispatch history of " + hiddenGapIssue + " is unavailable at revision"
	for _, reader := range hiddenGapReaders() {
		t.Run(reader.name, func(t *testing.T) {
			events := reader.events()
			byseq := func(seq int64) json.RawMessage {
				for _, raw := range events {
					if hiddenGapSeq(t, raw) == seq {
						return raw
					}
				}
				t.Fatalf("%s has no event at %d", reader.name, seq)
				return nil
			}
			shown := slices.Clone(events)
			shown = slices.Insert(shown, 2, hiddenGapChild())
			for _, tc := range []struct {
				name    string
				log     []json.RawMessage
				size    int
				through int64
				hide    bool
				want    string
			}{
				{name: "hidden child event inside one page", log: shown, size: 200, through: reader.through, hide: true, want: reader.found},
				{name: "hidden child event at the page boundary", log: shown, size: 2, through: reader.through, hide: true, want: reader.found},
				{name: "hidden child event on its own page", log: shown, size: 1, through: reader.through, hide: true, want: reader.found},
				{name: "read through the hidden child event, a later event bounds it", log: shown, size: 200, through: 3, hide: true, want: reader.before},
				{name: "read through the hidden child event at the page boundary", log: shown, size: 2, through: 3, hide: true, want: reader.before},
				{name: "read through a trailing hidden child event", log: shown[:3], size: 200, through: 3, hide: true, want: reader.before},
				{name: "control: shown child event inside one page", log: shown, size: 200, through: reader.through, want: reader.found},
				{name: "control: shown child event at the page boundary", log: shown, size: 2, through: reader.through, want: reader.found},
				{name: "control: read through the shown child event", log: shown, size: 200, through: 3, want: reader.before},
			} {
				t.Run(tc.name, func(t *testing.T) {
					got, err := reader.read(t, hiddenGapPages(t, tc.log, tc.size, tc.hide), 0, tc.through)
					if err != nil || got != tc.want {
						t.Fatalf("%s through %d answered %s, %v; want %s and no error", reader.name, tc.through, got, err, tc.want)
					}
				})
			}
			t.Run("a missing revision stops certified coverage", func(t *testing.T) {
				got, err := reader.read(t, hiddenGapPages(t, events, 200, true), 0, reader.through)
				if err == nil || !strings.Contains(err.Error(), refused+" 3") {
					t.Fatalf("%s answered %s, %v; want history unavailable at revision 3", reader.name, got, err)
				}
			})
			covered := int64(4)
			for _, tc := range []struct {
				name    string
				page    dispatch.EventPage
				through int64
			}{
				{name: "refuse an event of another issue",
					page: dispatch.EventPage{Events: []json.RawMessage{byseq(1), hiddenGapEdited(t, byseq(2), "issue_key", "ACME-9"), byseq(4)}, Last: 4}, through: 4},
				{name: "refuse a repeated seq",
					page: dispatch.EventPage{Events: []json.RawMessage{byseq(1), byseq(2), byseq(2), byseq(4)}, Last: 4, CoveredThrough: &covered}, through: 4},
				{name: "refuse a backwards seq",
					page: dispatch.EventPage{Events: []json.RawMessage{byseq(1), hiddenGapChild(), byseq(2), byseq(4)}, Last: 4, CoveredThrough: &covered}, through: 4},
				{name: "refuse an event with id 0",
					page: dispatch.EventPage{Events: []json.RawMessage{byseq(1), hiddenGapEdited(t, byseq(2), "id", 0), hiddenGapChild(), byseq(4)}, Last: 4}, through: 4},
				{name: "refuse a More page whose Last is not its last event",
					page: dispatch.EventPage{Events: []json.RawMessage{byseq(1), byseq(2)}, Last: 3, More: true}, through: 4},
				{name: "refuse a page that ends before the bound",
					page: dispatch.EventPage{Events: []json.RawMessage{byseq(1), byseq(2)}, Last: 2}, through: 4},
				{name: "refuse a page that ends before the bound at a hidden child event",
					page: dispatch.EventPage{Events: []json.RawMessage{byseq(1), byseq(2)}, Last: 2}, through: 3},
				{name: "refuse an empty More page that makes no progress",
					page: dispatch.EventPage{More: true}, through: 4},
			} {
				t.Run(tc.name, func(t *testing.T) {
					pages := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
						if key != hiddenGapIssue || after != 0 {
							t.Errorf("read %s after %d, want %s after 0", key, after, hiddenGapIssue)
							return dispatch.EventPage{}, fmt.Errorf("unexpected read of %s after %d", key, after)
						}
						return tc.page, nil
					}
					got, err := reader.read(t, pages, 0, tc.through)
					if err == nil || !strings.Contains(err.Error(), refused) {
						t.Fatalf("%s through %d answered %s, %v; want the refusal %q", reader.name, tc.through, got, err, refused)
					}
				})
			}
		})
	}
}
