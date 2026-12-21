package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testgolden"
)

// updateApprovalReads makes TestBaselineApprovalReadReplaysTheCapturedAnswers write
// daemon-approval-reads.json rather than require it.
var updateApprovalReads = flag.Bool("update", false, "rewrite packages/contracts/fixtures/approval-readers/daemon-approval-reads.json")

// approvalReaderFixtures is packages/contracts/fixtures/approval-readers from this package: the
// answers Dispatch's own routes gave about a document's reviews and approval, which
// TestTheApprovalReaderFixturesAreThisBuildsAnswers in packages/envoy/internal/dispatch/api
// captures, and what this client sent for them and read of them.
var approvalReaderFixtures = filepath.Join("..", "..", "..", "contracts", "fixtures", "approval-readers")

// carriedReason is the reason Dispatch wrote on the approval it carried to version 3 of the
// captured notes. The baseline tells that carry by its carries_version (Review.CarriesVersion,
// intake's DispatchArtifact.Carry), never by these words.
const carriedReason = "Carried forward from the approval of version 1: this version's text is that version's, unchanged."

// approvalReaderAnswers is one captured fixture's answers, by scenario, each the bytes Dispatch
// answered (indented by the capture).
func approvalReaderAnswers(t *testing.T, name string) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(approvalReaderFixtures, name))
	if err != nil {
		t.Fatalf("read the captured %s: %v", name, err)
	}
	var answers map[string]json.RawMessage
	if err := json.Unmarshal(data, &answers); err != nil {
		t.Fatalf("decode the captured %s: %v", name, err)
	}
	return answers
}

// sentRequest is what one request of the client looked like to the server that took it: its
// method, path, query, headers and how many body bytes it carried.
type sentRequest struct {
	Method    string            `json:"method"`
	Path      string            `json:"path"`
	Query     string            `json:"query"`
	Headers   map[string]string `json:"headers"`
	BodyBytes int               `json:"body_bytes"`
}

// recordedRequest is r as the server took it.
func recordedRequest(t *testing.T, r *http.Request) sentRequest {
	t.Helper()
	var body bytes.Buffer
	if _, err := body.ReadFrom(r.Body); err != nil {
		t.Errorf("read the request body: %v", err)
	}
	headers := map[string]string{}
	for name, values := range r.Header {
		headers[name] = strings.Join(values, ", ")
	}
	return sentRequest{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Headers: headers, BodyBytes: body.Len()}
}

// replayServer serves one captured body at a time at any path, and keeps each request it took.
type replayServer struct {
	mu       sync.Mutex
	body     []byte
	requests []sentRequest
	*httptest.Server
}

func newReplayServer(t *testing.T) *replayServer {
	t.Helper()
	server := &replayServer{}
	server.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertBearer(t, r)
		server.mu.Lock()
		server.requests = append(server.requests, recordedRequest(t, r))
		body := server.body
		server.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if _, err := w.Write(body); err != nil {
			t.Errorf("write the captured answer: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// serve makes body the answer of every later request, and answers the requests taken so far.
func (s *replayServer) serve(body []byte) []sentRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := s.requests
	s.body, s.requests = body, nil
	return taken
}

// withEveryReview is body, a captured review list, with change applied to each review.
func withEveryReview(t *testing.T, body []byte, change func(review map[string]any)) []byte {
	t.Helper()
	var reviews []map[string]any
	if err := json.Unmarshal(body, &reviews); err != nil {
		t.Fatalf("decode the review list: %v", err)
	}
	for _, review := range reviews {
		change(review)
	}
	changed, err := json.Marshal(reviews)
	if err != nil {
		t.Fatalf("encode the review list: %v", err)
	}
	return changed
}

// approvalRead is what TestBaselineApprovalReadReplaysTheCapturedAnswers records of one read: the
// request the client sent, the Approval it decoded and the verdicts that Approval gives.
type approvalRead struct {
	Request                sentRequest `json:"request"`
	Approval               Approval    `json:"approval"`
	Stands                 bool        `json:"stands"`
	ApprovedLatest         int         `json:"approved_latest"`
	OwesDigest             bool        `json:"owes_digest"`
	DigestFound            string      `json:"digest_found"`
	ChangesRequestedLatest struct {
		Version int    `json:"version"`
		Reason  string `json:"reason"`
	} `json:"changes_requested_latest"`
}

// The baseline daemon's approval read (D1 of the approval reader inventory) is the read the
// deployed daemon makes: HTTPClient.Approval sends GET /api/v1/artifacts/{id} with no query, no
// body and exactly the headers Accept, Accept-Encoding, Authorization and User-Agent, so no new
// parameter or capability header asks Dispatch for another shape. It replays every answer
// Dispatch's route gave in the capture (v1-artifact.json): a person's own approval, an approval
// Dispatch carried to a later version, a plan review's, a stale approval, a request for changes,
// an open request and a draft. None of them carries current_sha256 or digest_owed, so each
// approval stands by today's rule, approved at its latest version, and the carried one stands as
// a person's own does, told apart by its carries_version (Approval.CarriesVersion), never by its
// reason. Each answer with carried_from_version (a version on the carried approval, null on every
// other) and with members no release names, on the approval and on the document, decodes to the
// same Approval: json.Unmarshal ignores what the client does not declare.
// daemon-approval-reads.json holds each request and decode, which -update writes and which a
// later Dispatch must still give this client.
func TestBaselineApprovalReadReplaysTheCapturedAnswers(t *testing.T) {
	t.Parallel()
	answers := approvalReaderAnswers(t, "v1-artifact.json")
	scenarios := slices.Sorted(maps.Keys(answers))
	if want := []string{"awaiting", "carried", "changes_requested", "draft", "own", "plan_review", "stale"}; !slices.Equal(scenarios, want) {
		t.Fatalf("the captured artifact reads are %v, want %v", scenarios, want)
	}
	server := newReplayServer(t)
	client := New(server.URL, BearerTransport(dispatchToken, server.Client().Transport))
	read := func(t *testing.T, id string, body []byte) (Approval, sentRequest) {
		t.Helper()
		server.serve(body)
		approval, err := client.Approval(context.Background(), id)
		if err != nil {
			t.Fatalf("read the approval of %s: %v", id, err)
		}
		requests := server.serve(nil)
		if len(requests) != 1 {
			t.Fatalf("the read of %s sent %d requests, want one: %+v", id, len(requests), requests)
		}
		return approval, requests[0]
	}

	type want struct {
		state                 string
		version, latest       int
		stands                bool
		reason, askID, waits  string
		changesRequestedOfOne bool
	}
	wants := map[string]want{
		"own":               {state: "approved", version: 1, latest: 1, stands: true},
		"carried":           {state: "approved", version: 3, latest: 3, stands: true, reason: carriedReason},
		"plan_review":       {state: "approved", version: 2, latest: 2, stands: true},
		"stale":             {state: "stale", version: 1, latest: 2},
		"changes_requested": {state: "changes_requested", version: 1, latest: 1, reason: "Name the rollback path.", changesRequestedOfOne: true},
		"awaiting":          {state: "awaiting", latest: 1, askID: "00000000-0000-4000-8000-000000000010", waits: "human"},
		"draft":             {state: "draft", latest: 1},
	}
	allowed := []string{"Accept", "Accept-Encoding", "Authorization", "User-Agent"}
	reads := map[string]approvalRead{}
	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			var document struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(answers[scenario], &document); err != nil || document.ID == "" {
				t.Fatalf("the captured %s read names no document id: %v", scenario, err)
			}
			approval, request := read(t, document.ID, answers[scenario])
			if request.Method != http.MethodGet || request.Path != "/api/v1/artifacts/"+document.ID || request.Query != "" || request.BodyBytes != 0 {
				t.Fatalf("the read sent %+v, want GET /api/v1/artifacts/%s with no query and no body", request, document.ID)
			}
			if headers := slices.Sorted(maps.Keys(request.Headers)); !slices.Equal(headers, allowed) {
				t.Fatalf("the read sent the headers %v (%+v), want exactly %v", headers, request.Headers, allowed)
			}

			w := wants[scenario]
			gotVersion := 0
			if approval.Version != nil {
				gotVersion = *approval.Version
			}
			if approval.State != w.state || gotVersion != w.version || approval.LatestVersion != w.latest || approval.IssueKey != "READER-1" {
				t.Fatalf("approval = %#v, want %s of version %d at latest %d on READER-1", approval, w.state, w.version, w.latest)
			}
			if approval.CurrentSHA256 != nil || approval.DigestOwed != nil || approval.OwesDigest() || approval.DigestFound() != "" {
				t.Fatalf("approval = %#v, want no hash-gate verdict from a Dispatch that sends none", approval)
			}
			if approval.Stands() != w.stands || (approval.ApprovedLatest() != 0) != w.stands {
				t.Fatalf("Stands = %t and ApprovedLatest = %d, want %t by today's rule", approval.Stands(), approval.ApprovedLatest(), w.stands)
			}
			gotReason := ""
			if approval.Reason != nil {
				gotReason = *approval.Reason
			}
			if gotReason != w.reason || approval.AskID != w.askID || approval.WaitingOn != w.waits {
				t.Fatalf("approval = %#v, want reason %q, ask %q waiting on %q", approval, w.reason, w.askID, w.waits)
			}
			if version, reason := approval.ChangesRequestedLatest(); (version == 1 && reason == w.reason) != w.changesRequestedOfOne {
				t.Fatalf("ChangesRequestedLatest = %d, %q", version, reason)
			}
			if w.state != "draft" && w.state != "awaiting" && (approval.By != Actor{Kind: "user", ID: "alice"} || approval.At.IsZero() || approval.Seq == 0) {
				t.Fatalf("approval = %#v, want alice's review with its time and sequence", approval)
			}

			provenance := json.RawMessage("null")
			if scenario == "carried" {
				provenance = json.RawMessage("1")
			}
			var whole map[string]any
			if err := json.Unmarshal(answers[scenario], &whole); err != nil {
				t.Fatalf("decode the GET body: %v", err)
			}
			addedApproval, ok := whole["approval"].(map[string]any)
			if !ok {
				t.Fatalf("the GET body %s has no approval object", answers[scenario])
			}
			addedApproval["carried_from_version"] = provenance
			addedApproval["a_member_no_release_names"] = map[string]any{"nested": []any{1, "two", nil}}
			whole["another_member_no_release_names"] = true
			added, err := json.Marshal(whole)
			if err != nil {
				t.Fatalf("encode the read with added members: %v", err)
			}
			again, againRequest := read(t, document.ID, added)
			if !reflect.DeepEqual(again, approval) || !reflect.DeepEqual(againRequest, request) {
				t.Fatalf("the read with carried_from_version %s and unknown members = %#v from %+v, want %#v from %+v", provenance, again, againRequest, approval, request)
			}

			recorded := approvalRead{Request: request, Approval: approval, Stands: approval.Stands(), ApprovedLatest: approval.ApprovedLatest(),
				OwesDigest: approval.OwesDigest(), DigestFound: approval.DigestFound()}
			recorded.ChangesRequestedLatest.Version, recorded.ChangesRequestedLatest.Reason = approval.ChangesRequestedLatest()
			reads[scenario] = recorded
		})
	}
	if t.Failed() {
		return
	}

	testgolden.Check(t, filepath.Join(approvalReaderFixtures, "daemon-approval-reads.json"), reads, *updateApprovalReads,
		"go test ./internal/dispatch/ -run '^TestBaselineApprovalReadReplaysTheCapturedAnswers$' -update, only where the change is this client's own")
}

// The baseline daemon's review reads (D2 of the approval reader inventory): HTTPClient.Reviews
// and ApprovedVersionBefore read GET /api/v1/artifacts/{id}/reviews into its version, state,
// actor, reason, time, kind and carries_version (Review.Kind, CarriesVersion and CarryKnown), and
// leave the rest undecoded. So each review list Dispatch's route gave in the capture
// (v1-reviews.json) decodes to the same reviews, and ApprovedVersionBefore finds the same version
// a person approved before the one asked about and passes over the same approvals below it that
// are no person's (Review.ByPerson: the session's plan review of version 1), with
// carried_from_version on each review (the approved version on the carried one, null on every
// other) and a member no release names. The carried review keeps its actor, alice, and its
// reason, and the baseline tells it from her own act by its carries_version alone.
func TestBaselineReviewsAcceptCarryProvenance(t *testing.T) {
	t.Parallel()
	answers := approvalReaderAnswers(t, "v1-reviews.json")
	scenarios := slices.Sorted(maps.Keys(answers))
	if want := []string{"carried", "changes_requested", "own", "plan_review"}; !slices.Equal(scenarios, want) {
		t.Fatalf("the captured review lists are %v, want %v", scenarios, want)
	}
	server := newReplayServer(t)
	client := New(server.URL, BearerTransport(dispatchToken, server.Client().Transport))
	at := func(seconds int) time.Time {
		return time.Date(2000, 1, 1, 0, 0, seconds, 0, time.UTC)
	}
	alice := Actor{Kind: "user", ID: "alice"}
	sessionsPlanReview := Review{Version: 1, State: "approved", Actor: Actor{Kind: "session", ID: "session-0123456789abcdef"}, At: at(11),
		Kind: new("plan_review"), CarryKnown: true}
	wants := map[string]struct {
		reviews []Review
		// before is the version ApprovedVersionBefore is asked about, approved the version it
		// answers, and passed the approvals it passes over as no person's.
		before, approved int
		passed           []Review
	}{
		"own": {reviews: []Review{{Version: 1, State: "approved", Actor: alice, At: at(3), Kind: new("person"), CarryKnown: true}}, before: 2, approved: 1},
		"carried": {reviews: []Review{
			{Version: 3, State: "approved", Actor: alice, At: at(8), Reason: carriedReason, Kind: new("person"), CarriesVersion: new(1), CarryKnown: true},
			{Version: 1, State: "approved", Actor: alice, At: at(6), Kind: new("person"), CarryKnown: true},
		}, before: 3, approved: 1},
		"plan_review": {reviews: []Review{
			{Version: 2, State: "approved", Actor: alice, At: at(13), Kind: new("plan_review"), CarryKnown: true},
			sessionsPlanReview,
		}, before: 2, approved: 0, passed: []Review{sessionsPlanReview}},
		"changes_requested": {reviews: []Review{{Version: 1, State: "changes_requested", Actor: alice, At: at(16), Reason: "Name the rollback path.",
			Kind: new("person"), CarryKnown: true}}, before: 2, approved: 0},
	}
	for _, scenario := range scenarios {
		t.Run(scenario, func(t *testing.T) {
			var listed []struct {
				ArtifactID string `json:"artifact_id"`
			}
			if err := json.Unmarshal(answers[scenario], &listed); err != nil || len(listed) == 0 || listed[0].ArtifactID == "" {
				t.Fatalf("the captured %s list names no document: %v", scenario, err)
			}
			id := listed[0].ArtifactID
			provenance := withEveryReview(t, answers[scenario], func(review map[string]any) {
				review["carried_from_version"] = nil
				if reason, _ := review["reason"].(string); reason == carriedReason {
					review["carried_from_version"] = 1
				}
				review["a_member_no_release_names"] = []any{"one", 2}
			})
			w := wants[scenario]
			for name, body := range map[string][]byte{"as captured": answers[scenario], "with carried_from_version": provenance} {
				server.serve(body)
				reviews, err := client.Reviews(context.Background(), id)
				if err != nil {
					t.Fatalf("%s: read the reviews of %s: %v", name, id, err)
				}
				approved, passed, err := client.ApprovedVersionBefore(context.Background(), id, w.before)
				if err != nil {
					t.Fatalf("%s: read the approval before version %d of %s: %v", name, w.before, id, err)
				}
				for _, request := range server.serve(nil) {
					if request.Method != http.MethodGet || request.Path != "/api/v1/artifacts/"+id+"/reviews" || request.Query != "" {
						t.Fatalf("%s: the client sent %+v, want GET /api/v1/artifacts/%s/reviews with no query", name, request, id)
					}
				}
				if !reflect.DeepEqual(reviews, w.reviews) || approved != w.approved || !reflect.DeepEqual(passed, w.passed) {
					t.Fatalf("%s: reviews = %#v %v, the approval before version %d = %d and the approvals passed over = %v, want %#v %v, %d and %v",
						name, reviews, recordsOfReviews(reviews), w.before, approved, recordsOfReviews(passed), w.reviews, recordsOfReviews(w.reviews), w.approved,
						recordsOfReviews(w.passed))
				}
			}
		})
	}
}

func TestReviewKeepsItsApprovalRequest(t *testing.T) {
	t.Parallel()
	const ask = "11111111-1111-4111-8111-111111111111"
	server := newReplayServer(t)
	body := approvalReaderAnswers(t, "v1-reviews.json")["own"]
	server.serve(withEveryReview(t, body, func(review map[string]any) {
		review["ask_id"] = ask
	}))
	client := New(server.URL, BearerTransport(dispatchToken, server.Client().Transport))
	reviews, err := client.Reviews(t.Context(), "spec-with-verification")
	if err != nil {
		t.Fatal(err)
	}
	if len(reviews) != 1 || reviews[0].AskID != ask || !reviews[0].ByPerson() {
		t.Fatalf("trusted approval request from review history = %+v, want %s", reviews, ask)
	}
}
