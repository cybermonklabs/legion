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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// If this test fails because it is brittle, delete it.
// TestRigPlanCheck is the label's own code for the skill-scenario rig's plan check
// (packages/pi-legion/scripts/skill-scenarios/label-texts.sh plan-check): the answer of this
// label's own register_plan route and workflow to a plan version as the run's Dispatch holds it
// (rigPlanCheck), given the request's blocks as the request's version of the request's document,
// by the tree root's architect. With RIG_TEXTS_REQUEST and RIG_TEXTS_ANSWER it reads the plan
// request (scored-runs-contracts.ts, PlanRequest) and writes the plan answer; with neither it runs
// its own cases.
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

	task := func(id, steps string) rigPlanBlock {
		return rigPlanBlock{ID: id, Type: plan.TaskBlockType, Attributes: map[string]string{"steps": steps}, Text: "Build the rig's widget."}
	}
	for _, tc := range []struct {
		name   string
		blocks []rigPlanBlock
		// files are the role files of the case's repository, by name, which rolesDir holds.
		files map[string]string
		want  int
		holds string
	}{
		{"a plan of one task is taken", []rigPlanBlock{task("rig-a", "implementer reviewer")}, nil, http.StatusOK, `"id":"rig-a"`},
		// The rig's feature reader gives this plan to learn whether the label refuses an
		// implementation task that no step attests (label-features.ts UNATTESTED_PLAN); the row
		// above, whose reviewer attests the task, is its control.
		{"a lone implementer is refused: no step attests its work", []rigPlanBlock{task("rig-a", "implementer")}, nil, http.StatusConflict, "attests its work"},
		// A role a file of the repository defines is judged by the type the file gives it. The same
		// task shape, the file role right after the implementer, is taken where the file gives the
		// type review, which attests the implementer's work, and refused where it gives the type
		// implementation, which this release does not take after the implementer. A reader that
		// typed every file role as review, or let any file role attest, would take both.
		{"a file role of the type review attests the implementer's work", []rigPlanBlock{task("rig-a", "implementer rig-critic")},
			map[string]string{"rig-critic.md": "---\ntype: review\n---\n# Critic\n"}, http.StatusOK, `"id":"rig-a"`},
		{"a file role of the type implementation after the implementer is refused", []rigPlanBlock{task("rig-a", "implementer rig-coder")},
			map[string]string{"rig-coder.md": "---\ntype: implementation\n---\n# Coder\n"}, http.StatusConflict, "a step of the type implementation after the step implementer"},
		// A step of a role neither Legion nor the plan defines is refused at every label this entry
		// builds at, where a plan of two tasks is not: a label that runs several tasks of one plan
		// takes one.
		{"a plan whose step names a role nobody defines is refused", []rigPlanBlock{task("rig-a", "implementer rig-prober")}, nil, http.StatusConflict, "rig-prober"},
		{"a role a file of the repository defines is taken", []rigPlanBlock{task("rig-a", "implementer rig-prober")},
			map[string]string{"rig-prober.md": "---\ntype: testing\n---\n# Prober\n"}, http.StatusOK, `"id":"rig-a"`},
		{"a file that defines no role is refused naming it", []rigPlanBlock{task("rig-a", "implementer rig-prober")},
			map[string]string{"rig-prober.md": "# Prober with no type\n"}, http.StatusConflict, "rig-prober.md"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := rigPlanRequest{ArtifactID: "5d1e0c3e-2b7d-4e5a-9c81-3d4f5e6a7b80", Version: 2, LatestVersion: 2, Blocks: tc.blocks}
			if tc.files != nil {
				req.RolesDir = t.TempDir()
				for name, text := range tc.files {
					if err := os.WriteFile(filepath.Join(req.RolesDir, name), []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			// register_plan takes a document by its Dispatch id, a UUID.
			got := rigPlanCheck(t, req)
			if got.Status != tc.want || !strings.Contains(got.Body, tc.holds) {
				t.Fatalf("register_plan answered %d %s, want %d with a body holding %s", got.Status, got.Body, tc.want, tc.holds)
			}
		})
	}
}

// rigPlanRequest is the request of label-texts.sh plan-check (PlanRequest in
// packages/pi-legion/scripts/skill-scenarios/scored-runs-contracts.ts): RolesDir, where set, is
// the directory of the case's repository's role files, `.legion/roles` of its checkout, which the
// route reads a role a step names and the plan does not define from (rolesDirReader).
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

// rigPlanAnswer is the answer of label-texts.sh plan-check (PlanAnswer): the route's status and
// its body as text.
type rigPlanAnswer struct {
	Status int    `json:"status"`
	Body   string `json:"body"`
}

// decodeRigPlanRequest reads a plan request, refusing a field this test does not handle by its
// name.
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

// rolesDirReader is the route's reader of the roles a repository defines (Options.RepositoryRoles)
// over dir, a checkout's `.legion/roles`, as the daemon reads them from GitHub
// (internal/daemon's repositoryRoles.definitions): each name's file read as the role it defines; a
// name with no file defines nothing, and a file that defines none is a refusal naming it, keyed by
// its name.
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

// rigPlanCheck gives req's blocks to Dispatch as version req.Version of the document req.ArtifactID
// of the tree root LEGION-208, recorded at admitted in its first run, whose latest version is
// req.LatestVersion, and answers what register_plan answers the root's architect for that version.
// The route answers on the daemon's own workflow (newWorkflowHarnessWith), which judges the version
// after the route's checks, attestation among it, so the answer is the one a label's daemon
// gives. The route and the workflow judge against Legion's roles, the plan's, and, where RolesDir
// is set, the roles its files define (rolesDirReader).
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
		blocks = append(blocks, dispatch.DocumentBlock{ID: block.ID, Type: block.Type, Attributes: block.Attributes, Text: block.Text})
	}
	h.handoffs.givePlan(req.ArtifactID, req.Version, blocks...)
	architect := newLiveClaim(t, h, root, claim.RoleArchitect)
	recorder := registerPlan(h, architect.grant(t), root, req.ArtifactID, req.Version)
	return rigPlanAnswer{Status: recorder.Code, Body: recorder.Body.String()}
}
