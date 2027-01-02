package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheMergerAndTheRetroOfAPullRequestWorkInOneMergeCopyAtItsHead(t *testing.T) {
	t.Parallel()
	const project, issue, model = "s1", "WORK-1", "test-provider/model"
	head := strings.Repeat("b", 40)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	builder := specs{stateDir: t.TempDir(), project: project, runtimeName: "kubernetes", prompts: composer, models: []string{model}}
	spawn := func(role claim.Role, definition dispatch.WorkflowTask, placement report.Placement) *runtime.TaskWorktree {
		t.Helper()
		worker, err := claim.NewToken(project, issue, role)
		if err != nil {
			t.Fatal(err)
		}
		ctx := withTaskLaunch(t.Context(), taskLaunchSpec{Definition: definition, Placement: placement})
		spec, err := builder.SpawnSpec(ctx, supervise.Claim{Token: worker, Issue: issue, Tree: issue, Role: role})
		if err != nil {
			t.Fatalf("the %s's spawn spec: %v", role, err)
		}
		return spec.TaskWorktree
	}
	merged := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: "acme/source", Revision: head, PullRequest: 1}
	mergerTask := "generated/merger/1/" + issue + "/plan-md#i@1"
	retroTask := claim.RetroTaskPrefix + "1/" + issue + "/plan-md#i@1"
	merger := spawn(claim.RoleMerger, dispatch.WorkflowTask{Role: "merger", ID: mergerTask, BlockID: mergerTask, Model: model}, merged)
	retro := spawn(claim.RoleRetro, dispatch.WorkflowTask{Role: "retro", ID: retroTask, BlockID: retroTask, Model: model}, merged)
	if merger == nil || retro == nil {
		t.Fatalf("the merger's copy is %+v and the retro's %+v, want both to work in a copy of the pull request's head, not in the issue's working copy", merger, retro)
	}
	if merger.Revision != head || retro.Revision != head || merger.Name != retro.Name {
		t.Fatalf("the merger's copy is %+v and the retro's %+v, want one copy at %s", *merger, *retro, head)
	}

	other := merged
	other.PullRequest, other.Revision = 2, strings.Repeat("c", 40)
	if next := spawn(claim.RoleMerger, dispatch.WorkflowTask{Role: "merger", ID: mergerTask, BlockID: mergerTask, Model: model}, other); next == nil || next.Name == merger.Name || next.Revision != other.Revision {
		t.Fatalf("the merger of another pull request got copy %+v, want a copy of its own at %s", next, other.Revision)
	}

	implementer := spawn(claim.RoleImplementer, dispatch.WorkflowTask{Role: "implementer", Type: "implementation", Model: model},
		report.Placement{Workspace: "issue", PlaceKey: issue, Repository: "acme/source"})
	if implementer != nil {
		t.Fatalf("an implementer placed in the issue's working copy got copy %+v, want none", *implementer)
	}
}
