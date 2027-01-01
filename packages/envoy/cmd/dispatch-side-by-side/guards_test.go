package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

// A guard that the server ignores is found by its stale value, though both sides ignore it alike: the run
// says so and does not fail for it. A guard that no accepted write names is a gap.
func TestTheReportNamesAGuardThatStopsNothingAndOneNoWriteGotPast(t *testing.T) {
	t.Parallel()
	run := newRunLog(nil)
	add := func(route, detail string, setup, status int, code string) {
		run.Requests = append(run.Requests, sidebyside.Request{Mount: route, Kind: sidebyside.KindGuard, Detail: detail, Setup: setup})
		run.Answered = append(run.Answered, baseAnswer{Status: status, Code: code})
	}
	const edits, comments, asks = "POST /api/v2/artifacts/{id}/edits", "PATCH /api/v1/comments/{id}", "PUT /api/v2/asks/{id}/state"
	add(edits, "delete_count, held", 1, http.StatusCreated, "")
	add(edits, "delete_count, held", 0, http.StatusOK, "")
	add(edits, "delete_count, stale", 0, http.StatusConflict, "DOCUMENT_DELETED_SINCE_READ")
	add(comments, "base_revision, held", 0, http.StatusOK, "")
	add(comments, "base_revision, stale", 0, http.StatusOK, "")
	add(asks, "expected_answer_at, held", 0, http.StatusConflict, "ASK_ANSWER_CHANGED")
	got := newGuardReport(run, scope{})
	want := []guardedWrite{
		{Route: comments, Guard: "base_revision", Held: "200", Stale: "200"},
		{Route: edits, Guard: "delete_count", Held: "200", Stale: "409 DOCUMENT_DELETED_SINCE_READ"},
		{Route: asks, Guard: "expected_answer_at", Held: "409 ASK_ANSWER_CHANGED"},
	}
	if !slices.Equal(got.Guards, want) {
		t.Fatalf("the guarded writes are %+v, want %+v", got.Guards, want)
	}
	found := newReport(nil, nil, run, scope{})
	said := found.markdown()
	for _, line := range []string{
		"though the value was just read (1):\n\n- `expected_answer_at` on " + asks + ": the base answered 409 ASK_ANSWER_CHANGED\n",
		"so they stop no lost write there (1):\n\n- `base_revision` on " + comments + ": the base answered 200\n",
	} {
		if !strings.Contains(said, line) {
			t.Errorf("the report does not say %q:\n%s", line, said)
		}
	}
	if _, why := found.verdict(); strings.Contains(why, "guard") {
		t.Errorf("the run fails for a guard: %s", why)
	}
}
