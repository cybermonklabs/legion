package intake

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

func TestTaskClosedPeriodReturnsOnlyFailuresBetweenVerifiedCloseAndReopen(t *testing.T) {
	const issue = "ACME-1"
	first := []json.RawMessage{
		json.RawMessage(`{"id":101,"seq":1,"type":"result.recorded","issue_key":"ACME-1","payload":{"verdict":"fail","result_id":"before-close","check_block_id":"doc"}}`),
		json.RawMessage(`{"id":102,"seq":2,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"cancelled","request_id":"6bb8ade0-6c22-46a9-a4b2-e0291a1a5cdd"}}}`),
		json.RawMessage(`{"id":103,"seq":3,"type":"result.recorded","issue_key":"ACME-1","payload":{"verdict":"fail","result_id":"after-cancel","check_block_id":"doc"}}`),
		json.RawMessage(`{"id":104,"seq":4,"type":"issue.updated","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"todo","changed":["status","closed_at"]}}`),
		json.RawMessage(`{"id":105,"seq":5,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:05:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`),
	}
	second := []json.RawMessage{
		json.RawMessage(`{"id":106,"seq":6,"type":"result.recorded","issue_key":"ACME-1","payload":{"verdict":"pass","result_id":"late-pass","check_block_id":"doc"}}`),
		json.RawMessage(`{"id":107,"seq":7,"type":"result.recorded","issue_key":"ACME-1","payload":{"verdict":"fail","result_id":"late-fail","check_block_id":"doc","commit_sha":"8d393bec13e211a3d9c8d00b5ea2fa543897ebea"}}`),
		json.RawMessage(`{"id":108,"seq":8,"type":"issue.updated","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"todo","changed":["status","closed_at"]}}`),
		json.RawMessage(`{"id":109,"seq":9,"type":"result.recorded","issue_key":"ACME-1","payload":{"verdict":"fail","result_id":"after-reopen","check_block_id":"doc"}}`),
	}
	for _, tc := range []struct {
		name    string
		through int64
		want    []int64
	}{
		{name: "cancelled close conveys no retained defect", through: 3},
		{name: "before the authorized reopen", through: 7, want: []int64{105, 107}},
		{name: "after the reopen", through: 9},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
				if key != issue {
					t.Fatalf("read issue %s, want %s", key, issue)
				}
				switch after {
				case 0:
					return dispatch.EventPage{Events: first, Last: 5, More: true}, nil
				case 5:
					return dispatch.EventPage{Events: second, Last: 9}, nil
				default:
					t.Fatalf("unexpected page after revision %d", after)
					return dispatch.EventPage{}, nil
				}
			}
			got, err := ReadTaskClosedPeriod(t.Context(), read, issue, 0, tc.through, false)
			if err != nil {
				t.Fatal(err)
			}
			var ids []int64
			for _, observation := range got {
				ids = append(ids, observation.Event)
			}
			if !slices.Equal(ids, tc.want) {
				t.Fatalf("recovered event IDs %v, want %v", ids, tc.want)
			}
			if len(got) == 2 {
				failure, ok := got[1].Fact.(DispatchResultChanged)
				if !ok || failure.Check != "doc" || failure.ResultID != "late-fail" || failure.Commit != "8d393bec13e211a3d9c8d00b5ea2fa543897ebea" {
					t.Fatalf("recovered failure %#v omits its source", got[1].Fact)
				}
			}
		})
	}
}

func TestTaskIssueFactRequiresTheStoredEvent(t *testing.T) {
	hint := IssueHint{Issue: "ACME-1", Event: 107, Revision: 7, Kind: "result.recorded"}
	for _, tc := range []struct {
		name  string
		raw   json.RawMessage
		found bool
		valid bool
	}{
		{name: "missing stored event"},
		{name: "wrong issue", found: true, raw: json.RawMessage(`{"id":107,"seq":7,"type":"result.recorded","issue_key":"ACME-2"}`)},
		{name: "exact stored event", found: true, valid: true, raw: json.RawMessage(`{"id":107,"seq":7,"type":"result.recorded","issue_key":"ACME-1","payload":{"verdict":"fail","result_id":"late-fail","check_block_id":"doc"}}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, issue string, event int64) (json.RawMessage, bool, error) {
				if issue != hint.Issue || event != hint.Event {
					t.Fatalf("read event %d of %s, want event %d of %s", event, issue, hint.Event, hint.Issue)
				}
				return tc.raw, tc.found, nil
			}
			fact, err := ReadTaskIssueFact(t.Context(), read, hint)
			if !tc.valid {
				if err == nil || fact != nil {
					t.Fatalf("readback returned fact=%+v error=%v, want a retryable read error and no fact", fact, err)
				}
				return
			}
			result, ok := fact.(DispatchResultChanged)
			if err != nil || !ok || result.ResultID != "late-fail" || result.Seq != hint.Revision {
				t.Fatalf("readback returned fact=%+v error=%v, want the exact stored failure", fact, err)
			}
		})
	}
}

func TestTaskIssueLifecycleRequiresTheStoredReopen(t *testing.T) {
	hint := IssueHint{Issue: "ACME-1", Event: 108, Revision: 8, Kind: "issue.updated", Lifecycle: true}
	read := func(_ context.Context, issue string, event int64) (json.RawMessage, bool, error) {
		if issue != hint.Issue || event != hint.Event {
			t.Fatalf("read event %d of %s, want event %d of %s", event, issue, hint.Event, hint.Issue)
		}
		return nil, false, nil
	}
	change, fact, err := ReadTaskIssueLifecycle(t.Context(), read, hint)
	if err == nil || change.Resumed || fact.Key != "" {
		t.Fatalf("readback returned change=%+v fact=%+v error=%v, want a read error and no transition", change, fact, err)
	}
}

func TestTaskClosedPeriodRequiresHistoryThroughItsBound(t *testing.T) {
	const issue = "ACME-1"
	read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
		if key != issue || after != 4 {
			t.Fatalf("read history of %s after %d, want %s after 4", key, after, issue)
		}
		return dispatch.EventPage{Last: 6, Events: []json.RawMessage{
			json.RawMessage(`{"id":105,"seq":5,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:05:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`),
			json.RawMessage(`{"id":106,"seq":6,"type":"result.recorded","issue_key":"ACME-1","payload":{"verdict":"fail","result_id":"late-fail","check_block_id":"doc"}}`),
		}}, nil
	}
	if facts, err := ReadTaskClosedPeriod(t.Context(), read, issue, 4, 6, false); err != nil || len(facts) != 2 || facts[1].Event != 106 {
		t.Fatalf("complete history returned facts=%+v error=%v, want the verified close and exact failure", facts, err)
	}
	if facts, err := ReadTaskClosedPeriod(t.Context(), read, issue, 4, 7, false); err == nil || len(facts) != 0 {
		t.Fatalf("short history returned facts=%+v error=%v, want a read error and no partial facts", facts, err)
	}
}
