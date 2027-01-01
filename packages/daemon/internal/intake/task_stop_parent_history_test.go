package intake

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

// A root's stop reads the root's history for a verified close it must not overtake, and a parent the root
// gained and lost in that history is part of it. An admission refuses the same history: its root moved.
func TestAStopsHistoryReadReadsPastAParentChangeThatAnAdmissionRefuses(t *testing.T) {
	t.Parallel()
	const key = "ACME-1"
	closedAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	event := func(seq int64, body string) json.RawMessage {
		raw, err := json.Marshal(map[string]any{"id": 100 + seq, "seq": seq, "issue_key": key})
		if err != nil {
			t.Fatal(err)
		}
		return append(raw[:len(raw)-1], ","+body+"}"...)
	}
	parented := func(seq int64, status string) json.RawMessage {
		return event(seq, `"type":"issue.updated","actor":{"kind":"user","id":"person"},"payload":{"key":"ACME-1","status":"`+status+
			`","parent":"ACME-9","labels":["legion"],"changed":["parent"]}`)
	}
	unparented := func(seq int64, status string) json.RawMessage {
		return event(seq, `"type":"issue.updated","actor":{"kind":"user","id":"person"},"payload":{"key":"ACME-1","status":"`+status+
			`","parent":null,"labels":["legion"],"changed":["parent"]}`)
	}
	closed := func(seq int64) json.RawMessage {
		return event(seq, `"type":"issue.closed","actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":{"key":"ACME-1","status":"done",`+
			`"closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}`)
	}
	failed := func(seq int64) json.RawMessage {
		return event(seq, `"type":"result.recorded","created_at":"2026-12-10T12:01:00Z","payload":{"verdict":"fail","result_id":"while-closed",`+
			`"check_block_id":"doc","commit_sha":"8d393bec13e211a3d9c8d00b5ea2fa543897ebea"}`)
	}
	reopened := func(seq int64) json.RawMessage {
		return event(seq, `"type":"issue.updated","actor":{"kind":"user","id":"person"},"payload":{"key":"ACME-1","status":"backlog",`+
			`"labels":["legion"],"changed":["status","closed_at"]}`)
	}
	for _, tc := range []struct {
		name   string
		events []json.RawMessage
		close  int64
	}{
		{name: "a parent gained and lost before the close", close: 14,
			events: []json.RawMessage{parented(12, "in_progress"), unparented(13, "in_progress"), closed(14), failed(15), reopened(16)}},
		{name: "a parent gained and lost after the close", close: 12,
			events: []json.RawMessage{closed(12), parented(13, "done"), unparented(14, "done"), failed(15), reopened(16)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			read := func(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
				if issue != key {
					t.Fatalf("read %s, want %s", issue, key)
				}
				page := dispatch.EventPage{Last: after}
				for _, raw := range tc.events {
					var stored struct {
						Seq int64 `json:"seq"`
					}
					if err := json.Unmarshal(raw, &stored); err != nil {
						t.Fatal(err)
					}
					if stored.Seq > after {
						page.Events, page.Last = append(page.Events, raw), stored.Seq
					}
				}
				return page, nil
			}
			observed, err := ReadUnobservedTaskCloseBeforeStop(t.Context(), read, key, 11, 16)
			if err != nil || observed.Event != 100+tc.close {
				t.Fatalf("the stop's read of revisions 12-16 found %+v, %v; want the verified close at %d", observed, err, tc.close)
			}
			recovered, err := ReadTaskReopenProgress(t.Context(), read, key, tc.close, 16, closedAt)
			if err != nil || recovered.CloseRevision != tc.close || recovered.Reopen.Revision != 16 ||
				len(recovered.Failures) != 1 || recovered.Failures[0].Event != 115 {
				t.Fatalf("the stop's read of the closed period from %d = %+v, %v; want the close at %d, the failure at 15 and the reopen at 16",
					tc.close, recovered, err, tc.close)
			}
			if _, err := ReadUnobservedTaskClose(t.Context(), read, key, 11, 16); !errors.Is(err, ErrTaskRootMembershipChanged) {
				t.Fatalf("the admission's read of revisions 12-16 = %v, want %v", err, ErrTaskRootMembershipChanged)
			}
		})
	}
}

func TestAStopsHistoryReadRejectsAMalformedUpdate(t *testing.T) {
	t.Parallel()
	const key = "ACME-1"
	read := func(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
		if issue != key || after != 11 {
			t.Fatalf("read history of %s after %d, want %s after 11", issue, after, key)
		}
		return dispatch.EventPage{
			Events: []json.RawMessage{json.RawMessage(`{"id":112,"seq":12,"issue_key":"ACME-1","type":"issue.updated","payload":{"changed":"parent"}}`)},
			Last:   12,
		}, nil
	}
	_, err := ReadUnobservedTaskCloseBeforeStop(t.Context(), read, key, 11, 12)
	var payloadErr *json.UnmarshalTypeError
	if !errors.As(err, &payloadErr) || payloadErr.Field != "changed" {
		t.Fatalf("the stop's read of a malformed update returned %v, want a JSON type error for changed", err)
	}
}
