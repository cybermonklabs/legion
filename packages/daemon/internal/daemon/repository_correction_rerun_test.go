package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	rerunChildKey   = "LEGION-401"
	rerunChildTitle = "the child"
	rerunChildRank  = "B"
)

func (r *correctionRig) childStatusWrite(seq int64, status, resolved string) {
	r.t.Helper()
	parent := correctionKey
	written := dispatch.Issue{Key: rerunChildKey, Project: correctionProject, Title: rerunChildTitle, Status: status, Parent: &parent,
		Rank: rerunChildRank, LastSeq: seq, ResolvedRepo: resolved, HandedOver: true}
	event := intake.OwnStatusWrite(written, claim.RoleArchitect, "")
	fact := r.prepared(intake.ObservedIssue(written))
	fact.Delivered = &event
	applyFact(r.t, r.pool, "api", fmt.Sprintf("status/own-write-%d", seq), fact, r.engine, r.admission)
}

type rerunLaunchBoard struct {
	dispatch.Client
	dispatch.TaskIssueClient
	dispatch.TaskPlanClient
	child dispatch.WorkflowSnapshot
}

func (b *rerunLaunchBoard) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	switch key {
	case rerunChildKey:
		return b.child, nil
	case correctionKey:
		return dispatch.WorkflowSnapshot{Issue: key, Project: correctionProject, Revision: 1,
			Open: true, Labeled: true, Status: "in_progress", Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
	default:
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("the fixture has no workflow for %s", key)
	}
}

func (b *rerunLaunchBoard) checkAdmission(_ context.Context, slot record.SlotReservation) (int64, error) {
	if slot.Issue != b.child.Issue || slot.Revision != b.child.Revision || !slot.MoveToActive || b.child.Status != "todo" {
		return 0, fmt.Errorf("unexpected admission check for %s at revision %d (%s is %s at revision %d)",
			slot.Issue, slot.Revision, b.child.Issue, b.child.Status, b.child.Revision)
	}
	b.child.Status = "in_progress"
	b.child.Revision++
	return b.child.Revision, nil
}

func TestRepositoryCorrectionFollowsRerunChildIntoTheFirstLaunch(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	r := newCorrectionRig(t)
	r.admission = admit.New(r.records, r.engine, 2, correctionProject, quietLogger())
	root := correctionKey
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutGate(ctx, tx, openSpecGate(correctionKey, 1)); err != nil {
			return err
		}
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{Key: rerunChildKey, Tree: correctionKey, Parent: &root, Project: correctionProject,
			Title: rerunChildTitle, Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: rerunChildRank,
			LastDispatchSeq: 2, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", HandedOver: true}, phase.Planning)
		return err
	}); err != nil {
		t.Fatalf("record the child of %s: %v", correctionKey, err)
	}

	applyFact(t, r.pool, "dispatch", "child-backlog-3", r.prepared(intake.DispatchIssue{Key: rerunChildKey, Seq: 3, Type: "issue.updated",
		Status: "backlog", Title: rerunChildTitle, Parent: correctionKey, Rank: rerunChildRank, ResolvedRepo: "acme/widgets", HandedOver: true}), r.engine, r.admission)
	out := recordOf(t, r.pool, r.records, rerunChildKey)
	if out.Phase != phase.Done || out.Status != "backlog" || out.Generation != 1 || out.Repo != "acme/widgets" || out.RepoCorrection != nil {
		t.Fatalf("the child out of the workflow = %#v, want it at generation 1, backlog, on acme/widgets and corrected in nothing", out)
	}

	board := &rerunLaunchBoard{child: dispatch.WorkflowSnapshot{
		Issue: rerunChildKey, Project: correctionProject, Revision: 4, Open: true, Labeled: true, Status: "todo",
		Admission: dispatch.WorkflowAdmission{Eligible: true},
	}}
	w := launchReadRuntime(r.pool, r.records, quietLogger(), "acme/widgets", "acme/tools")
	w.engine, w.admission, w.dispatch, w.dispatchProject = r.engine, r.admission, board, correctionProject
	w.bootStore = openOutboxStore(t, r.pool)
	w.handlers = admit.Handlers(w.records, correctionProject, w.engine, w.admission)
	queue, err := newTaskIssueQueue(w, board, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return w.applyTaskSnapshot(ctx, snapshot, board, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = w.handlers
	w.taskIssues = queue
	r.admission.UseTaskAdmission(board.WorkflowSnapshot, w.wakeIssueReconcile)
	r.admission.UseTaskGrantFence(board.checkAdmission)

	r.childStatusWrite(4, "todo", "acme/tools")
	rerun := recordOf(t, r.pool, r.records, rerunChildKey)
	r.correctedOn(rerun, "acme/tools", "release/v7.1", "acme/tools", "acme/widgets")
	if rerun.Generation != 2 || rerun.Phase != phase.Admitted || rerun.Status != "todo" {
		t.Fatalf("the rerun child is at generation %d in %s/%s, want generation 2 in admitted/todo before its admission grant",
			rerun.Generation, rerun.Phase, rerun.Status)
	}
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: rerunChildKey, Revision: 4}); err != nil {
		t.Fatalf("reconcile the rerun in the native task queue: %v", err)
	}
	listed := []dispatch.IssueSummary{{Key: rerunChildKey, Title: rerunChildTitle, Status: "todo", Parent: &root,
		LastSeq: 4, Rank: rerunChildRank, ResolvedRepo: "acme/tools", Labels: []string{dispatch.LegionLabel}, HandedOver: true}}
	if err := w.reconcileTaskAdmission(ctx, listed, false); err != nil {
		t.Fatalf("reconcile native admission of %s: %v", rerunChildKey, err)
	}
	owed, paid, last := r.admission.OwedPasses()
	if owed <= paid {
		t.Fatalf("native admission owes no pass to check the rerun child's reservation (owed %d, paid %d)", owed, paid)
	}
	result, err := w.applyOwedAdmissionPass(ctx, "rerun-admission-grant", intake.OwedPass{Since: last.Began})
	if err != nil || result.Refusal != nil {
		t.Fatalf("settle the native admission of %s: refusal %+v, error %v", rerunChildKey, result.Refusal, err)
	}
	starts := entryStartRows(t, r.pool, rerunChildKey)
	if len(starts) != 1 {
		t.Fatalf("the rerun child holds %d starts, want the first architect start", len(starts))
	}
	if start := starts[0].request; start.Role != claim.RoleArchitect || start.Generation != 2 || start.Tree != correctionKey {
		t.Fatalf("the rerun child's first start = %+v, want its generation 2 architect in tree %s", start, correctionKey)
	}

	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatalf("compose the shipped prompts: %v", err)
	}
	const project = "legion"
	stateDir := t.TempDir()
	sup, rt := newOutboxSupervisor(t, project, stateDir)
	rt.InPod = true
	onTheClaimsStore(sup, w.bootStore, false)
	sup.deps.Specs = specs{stateDir: stateDir, project: project, prompts: composer, repository: w.issueLaunchRepository}
	sup.deps.CheckProcessStart = w.checkArchitectProcessStart
	w.outbox = &outbox{pool: r.pool, records: r.records, dispatch: board, supervisor: sup, trees: w.bootStore,
		project: project, dispatchProject: correctionProject, stateDir: stateDir, log: quietLogger(), now: time.Now}
	if err := w.outbox.execute(ctx, starts[0].row); err != nil {
		t.Fatalf("run the rerun child's architect start: %v", err)
	}
	token := mustClaimToken(t, rerunChildKey, claim.RoleArchitect)
	machine, found := sup.Machine(token)
	if !found {
		t.Fatalf("running the admitted start did not create %s", token)
	}
	testwait.Returns(t, "the rerun child's first architect launch", machine.Wait)
	spawns := rt.CallsOf("Spawn")
	if len(spawns) != 1 || spawns[0].Spec.Claim != token {
		t.Fatalf("the runtime saw %d spawns (%v), want one for %s", len(spawns), rt.Methods(), token)
	}
	spec := spawns[0].Spec
	if spec.Repository.String() != "acme/tools" || spec.DefaultBranch != "release/v7.1" {
		t.Errorf("the first launch of the rerun child works %s at %s, want acme/tools at release/v7.1", spec.Repository, spec.DefaultBranch)
	}
	addressing := spec.Prompt.Addressing
	for _, want := range []string{"acme/tools", "release/v7.1", "acme/widgets", "2026-11-12T09:30:00Z"} {
		if !strings.Contains(addressing, want) {
			t.Errorf("the first launch addressing of the rerun child omits %q: %s", want, addressing)
		}
	}
}
