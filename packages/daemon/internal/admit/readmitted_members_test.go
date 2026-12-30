package admit

import (
	"context"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const (
	rmRoot         = "LEGION-300"
	rmImplementing = "LEGION-301"
	rmMerging      = "LEGION-302"
	rmAccepting    = "LEGION-303"
	rmReopened     = "LEGION-304"
	rmAdmitted     = "LEGION-305"
	rmActive       = "LEGION-750"
)

var rmMembers = []string{rmImplementing, rmMerging, rmAccepting, rmReopened}

func putClaimRow(t *testing.T, pool *pgxpool.Pool, root, key string, token claim.Token, role claim.Role, generation int, state string) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	if token == "" {
		if token, err = claim.NewToken(project, key, role); err != nil {
			t.Fatal(err)
		}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, $2, $3, $4, $5, $6, 'ses', '/sessions/ses.jsonl', $7, $6, 0, 0, 0, 0) on conflict (token) do nothing`,
			string(token), project, root, key, string(role), generation, state); err != nil {
			t.Fatalf("seed the %s of %s: %v", role, key, err)
		}
	})
}

func readmittedTree(t *testing.T, pool *pgxpool.Pool, admission *Admission, cleaned bool) {
	t.Helper()
	runningTree(t, pool, cleaned)
	applyAsTheIssueWorker(t, pool, admission, "root-backlog", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: "root", Rank: "B", HandedOver: handed})
	if got := issue(t, pool, rmRoot); !got.Lingers() || got.Status != "backlog" {
		t.Fatalf("the parked %s = %#v, want it lingering in backlog", rmRoot, got)
	}
	if !holdsSlot(t, pool, rmActive) || holdsSlot(t, pool, rmRoot) {
		t.Fatalf("the slots after %s's backlog = %#v, want %s promoted onto the slot it gave back", rmRoot, slots(t, pool), rmActive)
	}
	if cleaned {
		inTx(t, pool, func(tx pgx.Tx) {
			if _, err := treelifecycle.ReserveCleanup(testpg.Held(t, context.Background()), tx, "legion", rmRoot, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("reserve the cleanup of %s's tree: %v", rmRoot, err)
			}
		})
	}

	applyAsTheIssueWorker(t, pool, admission, "root-todo", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "B", HandedOver: handed, StatusChanged: true})
	if got := issue(t, pool, rmRoot); got.Generation != 2 || got.Phase != phase.Admitted || got.Status != "todo" {
		t.Fatalf("the re-admitted %s = %#v, want generation 2 at admitted and todo: the fixture must leave the root waiting in the line", rmRoot, got)
	}
	if holdsSlot(t, pool, rmRoot) || !slices.Contains(waitingLine(t, pool, testProject, nil), rmRoot) {
		t.Fatalf("the re-admitted %s holds a slot or stands outside the line (%v), want it waiting there behind %s's slot",
			rmRoot, waitingLine(t, pool, testProject, nil), rmActive)
	}
}

// applyAsTheIssueWorker hands a root's status event to the workflow as the daemon's issue worker
// does (daemon applyLifecycleEventShown): a root that began work carries the read of its event log
// since its record, which found no close (recoverVerifiedCloseBeforeTaskStop, recoverTaskRootReopen);
// the workflow waits for that read otherwise (workflow.TaskRootStatusWaitsForHistory).
func applyAsTheIssueWorker(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string, fact intake.DispatchIssue) {
	t.Helper()
	if recorded := maybeIssue(t, pool, fact.Key); recorded != nil && recorded.TaskRootNeedsHistory(fact.Seq) {
		fact.TaskRootHistory = &intake.TaskRootHistoryRead{After: recorded.LastDispatchSeq, Through: fact.Seq}
	}
	apply(t, pool, admission, id, fact, admission.engine)
}

func runningTree(t *testing.T, pool *pgxpool.Pool, cleaned bool) {
	t.Helper()
	seedSlottedInPhase(t, pool, testProject, rmRoot, "B", phase.Admitted, func(root *record.Issue) {
		root.Title, root.DispatchStatus, root.LastDispatchSeq = "root", "in_progress", 1
	})
	openRootGate(t, pool)
	seedWaiting(t, pool, rmActive, "A")
	midPhaseChild(t, pool, rmRoot, rmImplementing, phase.Implementing, "in_progress")
	midPhaseChild(t, pool, rmRoot, rmMerging, phase.Merging, "in_progress")
	midPhaseChild(t, pool, rmRoot, rmAccepting, phase.Accepting, "needs_review")
	putClaimRow(t, pool, rmRoot, rmAccepting, "", claim.RoleImplementer, 1, "queued")
	parent := rmRoot
	putIssue(t, pool, record.Issue{Key: rmReopened, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: rmReopened, Tree: rmRoot, Parent: &parent, Phase: phase.Done, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B4", LastDispatchSeq: 1})
	if cleaned {
		putIssue(t, pool, record.Issue{Key: rmAdmitted, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
			Title: rmAdmitted, Tree: rmRoot, Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B5", LastDispatchSeq: 1})
	}
}

func openRootGate(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedGate(t, pool, record.DesignGate{Issue: rmRoot, ArtifactID: "artifact-300", LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true})
}

func registerApprovedSpec(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	putClaimRow(t, pool, rmRoot, rmRoot, "", claim.RoleArchitect, 2, "ready")
	if states := claimStates(t, pool); states[string(architectToken(t, rmRoot))] != "ready" {
		t.Fatalf("the claims = %v, want %s's architect started before it registers its spec", states, rmRoot)
	}
	applyFact(t, pool, admission, id, intake.GateRegistered{Issue: rmRoot, ArtifactID: "artifact-300", Version: 3, ApprovedVersion: 3,
		ApprovedMark: record.EventMark{Seq: 9, At: reviewedAt}})
}

func promoteRoot(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	apply(t, pool, admission, "active-done", intake.DispatchIssue{Key: rmActive, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "done", Title: rmActive, Rank: "A"}, admission.engine)
	if !holdsSlot(t, pool, rmRoot) {
		t.Fatalf("the slots after %s's done = %#v, want %s promoted onto one", rmActive, slots(t, pool), rmRoot)
	}
}

type memberStart struct {
	role      claim.Role
	withTask  bool
	needsSlot bool
}

func memberStarts(t *testing.T, pool *pgxpool.Pool, issue string) []memberStart {
	t.Helper()
	var got []memberStart
	for _, start := range startsOf(t, pool, issue) {
		if !start.news {
			got = append(got, memberStart{role: start.role, withTask: start.task != "", needsSlot: start.needsSlot})
		}
	}
	return got
}

func membersStarted(t *testing.T, pool *pgxpool.Pool) map[string]any {
	t.Helper()
	got := map[string]any{}
	for _, key := range rmMembers {
		got[key] = memberStarts(t, pool, key)
	}
	reopened := issue(t, pool, rmReopened)
	got["reopened"] = []any{reopened.Phase, reopened.Generation}
	return got
}

type returnedMemberLog struct {
	strings.Builder
	reads []string
}

func readmittedAdmission(t *testing.T, cap int) (*Admission, *returnedMemberLog) {
	t.Helper()
	lines := new(returnedMemberLog)
	admission := newAdmission(t, cap, slog.New(slog.NewTextHandler(lines, nil)))
	admission.UseTaskReader(func(key string) { lines.reads = append(lines.reads, key) })
	return admission, lines
}

func assertNoMemberUnclassified(t *testing.T, pool *pgxpool.Pool, admission *Admission, lines *returnedMemberLog, id string, members ...string) {
	t.Helper()
	applyFact(t, pool, admission, id, intake.ControllerTick{})
	for line := range strings.SplitSeq(lines.String(), "\n") {
		if !strings.Contains(line, "no held word is true of") {
			continue
		}
		for _, key := range members {
			if strings.Contains(line, "issue="+key+" ") {
				t.Fatalf("the admission pass logged the member %s as unclassified: %s", key, line)
			}
		}
	}
}

// Check the root's wake and the member's separate return after its own resume.
func assertMembersBack(t *testing.T, pool *pgxpool.Pool, admission *Admission, lines *returnedMemberLog) {
	t.Helper()
	for _, key := range rmMembers {
		if !slices.Contains(lines.reads, key) {
			t.Fatalf("admission asked Dispatch to reread %v, want the returning member %s included", lines.reads, key)
		}
		if starts := workerStartsOf(t, pool, key); len(starts) != 0 {
			t.Fatalf("admission also queued positional worker starts for %s: %+v", key, starts)
		}
	}
	for _, member := range []struct {
		key   string
		phase phase.Phase
	}{
		{rmImplementing, phase.Implementing},
		{rmMerging, phase.Merging},
		{rmAccepting, phase.Accepting},
	} {
		if got := issue(t, pool, member.key); got.Tree != rmRoot || got.Generation != 1 || got.Phase != member.phase {
			t.Fatalf("%s after the return = %+v, want its original %s work at generation 1 in %s", member.key, got, member.phase, rmRoot)
		}
	}
	if got := issue(t, pool, rmReopened); got.Tree != rmRoot || got.Phase != phase.Admitted || got.Generation != 2 {
		t.Fatalf("the reopened %s = %#v, want it re-entered at admitted on generation 2 in %s's tree", rmReopened, got, rmRoot)
	}
	if got := issue(t, pool, rmImplementing); got.StoppedBy != "" {
		if got.StoppedBy != rmRoot {
			t.Fatalf("the returning member %s is stopped by %q, want its own root %s", rmImplementing, got.StoppedBy, rmRoot)
		}
		assertMemberReturnLine(t, pool, admission, true)
		// Model the committed stop release from the member's own checked resume.
		if err := store.TransactAdmission(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			changed, err := record.NewStore().ResumeStopped(ctx, tx, rmImplementing)
			if err == nil && !slices.Equal(changed, []string{rmImplementing}) {
				t.Fatalf("the member's own resume cleared %v, want only %s", changed, rmImplementing)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	assertMemberReturnLine(t, pool, admission, false)
}

func assertMemberReturnLine(t *testing.T, pool *pgxpool.Pool, admission *Admission, stopped bool) {
	t.Helper()
	reader := returningMemberAdmission(t, pool, admission.cap)
	ctx := reader.ReadTaskAdmission(t.Context(), rmMembers)
	if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		judged, err := (&operation{Admission: reader}).finalJudgement(ctx, tx)
		if err != nil {
			return err
		}
		facts := judged.judgedFacts
		open := facts.Gates[rmRoot].Open()
		at := slices.IndexFunc(judged.line, func(entry record.LineEntry) bool { return entry.Issue.Key == rmImplementing })
		returned := at >= 0 && judged.line[at].Kind == record.LineReturning && judged.line[at].ReadyTaskWork
		held := slices.ContainsFunc(judged.slots, func(slot record.Slot) bool { return slot.Issue == rmImplementing })
		if facts.StoppedIssues[rmImplementing] != stopped || !facts.ReadyTaskWork[rmImplementing] {
			t.Fatalf("member %s: stopped %t, current ready task %t; want stopped %t and ready work",
				rmImplementing, facts.StoppedIssues[rmImplementing], facts.ReadyTaskWork[rmImplementing], stopped)
		}
		if stopped && (held || at >= 0) {
			t.Fatalf("the root's resume gave the stopped member %s a slot or a returning place", rmImplementing)
		}
		if stopped {
			return nil
		}
		if open && !held && !returned {
			t.Fatalf("the active returning member %s was absent from the line with its current ready task and its root's gate open", rmImplementing)
		}
		for _, held := range record.HeldList(judged.issues, judged.slots, judged.line, judged.dropped, facts) {
			if slices.Contains(rmMembers, held.Issue) && held.Reason == record.HeldUnclassified {
				t.Fatalf("admission classified a member with a current Dispatch read as unknown: %+v", held)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func returningMemberAdmission(t *testing.T, pool *pgxpool.Pool, cap int) *Admission {
	t.Helper()
	reader := quiet(t, cap)
	reader.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		got := issue(t, pool, key)
		var parent *dispatch.WorkflowTaskReference
		if parentKey := intake.ParentKey(got.Parent); parentKey != "" {
			parent = &dispatch.WorkflowTaskReference{Issue: parentKey, TaskKey: "member-" + key}
		}
		return dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: got.LastDispatchSeq,
			Open: true, Labeled: got.HandedOver || key == rmImplementing, Status: got.Status,
			Parent:    parent,
			Admission: dispatch.WorkflowAdmission{Eligible: true},
			Tasks:     []dispatch.WorkflowTaskSlot{{Key: "current-work", Ready: key == rmImplementing}},
		}, nil
	}, func(string) {})
	reader.UseTaskWorkReadiness(func(_ context.Context, snapshot dispatch.WorkflowSnapshot) (bool, error) {
		return snapshot.Tasks[0].Ready, nil
	})
	return reader
}

func releaseForWait(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().ReleaseSlotForWait(context.Background(), tx, key, fixedNow); err != nil {
			t.Fatalf("release the slot of %s for a wait: %v", key, err)
		}
	})
}

type slotChange struct {
	issue, from, to string
}

func slotChanges(t *testing.T, pool *pgxpool.Pool) []slotChange {
	t.Helper()
	var changes []slotChange
	for _, change := range outboxEvents(t, pool, "state change", func(change record.StateChange) (string, string) { return change.Project, change.Run }) {
		for _, field := range change.Changes {
			if field.Field == record.StateFieldSlot {
				changes = append(changes, slotChange{issue: change.Issue, from: string(field.Old), to: string(field.New)})
			}
		}
	}
	return changes
}

// If this test fails because it is brittle, delete it.
func TestReadmittedMembersOfATreePromotedBeforeTheChangeStartNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	seedSlottedInPhase(t, pool, testProject, rmRoot, "B", phase.Admitted, func(root *record.Issue) { root.Generation = 2 })
	openRootGate(t, pool)
	midPhaseChild(t, pool, rmRoot, rmImplementing, phase.Implementing, "in_progress")
	midPhaseChild(t, pool, rmRoot, rmMerging, phase.Merging, "in_progress")
	midPhaseChild(t, pool, rmRoot, rmAccepting, phase.Accepting, "needs_review")
	parent := rmRoot
	putIssue(t, pool, record.Issue{Key: rmReopened, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: rmReopened, Tree: rmRoot, Parent: &parent, Phase: phase.Done, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B4", LastDispatchSeq: 1})
	if issue(t, pool, rmRoot).MembersOwed {
		t.Fatalf("the promoted %s owes its members their return, want the mark a promoted generation carries, none", rmRoot)
	}
	before := membersStarted(t, pool)

	applyFact(t, pool, admission, "first-pass", intake.ControllerTick{})
	if got := membersStarted(t, pool); !reflect.DeepEqual(got, before) {
		t.Fatalf("the members after the first pass = %#v, want them as they stood, %#v: its root's promotion before the change brought them back", got, before)
	}
}
