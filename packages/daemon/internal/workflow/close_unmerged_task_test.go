package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	closeTaskIssue = "LEGION-208"
	closeTaskRepo  = "sjawhar/legion"
	closeTaskHead  = "head-t"
	closeTaskGen   = 1
)

// Walk the merging task to its real merge. Task t passed at head-t, but u's
// only pass of t is at old-t. The production check of #42 cannot settle #44.
func TestVerifyingClosePreservesOpenTaskPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		pull record.PullRequestState
		want phase.Phase
	}{
		{name: "open at the untested head", pull: record.PullRequestOpen, want: phase.Verifying},
		{name: "merged by its own pull request", pull: record.PullRequestMerged, want: phase.Done},
		{name: "no pull request of its own", want: phase.Done},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := staleTesterCloseRig(t, tc.pull)
			passCloseTaskCheck(t, r)
			issue := issueRecord(t, r.pool, closeTaskIssue)
			task := tasksOf(t, r.pool, r.engine, closeTaskIssue)["t"]
			wantTask := record.TaskDone
			if tc.want == phase.Verifying {
				wantTask = record.TaskPassed
				pr := storedPullRequest(t, r.pool, closeTaskRepo, 44)
				if pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != closeTaskHead {
					t.Fatalf("pull request #44 after the check = %+v, want open at %s", pr, closeTaskHead)
				}
				for _, close := range pullRequestCloses(t, r.pool) {
					if close.Comment == "Merged in #42." && len(close.SiblingHeads) == 0 {
						t.Errorf("merging #42 queued a blind close: %+v", close)
					}
				}
			}
			if issue.Phase != tc.want || task.State != wantTask || task.Place != stepPlace(1) {
				t.Errorf("after the production check pass: issue %s, task t %s at %+v; want issue %s, t %s at step 1", issue.Phase, task.State, task.Place, tc.want, wantTask)
			}
		})
	}
}

func TestLingeringVerifyingClosePreservesOpenTaskPullRequest(t *testing.T) {
	t.Parallel()
	r := staleTesterCloseRig(t, record.PullRequestOpen)
	parent := "LEGION-300"
	until := r.clock.now.Add(time.Hour)
	seedAt(t, r.pool, record.Issue{Key: parent, Tree: parent, Repo: closeTaskRepo, GitHubRepo: closeTaskRepo, DefaultBranch: "main",
		Project: "LEGION", Title: parent, Status: "done", Rank: "U", Generation: 1, LingerUntil: &until}, phase.Done)
	issue := issueRecord(t, r.pool, closeTaskIssue)
	issue.Tree, issue.Parent = parent, &parent
	seedIssue(t, r.pool, *issue)
	lingering(t, r.pool, parent)

	passCloseTaskCheck(t, r)
	issueStandsIn(t, r.pool, closeTaskIssue, phase.Verifying)
	if task := tasksOf(t, r.pool, r.engine, closeTaskIssue)["t"]; task.State != record.TaskPassed || task.Place != stepPlace(1) {
		t.Fatalf("lingering member's task t after the check = %s at %+v, want passed at step 1", task.State, task.Place)
	}
}

// A plan text edit does not account for the head in the open pull request.
// Repeat the checks read on the edited plan and then close the pull request.
func TestAnExplicitTaskPullRequestCloseRejudgesTheWait(t *testing.T) {
	t.Parallel()
	r := staleTesterCloseRig(t, record.PullRequestOpen)
	passCloseTaskCheck(t, r)
	issueStandsIn(t, r.pool, closeTaskIssue, phase.Verifying)
	assertCloseTaskNotice(t, r)

	var edit intake.PlanGiven
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		p, err := store.Plan(ctx, tx, closeTaskIssue, closeTaskGen)
		if err != nil {
			return err
		}
		next := heldPlan(p, intake.HeldPlan{})
		held := intake.HeldPlanOf(next)
		next.Version++
		for i := range next.Tasks {
			if next.Tasks[i].ID == "t" {
				next.Tasks[i].Text = "Keep the work of t."
			}
		}
		edit = intake.PlanGiven{Issue: closeTaskIssue, Generation: closeTaskGen, GivenBy: p.Version.GivenBy,
			Plan: next, Held: held}
		return nil
	})
	mustTake(t, "the architect registers a text-only plan version", r.apply("plan-edit", edit))
	issueStandsIn(t, r.pool, closeTaskIssue, phase.Verifying)
	readCloseTaskChecks(t, r, "after the plan edit", 3*time.Second, record.CheckReadAnswer{})
	issueStandsIn(t, r.pool, closeTaskIssue, phase.Verifying)
	assertCloseTaskNotice(t, r)

	mustTake(t, "the architect closes #44", r.apply("closed-44", intake.PullRequestClosed{Repo: closeTaskRepo, Number: 44,
		HeadSHA: closeTaskHead, UpdatedAt: r.clock.now.Add(time.Minute)}))
	issueStandsIn(t, r.pool, closeTaskIssue, phase.Done)
	assertCloseTaskNotice(t, r)
}

func TestARecordedTaskPullRequestMergeRejudgesTheWait(t *testing.T) {
	t.Parallel()
	r := staleTesterCloseRig(t, record.PullRequestOpen)
	passCloseTaskCheck(t, r)
	issueStandsIn(t, r.pool, closeTaskIssue, phase.Verifying)

	r.at(time.Minute)
	mustTake(t, "the merge of #44", r.apply("merged-44", intake.PullRequestMerged{Repo: closeTaskRepo, Number: 44,
		HeadSHA: closeTaskHead, Base: "main", MergeSHA: "merge-44", MergedAt: r.clock.now}))
	readCloseTaskChecks(t, r, "read after #44 merged", time.Second, record.CheckReadAnswer{})
	if issueRecord(t, r.pool, closeTaskIssue).Phase != phase.Done {
		// If #44 is the latest merge now, the engine opens its own production check.
		check := productionCheck(t, r.pool, closeTaskIssue)
		if check == nil || check.Number != 44 || !check.Open() {
			t.Fatal("the merged head still holds the close and no new production check is open")
		}
		mustTake(t, "the production check of #44 passes", r.apply("pass-44", intake.CheckReport{Issue: closeTaskIssue,
			Look: 1, OpenedAt: check.OpenedAt, Verdict: "pass", Summary: "the task works in production"}))
		readCloseTaskChecks(t, r, "read after the second pass", 2*time.Second, record.CheckReadAnswer{})
	}
	issueStandsIn(t, r.pool, closeTaskIssue, phase.Done)
}

func TestAVerifyingCloseTakesOnlyProofOfTheCurrentTaskHead(t *testing.T) {
	t.Parallel()
	r := staleTesterCloseRig(t, "")
	// This pull request appeared after #42 merged, so its head can be proved
	// independently of the sibling-cleanup row queued at that merge.
	seedPR(t, r.pool, record.PullRequest{State: record.PullRequestOpen, Issue: closeTaskIssue, Repo: closeTaskRepo, Number: 44,
		Branch: claim.IssueBranch(closeTaskIssue) + ".t", Base: "main", HeadSHA: closeTaskHead, Failing: []string{}})
	passCloseTaskCheck(t, r)
	issueStandsIn(t, r.pool, closeTaskIssue, phase.Verifying)
	proof := record.CloseTaskHead{Task: "t", Repo: closeTaskRepo, Number: 44, Head: "old-t", DefaultBranch: "main"}
	readCloseTaskChecks(t, r, "stale head", 3*time.Second, record.CheckReadAnswer{TaskHeadProofs: provedOnUnmovedMain(proof)})
	issueStandsIn(t, r.pool, closeTaskIssue, phase.Verifying)
	assertCloseTaskNotice(t, r)
	proof.Head = closeTaskHead
	readCloseTaskChecks(t, r, "current head", 4*time.Second, record.CheckReadAnswer{TaskHeadProofs: provedOnUnmovedMain(proof)})
	issueStandsIn(t, r.pool, closeTaskIssue, phase.Done)
}

// provedOnUnmovedMain is a read's proof of head against a main no processed push has moved.
func provedOnUnmovedMain(head record.CloseTaskHead) []record.CloseTaskHeadProof {
	return []record.CloseTaskHeadProof{{Head: head, Ref: record.CloseDefaultRef{Repo: head.Repo, Branch: head.DefaultBranch, Tip: "main-tip"}}}
}

func assertCloseTaskNotice(t *testing.T, r *retroRig) {
	t.Helper()
	notices := noticesOfKind(t, r.pool, closeTaskIssue, "close-unmerged-task-head")
	if len(notices) != 1 {
		t.Fatalf("close notices = %+v, want exactly one for #44 at %s", notices, closeTaskHead)
	}
	n := notices[0]
	if n.Role != claim.RoleArchitect || !strings.Contains(n.Reason, "#44") || !strings.Contains(n.Reason, closeTaskHead) ||
		!strings.Contains(n.Reason, "plan") || !strings.Contains(n.Reason, "close") {
		t.Fatalf("notice = %+v, want the architect told the pull request, head and ways to settle it", n)
	}
}

func staleTesterCloseRig(t *testing.T, pull record.PullRequestState) *retroRig {
	t.Helper()
	const key, gen, repo, head = closeTaskIssue, closeTaskGen, closeTaskRepo, closeTaskHead
	r := newRetroRig(t)
	r.root(t, phase.Admitted)
	r.runTo(t, key, phase.Merging)
	branch := claim.IssueBranch(key) + ".t"
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		p, err := store.Plan(ctx, tx, key, gen)
		if err != nil {
			return err
		}
		merging, _ := p.MergingTask()
		m, _ := p.TaskOf(merging)
		m.PlanVersion, m.Needs = 2, []string{"u"}
		v := p.Version
		v.Version, v.ArtifactID, v.Source = 2, planArtifact, record.PlanSourceOwner
		v.GivenBy = claim.Token(treeRoleToken(t, key, claim.RoleArchitect))
		rows := []record.PlanTask{m,
			{Issue: key, Generation: gen, Task: "t", PlanVersion: 2, BlockText: "Implement t.", State: record.TaskPassed, Place: stepPlace(1)},
			{Issue: key, Generation: gen, Task: "u", PlanVersion: 2, BlockText: "Test t.", Needs: []string{"t"}, State: record.TaskDone, Place: stepPlace(1)},
		}
		steps := append(p.Steps[merging],
			record.PlanStep{Issue: key, Generation: gen, Task: "t", Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "impl-t"},
			record.PlanStep{Issue: key, Generation: gen, Task: "u", Position: 1, Role: "tester", Type: plan.BuiltinRoles()["tester"].Type, Agent: "test-u"})
		if err := store.PutPlan(ctx, tx, v, rows, steps); err != nil {
			return err
		}
		if err := store.SetPassedHead(ctx, tx, key, gen, "t", head); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, key, gen, "t", head, nil); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, key, gen, "u", "head-u", map[string]string{"t": head}); err != nil {
			return err
		}
		if err := store.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: gen, Task: "t", Attester: "u",
			Position: 1, Entry: 1, SourceHead: head, ReadHead: "head-u", Verdict: "pass"}); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `update run_retros set task_attestations = true where issue = $1 and generation = $2`, key, gen)
		return err
	})
	seedTaskBranch(t, r.pool, key, "t", branch)
	if pull != "" {
		pr := record.PullRequest{State: pull, Issue: key, Repo: repo, Number: 44, Branch: branch, Base: "main", HeadSHA: head, Failing: []string{}}
		if pull == record.PullRequestMerged {
			pr.MergeSHA, pr.MergedAt = "merge-44", retroOpened.Add(-time.Minute)
		}
		seedPR(t, r.pool, pr)
	}
	seedRunAt(t, r.pool, key, gen, record.StepPlace{Task: "t", Kind: record.PlaceStep, Place: 1},
		agentClaim(t, key, "impl-t"), record.RunEntry{Entry: 1, Task: "Implement t."}, stepClock, false)
	assertAttestationRun(t, r.pool, key, gen)
	mustTake(t, "the merge of #42", r.apply("merged-42", intake.PullRequestMerged{Repo: repo, Number: 42, MergeSHA: "merge-42", HeadSHA: headOne, MergedAt: retroOpened}))
	mustTake(t, "the retro of #42", r.report(t, key, gen))
	issueStandsIn(t, r.pool, key, phase.Verifying)

	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		if err := store.SetJoinedHeads(ctx, tx, key, gen, "u", "head-u", map[string]string{"t": "old-t"}); err != nil {
			return err
		}
		return store.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: gen, Task: "t", Attester: "u",
			Position: 1, Entry: 1, SourceHead: "old-t", ReadHead: "head-u", Verdict: "pass"})
	})
	seedRecord(t, r.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		p, err := store.Plan(ctx, tx, key, gen)
		if err != nil {
			return err
		}
		row, found := p.TaskOf("t")
		if !found {
			t.Fatal("the fixture has no task t")
		}
		own, err := store.PullRequestRowOfTask(ctx, tx, row.ID)
		if err != nil {
			return err
		}
		if pull == "" && own != nil || pull != "" && (own == nil || own.State != pull || own.Number != 44 || own.HeadSHA != head) {
			t.Fatalf("the selected own pull request of t = %+v, want #44 at %s in state %q (none for empty state)", own, head, pull)
		}
		return nil
	})
	if pull == record.PullRequestOpen {
		proveTaskHead(t, r.pool, r.engine, key, "t")
		seed := tasksOf(t, r.pool, r.engine, key)
		if seed["t"].State != record.TaskPassed || seed["t"].PassedHead != head || seed["t"].JoinedInputs[record.HeadReadKey("t")] != head ||
			seed["u"].State != record.TaskDone || seed["u"].JoinedInputs["t"] != "old-t" {
			t.Fatalf("fixture before close: t=%+v u=%+v", seed["t"], seed["u"])
		}
	}
	return r
}

func readCloseTaskChecks(t *testing.T, r *retroRig, id string, after time.Duration, answer record.CheckReadAnswer) {
	t.Helper()
	answer.Results = dispatch.IssueResults{Issue: closeTaskIssue}
	mustTake(t, id, r.apply(id, intake.CloseChecksRead{Issue: closeTaskIssue, Generation: closeTaskGen, ReadAt: r.clock.now.Add(after), Answer: &answer}))
}

func passCloseTaskCheck(t *testing.T, r *retroRig) {
	t.Helper()
	readCloseTaskChecks(t, r, "read checks", time.Second, record.CheckReadAnswer{})
	check := productionCheck(t, r.pool, closeTaskIssue)
	if check == nil || !check.Open() || check.Number != 42 {
		t.Fatal("the checks read did not open the production check of #42")
	}
	mustTake(t, "the production check's pass", r.apply("pass", intake.CheckReport{Issue: closeTaskIssue, Look: 1,
		OpenedAt: check.OpenedAt, Verdict: "pass", Summary: "the change works in production"}))
	readCloseTaskChecks(t, r, "read after the pass", 2*time.Second, record.CheckReadAnswer{})
}
