package dispatch

import (
	"bytes"
	"context"
	"encoding/json"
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

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

var approvalReaderFixtures = filepath.Join("..", "..", "..", "contracts", "fixtures", "approval-readers")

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

type sentRequest struct {
	Method    string            `json:"method"`
	Path      string            `json:"path"`
	Query     string            `json:"query"`
	Headers   map[string]string `json:"headers"`
	BodyBytes int               `json:"body_bytes"`
}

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

func (s *replayServer) serve(body []byte) []sentRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	taken := s.requests
	s.body, s.requests = body, nil
	return taken
}

func TestBaselineApprovalReadReplaysTheCapturedAnswers(t *testing.T) {
	t.Parallel()
	answers := approvalReaderAnswers(t, "v1-artifact.json")
	scenarios := slices.Sorted(maps.Keys(answers))
	if want := []string{"awaiting", "carried", "changes_requested", "draft", "own", "plan_review", "stale"}; !slices.Equal(scenarios, want) {
		t.Fatalf("the captured artifact reads are %v, want %v", scenarios, want)
	}
	server := newReplayServer(t)
	client := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, server.Client().Transport))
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

	wants := map[string]Approval{
		"own":               {IssueKey: "READER-1", LatestVersion: 1, Primary: true, Slug: "spec"},
		"carried":           {IssueKey: "READER-1", LatestVersion: 3, Slug: "notes-md"},
		"plan_review":       {IssueKey: "READER-1", LatestVersion: 2, Slug: "plan-md"},
		"stale":             {IssueKey: "READER-1", LatestVersion: 2, Slug: "notes-md"},
		"changes_requested": {IssueKey: "READER-1", LatestVersion: 1, Slug: "changes-md"},
		"awaiting":          {IssueKey: "READER-1", LatestVersion: 1, Slug: "awaiting-md"},
		"draft":             {IssueKey: "READER-1", LatestVersion: 1, Slug: "draft-md"},
	}
	allowed := []string{"Accept", "Accept-Encoding", "Authorization", DaemonContractHeader, "User-Agent"}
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

			if want := wants[scenario]; approval != want {
				t.Fatalf("approval = %#v, want %#v", approval, want)
			}

			var whole map[string]any
			if err := json.Unmarshal(answers[scenario], &whole); err != nil {
				t.Fatalf("decode the GET body: %v", err)
			}
			addedApproval, ok := whole["approval"].(map[string]any)
			if !ok {
				t.Fatalf("the GET body %s has no approval object", answers[scenario])
			}
			addedApproval["a_member_no_release_names"] = map[string]any{"nested": []any{1, "two", nil}}
			whole["another_member_no_release_names"] = true
			added, err := json.Marshal(whole)
			if err != nil {
				t.Fatalf("encode the read with added members: %v", err)
			}
			again, againRequest := read(t, document.ID, added)
			if !reflect.DeepEqual(again, approval) || !reflect.DeepEqual(againRequest, request) {
				t.Fatalf("the read with unknown members = %#v from %+v, want %#v from %+v", again, againRequest, approval, request)
			}
		})
	}
}
