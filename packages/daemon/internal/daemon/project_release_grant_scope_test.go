package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestProjectReleaseClosesPlannerOnlyCustody(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"old_server", "lost_close_reply"} {
		t.Run(name, func(t *testing.T) {
			f := newProjectReleaseCustodyFixtureFor(t, false, false, "@plan", claim.RolePlanner)
			worker, loc := f.processLaunch(f.launch, claim.RolePlanner, supervise.StateReady, true)
			ctx := pg.Worker(t.Context(), pg.ClassSupervise)
			row, _, err := f.store.StartProjectRelease(ctx, "LEGION", time.Now, 0)
			if err != nil {
				t.Fatal(err)
			}
			var exact, ordinary atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/tasks/@plan/release/close-exact") {
					attempt := exact.Add(1)
					if name == "old_server" {
						http.NotFound(w, req)
						return
					}
					if attempt == 1 {
						saved := httptest.NewRecorder()
						f.dispatchRequest(saved, req)
						if saved.Code != http.StatusOK {
							t.Errorf("the first planner Close did not commit: HTTP %d %s", saved.Code, saved.Body)
						}
						http.Error(w, "Close replied after the gateway disconnected", http.StatusBadGateway)
						return
					}
				}
				if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/release/close") {
					ordinary.Add(1)
				}
				f.dispatchRequest(w, req)
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, 1, server.Client().Transport)
			w := &workflowRuntime{bootStore: f.store, dispatch: client, projectID: f.rig.project, dispatchProject: "LEGION",
				outbox: &outbox{pool: f.store.Pool(), supervisor: f.rig.sup, records: record.NewStore(), dispatchProject: "LEGION"}}
			r := newProjectReleaser(&supervision{cfg: config.Config{Project: "LEGION", WorkerStopTimeout: 2 * time.Second},
				log: quietLogger(), plan: plan{project: f.rig.project, release: &projectRelease{}}, supervisor: f.rig.sup}, f.store, w)
			pod := &releasePod{sandbox: runtime.ProjectSandbox{Issue: worker.Issue, Tree: worker.Tree},
				stop: []store.ProjectReleaseClaim{{Token: worker.Token, Issue: worker.Issue, Tree: worker.Tree,
					Session: worker.Session, Generation: worker.Generation, Locator: &loc}}}
			f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			_, err = r.stopPodClaims(ctx, &releaseRun{id: row.ID, bound: row.BoundAt}, pod, nil)
			stops := f.rig.rt.CallsOf("Stop")
			if name == "old_server" {
				if err == nil || exact.Load() != 1 || ordinary.Load() != 0 || len(stops) != 0 || f.closed.Load() || f.opened.Load() {
					t.Fatalf("old Envoy with only planning custody: error %v, exact %d, ordinary %d, STOPs %d, closed %t, opened %t",
						err, exact.Load(), ordinary.Load(), len(stops), f.closed.Load(), f.opened.Load())
				}
				return
			}
			if err != nil || exact.Load() != 2 || ordinary.Load() != 0 || len(stops) != 1 || !f.opened.Load() {
				t.Fatalf("planner Close reply loss: error %v, exact %d, ordinary %d, STOPs %d, opened %t",
					err, exact.Load(), ordinary.Load(), len(stops), f.opened.Load())
			}
			if !supervise.SameProjectReleaseLocator(&stops[0].Locator, &loc) {
				t.Fatalf("release STOP targeted %+v instead of %+v", stops[0].Locator, loc)
			}
		})
	}
}

func TestProjectReleaseBootCompletesOnlyProvedPredecessorClose(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"durable_original_end", "retired_original_with_durable_end", "missing_retired_predecessor"} {
		t.Run(name, func(t *testing.T) {
			f := newProjectReleaseCustodyFixture(t, false, false)
			_, loc := f.process(supervise.StateReady, true)
			ctx := t.Context()
			run, _, err := f.store.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			before, err := f.client.WorkflowSnapshot(ctx, custodyTestIssue)
			if err != nil {
				t.Fatal(err)
			}
			slot := before.Tasks[0]
			id := taskReleaseID("project", run.ID, custodyTestIssue, custodyTestIssue, slot)
			if _, err := f.client.CloseTaskRelease(ctx, custodyTestIssue, slot.Key, dispatch.TaskReleaseClose{
				ReleaseID: id, TeamRun: slot.TeamRun, Attempt: slot.Attempt,
			}); err != nil {
				t.Fatal(err)
			}
			operation, _, err := f.store.ReadProjectTaskReleaseIntent(ctx, f.rig.project, id)
			if err != nil || operation != 0 {
				t.Fatalf("the ordinary predecessor Close acquired exact intent %d: %v", operation, err)
			}
			saved, err := f.store.ReadTaskLaunch(ctx, f.launch.TaskLaunch, f.launch.TeamRun)
			if err != nil {
				t.Fatal(err)
			}
			f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			observed, err := f.rig.rt.Probe(ctx, loc)
			if err != nil {
				t.Fatal(err)
			}
			if err := f.store.RecordObservedTaskExit(ctx, saved, observed); err != nil {
				t.Fatal(err)
			}
			if _, err := f.store.EndProjectReleasesAtBoot(ctx, f.rig.project, time.Now()); err != nil {
				t.Fatal(err)
			}
			stopped, err := readReleaseStoppedClaims(ctx, f.store, f.rig.project, nil, quietLogger())
			if err != nil {
				t.Fatal(err)
			}
			f.retired.Store(name == "retired_original_with_durable_end")
			var opens atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/workflow") {
					response := httptest.NewRecorder()
					f.dispatchRequest(response, req)
					var snapshot dispatch.WorkflowSnapshot
					if err := json.Unmarshal(response.Body.Bytes(), &snapshot); err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					snapshot.Attempts[0].TeamIssue, snapshot.Attempts[0].TeamProject = custodyTestIssue, "LEGION"
					snapshot.Attempts[0].Launches[0].Session = releaseCustodySession
					if name == "missing_retired_predecessor" {
						snapshot.Attempts[0].Previous = releaseJoinedAttempt
						snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: releaseJoinedAttempt, TaskKey: slot.Key,
							TeamIssue: custodyTestIssue, TeamProject: "LEGION", TeamRun: slot.TeamRun,
							Launches: []dispatch.WorkflowLaunch{{Number: 1, Retired: true, Session: "unrecorded-predecessor"}}})
					}
					if err := json.NewEncoder(w).Encode(snapshot); err != nil {
						t.Error(err)
					}
					return
				}
				if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/release/open") {
					opens.Add(1)
				}
				f.dispatchRequest(w, req)
			}))
			t.Cleanup(server.Close)
			client := dispatch.New(server.URL, 1, server.Client().Transport)
			var why bytes.Buffer
			boot := &workflowRuntime{bootStore: f.store, dispatch: client, projectID: f.rig.project, dispatchProject: "LEGION",
				releaseStopped: stopped, outbox: &outbox{supervisor: f.rig.sup}, log: slog.New(slog.NewTextHandler(&why, nil))}
			for range 2 {
				snapshot, err := client.WorkflowSnapshot(ctx, custodyTestIssue)
				if err != nil {
					t.Fatal(err)
				}
				if err := boot.resumeProjectTaskReleases(ctx, client, snapshot); err != nil {
					t.Fatal(err)
				}
			}
			want := name != "missing_retired_predecessor"
			if f.opened.Load() != want || (opens.Load() == 1) != want || opens.Load() > 1 || len(f.rig.rt.CallsOf("Stop")) != 0 {
				t.Fatalf("predecessor Close: open %t, Open requests %d, STOPs %d, want open %t",
					f.opened.Load(), opens.Load(), len(f.rig.rt.CallsOf("Stop")), want)
			}
			if !want && !strings.Contains(why.String(), "cannot prove all launches of the predecessor Close ended") {
				t.Fatalf("the closed grant has no recorded hold reason: %s", &why)
			}
		})
	}
}

func TestProjectReleaseRetriesOnlyTypedOpenRetirement(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"original_subset", "foreign_replacement", "untyped_conflict"} {
		t.Run(name, func(t *testing.T) {
			f, r, run, pod, _ := forcedReleaseCustody(t)
			var opens atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/release/open") && opens.Add(1) == 1 {
					var posted dispatch.TaskReleaseOpen
					err := json.NewDecoder(req.Body).Decode(&posted)
					want := []dispatch.TaskLaunchEnd{{Attempt: custodyTestAttempt, Number: 1, BindingID: f.launch.BindingID}}
					if err != nil || !slices.Equal(posted.Ended, want) {
						t.Errorf("initial Open did not name the original active binding: %+v, %v", posted, err)
					}
					f.retired.Store(true)
					f.joined.Store(name == "foreign_replacement")
					if name == "untyped_conflict" {
						http.Error(w, "untyped proxy conflict", http.StatusConflict)
						return
					}
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusConflict)
					if err := json.NewEncoder(w).Encode(map[string]string{"code": "RUN_REPORT_CONFLICT",
						"error": "the end proof must name each launch that requires an end"}); err != nil {
						t.Error(err)
					}
					return
				}
				f.dispatchRequest(w, req)
			}))
			t.Cleanup(server.Close)
			r.taskWorkflow.dispatch = dispatch.New(server.URL, 1, server.Client().Transport)
			f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
			_, err := r.stopPodClaims(pg.Worker(t.Context(), pg.ClassSupervise), run, pod, nil)
			if name == "original_subset" {
				if err != nil || opens.Load() != 2 || !f.opened.Load() {
					t.Fatalf("retired original: error %v, Open requests %d, released %t", err, opens.Load(), f.opened.Load())
				}
				return
			}
			if err == nil || opens.Load() != 1 || f.opened.Load() {
				t.Fatalf("unsafe retry: error %v, Open requests %d, released %t", err, opens.Load(), f.opened.Load())
			}
			if name == "foreign_replacement" && !errors.Is(err, store.ErrTaskCustodyChanged) {
				t.Fatalf("the refreshed census did not reject the foreign launch: %v", err)
			}
		})
	}
}
