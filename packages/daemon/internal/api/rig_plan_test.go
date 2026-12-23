package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestRigPlanCheck is the label's own code for the skill-scenario rig's plan check
// (packages/pi-legion/scripts/skill-scenarios/label-texts.sh plan-check): the answer of this
// label's own register_plan route and workflow to a plan version as the run's Dispatch holds it
// (rigPlanCheck), given the request's blocks as the request's version of the request's document,
// by the tree root's architect. With RIG_TEXTS_REQUEST and RIG_TEXTS_ANSWER it reads the plan
// request (scored-runs-contracts.ts, PlanRequest) and writes the plan answer; with neither it runs
// its own cases.
func TestRigPlanCheck(t *testing.T) {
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

	task := func(id, steps string) rigPlanBlock {
		return rigPlanBlock{ID: id, Type: plan.TaskBlockType, Attributes: map[string]string{"steps": steps}, Text: "Build the rig's widget."}
	}
	for _, tc := range []struct {
		name   string
		blocks []rigPlanBlock
		roles  []rigPlanRole
		want   int
		holds  string
	}{
		{"a plan of one task is taken", []rigPlanBlock{task("rig-a", "implementer reviewer")}, nil, http.StatusOK, `"id":"rig-a"`},
		{"a lone implementer is refused: no step attests its work", []rigPlanBlock{task("rig-a", "implementer")}, nil, http.StatusConflict, "attests its work"},
		{"a plan whose step names a role nobody defines is refused", []rigPlanBlock{task("rig-a", "implementer rig-prober")}, nil, http.StatusConflict, "rig-prober"},
		{"a deployment role given in the request is taken", []rigPlanBlock{task("rig-a", "implementer rig-prober")}, []rigPlanRole{{Name: "rig-prober", Type: plan.TypeReview, PromptFile: "/roles/prober.md"}}, http.StatusOK, `"id":"rig-a"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := rigPlanCheck(t, rigPlanRequest{ArtifactID: "5d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80", Version: 2, LatestVersion: 2, Blocks: tc.blocks, Roles: tc.roles})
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
	Blocks        []rigPlanBlock `json:"blocks"`
	Roles         []rigPlanRole  `json:"roles,omitempty"`
}

type rigPlanBlock struct {
	ID         string            `json:"id"`
	Type       string            `json:"type"`
	Attributes map[string]string `json:"attributes"`
	Text       string            `json:"text"`
}

type rigPlanRole struct {
	Name       string    `json:"name"`
	Type       plan.Type `json:"type"`
	PromptFile string    `json:"promptFile"`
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
	return req, nil
}

func rigPlanCheck(t *testing.T, req rigPlanRequest) rigPlanAnswer {
	t.Helper()
	roles := plan.BuiltinRoles()
	for _, role := range req.Roles {
		roles[role.Name] = plan.RoleDef{Name: role.Name, Type: role.Type}
	}
	h, _, _ := newWorkflowHarness(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Deployment: plan.Deployment{Roles: roles}})
	const root = "LEGION-208"
	seedIssueAt(t, h, root, phase.Admitted)
	h.handoffs.documents = map[string]string{req.ArtifactID: root}
	h.handoffs.approvals = map[string]dispatch.Approval{req.ArtifactID: {State: "none", LatestVersion: req.LatestVersion}}
	h.handoffs.plans = map[string]dispatch.DocumentVersion{}
	h.handoffs.issues = map[string]dispatch.Issue{root: {Key: root, Status: "todo", LastSeq: 7}}
	blocks := make([]dispatch.DocumentBlock, 0, len(req.Blocks))
	for _, block := range req.Blocks {
		blocks = append(blocks, dispatch.DocumentBlock{ID: block.ID, Type: block.Type, Attributes: block.Attributes, Text: block.Text})
	}
	h.handoffs.givePlan(req.ArtifactID, req.Version, blocks...)
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	recorder := registerPlan(h, architect.grant(t), root, req.ArtifactID, req.Version)
	return rigPlanAnswer{Status: recorder.Code, Body: recorder.Body.String()}
}
