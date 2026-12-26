package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type releasePodRuntime struct {
	*fake.Runtime
	*releasePods
}

func TestProjectReleaseRefusesADaemonThatRunsNoWorkflow(t *testing.T) {
	t.Parallel()
	st := outboxTreeStore(t, isolatedOutboxPool(t))
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	pods := &releasePods{sandboxes: []runtime.ProjectSandbox{{Name: "legion-legion-legion-208", Kind: runtime.ProjectSandboxIssue,
		Issue: "LEGION-208", Tree: "LEGION-208", PodUID: "uid-208", ConfiguredImage: true}}}
	mark := &projectRelease{}
	s := &supervision{cfg: config.Config{Project: "LEGION", PodUpdateGrace: time.Minute, WorkerStopTimeout: time.Second},
		log: quietLogger(), plan: plan{project: "legion", release: mark}, runtime: releasePodRuntime{Runtime: rt, releasePods: pods}, supervisor: sup}
	const operatorToken = "operator-token"
	server := api.NewServer("127.0.0.1", 8437, api.Options{
		Supervisor: sup, BootTokens: api.NewBootTokens(st), Project: "legion", DispatchProject: "LEGION",
		OperatorToken: operatorToken, Controller: st, Trees: st, Releaser: rt, Pool: st.Pool(), Record: record.NewStore(),
		Log: quietLogger(), ProjectRelease: newProjectReleaser(s, st, nil),
	}).Handler

	for _, body := range []api.ProjectReleaseRequest{{DryRun: true}, {}} {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, api.ProjectReleaseRoute, bytes.NewReader(encoded))
		request.Header.Set("Authorization", "Bearer "+operatorToken)
		recorder := httptest.NewRecorder()
		server.ServeHTTP(recorder, request)
		var refused api.Failure
		if err := json.Unmarshal(recorder.Body.Bytes(), &refused); recorder.Code != http.StatusConflict || err != nil ||
			refused.Code != "PROJECT_RELEASE_NO_WORKFLOW" || refused.Error != api.ProjectReleaseRunsNoWorkflow {
			t.Fatalf("POST %s %+v with no workflow answered %d %s, want 409 PROJECT_RELEASE_NO_WORKFLOW and %q",
				api.ProjectReleaseRoute, body, recorder.Code, recorder.Body, api.ProjectReleaseRunsNoWorkflow)
		}
	}
	var releases int
	if err := st.Pool().QueryRow(context.Background(), `select count(*) from project_releases`).Scan(&releases); err != nil || releases != 0 {
		t.Fatalf("the refused release left %d records, %v; want none", releases, err)
	}
	pods.mu.Lock()
	touched := pods.storeLists + pods.lists + len(pods.deleted) + len(pods.removed) + len(pods.released)
	pods.mu.Unlock()
	if touched != 0 {
		t.Fatalf("the refused release touched the project's Sandboxes %d times, want none", touched)
	}
	if mark.held() {
		t.Fatal("the refused release set the mark")
	}
}

func TestProjectReleaseBootServesAnUnfinishedEpisodeWithoutAWayToContinue(t *testing.T) {
	t.Parallel()
	for _, podRuntime := range []bool{false, true} {
		name := "tmux"
		if podRuntime {
			name = "pod runtime without a workflow"
		}
		t.Run(name, func(t *testing.T) {
			cfg := testConfig(t)
			rt := fake.NewRuntime()
			var running runtime.Runtime = rt
			if podRuntime {
				cfg.Runtime = kubernetesConfig(t, "https://127.0.0.1:1").Runtime
				running = releasePodRuntime{Runtime: rt, releasePods: &releasePods{}}
			}
			st, err := store.Open(t.Context(), cfg.PostgresDSN)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(st.Close)
			migrateTestStore(t, t.Context(), cfg.PostgresDSN, st)
			project, err := claim.ProjectToken(cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			var id int64
			if err := st.Pool().QueryRow(t.Context(), `insert into project_releases (project, started_at, bound_at)
				values ($1, now(), now() + interval '15 min') returning id`, project).Scan(&id); err != nil {
				t.Fatal(err)
			}

			d := startDaemon(t, cfg, fakeRuntime(running, &built{}))
			code, body := d.request(http.MethodGet, api.ProjectReleaseRoute, nil, true)
			var view api.ProjectReleaseResponse
			if err := json.Unmarshal(body, &view); code != http.StatusOK || err != nil ||
				view.ID != id || view.FinishedAt != nil || view.EndedAt != nil {
				t.Fatalf("GET after boot = %d %s, decode error %v; want the inherited unfinished release %d", code, body, err, id)
			}
			code, body = d.request(http.MethodPost, "/legion/v1/operator/claims", architect(), true)
			var refusal api.Failure
			if err := json.Unmarshal(body, &refusal); code != http.StatusConflict || err != nil || refusal.Code != "PROJECT_RELEASED" {
				t.Fatalf("spawn after boot = %d %s, decode error %v; want the unfinished release to hold starts", code, body, err)
			}
			if calls := rt.CallsOf("Spawn"); len(calls) != 0 {
				t.Fatalf("the boot and the refused spawn started %d agents, want none", len(calls))
			}
		})
	}
}
