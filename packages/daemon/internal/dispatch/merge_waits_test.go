package dispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// mergeWaitsRoute is the route the read asks, for project ACME.
const mergeWaitsRoute = "/api/v1/projects/ACME/merge-window/issue-waits"

// mergeWaitsBody is a project read as Dispatch answers it (dispatch://INFRA-6597's route): one
// issue whose receipt is current, waiting on one predecessor and holding a rank another issue lent
// it, and one whose receipt is stale, which Dispatch answers unknown with no wait.
const mergeWaitsBody = `{"project": "ACME", "issues": [
	{"issue": "ACME-7", "state": "current", "repo": "acme/widgets", "head_sha": "4f2a9c1", "check_run_id": 991,
	 "receipt_seq": 12, "posted_at": "2026-11-30T04:12:09.5Z",
	 "waits": [{"predecessor": "ACME-3", "reason": "order_pending"}],
	 "inherited_rank": {"ranks": ["0|hzzzzz:"], "lent_by": ["ACME-2"]}},
	{"issue": "ACME-9", "state": "unknown", "unknown": "stale_head", "repo": "acme/widgets", "head_sha": "77be010",
	 "check_run_id": 980, "receipt_seq": 11, "posted_at": "2026-11-30T03:58:40Z", "waits": [], "inherited_rank": null}
]}`

// The read is one GET of the project's route, with the client's own bearer, and every field of
// each issue Dispatch answers is read: the state, why an unknown one is unknown, the receipt it
// was read from, the waits and the rank it inherited.
func TestProjectMergeWaitsReadsTheMergeWindowsIssueWaits(t *testing.T) {
	asked := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		asked++
		if r.Method != http.MethodGet || r.URL.EscapedPath() != mergeWaitsRoute {
			t.Errorf("request = %s %s, want GET %s", r.Method, r.URL.EscapedPath(), mergeWaitsRoute)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(mergeWaitsBody))
	}))
	defer server.Close()

	got, err := New(server.URL, BearerTransport(dispatchToken, nil)).ProjectMergeWaits(context.Background(), "ACME")
	if err != nil {
		t.Fatalf("ProjectMergeWaits(ACME) = %v", err)
	}
	if asked != 1 {
		t.Fatalf("the read asked Dispatch %d times, want once", asked)
	}
	current := time.Date(2026, 11, 30, 4, 12, 9, 500_000_000, time.UTC)
	stale := time.Date(2026, 11, 30, 3, 58, 40, 0, time.UTC)
	want := ProjectMergeWaits{Project: "ACME", Issues: []IssueMergeWaits{
		{Issue: "ACME-7", State: MergeWaitsCurrent, Repo: "acme/widgets", HeadSHA: "4f2a9c1", CheckRunID: 991,
			ReceiptSeq: 12, PostedAt: &current, Waits: []MergeWait{{Predecessor: "ACME-3", Reason: "order_pending"}},
			InheritedRank: &InheritedRank{Ranks: []string{"0|hzzzzz:"}, LentBy: []string{"ACME-2"}}},
		{Issue: "ACME-9", State: MergeWaitsUnknown, Unknown: "stale_head", Repo: "acme/widgets", HeadSHA: "77be010",
			CheckRunID: 980, ReceiptSeq: 11, PostedAt: &stale, Waits: []MergeWait{}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ProjectMergeWaits(ACME) = %+v, want %+v", got, want)
	}
}

// A project with no issue to list is an empty list, and still a read: the list is never nil, so a
// caller can tell it from a read that failed.
func TestProjectMergeWaitsOfAProjectWithNoIssueIsAnEmptyList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{"project": "ACME", "issues": []any{}})
	}))
	defer server.Close()

	got, err := New(server.URL, nil).ProjectMergeWaits(context.Background(), "ACME")
	if err != nil || got.Issues == nil || len(got.Issues) != 0 {
		t.Fatalf("ProjectMergeWaits(ACME) = %+v, %v; want an empty, non-nil list", got, err)
	}
}

// A Dispatch without the route, or one that does not know the project, answers 404, which the
// caller tells apart from a failed read (Missing).
func TestProjectMergeWaitsOfADispatchWithoutTheRouteIsMissing(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONStatus(t, w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "no route for GET " + r.URL.Path})
	}))
	defer server.Close()

	got, err := New(server.URL, nil).ProjectMergeWaits(context.Background(), "ACME")
	if !Missing(err) {
		t.Fatalf("ProjectMergeWaits on a Dispatch without the route = %+v, %v; want the 404 Missing reports", got, err)
	}
}

// A body that is not the route's shape is an error and never a read: a missing or stale receipt
// is unknown, never an empty wait, so a body the client cannot read as the route's must not reach
// a reader as a project whose issues wait on nothing. Each case below differs from a body the
// client reads (TestProjectMergeWaitsReadsTheMergeWindowsIssueWaits) in one member.
func TestProjectMergeWaitsRefusesABodyThatIsNotTheRoutesShape(t *testing.T) {
	issue := `{"issue": "ACME-7", "state": "current", "waits": [], "inherited_rank": null}`
	for _, tc := range []struct {
		name, body, names string
	}{
		{name: "not JSON", body: `<html>bad gateway</html>`, names: "decode"},
		{name: "a list", body: `[]`, names: "decode"},
		{name: "no issues", body: `{"project": "ACME"}`, names: "issues"},
		{name: "null issues", body: `{"project": "ACME", "issues": null}`, names: "issues"},
		{name: "no project", body: `{"issues": []}`, names: "project"},
		{name: "another project", body: `{"project": "OTHER", "issues": []}`, names: "OTHER"},
		{name: "an issue with no key", body: `{"project": "ACME", "issues": [{"state": "current", "waits": []}]}`, names: "key"},
		{name: "an issue with no state", body: `{"project": "ACME", "issues": [{"issue": "ACME-7", "waits": []}]}`, names: "state"},
		{name: "a state of no word the route answers", body: `{"project": "ACME", "issues": [{"issue": "ACME-7", "state": "pending", "waits": []}]}`, names: "pending"},
		{name: "an issue with no waits", body: `{"project": "ACME", "issues": [{"issue": "ACME-7", "state": "current"}]}`, names: "waits"},
		{name: "null waits", body: `{"project": "ACME", "issues": [{"issue": "ACME-7", "state": "current", "waits": null}]}`, names: "waits"},
		{name: "an unknown issue with no reason", body: `{"project": "ACME", "issues": [{"issue": "ACME-7", "state": "unknown", "waits": []}]}`, names: "unknown"},
		{name: "an unknown issue with a wait", body: `{"project": "ACME", "issues": [{"issue": "ACME-7", "state": "unknown", "unknown": "no_receipt",
			"waits": [{"predecessor": "ACME-3", "reason": "order_pending"}]}]}`, names: "unknown"},
		{name: "a wait with no predecessor", body: `{"project": "ACME", "issues": [{"issue": "ACME-7", "state": "current",
			"waits": [{"reason": "order_pending"}]}]}`, names: "predecessor"},
		{name: "a wait with no reason", body: `{"project": "ACME", "issues": [{"issue": "ACME-7", "state": "current",
			"waits": [{"predecessor": "ACME-3"}]}]}`, names: "reason"},
		{name: "an inherited rank with no ranks", body: `{"project": "ACME", "issues": [{"issue": "ACME-7", "state": "current",
			"waits": [], "inherited_rank": {"lent_by": ["ACME-2"]}}]}`, names: "ranks"},
		{name: "an inherited rank lent by nobody", body: `{"project": "ACME", "issues": [{"issue": "ACME-7", "state": "current",
			"waits": [], "inherited_rank": {"ranks": ["0|hzzzzz:"]}}]}`, names: "lent_by"},
		{name: "a waits member of another type", body: `{"project": "ACME", "issues": [{"issue": "ACME-7", "state": "current", "waits": "none"}]}`, names: "decode"},
		{name: "a second issue that is not the shape", body: `{"project": "ACME", "issues": [` + issue + `, {"issue": "ACME-8", "state": "current"}]}`, names: "ACME-8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			got, err := New(server.URL, nil).ProjectMergeWaits(context.Background(), "ACME")
			if err == nil {
				t.Fatalf("ProjectMergeWaits of %s = %+v, want an error", tc.body, got)
			}
			if !strings.Contains(err.Error(), tc.names) {
				t.Fatalf("ProjectMergeWaits of %s = %v, want an error naming %q", tc.body, err, tc.names)
			}
			if !reflect.DeepEqual(got, ProjectMergeWaits{}) {
				t.Fatalf("ProjectMergeWaits of %s answered %+v beside its error, want nothing", tc.body, got)
			}
		})
	}
}
