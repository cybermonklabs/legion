package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type hiddenGapSibling struct {
	name   string
	events func() []json.RawMessage
	// from is the reader's own start: it reads after from.
	from, through int64
	read          func(t *testing.T, pages func(context.Context, string, int64) (dispatch.EventPage, error), through int64) (string, error)
	found, before string
	beforeError   string
	// refused are the words of the reader's refusals of a page that is no complete history.
	refused []string
}

func hiddenGapSiblings() []hiddenGapSibling {
	closedAt := time.Date(2026, 12, 10, 12, 1, 0, 0, time.UTC)
	rootClose := func() json.RawMessage {
		return hiddenGapEvent(1, "issue.closed", hiddenGapDaemon,
			`{"key":"ACME-2","status":"done","closed_at":"2026-12-10T12:01:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}`)
	}
	return []hiddenGapSibling{
		{
			name: "ReadTaskClosedPeriod",
			events: func() []json.RawMessage {
				return []json.RawMessage{rootClose(), hiddenGapTitle(2, "done", ""),
					hiddenGapEvent(4, "result.recorded", hiddenGapPerson, `{"verdict":"fail","result_id":"late-fail","check_block_id":"doc","commit_sha":"`+hiddenGapCommit+`"}`)}
			},
			through: 4,
			read: func(t *testing.T, pages func(context.Context, string, int64) (dispatch.EventPage, error), through int64) (string, error) {
				facts, err := ReadTaskClosedPeriod(t.Context(), pages, hiddenGapIssue, 0, through, false)
				var ids []int64
				for _, fact := range facts {
					ids = append(ids, fact.Event)
				}
				return fmt.Sprint(ids), err
			},
			found: "[101 104]", before: "[101]",
			refused: []string{"is unavailable at revision", "while reading the closed period of"},
		},
		{
			name: "ReadTaskResultRetraction",
			events: func() []json.RawMessage {
				return []json.RawMessage{
					hiddenGapEvent(1, "result.recorded", hiddenGapPerson, `{"verdict":"fail","result_id":"our-result","check_block_id":"doc","commit_sha":"`+hiddenGapCommit+`"}`),
					hiddenGapTitle(2, "in_progress", ""),
					hiddenGapEvent(4, "result.retracted", hiddenGapPerson, `{"result_id":"our-result","check_block_id":"doc","commit_sha":"`+hiddenGapCommit+`"}`),
				}
			},
			from: 1, through: 4,
			read: func(t *testing.T, pages func(context.Context, string, int64) (dispatch.EventPage, error), through int64) (string, error) {
				failed := DispatchResultChanged{Key: hiddenGapIssue, Seq: 1, ResultID: "our-result", Check: "doc", Commit: hiddenGapCommit, Verdict: "fail"}
				observed, err := ReadTaskResultRetraction(t.Context(), pages, failed, through)
				return fmt.Sprintf("retraction %d", observed.Event), err
			},
			found: "retraction 104", before: "retraction 0",
			refused: []string{"is unavailable at revision"},
		},
		{
			// ReadTaskReopenProgress reads with readTaskReopenRecovery from the close (cursor 1).
			name: "ReadTaskReopenProgress",
			events: func() []json.RawMessage {
				return []json.RawMessage{rootClose(),
					hiddenGapEvent(2, "result.recorded", hiddenGapPerson, `{"verdict":"fail","result_id":"closed-receipt","check_block_id":"doc"}`),
					hiddenGapEvent(4, "issue.updated", hiddenGapPerson, `{"key":"ACME-2","status":"todo","labels":["legion"],"changed":["status","closed_at"]}`)}
			},
			through: 4,
			read: func(t *testing.T, pages func(context.Context, string, int64) (dispatch.EventPage, error), through int64) (string, error) {
				recovered, err := ReadTaskReopenProgress(t.Context(), pages, hiddenGapIssue, 1, through, closedAt)
				return fmt.Sprintf("reopen %d failures %d", recovered.Reopen.Event, len(recovered.Failures)), err
			},
			found:       "reopen 104 failures 1",
			before:      "reopen 0 failures 0",
			beforeError: "through revision 3 has no authorized reopen",
			refused:     []string{"is unavailable at revision", "returned an invalid event", "is unavailable in the issue history"},
		},
	}
}

// TestSiblingIssueHistoryReadersReadPastAHiddenChildEvent is
// TestIssueHistoryReadersReadPastAHiddenChildEvent for the readers with their own copy of the walk.
func TestSiblingIssueHistoryReadersReadPastAHiddenChildEvent(t *testing.T) {
	for _, reader := range hiddenGapSiblings() {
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
			shown := slices.Insert(slices.Clone(events), 2, hiddenGapChild())
			boundary := int(2 - reader.from)
			for _, tc := range []struct {
				name    string
				log     []json.RawMessage
				size    int
				through int64
				hide    bool
				want    string
			}{
				{name: "hidden child event inside one page", log: shown, size: 200, through: reader.through, hide: true, want: reader.found},
				{name: "hidden child event at the page boundary", log: shown, size: boundary, through: reader.through, hide: true, want: reader.found},
				{name: "hidden child event on its own page", log: shown, size: 1, through: reader.through, hide: true, want: reader.found},
				{name: "read through the hidden child event, a later event bounds it", log: shown, size: 200, through: 3, hide: true, want: reader.before},
				{name: "read through a trailing hidden child event", log: shown[:3], size: 200, through: 3, hide: true, want: reader.before},
				{name: "control: shown child event inside one page", log: shown, size: 200, through: reader.through, want: reader.found},
				{name: "control: shown child event at the page boundary", log: shown, size: boundary, through: reader.through, want: reader.found},
				{name: "control: read through the shown child event", log: shown, size: 200, through: 3, want: reader.before},
			} {
				t.Run(tc.name, func(t *testing.T) {
					got, err := reader.read(t, hiddenGapPages(t, tc.log, tc.size, tc.hide), tc.through)
					wantError := ""
					if tc.through == 3 {
						wantError = reader.beforeError
					}
					if got != tc.want || wantError == "" && err != nil ||
						wantError != "" && (err == nil || !strings.Contains(err.Error(), wantError)) {
						t.Fatalf("%s through %d answered %s, %v; want %s and error %q", reader.name, tc.through, got, err, tc.want, wantError)
					}
				})
			}
			t.Run("a missing revision stops certified coverage", func(t *testing.T) {
				got, err := reader.read(t, hiddenGapPages(t, events, 200, true), reader.through)
				if err == nil || !strings.Contains(err.Error(), "is unavailable at revision 3") {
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
					page := tc.page
					var kept []json.RawMessage
					for _, raw := range page.Events {
						if hiddenGapSeq(t, raw) > reader.from {
							kept = append(kept, raw)
						}
					}
					page.Events = kept
					if len(kept) == 0 && page.Last == 0 {
						page.Last = reader.from
					}
					pages := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
						if key != hiddenGapIssue || after != reader.from {
							t.Errorf("read %s after %d, want %s after %d", key, after, hiddenGapIssue, reader.from)
							return dispatch.EventPage{}, fmt.Errorf("unexpected read of %s after %d", key, after)
						}
						return page, nil
					}
					got, err := reader.read(t, pages, tc.through)
					if err == nil || !slices.ContainsFunc(reader.refused, func(words string) bool { return strings.Contains(err.Error(), words) }) {
						t.Fatalf("%s through %d answered %s, %v; want a refusal naming one of %q", reader.name, tc.through, got, err, reader.refused)
					}
				})
			}
		})
	}
}
