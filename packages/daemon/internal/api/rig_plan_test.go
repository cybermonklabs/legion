package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

// If this test fails because it is brittle, delete it.
func TestRigPlanCheck(t *testing.T) {
	t.Parallel()
	request, answer := os.Getenv("RIG_TEXTS_REQUEST"), os.Getenv("RIG_TEXTS_ANSWER")
	if (request == "") != (answer == "") {
		t.Fatalf("RIG_TEXTS_REQUEST is %q and RIG_TEXTS_ANSWER is %q: give both or neither", request, answer)
	}
	if request != "" {
		data, err := os.ReadFile(request)
		if err != nil {
			t.Fatal(err)
		}
		req, err := decodeRigPlanRequest(data)
		if err != nil {
			t.Fatalf("the plan request %s: %v", request, err)
		}
		encoded, err := json.MarshalIndent(rigPlanCheck(t, req), "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(answer, append(encoded, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}

	task := func(id, role string) rigPlanBlock {
		return rigPlanBlock{ID: id, Type: plan.TaskBlockType, Attributes: map[string]string{"role": role}, Text: "Build the rig's widget."}
	}
	withNeeds := func(block rigPlanBlock, needs string) rigPlanBlock {
		block.Attributes["needs"] = needs
		return block
	}
	review := withNeeds(task("rig-b", "reviewer"), "rig-a")
	review.Attributes["attests"] = "rig-a"
	positional := rigPlanBlock{ID: "rig-a", Type: plan.TaskBlockType, Attributes: map[string]string{"steps": "implementer reviewer"}, Text: "Build the rig's widget."}
	for _, tc := range []struct {
		name   string
		blocks []rigPlanBlock
		want   int
		holds  string
	}{
		{"a task of one role is taken", []rigPlanBlock{task("rig-a", "implementer")}, http.StatusOK, `"id":"rig-a"`},
		{"a reviewer that needs and attests the task before it is taken", []rigPlanBlock{task("rig-a", "implementer"), review}, http.StatusOK, `"id":"rig-b"`},
		{"a task that needs a task outside the plan is refused", []rigPlanBlock{withNeeds(task("rig-a", "implementer"), "rig-missing")},
			http.StatusConflict, "a task names a prerequisite or parent outside its selected plan"},
		{"a cycle of needs is refused as Dispatch refuses it", []rigPlanBlock{withNeeds(task("rig-a", "implementer"), "rig-b"), withNeeds(task("rig-b", "reviewer"), "rig-a")},
			http.StatusConflict, "task rig-a is in a cycle of dependencies"},
		{"a plan of positional steps is refused", []rigPlanBlock{positional}, http.StatusConflict,
			"Give each runnable task one role and name its prerequisites in needs."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := rigPlanCheck(t, rigPlanRequest{ArtifactID: "5d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80", Version: 2, LatestVersion: 2, Blocks: tc.blocks})
			if got.Status != tc.want || !strings.Contains(got.Body, tc.holds) {
				t.Fatalf("register_plan answered %d %s, want %d with a body holding %s", got.Status, got.Body, tc.want, tc.holds)
			}
		})
	}
}

type rigPlanRequest struct {
	ArtifactID    string         `json:"artifactId"`
	Version       int            `json:"version"`
	LatestVersion int            `json:"latestVersion"`
	RolesDir      string         `json:"rolesDir,omitempty"`
	Blocks        []rigPlanBlock `json:"blocks"`
}

type rigPlanBlock struct {
	ID         string            `json:"id"`
	Type       string            `json:"type"`
	Attributes map[string]string `json:"attributes"`
	Text       string            `json:"text"`
}

type rigPlanAnswer struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

func decodeRigPlanRequest(data []byte) (rigPlanRequest, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var req rigPlanRequest
	if err := decoder.Decode(&req); err != nil {
		return rigPlanRequest{}, err
	}
	if decoder.More() {
		return rigPlanRequest{}, errors.New("the request holds more than one JSON value")
	}
	if req.ArtifactID == "" || req.Version < 1 || req.LatestVersion < 1 {
		return rigPlanRequest{}, errors.New("the request names no artifactId, version or latestVersion")
	}
	if req.RolesDir != "" && !filepath.IsAbs(req.RolesDir) {
		return rigPlanRequest{}, fmt.Errorf("rolesDir is %q, want an absolute path", req.RolesDir)
	}
	return req, nil
}

func rolesDirReader(dir string) func(context.Context, string, []string) ([]plan.PlanRole, map[string]plan.Refusal, error) {
	return func(_ context.Context, _ string, names []string) ([]plan.PlanRole, map[string]plan.Refusal, error) {
		var defined []plan.PlanRole
		refused := map[string]plan.Refusal{}
		for _, name := range names {
			text, err := os.ReadFile(filepath.Join(dir, name+".md"))
			switch {
			case errors.Is(err, fs.ErrNotExist):
				continue
			case err != nil:
				return nil, nil, err
			}
			role, err := prompts.ParseRepositoryRoleDefinition(name, string(text))
			if err != nil {
				refused[name] = plan.Refusal{Reason: fmt.Sprintf("the file .legion/roles/%s.md defines no role: %v.", name, err)}
				continue
			}
			defined = append(defined, role)
		}
		return defined, refused, nil
	}
}

func rigPlanCheck(t *testing.T, req rigPlanRequest) rigPlanAnswer {
	t.Helper()
	var withRoles func(*Options)
	if req.RolesDir != "" {
		withRoles = func(o *Options) { o.RepositoryRoles = rolesDirReader(req.RolesDir) }
	}
	h, _, _ := newWorkflowHarnessWith(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Deployment: plan.Deployment{Roles: plan.BuiltinRoles()}}, withRoles)
	const root = "LEGION-208"
	seedIssueAt(t, h, root, phase.Admitted)
	h.handoffs.documents = map[string]string{req.ArtifactID: root}
	h.handoffs.approvals = map[string]dispatch.Approval{req.ArtifactID: {State: "none", LatestVersion: req.LatestVersion}}
	h.handoffs.plans = map[string]dispatch.DocumentVersion{}
	h.handoffs.issues = map[string]dispatch.Issue{root: {Key: root, Status: "todo", LastSeq: 7}}
	blocks := make([]dispatch.DocumentBlock, 0, len(req.Blocks))
	for _, block := range req.Blocks {
		blocks = append(blocks, dispatch.DocumentBlock{ID: block.ID, BlockID: root + "/plan-md#" + block.ID + "@1", Type: block.Type, Attributes: block.Attributes, Text: block.Text})
	}
	h.handoffs.givePlan(req.ArtifactID, req.Version, blocks...)
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	recorder := registerPlan(h, architect.grant(t), root, req.ArtifactID, req.Version)
	return rigPlanAnswer{Status: recorder.Code, Body: recorder.Body.String()}
}
