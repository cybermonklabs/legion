package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAnObservedTaskMergeUsesDispatchWithoutAdvancingThePositionalCursor(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		selected  bool
		protected bool
	}{
		{name: "selected protected merge", selected: true, protected: true},
		{name: "selected merge lacks protected evidence", selected: true},
		{name: "the earlier merger still owns its merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const issue, repo, event = "CAPTURE-1", "acme/widgets", "github-observed-task-merge"
			head, merged := strings.Repeat("a", 40), strings.Repeat("b", 40)
			at := captureHeadUpdated.Add(time.Minute)
			rig := newReadRig(t, seedObservationMerge, func(int32) pullAnswer { return cleanPull })
			recordCapture(t, rig.pool, func(pr *record.PullRequest) { pr.HeadSHA, pr.Base = head, "main" })
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "CAPTURE", Revision: 37, Status: "in_progress", Open: true, Labeled: true}
			if tc.selected {
				snapshot.Plan = &dispatch.WorkflowPlan{ID: "selected-task-plan", Generation: 1, Tasks: []dispatch.WorkflowTask{{ID: "work", Role: "implementer"}}}
				pull := dispatch.WorkflowPull{Repository: repo, Number: 86, Head: head, Base: "main", State: "open"}
				if tc.protected {
					pull.State, pull.Merge, pull.Protected = "merged", merged, true
				}
				snapshot.PullRequests = []dispatch.WorkflowPull{pull}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+issue+"/workflow" {
					t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(snapshot)
			}))
			defer server.Close()
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			reads := make(chan dispatch.WorkflowSnapshot, 2)
			answered := make(chan struct{})
			var applied atomic.Int32
			queue, err := newTaskIssueQueue(rig.w, client, func(ctx context.Context, current dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
				if hint.Issue != issue || !hint.Reload {
					return errors.New("merge did not request a current read of its issue")
				}
				if applied.Add(1) == 1 {
					reads <- current
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-answered:
						return errors.New("cannot apply Dispatch's first merge reread")
					}
				}
				reads <- current
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			conn := testnats.Connect(t, testnats.InProcessURL(t))
			js, err := jetstream.New(conn)
			if err != nil {
				t.Fatal(err)
			}
			testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
			unused := func(context.Context, string, int64) (json.RawMessage, bool, error) {
				return nil, false, errors.New("unexpected Dispatch event readback")
			}
			spec := intake.ConsumerSpec{Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse(repo)},
				ReadDispatchEvent: unused, ReadDispatchProjectEvent: unused, Logger: quietLogger(), NakDelay: 20 * time.Millisecond}
			queue.configureIntake(&spec)
			ctx, cancel := context.WithCancel(t.Context())
			consumers, err := intake.OpenConsumers(ctx, js, rig.pool, spec)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- consumers.Run(ctx, rig.w.handlers...) }()
			defer func() {
				cancel()
				<-done
				consumers.Close()
			}()
			body, err := json.Marshal(map[string]string{
				"action": "closed", "kind": "pr", "repo": repo, "number": "86", "merged": "true",
				"merge_commit_sha": merged, "head_sha": head, "base_ref": "main", "head_ref": "legion/CAPTURE-1", "head_repo": repo,
				"updated_at": at.Format(time.RFC3339), "merged_at": at.Format(time.RFC3339),
			})
			if err != nil {
				t.Fatal(err)
			}
			publishEnvelopeOn(t, js, "notifications.github.acme.widgets.pr.86", "github", event, string(body))
			testwait.Until(t, "the GitHub merge receipt to commit", func() (bool, bool) {
				receipts, err := intake.Applied(ctx, rig.pool, "github", []string{event})
				if err != nil {
					t.Fatal(err)
				}
				return receipts[event], receipts[event]
			})
			standing, pr := capturePhase(t, rig.pool)
			if pr.State != record.PullRequestMerged || pr.HeadSHA != head || pr.MergeSHA != merged || pr.Base != "main" || !pr.MergedAt.Equal(at) {
				t.Fatalf("observed merge = %+v, want %s#86 at %s merged as %s into main", pr, repo, head, merged)
			}
			localClose := outboxRowsOfKind(t, rig.pool, issue, record.OutboxKindCloseRead)
			var coreEvents, mergeObservations int
			if err := rig.pool.QueryRow(ctx, `select (select count(*) from core_events where subject = $1),
				(select count(*) from flow_merge_observations where issue = $1 and repo = $2 and number = 86)`,
				issue, repo).Scan(&coreEvents, &mergeObservations); err != nil {
				t.Fatalf("read the source observation and core events: %v", err)
			}
			if mergeObservations != 1 {
				t.Fatalf("GitHub retained %d merge observations, want one", mergeObservations)
			}
			awaitAck := func() {
				t.Helper()
				testwait.Until(t, "GitHub to acknowledge the source merge", func() (bool, bool) {
					ack, err := consumers.GitHubCaughtUp(ctx, 1)
					if err != nil {
						t.Fatal(err)
					}
					return ack.CaughtUp, ack.CaughtUp
				})
			}
			if !tc.selected {
				if standing != phase.Verifying || localClose != 1 || coreEvents == 0 {
					t.Fatalf("earlier merger stood in %s and owed %d close reads with %d core events, want verifying and one close read", standing, localClose, coreEvents)
				}
				awaitAck()
				if applied.Load() != 0 {
					t.Fatal("the legacy-only merge was also sent for task reconciliation")
				}
				return
			}
			if standing != phase.Merging || localClose != 0 || coreEvents != 0 {
				t.Fatalf("the selected task's observed merge advanced the old workflow to %s and owed %d local close reads with %d core events", standing, localClose, coreEvents)
			}
			for retry := range 2 {
				current := testwait.Receive(t, "the current task read for the retained source", reads)
				if current.Revision != 37 || len(current.PullRequests) != 1 || current.PullRequests[0].Protected != tc.protected {
					t.Fatalf("the issue read applied %+v, want the selected workflow and its own merge evidence", current)
				}
				if retry == 0 {
					ack, err := consumers.GitHubCaughtUp(ctx, 1)
					if err != nil || ack.CaughtUp {
						t.Fatalf("GitHub acknowledged the merge before the current issue read finished: %+v, %v", ack, err)
					}
					close(answered)
				}
			}
			awaitAck()
			if count := applied.Load(); count != 2 {
				t.Fatalf("applying a failed reread and its retry made %d calls, want two", count)
			}
		})
	}
}
