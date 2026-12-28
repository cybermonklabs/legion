package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

type releasePodRuntime struct {
	*fake.Runtime
	*releasePods
}

func (r releasePodRuntime) PodWorkspaceWork(ctx context.Context, issue string, mergedHeads []string) (runtime.WorkspaceWork, error) {
	return r.releasePods.PodWorkspaceWork(ctx, issue, mergedHeads)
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
	touched := pods.storeLists + pods.lists + len(pods.reads) + len(pods.launcherReads) + len(pods.deleted) + len(pods.removed) + len(pods.released)
	pods.mu.Unlock()
	if touched != 0 {
		t.Fatalf("the refused release listed, read or deleted the project's Sandboxes %d times, want none", touched)
	}
	if mark.held() {
		t.Fatal("the refused release set the mark")
	}
}
