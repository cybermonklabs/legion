package conflicts

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// The review comparison takes commit ids of either form, 40 lowercase hex digits in a SHA-1
// repository and 64 in a SHA-256 one, and refuses two forms in one comparison.

const commitIDFormsRefusal = "the review requires an exact repository and full commit IDs of one format\n"

func TestCommitIDFormsReviewCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, id, head string
		want           bool
	}{
		{name: "sha1", id: strings.Repeat("b", 40), head: strings.Repeat("a", 40), want: true},
		{name: "sha256", id: strings.Repeat("b", 64), head: strings.Repeat("a", 64), want: true},
		{name: "40 with head 64", id: strings.Repeat("b", 40), head: strings.Repeat("a", 64)},
		{name: "64 with head 40", id: strings.Repeat("b", 64), head: strings.Repeat("a", 40)},
		{name: "uppercase 64", id: strings.Repeat("B", 64), head: strings.Repeat("a", 64)},
		{name: "uppercase 40", id: strings.Repeat("B", 40), head: strings.Repeat("a", 40)},
		{name: "39 digits", id: strings.Repeat("b", 39), head: strings.Repeat("a", 39)},
		{name: "63 digits", id: strings.Repeat("b", 63), head: strings.Repeat("a", 63)},
		{name: "65 digits", id: strings.Repeat("b", 65), head: strings.Repeat("a", 65)},
		{name: "zero 40", id: strings.Repeat("0", 40), head: strings.Repeat("a", 40)},
		{name: "zero 64", id: strings.Repeat("0", 64), head: strings.Repeat("a", 64)},
	} {
		if got := reviewCommit(tc.id, tc.head); got != tc.want {
			t.Errorf("%s: reviewCommit(%d digits %q, head %d digits) = %t, want %t", tc.name, len(tc.id), tc.id, len(tc.head), got, tc.want)
		}
	}
}

// TestCommitIDFormsClientReviewComparison drives the client against a worker that echoes the
// subject with a chosen merge base, and checks the exact ids the client sent.
func TestCommitIDFormsClientReviewComparison(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, base, head, mergeBase string
		accepted                    bool
	}{
		{name: "sha1", base: strings.Repeat("b", 40), head: strings.Repeat("a", 40), mergeBase: strings.Repeat("c", 40), accepted: true},
		{name: "sha256", base: strings.Repeat("b", 64), head: strings.Repeat("a", 64), mergeBase: strings.Repeat("c", 64), accepted: true},
		{name: "merge base 40 for head 64", base: strings.Repeat("b", 64), head: strings.Repeat("a", 64), mergeBase: strings.Repeat("c", 40)},
		{name: "merge base 64 for head 40", base: strings.Repeat("b", 40), head: strings.Repeat("a", 40), mergeBase: strings.Repeat("c", 64)},
		{name: "uppercase merge base 64", base: strings.Repeat("b", 64), head: strings.Repeat("a", 64), mergeBase: strings.Repeat("C", 64)},
		{name: "merge base 63 for head 64", base: strings.Repeat("b", 64), head: strings.Repeat("a", 64), mergeBase: strings.Repeat("c", 63)},
		{name: "merge base 65 for head 64", base: strings.Repeat("b", 64), head: strings.Repeat("a", 64), mergeBase: strings.Repeat("c", 65)},
		{name: "merge base 39 for head 40", base: strings.Repeat("b", 40), head: strings.Repeat("a", 40), mergeBase: strings.Repeat("c", 39)},
		{name: "zero merge base 64", base: strings.Repeat("b", 64), head: strings.Repeat("a", 64), mergeBase: strings.Repeat("0", 64)},
		{name: "zero merge base 40", base: strings.Repeat("b", 40), head: strings.Repeat("a", 40), mergeBase: strings.Repeat("0", 40)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var sent []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/review-comparison" {
					http.NotFound(w, r)
					return
				}
				body, _ := io.ReadAll(r.Body)
				mu.Lock()
				sent = body
				mu.Unlock()
				var req ReviewRequest
				if err := json.Unmarshal(body, &req); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				respond(w, ReviewAnswer{Subject: req.ReviewSubject, MergeBase: tc.mergeBase})
			}))
			t.Cleanup(server.Close)
			client := NewClient(server.URL, server.Client())
			subject := ReviewSubject{Repo: "acme/widgets", RepositoryID: 91, Base: tc.base, Head: tc.head}
			got, err := client.ReviewComparison(t.Context(), ReviewRequest{ReviewSubject: subject, FetchToken: "ghs_forms"})
			mu.Lock()
			var wire ReviewRequest
			decodeErr := json.Unmarshal(sent, &wire)
			mu.Unlock()
			if decodeErr != nil || wire.Head != tc.head || wire.Base != tc.base {
				t.Fatalf("the client sent %s (%v), want head %q and base %q whole", sent, decodeErr, tc.head, tc.base)
			}
			if tc.accepted {
				if err != nil || got.Subject != subject || got.MergeBase != tc.mergeBase {
					t.Fatalf("ReviewComparison(head %d digits, merge base %d digits) = %+v, %v; want merge base %q taken", len(tc.head), len(tc.mergeBase), got, err, tc.mergeBase)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "inconsistent review evidence") || got != (ReviewAnswer{}) {
				t.Fatalf("ReviewComparison(head %d digits, merge base %d digits %q) = %+v, %v; want the inconsistent-evidence refusal", len(tc.head), len(tc.mergeBase), tc.mergeBase, got, err)
			}
		})
	}
}

// TestCommitIDFormsHandlerReviewComparison drives the worker's route. Its one review slot is held,
// so a request the route takes is answered at once without git: a 200 that echoes the subject and
// names no merge base. A request it refuses is a 400 with the refusal's text.
func TestCommitIDFormsHandlerReviewComparison(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, base, head, previous string
		taken                      bool
	}{
		{name: "sha1", base: strings.Repeat("b", 40), head: strings.Repeat("a", 40), taken: true},
		{name: "sha256", base: strings.Repeat("b", 64), head: strings.Repeat("a", 64), taken: true},
		{name: "sha1 with previous", base: strings.Repeat("b", 40), head: strings.Repeat("a", 40), previous: strings.Repeat("d", 40), taken: true},
		{name: "sha256 with previous", base: strings.Repeat("b", 64), head: strings.Repeat("a", 64), previous: strings.Repeat("d", 64), taken: true},
		{name: "base 40 with head 64", base: strings.Repeat("b", 40), head: strings.Repeat("a", 64)},
		{name: "base 64 with head 40", base: strings.Repeat("b", 64), head: strings.Repeat("a", 40)},
		{name: "previous 40 with head 64", base: strings.Repeat("b", 64), head: strings.Repeat("a", 64), previous: strings.Repeat("d", 40)},
		{name: "previous 64 with head 40", base: strings.Repeat("b", 40), head: strings.Repeat("a", 40), previous: strings.Repeat("d", 64)},
		{name: "uppercase head 64", base: strings.Repeat("b", 64), head: strings.Repeat("A", 64)},
		{name: "uppercase base 64", base: strings.Repeat("B", 64), head: strings.Repeat("a", 64)},
		{name: "39 digits", base: strings.Repeat("b", 39), head: strings.Repeat("a", 39)},
		{name: "63 digits", base: strings.Repeat("b", 63), head: strings.Repeat("a", 63)},
		{name: "65 digits", base: strings.Repeat("b", 65), head: strings.Repeat("a", 65)},
		{name: "zero base 64", base: strings.Repeat("0", 64), head: strings.Repeat("a", 64)},
		{name: "zero head 64", base: strings.Repeat("b", 64), head: strings.Repeat("0", 64)},
		{name: "zero head 40", base: strings.Repeat("b", 40), head: strings.Repeat("0", 40)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHandler(t.TempDir(), "http://127.0.0.1:9", 1, false)
			h.reviewSlots <- struct{}{} // no comparison starts: a taken request answers without git
			subject := ReviewSubject{Repo: "acme/widgets", RepositoryID: 91, Base: tc.base, Head: tc.head, Previous: tc.previous}
			body, err := json.Marshal(ReviewRequest{ReviewSubject: subject, FetchToken: "ghs_forms"})
			if err != nil {
				t.Fatal(err)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/review-comparison", bytes.NewReader(body)))
			if !tc.taken {
				if w.Code != http.StatusBadRequest || w.Body.String() != commitIDFormsRefusal {
					t.Fatalf("route answered %d %q for base %d, head %d, previous %d digits; want 400 %q",
						w.Code, w.Body.String(), len(tc.base), len(tc.head), len(tc.previous), commitIDFormsRefusal)
				}
				return
			}
			var answer ReviewAnswer
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &answer) != nil || answer != (ReviewAnswer{Subject: subject}) {
				t.Fatalf("route answered %d %q for base %d, head %d, previous %d digits; want 200 echoing the subject whole",
					w.Code, w.Body.String(), len(tc.base), len(tc.head), len(tc.previous))
			}
		})
	}
}
