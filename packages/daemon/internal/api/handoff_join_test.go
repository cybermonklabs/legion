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

// seedJoin gives key, at generation 1, an owner's plan of one task a whose steps are
// `implementer tester+reviewer acceptance:owner`, standing at its tester's step 2, the first step
// of the join, where the reviewer's step 3 runs beside it, and key's open pull request
// acme/widgets#42 at headSHA, which GitHub would merge (clean). The issue stands in testing.
func seedJoin(t *testing.T, h *harness, key string) {
	t.Helper()
	seedIssueAt(t, h, key, phase.Testing)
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
		if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 42,
			Branch: claim.IssueBranch(key), HeadSHA: headSHA, MergeState: record.MergeStateClean})
	}); err != nil {
		t.Fatalf("seed the join of %s: %v", key, err)
	}
	for _, step := range []struct {
		role  claim.Role
		place int
	}{{claim.RoleTester, 2}, {claim.RoleReviewer, 3}} {
		token, err := claim.NewToken(testProject, key, step.role)
		if err != nil {
			t.Fatal(err)
		}
		ranStep(t, h, key, "a", step.place, token, true)
		seedEntryRun(t, h, key, step.role, record.RunEntry{Entry: 1, Task: "Review the joined work."})
	}
}

// The reviewer of `tester+reviewer` completes its review while its issue stands in testing, the
// phase of the join's first step, where its own step runs beside the tester's. The completion
// route takes it as the completion of a running step: one naming no review record is refused
// HANDOFF_RECORD_REQUIRED before any fact, naming the command that writes the record, as a
// reviewer's in reviewing is; one naming its record is keyed by the reviewer and the phase the
// issue stands in, and the workflow records it on the reviewer's row as its completion of the
// round that runs. With the check states passing at the head the tester tested and the reviewer's
// approval of that head, the pull request's, on the record, that completion settles the round and
// the join moves the issue to the owner's acceptance.
//
// The fault it catches is a reviewer's completion at a join read as one of a phase the role has
// left (its controls: the route's record check without the running step's term, under which the
// completion naming no record reaches the workflow and is answered 409 there; and the workflow's
// handoff reading the join's reviewer as past its phase, under which the completion naming its
// record is refused HANDOFF_NOT_CURRENT_PHASE).
func TestAReviewersCompletionAtAJoinInTestingIsTaken(t *testing.T) {
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard)
	const key = "LEGION-231"
	seedJoin(t, h, key)
	at := readIssue(t, h, key)
	if at == nil {
		t.Fatalf("read %s: no issue recorded", key)
	}
	if roles := at.RolesAt(phase.Testing); len(roles) != 2 || roles[0] != claim.RoleTester || roles[1] != claim.RoleReviewer {
		t.Fatalf("the roles of the running steps of %s at testing = %v, want the tester and the reviewer", key, roles)
	}

	// The tester's completion carries no verdict: the check states at the head it names decide its
	// step (testedAs), here passing.
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	testedAs(t, h, key, headSHA, true)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Commit: headSHA,
		HandoffID: tester.writeHandoff("test", 1), HandoffVersion: 1}))
	if at := readIssue(t, h, key); at == nil || at.Phase != phase.Testing || !at.RunsAt(phase.Testing, claim.RoleReviewer) || at.RunsAt(phase.Testing, claim.RoleTester) {
		t.Fatalf("%s after the tester's completion at passing check states = %+v, want testing with the reviewer's step alone", key, at)
	}

	reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed", Commit: headSHA}), http.StatusBadRequest, "HANDOFF_RECORD_REQUIRED")
	if !strings.Contains(message, "dispatch handoff-write --issue "+key+" --phase review") {
		t.Fatalf("the reviewer's completion naming no record was refused with %q, want the command that writes the review record", message)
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
	written := reviewer.writeHandoff("review", 1)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: reviewer.grant(t), Summary: "reviewed", Commit: headSHA, HandoffID: written, HandoffVersion: 1}))

	keys := completionKeys(t, h, key)
	if want := "handoff:" + key + ":1:1:1:reviewer:testing:a:0:" + written + ":"; len(keys) != 2 || keys[0] != want {
		t.Fatalf("the completion keys of %s = %q, want the reviewer's %q beside the tester's", key, keys, want)
	}
	if row := phaseRowOf(t, h, key, claim.RoleReviewer); row == nil || row.HandoffRecord != written || row.HandoffCommit != headSHA || row.CompletedAt.IsZero() {
		t.Fatalf("the reviewer's row = %+v, want its completion naming %s at %s", row, written, headSHA)
	}
	if at := readIssue(t, h, key); at == nil || at.Phase != phase.Accepting {
		t.Fatalf("%s after the reviewer's completion = %+v, want accepting: the tester passed and the reviewer approved %s", key, at, headSHA)
	}
}
