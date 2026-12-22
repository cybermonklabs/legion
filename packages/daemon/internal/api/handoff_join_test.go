package api

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func seedJoin(t *testing.T, h *harness, key string, lead phase.Phase) {
	t.Helper()
	seedIssueAt(t, h, key, lead)
	ctx, records := context.Background(), record.NewStore()
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 12, 3, 6, 0, 0, 0, time.UTC)}
	task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
		{Issue: key, Generation: 1, Task: "a", Position: 3, Role: "reviewer", Type: "review", Agent: "reviewer", Together: true},
		{Issue: key, Generation: 1, Task: "a", Position: 4, Role: "acceptance", Type: "review", AgentKey: "owner"},
	}
	first, roles := 2, []claim.Role{claim.RoleTester, claim.RoleReviewer}
	if lead == phase.Planning {
		steps[0].Role, steps[0].Type, steps[0].Agent = "planner", "planning", "planner"
		steps[1].Role, steps[1].Type, steps[1].Agent, steps[1].Together = "implementer", "implementation", "implementer", true
		steps[2].Role, steps[2].Type, steps[2].Agent, steps[2].Together = "tester", "testing", "tester", false
		first, roles = 1, []claim.Role{claim.RolePlanner, claim.RoleImplementer}
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, key, 1); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: first}, record.TaskRunning); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 42,
			Branch: claim.IssueBranch(key), HeadSHA: headSHA, MergeState: record.MergeStateClean})
	}); err != nil {
		t.Fatalf("seed the join of %s: %v", key, err)
	}
	for i, role := range roles {
		token, err := claim.NewToken(testProject, key, role)
		if err != nil {
			t.Fatal(err)
		}
		ranStep(t, h, key, "a", first+i, token, true)
		seedEntryRun(t, h, key, role, record.RunEntry{Entry: 1, Task: "Work on the joined task."})
	}
}

// The reviewer of `tester+reviewer` completes its review while its issue stands in testing, the
// phase of the join's first step, where its own step runs beside the tester's. The completion
// route takes it as the completion of a running step: one carrying no review report is refused
// HANDOFF_REPORT_REQUIRED before any fact, as a reviewer's in reviewing is; one carrying its report
// is keyed by the reviewer and the phase its run is of, reviewing, and the workflow records it on
// the reviewer's row as its completion of the round that runs, naming the record the daemon wrote
// of that report. With the tester's pass and the reviewer's approval of one head, the pull
// request's, on the record, that completion settles the round and the join moves the issue to the
// owner's acceptance.
//
// The fault it catches is a reviewer's completion at a join read as one of a phase the role has
// left (its controls: the route's report check without the running step's term, runsJoinedAt in
// answerCompletion's required, under which the completion carrying no report reaches the workflow
// and is answered there; and the workflow's handoff reading the join's reviewer as past its phase,
// under which the completion carrying its report is refused HANDOFF_NOT_CURRENT_PHASE).
func TestAReviewersCompletionAtAJoinInTestingIsTaken(t *testing.T) {
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	const key = "LEGION-231"
	seedJoin(t, h, key, phase.Testing)
	at := readIssue(t, h, key)
	if at == nil {
		t.Fatalf("read %s: no issue recorded", key)
	}
	if roles := at.RolesAt(phase.Testing); len(roles) != 2 || roles[0] != claim.RoleTester || roles[1] != claim.RoleReviewer {
		t.Fatalf("the roles of the running steps of %s at testing = %v, want the tester and the reviewer", key, roles)
	}

	tester := newLiveClaim(t, h, key, claim.RoleTester)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass", Commit: headSHA,
		Report: tester.report("test", 1)}))
	if at := readIssue(t, h, key); at == nil || at.Phase != phase.Testing || !at.RunsAt(phase.Testing, claim.RoleReviewer) || at.RunsAt(phase.Testing, claim.RoleTester) {
		t.Fatalf("%s after the tester's pass = %+v, want testing with the reviewer's step alone", key, at)
	}

	reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed", Commit: headSHA}), http.StatusBadRequest, "HANDOFF_REPORT_REQUIRED")
	if !strings.Contains(message, "phase reviewing of "+key+" ends with its review handoff") {
		t.Fatalf("the reviewer's completion carrying no report was refused with %q, want it to name the review handoff of reviewing", message)
	}
	if row := phaseRowOf(t, h, key, claim.RoleReviewer); row != nil && row.Completed() {
		t.Fatalf("the reviewer's row after the refused completion = %+v, want nothing recorded", row)
	}

	// The reviewer's own review approved the head, as its review event records it on its row.
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 3,
			Decision: &record.ReviewDecision{State: "approved", Head: headSHA}})
	}); err != nil {
		t.Fatalf("record the reviewer's approval of %s: %v", headSHA, err)
	}
	report := reviewer.report("review", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed", Commit: headSHA, Report: report}))

	keys := completionKeys(t, h, key)
	if want := "handoff:" + key + ":1:1:1:reviewer:reviewing:a:0:0:" + headSHA + ":"; len(keys) != 2 || keys[0] != want {
		t.Fatalf("the completion keys of %s = %q, want the reviewer's %q beside the tester's", key, keys, want)
	}
	written := h.writtenRecord(report)
	if row := phaseRowOf(t, h, key, claim.RoleReviewer); row == nil || row.HandoffRecord != written.ID || row.HandoffReport != report || row.HandoffCommit != headSHA || row.CompletedAt.IsZero() {
		t.Fatalf("the reviewer's row = %+v, want its completion naming the record the daemon wrote, %+v, at %s", row, written, headSHA)
	}
	if at := readIssue(t, h, key); at == nil || at.Phase != phase.Accepting {
		t.Fatalf("%s after the reviewer's completion = %+v, want accepting: the tester passed and the reviewer approved %s", key, at, headSHA)
	}
}

func TestAJoinedImplementersCompletionReadsGitHubWhileTheTaskPlans(t *testing.T) {
	github := newHandoffGitHub(t)
	github.set(func(g *handoffGitHub) { g.fail["pulls"] = http.StatusBadGateway })
	h, facts := newHandoffHarness(t, github, nil, nil)
	const key = "LEGION-231"
	seedJoin(t, h, key, phase.Planning)
	completion(t, completeImplementing(t, h, key)())
	if fact := lastCompletion(t, facts); fact.Task != "a" || fact.Role != claim.RoleImplementer || !fact.GitHubUnread {
		t.Fatalf("the completion recorded %+v; want task a's implementer, with GitHub unread after the failed pull request read", fact)
	}
}
