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
		resumeCancel     bool
		queued           bool
		want             []string
	}{
		{"failed reporter", "failure", false, false, false, false, []string{"observe"}},
		{"explicit cancellation", "cancelled", false, false, false, false, []string{"observe", "cancel"}},
		{"explicit cancellation while queued", "cancelled", false, false, false, true, []string{"observe", "cancel"}},
		{"changed test merge", "failure", true, false, false, false, []string{"observe", "cancel"}},
		{"explicit cancellation with unknown native state", "cancelled", false, true, false, false, []string{"observe"}},
		{"changed test merge with unknown native state", "failure", true, true, false, false, []string{"observe"}},
		{"resumed cancellation of a running worker", "cancelled", false, false, true, false, []string{"observe", "cancel"}},
		{"resumed cancellation with unknown native state", "cancelled", false, true, true, false, []string{"observe"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry, journal, now, unlock := testAttemptWithUnlock(t)
			t.Cleanup(func() { unlock() })
			source, tested, base := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
			body := fmt.Sprintf(`{"repository_id":1146927990,"head_repository_id":1146927990,"workflow_id":397779729,"run_id":4,"run_attempt":1,"job_id":5,"job":"ci","mode":"pr","pull_request":11,"ref":"refs/pull/11/merge","base_ref":"main","source_sha":"%s","tested_sha":"%s","base_sha":"%s","recipe_sha":"%s","started_at":"%s"}`,
				source, tested, base, base, entry.Request.StartedAt.Format(time.RFC3339))
			if err := json.Unmarshal([]byte(body), &entry.Request); err != nil {
				t.Fatal(err)
			}
			entry.SubmitStarted = true
			observationError := errors.New("original worker observation unavailable")
			entry.workerIdentity = workerIdentity{ManagerJobUID: "manager", WorkerJobUID: "worker", PodUID: "pod"}
			if tc.queued {
				entry.WorkerJobUID, entry.PodUID = "", ""
			}
			if tc.resumeCancel {
				entry.CancelStarted = true
				if err := journal.save(entry); err != nil {
					t.Fatal(err)
				}
				restored, err := journal.read(entry.AttemptID + ".json")
				if err != nil {
					t.Fatal(err)
				}
				entry = &restored
			}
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
			acknowledged := false
			controller := controller{journal: journal, github: githubBoundary{client: client}, now: now,
				worker: func(_ context.Context, op string, req workerRequest) (workerReply, error) {
					operations = append(operations, op)
					if req.workerIdentity != entry.workerIdentity {
						t.Fatalf("operation uses another allocation: %v", req.workerIdentity)
					}
					reply := workerReply{AttemptID: req.AttemptID, State: "running", workerIdentity: req.workerIdentity}
					if tc.queued {
						reply.State = "pending"
					}
					if op == "cancel" {
						saved, err := journal.read(req.AttemptID + ".json")
						if err != nil || !saved.CancelStarted || saved.workerIdentity != req.workerIdentity {
							t.Fatal("cancel did not follow the durable claim for the original identity")
						}
						reply.State = "absent"
					} else if tc.observeFails {
						return workerReply{}, observationError
					} else if acknowledged {
						reply.State = "cancelled"
						reply.Cancellation = &workerCancellation{ManagerJobResourceVersion: "original-version"}
					}
					return reply, nil
				}}
			if err := controller.reconcile(t.Context(), entry); !slices.Equal(operations, tc.want) ||
				(tc.observeFails && !errors.Is(err, observationError)) || (!tc.observeFails && err != nil) {
				t.Fatalf("native operations %v, want %v, error %v", operations, tc.want, err)
			}
			if entry.Receipt != nil || entry.Done {
				t.Fatalf("unacknowledged cancellation settled the original: %v, done %t", entry.Receipt, entry.Done)
			}
			want := slices.Clone(tc.want)
			if tc.conclusion == "failure" && !tc.changeMerge {
				controller.now = func() time.Time { return entry.Request.StartedAt.Add(97 * time.Minute) }
				want = append(want, "observe", "cancel")
				if err := controller.reconcile(t.Context(), entry); err != nil || !entry.CancelStarted || entry.Done || !slices.Equal(operations, want) {
					t.Fatalf("original cutoff did not start cancellation: %v, %v", operations, err)
				}
			}
			if slices.Contains(want, "cancel") {
				restored := restartReservationTest(t, &controller, &unlock, entry.AttemptID)
				entry, journal = &restored, controller.journal
				acknowledged = true
				want = append(want, "observe")
				if err := controller.reconcile(t.Context(), entry); err != nil || !entry.Done || entry.Receipt != nil ||
					entry.CancellationTerminal == nil || !slices.Equal(operations, want) {
					t.Fatalf("original acknowledgement did not settle without another cancel: %v, %v", operations, err)
				}
			}
		})
	}
}
