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

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // The selection race sequences the consumer's transaction with intake's process-wide hook.
func TestSelectedTaskSynchronizeKeepsTheSourceWithoutOpeningAPositionalRun(t *testing.T) {
	for _, tc := range []struct {
		name, source                 string
		implementer, tester          string
		positional, selectionChanges bool
	}{
		{name: "Dispatch selected the tester's task", source: "owner", implementer: "change", tester: "check-change"},
		{name: "Dispatch selected the converted tester's task", source: "default", implementer: "default", tester: "converted-ffd3abab05081a957260869bcc1ea70d"},
		{name: "Dispatch selects just before the local source transaction", source: "owner", implementer: "change", tester: "check-change", selectionChanges: true},
		{name: "earlier release still owns the held implementation"},
		{name: "Dispatch still records the earlier positional plan", positional: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const issue, repo = "CAPTURE-1", "acme/widgets"
			const event, attempt = "github-synchronize-to-held-report", "a73401a7-e801-46bd-b838-598b80b0cae1"
			selected := tc.tester != ""
			testerKey := "default/" + tc.tester
			before, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
			rig := newReadRig(t, captureInImplementing, func(int32) pullAnswer { return cleanPull })
			completed := time.Now().UTC().Truncate(time.Microsecond)
			at := completed.Truncate(time.Second).Add(time.Second)
			recordCapture(t, rig.pool, func(pr *record.PullRequest) {
				pr.HeadSHA, pr.Base, pr.Task = before, "main", "default"
				pr.HeadUpdatedAt = completed
			})
			if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				var worker string
				var place int
				if err := tx.QueryRow(ctx, `update retained_runs
					set entry = 1, entry_task = 'Implement the change.', pr_repo = $2, pr_number = 86
					where issue = $1 and task = 'default' and kind = 'step' and role = 'implementer' and run = 'open'
					returning claim, place`, issue, repo).Scan(&worker, &place); err != nil {
					return err
				}
				return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: issue, Role: claim.RoleImplementer,
					Claim: claim.Token(worker), StepTask: "default", StepPlace: place, CompletedAt: completed,
					HandoffCommit: head, HandoffRecord: "earlier-implementation-report", HandoffVersion: 1,
					HandoffReport: `{"head":"` + head + `"}`, HandoffSession: "earlier-implementation", Summary: "Implemented."})
			}); err != nil {
				t.Fatalf("retain the earlier worker and its implementation report: %v", err)
			}
			testerRuns := func() int {
				t.Helper()
				var runs int
				if err := rig.pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and role = 'tester'`, issue).Scan(&runs); err != nil {
					t.Fatal(err)
				}
				return runs
			}
			if got := testerRuns(); got != 0 {
				t.Fatalf("the held implementation already has %d tester runs", got)
			}

			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "CAPTURE", Revision: 37, Status: "in_progress", Open: true, Labeled: true}
			beforeSelection := snapshot
			beforeSelection.Revision = 36
			var selectedAtDispatch atomic.Bool
			var readsBeforeReceipt atomic.Int32
			if selected {
				snapshot.Plan = &dispatch.WorkflowPlan{ID: "c19e461b-9eba-4a1e-881b-0d56db6ce862", Generation: 1, Source: tc.source, Tasks: []dispatch.WorkflowTask{
					{ID: tc.implementer, Role: "implementer"},
					{ID: tc.tester, Role: "tester", Needs: []string{tc.implementer}, Attests: []string{tc.implementer}},
				}}
				if tc.source == "owner" {
					snapshot.Plan.ArtifactID = new("fa94fd3e-fdc4-4ef3-8aa8-e55c4d438635")
					snapshot.Plan.Version = new(1)
				}
				snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: attempt, Task: tc.implementer, TaskKey: "default/" + tc.implementer, Current: true, PassStands: true,
					Report: &report.Receipt{ID: "original-task-report", Issue: issue, Run: attempt, Launch: 1,
						Session: "earlier-implementation", HandoffID: "earlier-implementation-report", Status: "applied", Facts: report.Facts{Commit: head}}}}
				snapshot.Tasks = []dispatch.WorkflowTaskSlot{{ID: tc.tester, Key: testerKey, Role: "tester", Ready: true, ReadinessRevision: 37}}
				snapshot.PullRequests = []dispatch.WorkflowPull{{Repository: repo, Number: 86, Head: head, Base: "main", State: "open"}}
			} else if tc.positional {
				snapshot.Attempts = []dispatch.WorkflowAttempt{{
					ID: "69fde439-36ab-453a-8202-0fdc493a458f", Task: "default",
					Definition: dispatch.WorkflowTask{ID: "default", Role: "implementer", Type: "implementation"},
				}}
			}
			if tc.selectionChanges && (beforeSelection.Plan != nil || snapshot.Plan == nil ||
				len(snapshot.Plan.Tasks) == 0 || snapshot.Plan.Tasks[0].Role == "" || snapshot.Revision <= beforeSelection.Revision) {
				t.Fatal("the race fixture must advance from an unselected snapshot to a newer task-form plan")
			}
			if tc.selectionChanges {
				restore := intake.UseTestHooks(intake.TestHooks{BeforeTransaction: func(_ context.Context, source, id string, _ intake.Fact) error {
					if source == "github" && id == event {
						selectedAtDispatch.Store(true)
					}
					return nil
				}})
				defer restore()
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+issue+"/workflow" {
					t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				receipts, err := intake.Applied(r.Context(), rig.pool, "github", []string{event})
				if err != nil {
					t.Errorf("read the synchronize receipt: %v", err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				if !receipts[event] {
					readsBeforeReceipt.Add(1)
				}
				if tc.selectionChanges && !selectedAtDispatch.Load() {
					_ = json.NewEncoder(w).Encode(beforeSelection)
					return
				}
				if tc.positional {
					_ = json.NewEncoder(w).Encode(struct {
						dispatch.WorkflowSnapshot
						Plan json.RawMessage `json:"plan"`
					}{WorkflowSnapshot: snapshot, Plan: json.RawMessage(`{
						"id":"48f6556a-5a08-4d73-84b4-1a3d1693beb1","issue":"CAPTURE-1","generation":1,
						"source":"default","artifact_id":null,"version":null,
						"tasks":[{"id":"default","steps":["planner","implementer","tester","reviewer"],"needs":null,"attesters":null,
							"guidance":{"skills":"","docs":""},"role_prompt":null}]
					}`)})
					return
				}
				_ = json.NewEncoder(w).Encode(snapshot)
			}))
			defer server.Close()
			client := dispatch.New(server.URL, api.DaemonAPIVersion(), nil)
			reads := make(chan dispatch.WorkflowSnapshot, 2)
			answered := make(chan struct{})
			var applied atomic.Int32
			queue, err := newTaskIssueQueue(rig.w, client, func(ctx context.Context, current dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
				if hint.Issue != issue || !hint.Reload {
					return errors.New("synchronize did not request a current read of its issue")
				}
				if !selected {
					if tc.positional {
						reads <- current
					}
					return nil
				}
				if applied.Add(1) == 1 {
					reads <- current
					select {
					case <-ctx.Done():
						return ctx.Err()
					case <-answered:
						return errors.New("cannot apply Dispatch's first synchronize reread")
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
			if selected || tc.positional {
				queue.configureIntake(&spec)
			}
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
				"action": "synchronize", "kind": "pr", "repo": repo, "number": "86", "before": before,
				"head_sha": head, "base_ref": "main", "head_ref": claim.IssueBranch(issue), "head_repo": repo,
				"updated_at": at.Format(time.RFC3339),
			})
			if err != nil {
				t.Fatal(err)
			}
			publishEnvelopeOn(t, js, "notifications.github.acme.widgets.pr.86", "github", event, string(body))
			testwait.Until(t, "the synchronize receipt to commit", func() (bool, bool) {
				receipts, err := intake.Applied(ctx, rig.pool, "github", []string{event})
				if err != nil {
					t.Fatal(err)
				}
				return receipts[event], receipts[event]
			})
			readReceipt := func() time.Time {
				t.Helper()
				var saved time.Time
				if err := rig.pool.QueryRow(ctx, `select processed_at from processed_events
					where source = 'github' and event_id = $1`, event).Scan(&saved); err != nil {
					t.Fatal(err)
				}
				return saved
			}
			firstReceipt := readReceipt()
			standing, pr := capturePhase(t, rig.pool)
			if pr == nil || pr.HeadSHA != head || pr.Base != "main" || !pr.HeadUpdatedAt.Equal(at) {
				t.Fatalf("recorded synchronize = %+v, want pull request 86 at %s on main", pr, head)
			}
			if selected {
				if runs := testerRuns(); runs != 0 || standing != phase.Implementing {
					t.Fatalf("Dispatch-selected work created %d positional tester runs and advanced the legacy issue to %s", runs, standing)
				}
				for retry := range 2 {
					current := testwait.Receive(t, "Dispatch's current task read after the synchronize", reads)
					if current.Revision != 37 || len(current.Attempts) != 1 || current.Attempts[0].Report == nil ||
						current.Attempts[0].Report.Run != attempt || current.Attempts[0].Report.Commit != head ||
						len(current.Tasks) != 1 || current.Tasks[0].Key != testerKey || !current.Tasks[0].Ready {
						t.Fatalf("issue read = %+v, want the original implementation report and the ready testing task", current)
					}
					if retry == 0 {
						ack, err := consumers.GitHubCaughtUp(ctx, 1)
						if err != nil || ack.CaughtUp {
							t.Fatalf("synchronize acknowledged before its selected issue read: %+v, %v", ack, err)
						}
						close(answered)
					}
				}
			} else if tc.positional {
				current := testwait.Receive(t, "the earlier plan after committing the synchronize receipt", reads)
				if current.Plan == nil || len(current.Plan.Tasks) != 1 || current.Plan.Tasks[0].Role != "" ||
					len(current.Attempts) != 1 || current.Attempts[0].Definition.Role != "implementer" {
					t.Fatalf("issue read = %+v, want the earlier positional plan and implementation", current)
				}
				if runs := testerRuns(); runs != 0 || standing != phase.Implementing {
					t.Fatalf("the source observation opened %d positional tester runs and stood in %s", runs, standing)
				}
			} else if runs := testerRuns(); runs != 1 || standing != phase.Testing {
				var events int
				if err := rig.pool.QueryRow(ctx, `select count(*) from core_events where subject = $1`, issue).Scan(&events); err != nil {
					t.Fatal(err)
				}
				t.Fatalf("the earlier release's held implementation created %d tester runs and stood in %s after %d core events, want one run in testing", runs, standing, events)
			}
			testwait.Until(t, "GitHub to acknowledge the recorded synchronize", func() (bool, bool) {
				ack, err := consumers.GitHubCaughtUp(ctx, 1)
				if err != nil {
					t.Fatal(err)
				}
				return ack.CaughtUp, ack.CaughtUp
			})
			if after := readReceipt(); !after.Equal(firstReceipt) {
				t.Fatalf("the source receipt changed on delivery retry from %s to %s", firstReceipt, after)
			}
			if got := readsBeforeReceipt.Load(); got != 0 {
				t.Fatalf("the receiver read Dispatch %d times before committing the GitHub receipt", got)
			}
			if selected && (applied.Load() != 2 || testerRuns() != 0) {
				t.Fatalf("the failed reread and the retry applied %d task reads and made %d positional starts", applied.Load(), testerRuns())
			}
		})
	}
}
