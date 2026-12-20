package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testgolden"
)

// The daemon's trees that TestEveryDaemonFileThatDecodesAnApprovalIsInTheInventory scans, each
// relative to packages/. dispatch_approval_scan_test supplies the Go files of both through
// //packages/daemon:go_source_files in its data, which also holds every daemon file an anchor of the
// inventory names while each is a production Go file: an anchor on a daemon test file or a non-Go
// file needs that file added to the target's data.
const (
	approvalScanInternal = "daemon/internal"
	approvalScanCmd      = "daemon/cmd"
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

// approvalInventoryFile is packages/contracts/testdata/approval-readers.json from this package: the
// approval reader inventory, whose members packages/contracts/src/approval-readers.test.ts
// describes.
var approvalInventoryFile = filepath.Join("..", "..", "..", "contracts", "testdata", "approval-readers.json")

// approvalInventory is what the daemon's scan reads of the inventory: each entry's id and anchors,
// and the other approvals.
type approvalInventory struct {
	Readers []struct {
		ID      string     `json:"id"`
		Anchors [][]string `json:"anchors"`
	} `json:"readers"`
	OtherApprovals map[string]string `json:"other_approvals"`
}

// The approval reader inventory's completeness scan of the daemon: every Go file under
// approvalScanInternal and approvalScanCmd, but a test file and anything under a testdata
// directory, that decodes a JSON member named approval is an entry's anchor or one of the
// inventory's other approvals (an ask's approval request, a check's approval). So a daemon file
// that starts decoding a document's approval fails here until an entry of the inventory names it.
// wire.go, D1's and D2's decoder, is among the files it finds, so a scan that recognizes no
// decoder fails too. And each anchor of a daemon file cites text that file holds: an anchor whose
// text is empty or not in its file, or whose file is gone, fails here naming its entry's id, its
// file and its text, as the envoy arms fail on such an anchor of an envoy file
// (failInvalidAnchors in packages/envoy/internal/dispatch/api).
func TestEveryDaemonFileThatDecodesAnApprovalIsInTheInventory(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(approvalInventoryFile)
	if err != nil {
		t.Fatalf("read the inventory: %v", err)
	}
	var inventory approvalInventory
	if err := json.Unmarshal(data, &inventory); err != nil {
		t.Fatalf("decode the inventory: %v", err)
	}
	packages := filepath.Join("..", "..", "..")
	known := map[string]bool{}
	var deadAnchors []string
	for _, reader := range inventory.Readers {
		for _, anchor := range reader.Anchors {
			if len(anchor) != 2 {
				t.Fatalf("an anchor of the inventory is not [file, text]: %q", anchor)
			}
			file, text := anchor[0], anchor[1]
			known[file] = true
			if !strings.HasPrefix(file, "daemon/") {
				continue
			}
			content, err := os.ReadFile(filepath.Join(packages, filepath.FromSlash(file)))
			if err != nil || text == "" || !bytes.Contains(content, []byte(text)) {
				deadAnchors = append(deadAnchors, fmt.Sprintf("%s: %s: %q", reader.ID, file, text))
			}
		}
	}
	if len(deadAnchors) > 0 {
		t.Errorf("these anchors of packages/contracts/testdata/approval-readers.json are empty or cite text their daemon file does not hold:\n\t%s",
			strings.Join(deadAnchors, "\n\t"))
	}
	for file := range inventory.OtherApprovals {
		known[file] = true
	}
	decodesApproval := regexp.MustCompile(`json:"approval[",]`)
	var found, unknown []string
	for _, root := range []string{approvalScanInternal, approvalScanCmd} {
		err := filepath.WalkDir(filepath.Join(packages, filepath.FromSlash(root)), func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if entry.Name() == "testdata" {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			text, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if !decodesApproval.Match(text) {
				return nil
			}
			relative, err := filepath.Rel(packages, path)
			if err != nil {
				return err
			}
			file := filepath.ToSlash(relative)
			found = append(found, file)
			if !known[file] {
				unknown = append(unknown, file)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("scan %s: %v", root, err)
		}
	}
	if len(unknown) > 0 {
		t.Errorf("these daemon files decode a JSON member named approval, and no entry of the inventory anchors them nor names them among its other approvals: %v", unknown)
	}
	if !slices.Contains(found, "daemon/internal/dispatch/wire.go") {
		t.Errorf("the scan found %v, and not daemon/internal/dispatch/wire.go, D1's and D2's decoder", found)
	}
}
