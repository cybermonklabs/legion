package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A released root architect whose claim still names the tree its issue left, and whose process a task import still
// pending captured, waits at the next boot for that import: the boot points the claim at its issue's tree before it
// starts it, and on that tree the import holds the start. The release's forecast and a message to the architect read
// the import on the issue's tree too, so the release says whether the next boot starts the architect is not known
// and names the import, and the message does not wait for a start. Read on the claim's own tree, the import would
// hold nothing, and the release would say the next boot starts the architect.
func TestAReleasedRootArchitectOnTheTreeItsIssueLeftWaitsForItsPendingTaskImport(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newReleaseDeliveryRig(t)
	rig.runner.taskStore = rig.st
	rig.sup.deps.PendingTaskImport = func(ctx context.Context, c supervise.Claim) (bool, error) {
		return pendingArchitectTaskImport(ctx, rig.st, c)
	}
	board := releaseBootDispatch{
		bootClaimDispatch: &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, shown: map[string]dispatch.Issue{}},
		work:              map[string]dispatch.WorkflowSnapshot{},
	}
	rig.runner.dispatch = &board
	const (
		key        = "LEGION-212"
		leftTree   = "LEGION-112"
		importID   = "2a706e82-b0d4-49e3-b7f6-a98c5a5d499d"
		importRun  = "a73401a7-e801-46bd-b838-598b80b0cae1"
		binding    = "651c1741-84e5-4161-bdd2-e1b40c4835ef"
		repository = "acme/widgets"
	)
	root := record.Issue{Key: key, Tree: key, Project: "LEGION", Title: "Implementing root",
		Repo: repository, GitHubRepo: repository, DefaultBranch: "main",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true}
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, rig.records, root, root.Phase); err != nil {
			return err
		}
		return rig.records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 0, AdmittedAt: rig.clock.Now()})
	}); err != nil {
		t.Fatalf("seed %s: %v", key, err)
	}
	openTree(t, rig.pool, root.Project, key)
	openTree(t, rig.pool, root.Project, leftTree)
	board.shown[key] = dispatch.Issue{Key: key, Project: root.Project, Status: root.Status, HandedOver: true, LastSeq: 1}
	owner := stoppedByRelease(t, claim.RoleArchitect)
	owner.Token, owner.Issue, owner.Tree = mustClaimToken(t, key, claim.RoleArchitect), key, leftTree
	owner.Session, owner.SessionFile, owner.Generation = "ses-architect-"+key, "/tmp/architect-"+key+".jsonl", 2
	if _, err := rig.st.PutClaim(ctx, owner); err != nil {
		t.Fatalf("store %s as the release left it: %v", owner.Token, err)
	}
	machine := rig.supervise(t, owner)
	team, err := store.ReserveImportedTaskTeam(ctx, rig.pool, key)
	if err != nil {
		t.Fatalf("reserve the imported task team of %s: %v", key, err)
	}
	legacy := fmt.Sprintf(`{
		"claims":[{"token":%q,"role":%q,"state":"queued","session":%q,"generation":1}],
		"runs":[{"task":"build","kind":"step","run":"open","generation":1,"entry":7,
			"role":"implementer","claim":%q,"record":{"id":%q}}]
	}`, owner.Token, owner.Role, owner.Session, owner.Token, importRun)
	payload := fmt.Sprintf(`{"import_id":%q,"plan":{"id":%q,"generation":1,
		"tasks":[{"id":"build","block_id":"build","role":"implementer","agent_key":"owner","repository":%q}]},
		"attempts":[{"id":%q,"task":"build","team_run":%q,"current":true,
			"launches":[{"number":1,"session":%q,"agent_key":%q,"binding_id":%q,"retired":false}]}]}`,
		importID, importID, repository, importRun, team, owner.Session, owner.Token, binding)
	if _, err := rig.pool.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload)
		values ($1, 'LEGION', $2::uuid, 1, '[]', $3::jsonb, $4::jsonb)`, key, importID, legacy, payload); err != nil {
		t.Fatalf("stage the task import of %s: %v", key, err)
	}
	stored, found, err := rig.st.ReadClaim(ctx, owner.Token)
	if err != nil || !found || stored.Tree != leftTree || !stored.ProjectReleased() {
		t.Fatalf("the premise: %s is stored released on tree %s: %+v, found %t, %v", owner.Token, leftTree, stored, found, err)
	}
	if pending, err := pendingArchitectTaskImport(ctx, rig.st, stored); err != nil || pending {
		t.Fatalf("the premise: on the tree its issue left, the import of %s holds %s: %t, %v; want it to hold nothing there",
			key, owner.Token, pending, err)
	}
	onIssueTree := stored
	onIssueTree.Tree = key
	if pending, err := pendingArchitectTaskImport(ctx, rig.st, onIssueTree); err != nil || !pending {
		t.Fatalf("the premise: on its issue's tree, the import of %s holds %s: %t, %v; want it to hold the start",
			key, owner.Token, pending, err)
	}

	stop := []store.ProjectReleaseClaim{{Token: owner.Token, Tree: owner.Tree, Issue: owner.Issue, Role: owner.Role,
		Session: owner.Session, State: supervise.StateWorking}}
	forecasts := func(t *testing.T, lines []api.ReleasedClaim) {
		t.Helper()
		if len(lines) != 1 {
			t.Fatalf("the release returned claims %+v, want one line for %s", lines, owner.Token)
		}
		line := lines[0]
		if line.Ended != api.ReleasedClaimStopped || line.BootStarts || !line.BootStartUnknown ||
			!strings.Contains(line.Detail, "waits for the task import") {
			t.Errorf("the line of %s is %+v, want it stopped by the release with BootStarts=false, BootStartUnknown=true "+
				"and the pending task import named in its detail", key, line)
		}
	}
	t.Run("dry run", func(t *testing.T) {
		r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), stop: stop}},
			rig.sup, &releasePods{})
		r.bootLeaves = rig.runner.bootLeaves
		view, started, err := r.Start(ctx, time.Second, true)
		if err != nil || started || !view.DryRun {
			t.Fatalf("the dry run answered %+v, started %t, %v", view, started, err)
		}
		forecasts(t, view.Result.Claims)
	})
	t.Run("completed release", func(t *testing.T) {
		released := &releaseRecord{claims: rig.sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop}
		forecasts(t, runRelease(t, released, rig.sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = rig.runner.bootLeaves }).Claims)
	})
	if _, waits, err := rig.runner.bootStartComing(ctx, supervise.ClaimView{Claim: stored}); err != nil || waits {
		t.Errorf("a message to %s waits for its start: %t, %v; want no wait, since the pending import decides whether a start comes",
			owner.Token, waits, err)
	}

	engine := workflow.New(rig.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	for i, id := range []string{"release-gate-boot-1", "release-gate-boot-2"} {
		if _, err := intake.ApplyFact(ctx, rig.pool, "daemon", id, intake.DaemonBooted{Boot: int64(i + 1)}, engine); err != nil {
			t.Fatalf("apply boot %s: %v", id, err)
		}
	}
	if starts := startRequestsOf(t, rig.pool, key); len(starts) != 1 {
		t.Fatalf("boot queued %+v for %s, want its one restart", starts, key)
	}
	rig.clock.advance(5 * time.Minute)
	rows, err := rig.runner.listDue(ctx, "", nil, rig.clock.Now())
	if err != nil {
		t.Fatalf("list the due rows: %v", err)
	}
	var ran []string
	for _, row := range rows {
		err := rig.runner.runRow(ctx, row)
		ran = append(ran, fmt.Sprintf("row %d: %v", row.ID, err))
	}
	got := machine.Claim()
	if got.State == supervise.StateLaunching || got.Tree != key {
		t.Errorf("after the boot's start ran (%s), %s is %s on tree %s, want it on its issue's tree %s, not launching",
			strings.Join(ran, "; "), owner.Token, got.State, got.Tree, key)
	}
	if pending, err := pendingArchitectTaskImport(ctx, rig.st, got); err != nil || !pending {
		t.Errorf("after the boot's start ran, the import of %s holds %s: %t, %v; want it to hold the start", key, owner.Token, pending, err)
	}
	for _, call := range rig.sup.deps.Runtime.(*fake.Runtime).Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == owner.Token {
			t.Errorf("%s reached runtime %s while its task import is pending", owner.Token, call.Method)
		}
	}
}
