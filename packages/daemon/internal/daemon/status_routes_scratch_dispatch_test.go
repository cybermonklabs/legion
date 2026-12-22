package daemon

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAPersonReopensAClosedChildAfterACommentAgainstScratchDispatch(t *testing.T) {
	t.Parallel()
	natsURL := testnats.URL(t)
	projectKey := "S" + randomSuffix(t)[:9]
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	baseURL := scratch.base

	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return baseURL })
	cfg.Project = projectKey
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.AdmissionCap = 4
	cfg.ControllerWakeInterval = time.Hour
	cfg.Gates.Design = config.DesignGateOff.Steps()
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(scratch.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch Dispatch bearer: %v", err)
	}
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": cfg.Project, "name": "Dispatch status events"}, nil)
	dispatchCall(t, baseURL, http.MethodPut, "/api/v1/projects/"+cfg.Project+"/default-repository",
		map[string]string{"repo": liveRepo}, nil)
	// Dispatch refuses to start with the rule naming a project it does not hold yet.
	scratch.stop()
	scratch.env = append(scratch.env, "DISPATCH_PARENT_STATUS_RULE_PROJECTS="+projectKey)
	scratch.start()

	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = blockersGitHub(t)
	o.controllerFirstWake = time.Hour
	d := startDaemon(t, cfg, o)

	root := createBlockersIssue(t, baseURL, cfg.Project, "Ledger reconciliation overhaul", "", nil)
	movedByPerson(t, baseURL, root, "todo")
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, root, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the daemon to launch the architect of "+root, func() bool {
		return slices.ContainsFunc(rt.Calls(), func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == architect
		})
	})

	child := createBlockersIssue(t, baseURL, cfg.Project, "Cache warming script", root, nil)
	movedByPerson(t, baseURL, child, "todo")
	settled(t, d, "record the child's first run", func(s api.State) bool { return s.Issues[child].Generation > 0 })
	movedByPerson(t, baseURL, child, "done")
	state, _ := settled(t, d, "record the child's close", func(s api.State) bool { return s.Issues[child].Phase == phase.Done })
	generation := state.Issues[child].Generation

	// Backlog confirms that the previous run had no merge to extend.
	movedByPerson(t, baseURL, child, "backlog")
	settled(t, d, "record the person's backlog", func(s api.State) bool { return s.Issues[child].Status == "backlog" })
	dispatchCallAs(t, baseURL, http.MethodPost, "/api/v1/issues/"+child+"/comments",
		map[string]string{"body": "A note on the warmed paths."}, nil, asPerson)
	reading := scratchIssueOf(t, baseURL, child)
	var reopened scratchIssue
	dispatchCallAs(t, baseURL, http.MethodPatch, "/api/v1/issues/"+child,
		map[string]any{"status": "todo", "expected_sequence": reading.LastSeq}, &reopened, asPerson)
	if reopened.Status != "todo" || reopened.LastSeq <= reading.LastSeq {
		t.Fatalf("the child's reopen = %+v, want todo after the comment at %d", reopened, reading.LastSeq)
	}
	state, _ = settled(t, d, "start the child's next run from the Dispatch event", func(s api.State) bool {
		return s.Issues[child].Generation > generation
	})
	if got := state.Issues[child].Generation; got != generation+1 {
		t.Fatalf("the child's generation = %d, want exactly %d", got, generation+1)
	}
}

func refusedAs(t *testing.T, what string, status int, body []byte, wantStatus int, wantCode string) string {
	t.Helper()
	var failure api.Failure
	if err := json.Unmarshal(body, &failure); err != nil || status != wantStatus || failure.Code != wantCode {
		t.Fatalf("%s = %d %s, want %d %s", what, status, body, wantStatus, wantCode)
	}
	return failure.Error
}
