package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

func TestOperatorSpawnsTheScopedRepositoryRoleWithItsOwnPromptAndModel(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	const (
		role   = "fuzzer"
		model  = "repository-fuzz-model"
		prompt = "Exercise the decoder with deterministic malformed frames."
		dir    = "/repos/acme/widgets/contents/.legion/roles"
		secret = "fixture-operator"
	)
	github := newRoleFileGitHub(t, map[string]string{
		dir + "@" + mainHead:           `[{"name":"fuzzer.md","type":"file"}]`,
		dir + "/fuzzer.md@" + mainHead: "---\ntype: testing\nmodel: " + model + "\n---\n# Fuzzer\n\n" + prompt + "\n",
	})
	var rolesLog bytes.Buffer
	files := newTestRoleFiles(github, nil, &rolesLog)
	repo := ghrepo.MustParse("acme/widgets")
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = specs{
		stateDir: r.sup.stateDir, project: r.project, prompts: composer, models: []string{model},
		repository: func(_ context.Context, issue string) (launchRepository, error) {
			if issue != custodyTestIssue {
				t.Errorf("runtime looked up the repository of %q, want %s", issue, custodyTestIssue)
			}
			return launchRepository{Repo: repo, DefaultBranch: "main"}, nil
		},
	}
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	var roleReads []string
	server := api.NewServer("127.0.0.1", 0, api.Options{
		Supervisor: r.sup, Project: r.project, DispatchProject: "LEGION", OperatorToken: secret,
		Pool: st.Pool(), Record: record.NewStore(), Trees: st,
		Deployment: stepplan.Deployment{Models: []string{model}},
		RepositoryRoles: func(ctx context.Context, issue string, names []string) ([]stepplan.PlanRole, map[string]stepplan.Refusal, error) {
			roleReads = append(roleReads, issue)
			if issue != custodyTestIssue {
				t.Fatalf("the operator’s daemon looked up roles of the foreign issue %q", issue)
			}
			return files.definitions(ctx, repo, "main", names)
		},
	})
	request := func(spawn api.SpawnRequest, bearer string) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(spawn)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/legion/v1/operator/claims", bytes.NewReader(body)).WithContext(ctx)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+bearer)
		got := httptest.NewRecorder()
		server.Handler.ServeHTTP(got, req)
		return got
	}
	known := api.SpawnRequest{Tree: custodyTestIssue, Issue: custodyTestIssue, Role: role}
	foreignIssue := known
	foreignIssue.Issue = "FOREIGN-8"
	foreignTree := known
	foreignTree.Tree = "FOREIGN-8"
	unknown := known
	unknown.Role = "absent"
	for _, tc := range []struct {
		name   string
		body   api.SpawnRequest
		bearer string
		status int
	}{
		{"unauthenticated", known, "", http.StatusForbidden},
		{"foreign issue", foreignIssue, secret, http.StatusBadRequest},
		{"foreign tree", foreignTree, secret, http.StatusBadRequest},
		{"unknown role", unknown, secret, http.StatusBadRequest},
	} {
		if got := request(tc.body, tc.bearer); got.Code != tc.status {
			t.Fatalf("%s returned %d %s, want %d", tc.name, got.Code, got.Body, tc.status)
		}
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 0 {
		t.Fatalf("refused requests spawned %d processes", len(calls))
	}
	got := request(known, secret)
	if got.Code != http.StatusCreated {
		t.Fatalf("the operator spawn returned %d %s for the repository’s %s role, want 201", got.Code, got.Body, role)
	}
	calls := r.rt.CallsOf("Spawn")
	if len(calls) != 1 || calls[0].Spec.Role != role || calls[0].Spec.Model != model || calls[0].Spec.Repository != repo {
		t.Fatalf("runtime spawns = %+v, want exactly one %s using %s in %s", calls, role, model, repo)
	}
	composed, err := runtime.ComposePrompt(calls[0].Spec.Prompt)
	if err != nil || strings.Count(composed, prompt) != 1 {
		t.Fatalf("spawn prompt does not contain the repository role’s instructions exactly once: %v", err)
	}
	if len(roleReads) == 0 {
		t.Fatal("the operator route did not read its issue’s repository roles")
	}
}
