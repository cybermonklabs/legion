package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestPRStarterPreservesTheOriginalAfterItsReporterFails(t *testing.T) {
	for _, tc := range []struct {
		name, conclusion string
		changeMerge      bool
		observeFails     bool
		want             []string
	}{
		{"failed reporter", "failure", false, false, []string{"observe"}},
		{"explicit cancellation", "cancelled", false, false, []string{"observe", "cancel"}},
		{"changed test merge", "failure", true, false, []string{"observe", "cancel"}},
		{"explicit cancellation despite observe error", "cancelled", false, true, []string{"observe", "cancel"}},
		{"changed test merge despite observe error", "failure", true, true, []string{"observe", "cancel"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry, journal, now := testAttempt(t)
			source, tested, base := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
			body := fmt.Sprintf(`{"repository_id":1146927990,"head_repository_id":1146927990,"workflow_id":397779729,"run_id":4,"run_attempt":1,"job_id":5,"job":"ci","mode":"pr","pull_request":11,"ref":"refs/pull/11/merge","base_ref":"main","source_sha":"%s","tested_sha":"%s","base_sha":"%s","recipe_sha":"%s","started_at":"%s"}`,
				source, tested, base, base, entry.Request.StartedAt.Format(time.RFC3339))
			if err := json.Unmarshal([]byte(body), &entry.Request); err != nil {
				t.Fatal(err)
			}
			entry.SubmitStarted = true
			entry.workerIdentity = workerIdentity{ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod"}
			merge := tested
			if tc.changeMerge {
				merge = strings.Repeat("9", 40)
			}
			const root = "/repos/cybermonklabs/legion"
			pr := fmt.Sprintf(`{"number":11,"state":"open","draft":false,"merge_commit_sha":"%s","head":{"sha":"%s","ref":"feature","repo":{"id":1146927990}},"base":{"sha":"%s","ref":"main","repo":{"id":1146927990}}}`, merge, source, base)
			run := fmt.Sprintf(`{"id":4,"workflow_id":397779729,"run_attempt":1,"status":"completed","conclusion":"%s","event":"pull_request","path":".github/workflows/ci.yaml","head_sha":"%s","repository":{"id":1146927990,"full_name":"cybermonklabs/legion"},"head_repository":{"id":1146927990},"pull_requests":[%s]}`, tc.conclusion, tested, pr)
			job := fmt.Sprintf(`{"id":5,"run_id":4,"run_attempt":1,"name":"ci","head_sha":"%s","status":"completed","conclusion":"%s","started_at":"%s","steps":[{"name":"Publish the build service request","conclusion":"success"},{"name":"Await the build service verdict","conclusion":"%s"}]}`,
				tested, tc.conclusion, entry.Request.StartedAt.Format(time.RFC3339), tc.conclusion)
			endpoint := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case root + "/installation":
					fmt.Fprint(w, `{"id":7,"permissions":{"actions":"read","checks":"write","contents":"read","metadata":"read"}}`)
				case root:
					fmt.Fprint(w, `{"id":1146927990,"full_name":"cybermonklabs/legion"}`)
				case "/app/installations/7/access_tokens":
					w.WriteHeader(http.StatusCreated)
					json.NewEncoder(w).Encode(map[string]any{"token": "synthetic", "expires_at": time.Now().Add(time.Hour),
						"repositories": []map[string]any{{"id": 1146927990, "full_name": "cybermonklabs/legion"}}})
				case root + "/actions/runs/4":
					fmt.Fprint(w, run)
				case root + "/actions/jobs/5":
					fmt.Fprint(w, job)
				case root + "/pulls/11":
					fmt.Fprint(w, pr)
				default:
					t.Errorf("unexpected request: %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}})
			_, pem := githubtest.Key(t)
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.stopped-reporter-fixture", ID: 5341305, PEM: pem}, endpoint)
			if err != nil {
				t.Fatal(err)
			}
			var operations []string
			controller := controller{journal: journal, github: githubBoundary{client: client}, now: now,
				worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
					operations = append(operations, op)
					if req.workerIdentity != entry.workerIdentity {
						t.Fatalf("operation uses another allocation: %v", req.workerIdentity)
					}
					reply := workerReply{AttemptID: req.AttemptID, State: "running", workerIdentity: req.workerIdentity}
					if op == "cancel" {
						reply.State = "absent"
					} else if tc.observeFails {
						return workerReply{}, errors.New("original worker observation unavailable")
					}
					return reply, nil
				}}
			if err := controller.reconcile(t.Context(), entry); err != nil || !slices.Equal(operations, tc.want) {
				t.Fatalf("native operations %v, want %v, error %v", operations, tc.want, err)
			}
			if entry.Receipt != nil || entry.Done != slices.Contains(tc.want, "cancel") {
				t.Fatalf("unexpected receipt or state: %v, done %t", entry.Receipt, entry.Done)
			}
			if tc.conclusion == "failure" && !tc.changeMerge {
				controller.now = func() time.Time { return entry.Request.StartedAt.Add(97 * time.Minute) }
				if err := controller.reconcile(t.Context(), entry); err != nil || !entry.Done ||
					!slices.Equal(operations, []string{"observe", "observe", "cancel"}) {
					t.Fatalf("original cutoff did not settle: %v, %v", operations, err)
				}
			}
		})
	}
}
