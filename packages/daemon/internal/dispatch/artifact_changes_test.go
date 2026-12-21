package dispatch

import (
	"cmp"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

// The change set is read as Dispatch's route writes it (its api.artifactChanges): the pair it
// compared, whether the ask blocks were the whole change and whether nothing changed, and
// each changed unit and typed block with how it changed. Each run of the text outside every `##`
// section carries the place it stands at: before the first section, or after a named section,
// a repeated heading by its occurrence. The pair is asked for in the query, so the route compares
// the two versions the caller names.
func TestArtifactChangesReadsTheChangeSetDispatchAnswers(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/artifacts/doc-7/changes" {
			t.Fatalf("request = %s %s, want GET /api/v1/artifacts/doc-7/changes", r.Method, r.URL.Path)
		}
		if from, to := r.URL.Query().Get("from"), r.URL.Query().Get("to"); from != "3" || to != "5" {
			t.Fatalf("query from=%q to=%q, want from=3 to=5", from, to)
		}
		assertBearer(t, r)
		writeJSON(t, w, map[string]any{
			"artifact_id":   "doc-7",
			"from":          3,
			"to":            5,
			"decision_only": false,
			"unchanged":     false,
			"sections": []map[string]any{
				{"heading": "", "occurrence": 0, "change": "changed", "place": "before_first_section"},
				{"heading": "Requirements", "occurrence": 0, "change": "changed"},
				{"heading": "", "occurrence": 0, "change": "moved", "place": "after_section", "after_heading": "Requirements", "after_occurrence": 0},
				{"heading": "Rollout", "occurrence": 1, "change": "added"},
				{"heading": "Scope", "occurrence": 0, "change": "moved"},
				{"heading": "", "occurrence": 0, "change": "removed", "place": "after_section", "after_heading": "Notes", "after_occurrence": 2},
			},
			"blocks": []map[string]any{
				{"id": "r2", "type": "requirement", "change": "changed"},
				{"id": "c-live", "type": "check", "change": "removed"},
			},
		})
	}))
	defer server.Close()

	changes, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ArtifactChanges(context.Background(), "doc-7", 3, 5)
	if err != nil {
		t.Fatalf("read the change set: %v", err)
	}
	want := ArtifactChanges{
		ArtifactID: "doc-7", From: 3, To: 5,
		Sections: []SectionChange{
			{Heading: "", Occurrence: 0, Change: ChangeChanged, Place: PlaceBeforeFirstSection},
			{Heading: "Requirements", Occurrence: 0, Change: ChangeChanged},
			{Heading: "", Occurrence: 0, Change: ChangeMoved, Place: PlaceAfterSection, AfterHeading: "Requirements"},
			{Heading: "Rollout", Occurrence: 1, Change: ChangeAdded},
			{Heading: "Scope", Occurrence: 0, Change: ChangeMoved},
			{Heading: "", Occurrence: 0, Change: ChangeRemoved, Place: PlaceAfterSection, AfterHeading: "Notes", AfterOccurrence: 2},
		},
		Blocks: []BlockChange{
			{ID: "r2", Type: "requirement", Change: ChangeChanged},
			{ID: "c-live", Type: "check", Change: ChangeRemoved},
		},
	}
	if !reflect.DeepEqual(changes, want) {
		t.Fatalf("change set = %#v, want %#v", changes, want)
	}
}

// Two versions that hold no change at all are one unchanged answer: the route says so, names no
// unit and no block, and is not ask-only. A Dispatch from before the field sends no
// `unchanged` and no place for a run, and the client reads its answer as neither unchanged nor
// placed, so nothing it says is read as more than it says.
func TestArtifactChangesReadsAnUnchangedPair(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer map[string]any
		want   ArtifactChanges
	}{
		{name: "an unchanged pair",
			answer: map[string]any{"artifact_id": "doc-7", "from": 4, "to": 5, "decision_only": false, "unchanged": true,
				"sections": []any{}, "blocks": []any{}},
			want: ArtifactChanges{ArtifactID: "doc-7", From: 4, To: 5, Unchanged: true, Sections: []SectionChange{}, Blocks: []BlockChange{}}},
		{name: "a Dispatch from before the field",
			answer: map[string]any{"artifact_id": "doc-7", "from": 4, "to": 5, "decision_only": false,
				"sections": []map[string]any{{"heading": "", "occurrence": 0, "change": "changed"}}, "blocks": []any{}},
			want: ArtifactChanges{ArtifactID: "doc-7", From: 4, To: 5, Sections: []SectionChange{{Change: ChangeChanged}}, Blocks: []BlockChange{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeJSON(t, w, tc.answer)
			}))
			defer server.Close()

			changes, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ArtifactChanges(context.Background(), "doc-7", 4, 5)
			if err != nil {
				t.Fatalf("read the change set: %v", err)
			}
			if !reflect.DeepEqual(changes, tc.want) {
				t.Fatalf("change set = %#v, want %#v", changes, tc.want)
			}
		})
	}
}

// Two versions whose only difference is an answered ask block are one ask-only change:
// the route says so and names no section and no block, and the client keeps both lists empty
// rather than reading the change as unknown.
func TestArtifactChangesReadsADecisionOnlyChange(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(t, w, map[string]any{"artifact_id": "doc-7", "from": 4, "to": 5, "decision_only": true,
			"sections": []any{}, "blocks": []any{}})
	}))
	defer server.Close()

	changes, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ArtifactChanges(context.Background(), "doc-7", 4, 5)
	if err != nil {
		t.Fatalf("read the change set: %v", err)
	}
	if !changes.DecisionOnly || len(changes.Sections) != 0 || len(changes.Blocks) != 0 {
		t.Fatalf("change set = %#v, want an ask-only change naming no section and no block", changes)
	}
}

// A Dispatch build whose release has no changes route answers 404 from its router, `no route for
// <METHOD> <path>`, or 405 where the path matches a route of another method; either is
// ErrNoChangesRoute, wrapped around Dispatch's own refusal so the reason a caller records keeps
// what Dispatch said. A 404 ARTIFACT_NOT_FOUND is a document Dispatch no longer holds, which is
// ErrDocumentNotFound and never ErrNoChangesRoute, so the reason recorded says the document is
// gone rather than that Dispatch lacks the route. A 404 NOT_FOUND the route itself answers, for a
// version the document does not have, is neither, and nor is a 500, Dispatch failing the read:
// read as either, an answer of a build that has the route would be recorded as one of a build
// without it, or a pair nobody can ever read.
func TestArtifactChangesNamesADispatchWithoutTheRoute(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    any
		noRoute bool
		gone    bool
	}{
		{name: "the router's 404", status: http.StatusNotFound, body: map[string]string{"code": "NOT_FOUND", "error": "no route for GET /api/v1/artifacts/doc-7/changes"}, noRoute: true},
		{name: "a 405 for a path another method serves", status: http.StatusMethodNotAllowed, body: map[string]string{"error": "method not allowed"}, noRoute: true},
		{name: "a document Dispatch no longer holds", status: http.StatusNotFound, body: map[string]string{"code": "ARTIFACT_NOT_FOUND", "error": "artifact not found"}, gone: true},
		{name: "the route's 404 for a version the document does not have", status: http.StatusNotFound, body: map[string]string{"code": "NOT_FOUND", "error": "the document has no version 5"}},
		{name: "a 500", status: http.StatusInternalServerError, body: map[string]string{"code": "INTERNAL", "error": "the read failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeJSONStatus(t, w, tc.status, tc.body)
			}))
			defer server.Close()

			_, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ArtifactChanges(context.Background(), "doc-7", 3, 5)
			if err == nil {
				t.Fatalf("read the change set against a %d = no error, want one", tc.status)
			}
			if got := errors.Is(err, ErrNoChangesRoute); got != tc.noRoute {
				t.Fatalf("errors.Is(%v, ErrNoChangesRoute) = %t, want %t", err, got, tc.noRoute)
			}
			if got := errors.Is(err, ErrDocumentNotFound); got != tc.gone {
				t.Fatalf("errors.Is(%v, ErrDocumentNotFound) = %t, want %t", err, got, tc.gone)
			}
			var refusal *Error
			if !errors.As(err, &refusal) || refusal.Status != tc.status {
				t.Fatalf("error = %#v, want Dispatch's own %d refusal kept inside it", err, tc.status)
			}
		})
	}
}

// The approved version before a version is read from the document's review history, which
// Dispatch serves newest first with every review, changes requests among them. The answer is the
// highest version below the one asked about that a person approved (Review.ByPerson), a carry of a
// person's approval among them: a changes request names no approved version however high it
// stands, an approval at or above the version asked about is not before it, and a history with no
// approval below it answers 0, the version a document with no earlier approval is read from.
// Every `approved` review below the version asked that is no person's, a session's, an App's
// (`github_app`) or a plan review, is passed over and returned, each once, whatever its version and
// wherever Dispatch's list, ordered by when each review was made, holds it: one of the very version
// a person also approved, and one below the version taken, in either order.
func TestApprovedVersionBeforeReadsTheHighestApprovalBelowTheVersion(t *testing.T) {
	alice := map[string]string{"kind": "user", "id": "alice"}
	architect := map[string]string{"kind": "session", "id": "ses_architect"}
	checks := map[string]string{"kind": "github_app", "id": "acme-checks"}
	approval := func(id string, version int, kind string, actor map[string]string) map[string]any {
		return map[string]any{"id": id, "artifact_id": "doc-7", "version": version, "state": "approved", "kind": kind, "actor": actor}
	}
	passed := func(version int, kind string, actor map[string]string) Review {
		return Review{Version: version, State: "approved", Actor: Actor{Kind: actor["kind"], ID: actor["id"]}, Kind: new(kind)}
	}
	carry := approval("c6", 6, "person", alice)
	carry["carries_version"] = 5
	history := []map[string]any{
		approval("r6", 6, "person", alice),
		{"id": "r5", "artifact_id": "doc-7", "version": 5, "state": "changes_requested", "kind": "person", "reason": "Name the rollback."},
		approval("r4", 4, "person", alice),
		{"id": "r3", "artifact_id": "doc-7", "version": 3, "state": "changes_requested", "kind": "person", "reason": "Too broad."},
		approval("r2", 2, "person", alice),
	}
	for _, tc := range []struct {
		name    string
		reviews []map[string]any
		version int
		want    int
		passed  []Review
	}{
		{name: "the newest approval below the version", reviews: history, version: 7, want: 6},
		{name: "past a changes request above the newest approval below it", reviews: history, version: 6, want: 4},
		{name: "an approval of the version itself is not before it", reviews: history, version: 4, want: 2},
		{name: "no approval below the version", reviews: history, version: 2, want: 0},
		{name: "a history of changes requests alone", reviews: history[1:2], version: 9, want: 0},
		{name: "no review at all", reviews: []map[string]any{}, version: 3, want: 0},
		{name: "a session's approval of version 6 above a person's of version 4",
			reviews: []map[string]any{approval("s6", 6, "person", architect), approval("p4", 4, "person", alice)}, version: 7, want: 4,
			passed: []Review{passed(6, "person", architect)}},
		{name: "a github_app's approval of version 6 above a person's of version 4",
			reviews: []map[string]any{approval("a6", 6, "person", checks), approval("p4", 4, "person", alice)}, version: 7, want: 4,
			passed: []Review{passed(6, "person", checks)}},
		{name: "a plan review of version 6 above a person's approval of version 4",
			reviews: []map[string]any{approval("pr6", 6, "plan_review", alice), approval("p4", 4, "person", alice)}, version: 7, want: 4,
			passed: []Review{passed(6, "plan_review", alice)}},
		{name: "a session's approval of version 6 made after a person's of version 6",
			reviews: []map[string]any{approval("s6", 6, "person", architect), approval("p6", 6, "person", alice)}, version: 7, want: 6,
			passed: []Review{passed(6, "person", architect)}},
		{name: "a session's approval of version 6 made before a person's of version 6",
			reviews: []map[string]any{approval("p6", 6, "person", alice), approval("s6", 6, "person", architect)}, version: 7, want: 6,
			passed: []Review{passed(6, "person", architect)}},
		{name: "a session's approval of version 6, a github_app's of version 5 and a person's of version 5",
			reviews: []map[string]any{approval("s6", 6, "person", architect), approval("a5", 5, "person", checks), approval("p5", 5, "person", alice)},
			version: 7, want: 5, passed: []Review{passed(5, "person", checks), passed(6, "person", architect)}},
		{name: "a session's approval of version 4 made after a person's of version 6",
			reviews: []map[string]any{approval("s4", 4, "person", architect), approval("p6", 6, "person", alice)}, version: 7, want: 6,
			passed: []Review{passed(4, "person", architect)}},
		{name: "a session's approval of version 4 made before a person's of version 6",
			reviews: []map[string]any{approval("p6", 6, "person", alice), approval("s4", 4, "person", architect)}, version: 7, want: 6,
			passed: []Review{passed(4, "person", architect)}},
		{name: "a person's carry to version 6 above a person's approval of version 4",
			reviews: []map[string]any{carry, approval("p4", 4, "person", alice)}, version: 7, want: 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/artifacts/doc-7/reviews" {
					t.Fatalf("request = %s %s, want GET /api/v1/artifacts/doc-7/reviews", r.Method, r.URL.Path)
				}
				assertBearer(t, r)
				writeJSON(t, w, tc.reviews)
			}))
			defer server.Close()

			got, refused, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ApprovedVersionBefore(context.Background(), "doc-7", tc.version)
			if err != nil {
				t.Fatalf("read the review history: %v", err)
			}
			if got != tc.want {
				t.Errorf("approved version before %d = %d, want %d", tc.version, got, tc.want)
			}
			// The order of the reviews passed over is not the rule's; each is returned once.
			slices.SortFunc(refused, func(a, b Review) int {
				return cmp.Or(cmp.Compare(a.Version, b.Version), cmp.Compare(a.Actor.Name(), b.Actor.Name()))
			})
			if len(refused) != len(tc.passed) || (len(refused) != 0 && !reflect.DeepEqual(refused, tc.passed)) {
				t.Errorf("the reviews passed over before %d = %v, want %v", tc.version, recordsOfReviews(refused), recordsOfReviews(tc.passed))
			}
		})
	}
}

// A failed read of the review history is the request's failure, and never 0: answering 0 would
// read a document with an earlier approval as one with none.
func TestApprovedVersionBeforeReportsAFailedRead(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONStatus(t, w, http.StatusServiceUnavailable, map[string]string{"error": "maintenance"})
	}))
	defer server.Close()

	if got, _, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ApprovedVersionBefore(context.Background(), "doc-7", 5); err == nil {
		t.Fatalf("approved version before 5 against a 503 = %d with no error, want the failure", got)
	}
}

// A document Dispatch no longer holds answers its review history 404 ARTIFACT_NOT_FOUND, which is
// ErrDocumentNotFound wrapped around Dispatch's own refusal, as the changes route's answer is: a
// caller records that history unread at once rather than reads it again on its backoff. Any other
// failure of the read is not.
func TestApprovedVersionBeforeNamesADocumentDispatchNoLongerHolds(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   any
		gone   bool
	}{
		{name: "a document Dispatch no longer holds", status: http.StatusNotFound, body: map[string]string{"code": "ARTIFACT_NOT_FOUND", "error": "artifact not found"}, gone: true},
		{name: "the router's 404", status: http.StatusNotFound, body: map[string]string{"code": "NOT_FOUND", "error": "no route for GET /api/v1/artifacts/doc-7/reviews"}},
		{name: "a 503", status: http.StatusServiceUnavailable, body: map[string]string{"error": "maintenance"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				writeJSONStatus(t, w, tc.status, tc.body)
			}))
			defer server.Close()

			_, _, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).ApprovedVersionBefore(context.Background(), "doc-7", 5)
			if err == nil {
				t.Fatalf("read the review history against a %d = no error, want one", tc.status)
			}
			if got := errors.Is(err, ErrDocumentNotFound); got != tc.gone {
				t.Fatalf("errors.Is(%v, ErrDocumentNotFound) = %t, want %t", err, got, tc.gone)
			}
			var refusal *Error
			if !errors.As(err, &refusal) || refusal.Status != tc.status {
				t.Fatalf("error = %#v, want Dispatch's own %d refusal kept inside it", err, tc.status)
			}
		})
	}
}
