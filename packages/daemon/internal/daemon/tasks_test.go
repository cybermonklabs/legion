// Whole-daemon tests of an example plan and its tester-only variant: tasks a and b
// `implementer:cd reviewer:r`, and e, which needs d, runs `implementer tester`.
// E's implementer prepares the branch and opens its pull request without changing the tree.
// Each test boots the daemon under the Kubernetes runtime's fake with a real git repository
// behind the fake GitHub, then walks the plan to its merge (tasksRig, tasks_rig_test.go).
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// D begins its work with A's and C's final commits as ancestors. E's implementer starts after D
// passes its own steps, and prepares a head that contains every input's final commit.
func TestTheExamplePlanRunsItsTasksAtOneTime(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveExamplePlan()
	r.openGate(phase.Implementing)
	r.afterStep = func(_ *stepClaimant, step taskStep) {
		if step.task != "c" || step.phase != string(phase.Implementing) || step.place != 1 {
			return
		}
		started := r.stepOf("c", phase.Implementing, 1)
		if b := started.tasks["b"]; !b.state.StepsPassed() {
			t.Fatalf("c started before b passed its own steps: b stood %q. The tasks then: %v", b.state, started.tasks)
		}
	}
	r.walkFromGate()

	if r.together["a"] != record.TaskRunning || r.together["b"] != record.TaskRunning {
		t.Fatalf("once the first steps of a and b were both taken, the tasks stood %v: want a and b both running, neither done", r.together)
	}
	a, b := r.told["a"], r.told["b"]
	if a.dir == "" || b.dir == "" || a.dir == b.dir {
		t.Fatalf("the working copies of a and b are %+v and %+v: want two directories", a, b)
	}
	r.startedAfter("c", "b")
	r.startedAfter("d", "a", "c")
	r.startsFrom("d", "a", "c")
	r.startedAfter("e", "d")
	r.startsFrom("e", "a", "b", "c", "d")
	r.inOnePod()
}

// legion/<KEY>.b. D joins a and c before committing, and e starts with the last commit of
// each other task. Each launch is in the issue's one pod. E's implementer opens its pull request
// before its tester runs.
// Its controls: leaving c's input out of d's task leaves its work without c's last commit
// (startsFrom fails); and `legion working-copy` naming no branch
func TestEachTaskOfTheExamplePlanWorksInItsOwnCopyFromItsJoin(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.walk()

	for _, task := range []string{"a", "b", "c", "d"} {
		r.committedInItsCopy(task)
	}
	if r.together["a"] != record.TaskRunning || r.together["b"] != record.TaskRunning {
		t.Fatalf("once the first steps of a and b were both taken, the tasks stood %v: want a and b running at one time", r.together)
	}
	if a, want := r.told["a"], r.copyFor(claim.IssueBranch(r.key)); a != want {
		t.Fatalf("task a was told the working copy %+v, want the issue's own, %+v", a, want)
	}
	if b, want := r.told["b"], r.copyFor(claim.TaskBranch(r.key, "b")); b != want {
		t.Fatalf("task b was told the working copy %+v, want its own, %+v", b, want)
	}
	for _, test := range []struct{ task, input string }{{"c", "b"}, {"d", "a"}} {
		branch := claim.TaskBranch(r.key, test.task)
		if made, ok := r.copyOf(branch); !ok || r.lasts[test.input] == "" || made.start != r.lasts[test.input] {
			t.Fatalf("the first working copy of %s started at %s, want task %s's passed head %s", test.task, made.start, test.input, r.lasts[test.input])
		}
	}
	r.startsFrom("d", "a", "c")
	r.startsFrom("e", "a", "b", "c", "d")
	r.inOnePod()
	r.readsTheJoinedTree(map[string]string{"x.txt": tasksMainLine})
	r.examplePreparation()
}

// The first step of d is given the exact input revisions of a and c. Both changed the same
// line of x.txt, so the agent's merge on d's branch conflicts. The agent resolves it before
// writing its own work; e's implementer opens a pull request for that tree, which e's tester reads.
func TestAJoinThatConflictsIsRepairedByTheFirstStep(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, true)
	r.walk()

	branch := claim.TaskBranch(r.key, "d")
	if r.conflictedInput != "c" {
		t.Fatalf("d's agent hit a conflict merging %q, want c", r.conflictedInput)
	}
	for _, task := range []string{"a", "c"} {
		if !r.ancestor(r.lasts[task], r.joinRepaired) {
			t.Fatalf("the repair on %s at %s lacks task %s's last commit %s", branch, r.joinRepaired, task, r.lasts[task])
		}
	}
	joined := r.fileAt(r.joinRepaired, "x.txt")
	for _, line := range []string{"the line task a wrote\n", "the line task c wrote\n"} {
		if !strings.Contains(joined, line) {
			t.Fatalf("x.txt in the repair on %s holds %q, want the lines of a and c", branch, joined)
		}
	}
	for _, marker := range []string{"<<<<<<<", "=======", ">>>>>>>"} {
		if strings.Contains(joined, marker) {
			t.Fatalf("x.txt in the repair on %s holds the conflict marker %q: %q", branch, marker, joined)
		}
	}
	if !r.ancestor(r.joinRepaired, r.lasts["d"]) {
		t.Fatalf("the own work of d, %s, does not start from the repaired join %s", r.lasts["d"], r.joinRepaired)
	}
	r.startsFrom("d", "a", "c")
	r.readsTheJoinedTree(map[string]string{"x.txt": "the line task a wrote\nthe line task c wrote\n"})
	r.examplePreparation()
	r.inOnePod()
}

// A registered plan's merging task e has no implementation step, so its tester prepares e's branch
// from d's passed head, pushes it and opens its pull request with its own claim. The daemon restarts
// during e's tester step. After the tester passes, the daemon starts the merger and gives e's retro beside
// it (workflow's giveRetroBesideMerge). The issue's architect completes the retro with a rating
// of the plan, the daemon takes that completion (retroOf holds it to 200), and the issue reaches
// done after the merge. The daemon promises no order between
func TestTheOwnerDoesTheRetroOfATaskWithNoImplementationStep(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	testerOnly := examplePlan
	testerOnly.steps = maps.Clone(examplePlan.steps)
	testerOnly.steps["e"] = "tester"
	testerOnly.text = nil
	r.giveTasksPlan(testerOnly)
	r.openGate(phase.Implementing)
	r.walkOn(func() bool { return r.took("d", phase.Reviewing) == 1 })
	tester, test := r.nextStep("the tester of task e")
	if test.task != "e" || test.phase != string(phase.Testing) || test.place != 1 || tester.role != claim.RoleTester {
		t.Fatalf("the first step of e went to %s: %+v; want step 1 of its tester", tester.token, test)
	}
	if want := "`legion working-copy --branch " + test.branch + " --from " + r.lasts["d"] + "`"; !strings.Contains(test.text, want) {
		t.Fatalf("the tester's start of e is %q, want it to hold %s", test.text, want)
	}
	r.prepareTaskBranch(tester, test)
	r.restartAttestation()
	if task := r.taskRows()["e"]; task.state != record.TaskRunning || !task.open {
		t.Fatalf("after the restart, task e stands %+v; want its already-running tester step", task)
	}
	r.workStep(tester, test)
	owner, retro := r.stepWhere("the retro of task e", func(s taskStep) bool {
		return s.task == "e" && s.phase == string(phase.Retro)
	})
	if architect := r.token(claim.RoleArchitect); owner.token != architect {
		t.Fatalf("the retro of task e was given to %s, want the issue's own architect %s", owner.token, architect)
	}
	owner.mu.Lock()
	secret := owner.secret
	owner.mu.Unlock()
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/owed", api.OwedRequest{ClaimToken: owner.token, SessionID: owner.session, Secret: secret}, false)
	if status != http.StatusOK {
		t.Fatalf("the owner's ask of what %s owes at the retro of e = %d %s, want 200", owner.token, status, body)
	}
	var owed api.OwedResponse
	if err := json.Unmarshal(body, &owed); err != nil {
		t.Fatalf("decode the owed answer %s: %v", body, err)
	}
	if !owed.Owes || owed.Architect != "" {
		t.Fatalf("the owner %s is told %+v at the retro of e, want it to owe work with no architect named", owner.token, owed)
	}
	r.workStep(owner, retro)
	r.walkOn(nil)

	if owner := r.token(claim.RoleArchitect); r.retroBy != owner {
		t.Fatalf("the retro of task e went to %q, want the issue's own architect %s", r.retroBy, owner)
	}
}

func TestAReviewingTaskWithoutImplementationPreparesBeforeReview(t *testing.T) {
	t.Parallel()
	for _, first := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		t.Run(string(first), func(t *testing.T) {
			t.Parallel()
			r := newTasksRig(t, false)
			steps := "reviewer:r auditor"
			if first == claim.RoleTester {
				steps = "tester reviewer"
			}
			given := tasksPlan{
				order: []string{"a", "c", "join"},
				needs: map[string][]string{"join": {"a", "c"}},
				steps: map[string]string{"a": "implementer reviewer:r", "c": "implementer reviewer", "join": steps},
			}
			const auditor = ":::plan_role{#auditor type=\"review\"}\nReview the joined work and report pass or fail.\n:::\n\n"
			r.registeredRunning(r.document("plan.md", auditor+r.planText(given)), 1)
			r.openGate(phase.Implementing)
			r.walkOn(func() bool { return r.took("a", phase.Reviewing) == 1 && r.took("c", phase.Reviewing) == 1 })
			preparer, step := r.nextStep("the first step of the joining task")
			if step.task != "join" || step.place != 1 || preparer.role != first {
				t.Fatalf("the joining task's first step went to %s: %+v; want %s", preparer.token, step, first)
			}
			wantLaunches := 1
			if first == claim.RoleReviewer {
				wantLaunches = 2
				earlier := r.stepOf("a", phase.Reviewing, 1)
				if earlier.token != preparer.token || earlier.session != preparer.session {
					t.Fatalf("joining task started in %s/%s, want the reviewer of the first input in %s/%s",
						preparer.token, preparer.session, earlier.token, earlier.session)
				}
				if strings.Contains(step.text, reviewround.LaunchHeadLabel) {
					t.Fatal("the branch preparation brief names the preceding task's recorded review head")
				}
			}
			if got := launchesOfToken(r.rt, preparer.token); got != wantLaunches {
				t.Fatalf("the claim %s had %d launches by the start of the join, want %d", preparer.token, got, wantLaunches)
			}
			launch := lastLaunch(t, r.rt, preparer.token)
			if !launch.PhaseCommits.Commits || launch.ReviewHead != "" || r.openPullOf(step.branch) != 0 {
				t.Fatalf("the first step must launch able to commit before its PR exists: commits=%t, review head=%q, PR=%d",
					launch.PhaseCommits.Commits, launch.ReviewHead, r.openPullOf(step.branch))
			}
			if launch.PrepareBranch != step.branch {
				t.Errorf("launch prepares %q, want %q", launch.PrepareBranch, step.branch)
			}
			r.prepareTaskBranch(preparer, step)
			joined := r.repo.Head(t, step.branch)
			for _, input := range []string{"a", "c"} {
				if !r.ancestor(r.lasts[input], joined) {
					t.Fatalf("joining branch %s at %s lacks %s at %s", step.branch, joined, input, r.lasts[input])
				}
			}
			if first == claim.RoleReviewer {
				r.completeReview(preparer, step, joined)
				auditor, review := r.nextStep("the independent review of the joined branch")
				if auditor.token == preparer.token || auditor.role != "auditor" || review.task != "join" || review.place != 2 ||
					review.branch != step.branch {
					t.Fatalf("after preparation got %+v from %s, want the independent auditor of the same branch", review, auditor.token)
				}
				if status, body := r.complete(auditor, api.HandoffCompleteRequest{Summary: "Reviewed the joined inputs.", Commit: joined, Verdict: "pass"}); status != http.StatusOK {
					t.Fatalf("complete the independent review: %d %s", status, body)
				}
				auditor.endTurn()
				return
			}
			reviewer, review := preparer, step
			if first == claim.RoleTester {
				r.workStep(preparer, step)
				reviewer, review = r.nextStep("the review of the joined branch")
				if review.task != "join" || review.branch != step.branch || reviewer.role != claim.RoleReviewer {
					t.Fatalf("the next step went to %s: %+v; want review of %s", reviewer.token, review, step.branch)
				}
			}
			if !r.taskRows()[step.task].open {
				t.Fatal("the opened event did not bind the pull request to the joining task")
			}
			answer := r.d.submitReview(api.ReviewSubmitRequest{GrantID: reviewer.grant(), Event: record.ReviewApprove, Head: joined, Body: "The joined inputs are present."})
			if answer.Head != joined {
				t.Fatalf("the review recorded head %s, want the join at %s", answer.Head, joined)
			}
			testwait.Eventually(t, "the join's attestation read to settle after approval", func() bool {
				task, found := r.taskRows()[review.task]
				return found && task.wait == record.StepWaitNone
			})
			r.completeReview(reviewer, review, joined)
		})
	}
}

func TestAMigratedLaterReviewerPreparesItsBranchOrReadsItsBoundPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		bound bool
	}{
		{name: "no pull request was recorded"},
		{name: "the pull request was already bound", bound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, input, attempt := seedMigratedReviewerJoin(t, tc.bound)
			reviewer := r.token(claim.RoleReviewer)
			branch := claim.TaskBranch(r.key, stepplan.TaskSlug("join"))
			boundNumber := r.openPullOf(branch)
			if (boundNumber != 0) != tc.bound {
				t.Fatalf("the seeded branch %s has pull request number %d, want bound=%t", branch, boundNumber, tc.bound)
			}
			r.boot()
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the migrated reviewer's step-2 run to open", func() bool {
				row := r.taskRows()["join"]
				return row.position == 2 && row.open
			})
			wantPull, wantGrant := record.PullRequestSnapshot{Known: true}, branch
			if tc.bound {
				wantPull.Repo, wantPull.Number = liveRepo, boundNumber
				wantGrant = ""
			}
			var savedRun record.Run
			if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				run, found, err := r.records.RunOfClaim(ctx, tx, r.key, 1, reviewer)
				if err != nil {
					return err
				}
				if !found || run.Mark != record.RunOpen || run.Ref.Task().String() != "join" || run.Ref.Position() != 2 {
					t.Fatalf("the saved reviewer's run = %+v (found %t), want the open join at step 2", run, found)
				}
				stored, err := r.records.Plan(ctx, tx, r.key, 1)
				if err != nil {
					return err
				}
				if grants, err := preparationOfRun(ctx, tx, r.records, stored, run); err != nil || grants != wantGrant {
					t.Errorf("the saved reviewer's preparation authorization = %q, %v; want %q", grants, err, wantGrant)
				}
				if run.Entry.GivenPull != wantPull {
					t.Fatalf("the saved reviewer's recorded pull selection = %+v, want %+v", run.Entry.GivenPull, wantPull)
				}
				savedRun = run
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var launch runtime.SpawnSpec
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the migrated step-2 reviewer to launch", func() bool {
				for _, call := range r.rt.Calls() {
					if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == reviewer {
						launch = call.Spec
						return true
					}
				}
				return false
			})
			if tc.bound {
				if launch.PrepareBranch != "" || launch.PhaseCommits.Commits || launch.ReviewHead != input {
					t.Fatalf("the reviewer with a bound pull request launches preparing %q, commits=%t, head=%q; want review of %s",
						launch.PrepareBranch, launch.PhaseCommits.Commits, launch.ReviewHead, input)
				}
			} else if launch.PrepareBranch != branch || !launch.PhaseCommits.Commits || launch.ReviewHead != "" {
				t.Fatalf("the unbound reviewer launches preparing %q, commits=%t, review head=%q; want preparation of %s",
					launch.PrepareBranch, launch.PhaseCommits.Commits, launch.ReviewHead, branch)
			}

			c, step := r.stepWhere("the migrated reviewer's saved start", func(step taskStep) bool {
				return step.task == "join"
			}, func(c *stepClaimant, step taskStep) {
				if !tc.bound {
					r.reportChangedRetainedInput(c, step, input)
				}
			})
			if c.token != reviewer || step.place != 2 || step.phase != string(phase.Reviewing) || step.branch != branch ||
				!strings.Contains(step.text, "Keep the saved review instructions.") {
				t.Fatalf("the saved review went to %s: %+v; want the reviewer at step 2 on %s with its saved instructions", c.token, step, branch)
			}
			var generation, position, keptAttempt, plannerStarts int
			var forkHead, roles string
			if err := r.st.Pool().QueryRow(t.Context(), `select generation, position, join_attempt, coalesce(joined_inputs->>'a', ''),
				(select count(*) from step_starts s where s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.role = 'planner'),
				(select string_agg(s.role, ' ' order by s.position) from plan_steps s where s.issue = t.issue and s.generation = t.generation and s.task = t.task)
				from plan_tasks t where issue = $1 and task = 'join'`, r.key).Scan(&generation, &position, &keptAttempt, &forkHead, &plannerStarts, &roles); err != nil {
				t.Fatal(err)
			}
			if generation != 1 || position != 2 || keptAttempt != attempt || forkHead != input || plannerStarts != 1 || roles != "planner reviewer" ||
				launchesOfToken(r.rt, r.token(claim.RolePlanner)) != 0 || launchesOfToken(r.rt, reviewer) != 1 {
				t.Fatalf("migration changed the saved review: generation %d, position %d, attempt %d, input %q, planner starts %d, steps %q",
					generation, position, keptAttempt, forkHead, plannerStarts, roles)
			}
			if !tc.bound {
				if offered, from, ok := workingCopyStart(step.text); !ok || offered != branch || from == "" {
					t.Errorf("the migrated reviewer's brief offers no working-copy preparation for %s: %q", branch, step.text)
				}
				number := r.prepareTaskBranch(c, step)
				head := r.repo.Head(t, branch)
				if !r.ancestor(input, head) {
					t.Fatalf("prepared branch %s at %s lacks its saved input %s", branch, head, input)
				}
				if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					pull, err := r.records.PullRequestRowOfTask(ctx, tx, savedRun.Ref.Task())
					if err != nil {
						return err
					}
					if pull == nil || pull.Repo != liveRepo || pull.Number != number || pull.Branch != branch || pull.HeadSHA != head || pull.State != record.PullRequestOpen {
						t.Fatalf("the saved task's bound pull request = %+v, want open %s#%d on %s at %s", pull, liveRepo, number, branch, head)
					}
					run, found, err := r.records.RunOfClaim(ctx, tx, r.key, 1, reviewer)
					if err == nil && (!found || run.Ref != savedRun.Ref || run.Entry.Entry != savedRun.Entry.Entry || run.Mark != record.RunOpen) {
						t.Fatalf("binding the pull request left run %+v (found %t), want the same open step-2 run %+v", run, found, savedRun)
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
				c.endTurn()
				return
			}
			if strings.Contains(step.text, "`legion working-copy --branch ") || strings.Contains(step.text, "`gh pr create") {
				t.Fatalf("the carrier offered to prepare a branch with a bound pull request: %q", step.text)
			}

			head := r.repo.Head(t, branch)
			if !r.ancestor(input, head) {
				t.Fatalf("the review head %s does not contain its pinned input %s", head, input)
			}
			answer := r.d.submitReview(api.ReviewSubmitRequest{GrantID: c.grant(), Event: record.ReviewApprove, Head: head, Body: "The saved input is present."})
			if answer.Head != head {
				t.Fatalf("the review records head %s, want %s", answer.Head, head)
			}
			testwait.Eventually(t, "the carried review's attestation to settle", func() bool {
				row, found := r.taskRows()["join"]
				return found && row.wait == record.StepWaitNone
			})
			r.completeReview(c, step, head)
			if pulls := r.repo.PullRequests(); len(pulls) != 1 || pulls[0].Number != boundNumber || pulls[0].Head != branch {
				t.Fatalf("GitHub holds %+v, want only the original pull request %d on %s", pulls, boundNumber, branch)
			}
		})
	}
}

func TestAnOpenV34ReviewerResumesAtItsSavedStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		bound bool
	}{
		{name: "unbound"},
		{name: "bound", bound: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, input, _ := seedV34LaterReviewer(t, tc.bound, true)
			ctx, pool := t.Context(), r.st.Pool()
			reviewer := r.token(claim.RoleReviewer)
			branch := claim.TaskBranch(r.key, stepplan.TaskSlug("join"))
			number := r.openPullOf(branch)
			if (number != 0) != tc.bound {
				t.Fatalf("the release fixture has pull request number %d on %s, want bound=%t", number, branch, tc.bound)
			}

			readStartedAt := func(mark record.StepRun, end string) time.Time {
				t.Helper()
				var started time.Time
				var starts int
				var steps string
				if err := pool.QueryRow(ctx, `select s.started_at,
					(select count(*) from step_starts p where p.issue = s.issue and p.task = s.task and (s.run = 'open' or p.kind = 'step')),
					(select string_agg(role, ' ' order by position) from plan_steps where issue = s.issue and generation = s.generation and task = s.task)
					from step_starts s join plan_tasks t using (issue, generation, task)
					where s.issue = $1 and s.generation = 1 and s.task = 'join' and s.kind = 'step' and s.place = 2
					and s.starts = 1 and s.entry = 1 and s.claim = $2 and s.role = 'reviewer'
					and s.branch = $5 and s.run = $6 and s.end_commit = $7
					and not s.given_pull_known and s.given_pull_repo = '' and s.given_pull_number = 0
					and coalesce(s.pr_number, 0) = $3 and coalesce(s.pr_repo, '') = case when $3 = 0 then '' else $4::text end
					and (select coalesce(max(p.number), 0) from pull_requests p where p.issue = s.issue and p.branch = s.branch) = $3
					and ($6 = 'ended' or (t.state = 'running' and t.running_kind = 'step' and t.position = 2 and t.step_wait = ''))
					and exists (select 1 from step_starts p where (p.issue, p.generation, p.task) = (s.issue, s.generation, s.task)
						and p.kind = 'step' and p.place = 1 and p.role = 'planner' and p.run = 'ended')`,
					r.key, reviewer, number, liveRepo, branch, mark, end).Scan(&started, &starts, &steps); err != nil {
					runs := textRows(t, pool, `select row(generation, kind, place, starts, claim, entry, started_at, run,
						given_pull_known, given_pull_repo, given_pull_number, pr_repo, pr_number, start_commit, end_commit, start_totals)::text
						from step_starts where issue = $1 and task = 'join' order by generation, kind, place, starts`, r.key)
					t.Fatalf("read the original reviewer run at generation 1, step 2, start 1, entry 1, %s at %q with unknown pull selection and pull request %d: %v; saved starts: %q", mark, end, number, err, runs)
				}
				if started.IsZero() || starts != 2 || steps != "planner reviewer" {
					t.Fatalf("the saved task has start time %v, %d step starts and steps %q; want the ended planner and the original reviewer", started, starts, steps)
				}
				return started
			}
			started := readStartedAt(record.RunOpen, "")
			var lastStart int64
			if err := pool.QueryRow(ctx, `select last_start_row from claims
				where token = $1 and issue = $2 and role = 'reviewer' and state = 'queued' and given_entry = 0`,
				reviewer, r.key).Scan(&lastStart); err != nil || lastStart != 0 {
				t.Fatalf("the original reviewer claim's last start = %d, %v; want a queued claim still owed its first start", lastStart, err)
			}
			r.boot()
			testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the boot to take the saved reviewer's start", func() bool {
				c, found, err := r.st.ReadClaim(ctx, reviewer)
				if err != nil {
					t.Fatal(err)
				}
				return found && c.LastStartRow > 0
			})
			if got := readStartedAt(record.RunOpen, ""); !got.Equal(started) {
				t.Fatalf("after boot the review run started at %v, want the original start at %v", got, started)
			}
			wantGrant := branch
			if tc.bound {
				wantGrant = ""
			}
			if grant, err := branchPreparationOf(r.st)(ctx, r.key, claim.RoleReviewer, reviewer); err != nil || grant != wantGrant {
				t.Fatalf("the original open reviewer's preparation branch = %q, %v; want %q", grant, err, wantGrant)
			}

			c, step := r.stepWhere("the original open reviewer's brief", func(step taskStep) bool { return step.task == "join" },
				func(c *stepClaimant, step taskStep) {
					if !tc.bound {
						r.reportChangedRetainedInput(c, step, input)
					}
				})
			if c.token != reviewer || step.place != 2 || step.phase != string(phase.Reviewing) || step.branch != branch ||
				!strings.Contains(step.text, "Keep the saved review instructions.") {
				t.Fatalf("the saved review went to %s: %+v; want %s at step 2 on %s with its saved instructions", c.token, step, reviewer, branch)
			}
			if got := readStartedAt(record.RunOpen, ""); !got.Equal(started) {
				t.Fatalf("after delivery the review run started at %v, want the original start at %v", got, started)
			}
			if !tc.bound {
				if offered, from, ok := workingCopyStart(step.text); !ok || offered != branch || from != input {
					t.Fatalf("the original open reviewer's brief is missing `legion working-copy --branch %s --from %s`: %q", branch, input, step.text)
				}
				t.Logf("delivered working-copy command: `legion working-copy --branch %s --from %s`", branch, input)
				number = r.prepareTaskBranch(c, step)
				head := r.repo.Head(t, branch)
				if !r.ancestor(input, head) {
					t.Fatalf("prepared branch %s at %s lacks its saved input %s", branch, head, input)
				}
				if got := readStartedAt(record.RunOpen, ""); !got.Equal(started) {
					t.Fatalf("after binding pull request #%d the review run started at %v, want the original start at %v", number, got, started)
				}
				answer := r.d.submitReview(api.ReviewSubmitRequest{GrantID: c.grant(), Event: record.ReviewApprove, Head: head, Body: "The saved input is present."})
				if answer.Head != head {
					t.Fatalf("the review records head %s, want %s", answer.Head, head)
				}
				r.waitPhase(phase.Merging)
				r.completeReview(c, step, head)
				if got := readStartedAt(record.RunEnded, head); !got.Equal(started) {
					t.Fatalf("after handoff the review run started at %v, want the original start at %v", got, started)
				}
				if pulls := r.repo.PullRequests(); len(pulls) != 1 || pulls[0].Number != number || pulls[0].Head != branch {
					t.Fatalf("GitHub holds %+v, want only the reviewer-created pull request %d on %s", pulls, number, branch)
				}
				t.Logf("the original generation 1, step 2, start 1, entry 1 completed on the only pull request %s#%d, on %s at %s", liveRepo, number, branch, head)
				postReview := textRows(t, pool, `select row(kind, starts, role, run)::text from step_starts
					where issue = $1 and generation = 1 and task = 'join' and kind <> 'step' order by kind, starts`, r.key)
				t.Logf("post-review runs: %q", postReview)
				return
			}
			if strings.Contains(step.text, "`legion working-copy --branch ") || strings.Contains(step.text, "`gh pr create") {
				t.Fatalf("the original open reviewer was offered preparation despite its bound pull request: %q", step.text)
			}
			var launches int
			for _, call := range r.rt.Calls() {
				if (call.Method != "Spawn" && call.Method != "Resume") || call.Spec.Claim != reviewer {
					continue
				}
				launches++
				if call.Spec.ReviewHead != input || call.Spec.PrepareBranch != "" {
					t.Fatalf("the bound reviewer launched at %q preparing %q, want review of original pull request #%d at %s",
						call.Spec.ReviewHead, call.Spec.PrepareBranch, number, input)
				}
			}
			if launches != 1 {
				t.Fatalf("the original bound reviewer launched %d times, want one launch", launches)
			}
			if pulls := r.repo.PullRequests(); len(pulls) != 1 || pulls[0].Number != number || pulls[0].Head != branch {
				t.Fatalf("GitHub holds %+v, want only the original pull request %d on %s", pulls, number, branch)
			}
			t.Logf("the reviewer launched on the original %s#%d at %s", liveRepo, number, input)
			c.endTurn()
		})
	}
}

func seedMigratedReviewerJoin(t *testing.T, bound bool, seedInput ...func(*tasksRig, string) string) (*tasksRig, string, int) {
	t.Helper()
	r, input, attempt := seedV34LaterReviewer(t, bound, false, seedInput...)
	ctx, st := t.Context(), r.st
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the database with its saved reviewer: %v", err)
	}
	var legacyWriter bool
	if err := st.Pool().QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = 'task_branch')`, r.key).Scan(&legacyWriter); err != nil {
		t.Fatal(err)
	}
	if row := r.taskRows()["join"]; legacyWriter || row.position != 2 || row.wait != record.StepWaitJoin {
		t.Fatalf("migration left the old writer=%t and join=%+v; want only the saved wait at position 2", legacyWriter, row)
	}
	return r, input, attempt
}

func seedV34LaterReviewer(t *testing.T, bound, openRun bool, seedInput ...func(*tasksRig, string) string) (*tasksRig, string, int) {
	t.Helper()
	ctx := t.Context()
	later := migrationsFrom(t, "20261223125516_pull_request_merge_read_fence.up.sql")[1:]
	st, dsn := storeBefore(t, later...)
	requireV34Store(t, st.Pool())
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.st, proof.cfg.PostgresDSN = st, dsn
	r := newTasksPodRig(t, &proof, false)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 0, config.Project{}, nil)
	const title = "Resume its saved review"
	status := workflow.PhaseStatus(phase.Reviewing)
	created, spec := r.approvedIssue(title)
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": status, "labels": []string{"legion"}}, http.StatusOK, &created)
	r.issues = append(r.issues, walkIssue{key: created.Key, title: title})
	r.on(created.Key)
	r.specs[r.key] = spec
	artifact := r.document("plan.md", r.planText(tasksPlan{
		order: []string{"a", "join"},
		needs: map[string][]string{"join": {"a"}},
		steps: map[string]string{"a": "implementer", "join": "planner reviewer"},
	}))

	inputBranch, joinBranch := claim.IssueBranch(r.key), claim.TaskBranch(r.key, stepplan.TaskSlug("join"))
	var input string
	if len(seedInput) == 0 {
		input = r.repo.Commit(t, inputBranch, map[string]string{"a.txt": "the input to the saved review\n"}, "a passed before the migration")
	} else {
		input = seedInput[0](r, inputBranch)
	}
	if bound || openRun {
		r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joinBranch, input)
	}
	var pull struct{ Number int }
	if bound {
		request := httptest.NewRequest(http.MethodPost, "/repos/"+liveRepo+"/pulls", strings.NewReader(fmt.Sprintf(
			`{"title":%q,"head":%q,"base":"main","body":%q}`, title, joinBranch, "Dispatch: "+r.key)))
		reply := httptest.NewRecorder()
		if !r.repo.Handler(reply, request) || reply.Code != http.StatusCreated {
			t.Fatalf("seed the previously bound pull request: %d %s", reply.Code, reply.Body)
		}
		if err := json.Unmarshal(reply.Body.Bytes(), &pull); err != nil || pull.Number == 0 {
			t.Fatalf("read the previously bound pull request: %v, number %d", err, pull.Number)
		}
	}
	now := time.Now().UTC()
	var attempt int
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := tx.Exec(ctx, query, args...); err != nil {
				t.Fatalf("write the previous release's saved review: %v", err)
			}
		}
		exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			handed_over, dispatch_status, repo, default_branch, github_repo)
			values ($1, $1, $2, $3, 'reviewing', 1, 'in_progress', $4, $5, true, $6, $7, 'main', $7)`,
			r.key, r.cfg.Project, title, created.Rank, created.LastSeq, status, liveRepo)
		exec(`insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`, r.project, r.key)
		exec(`insert into design_gates (issue, artifact_id, latest_version, approved_version, ever_opened, step)
			values ($1, $2, 1, 1, true, 'spec')`, r.key, spec)
		exec(`insert into slots (issue, index, admitted_at) values ($1, 1, $2)`, r.key, now)
		exec(`insert into run_retros (issue, generation, tree, started_at, retro_beside_merge, task_attestations)
			values ($1, 1, $1, $2, true, true)`, r.key, now)
		exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, 1, 1, 'owner', $2, $3, $4)`, r.key, artifact, r.token(claim.RoleArchitect), now)
		exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, merges, state, running_kind, position)
			values ($1, 1, 'a', 1, '', '{}', false, 'passed', 'step', 1),
			       ($1, 1, 'join', 1, '', '{a}', true, 'running', 'step', 2)`, r.key)
		exec(`insert into plan_steps (issue, generation, task, position, role, type, agent)
			values ($1, 1, 'a', 1, 'implementer', 'implementation', 'implementer'),
			       ($1, 1, 'join', 1, 'planner', 'planning', 'planner'),
			       ($1, 1, 'join', 2, 'reviewer', 'review', 'reviewer')`, r.key)
		exec(`update plan_tasks set branch = $2, passed_head = $3, joined_head = $3 where issue = $1 and task = 'a'`, r.key, inputBranch, input)
		exec(`update plan_tasks set branch = $2 where issue = $1 and task = 'join'`, r.key, joinBranch)
		exec(`insert into plan_branches (issue, generation, branch, one_task) values ($1, 1, $2, false), ($1, 1, $3, false)`,
			r.key, inputBranch, joinBranch)
		exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, branch, role)
			values ($1, 1, 'a', 'step', 1, 1, $2, $3, 'ended', 1, $4, 'implementer'),
			       ($1, 1, 'join', 'step', 1, 1, $5, $3, 'ended', 1, $6, 'planner')`,
			r.key, r.token(claim.RoleImplementer), now, inputBranch, r.token(claim.RolePlanner), joinBranch)
		if bound {
			if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: r.key, Generation: 1, Task: "join",
				Repo: liveRepo, Number: pull.Number, Branch: joinBranch, Base: "main", State: record.PullRequestOpen,
				HeadSHA: input, MergeState: record.MergeStateClean, Failing: []string{}}); err != nil {
				return err
			}
		}
		saved := fmt.Sprintf("Working copy: branch %s, directory %s.\nContinue %s. Issue: %s. Phase: reviewing. Task: join. Step 2 of 2: reviewer. Keep the saved review instructions.",
			joinBranch, r.taskDir(joinBranch), title, r.key)
		if openRun {
			reviewer := r.token(claim.RoleReviewer)
			place := record.StepPlace{Task: "join", Kind: record.PlaceStep, Place: 2}
			kept := record.StepRecord{ID: workflow.StepID(r.key, 1, place, 1), Task: "join", Kind: record.PlaceStep,
				Step: 2, Role: "reviewer", Type: "review", Agent: string(reviewer), Generation: 1, StartedAt: &now}
			startHead := ""
			if bound {
				startHead = input
				kept.StartCommit = &startHead
			}
			row, err := json.Marshal(kept)
			if err != nil {
				return err
			}
			exec(`update plan_tasks set join_attempt = 1, joined_head = $2, joined_inputs = jsonb_build_object('a', $2::text)
				where issue = $1 and generation = 1 and task = 'join'`, r.key, input)
			exec(`insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
				values ($1, 'reviewer', $2, '', '', 'join', 2)`, r.key, reviewer)
			exec(`insert into claims (token, project, tree, issue, role, generation, session, session_file, state, tree_epoch,
				launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, $2, $3, $3, 'reviewer', 0, '', '', 'queued', 1, 0, 0, 0, 0)`, reviewer, r.project, r.key)
			exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, entry_task,
				given_task, entry_from, plan_artifact, plan_version, branch, pr_repo, pr_number, role, record, start_commit, start_totals)
				values ($1, 1, 'join', 'step', 2, 1, $2, $3, 'open', 1, $4, $4, 'planning', $5, 1, $6,
				case when $7::integer > 0 then $8::text end, nullif($7, 0), 'reviewer', $9, $10,
				'{"generation":0,"live":false,"fromZero":0}'::jsonb)`,
				r.key, reviewer, now, saved, artifact, joinBranch, pull.Number, liveRepo, row, startHead)
			return nil
		}
		var err error
		attempt, err = recordtest.SeedLegacyJoinWait(ctx, tx, r.key, 1, "join", now)
		if err != nil {
			return err
		}
		begin := record.WaitedStart{StartTask: saved, StepWaitFrom: phase.Reviewing}
		if err := r.records.KeepWaitedStart(ctx, tx, r.key, 1, "join", begin); err != nil {
			return err
		}
		exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('task_branch', $1, jsonb_build_object('generation', 1, 'task', 'join', 'attempt', $2::integer), 0, $3, '')`,
			r.key, attempt, now)
		return nil
	}); err != nil {
		t.Fatalf("seed the previous release's reviewer: %v", err)
	}
	return r, input, attempt
}

func TestACustomImplementationStepRegistersReturnsAndFinishesItsTask(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	const builderRole = "builder"
	const role = ":::plan_role{#builder type=\"implementation\"}\nBuild the task's work, commit and push it.\n:::\n\n"
	plan := tasksPlan{
		order: []string{"a", "b"},
		needs: map[string][]string{"b": {"a"}},
		steps: map[string]string{"a": "implementer reviewer", "b": "builder tester reviewer"},
	}
	artifact := r.document("plan.md", role+r.planText(plan))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register_plan of b with only a custom implementation role = %d %s, want 200", status, body)
	}

	r.openGate(phase.Implementing)
	for _, action := range []phase.Phase{phase.Implementing, phase.Reviewing} {
		c, step := r.stepWhere("a's "+string(action)+" step", func(step taskStep) bool {
			return step.task == "a" && step.phase == string(action)
		})
		r.workStep(c, step)
	}
	build := func(c *stepClaimant, step taskStep, text string) string {
		t.Helper()
		if step.task != "b" || step.place != 1 || step.phase != string(phase.Step) || c.role != builderRole {
			t.Fatalf("b's implementation was given to %s as %s: %+v", c.token, c.role, step)
		}
		if !strings.Contains(step.text, "`legion working-copy --branch "+step.branch) {
			t.Fatalf("b's builder was not given branch preparation: %q", step.text)
		}
		if !strings.Contains(step.text, "`gh pr create --head "+step.branch+"`") {
			t.Fatalf("b's builder was not told to open the pull request: %q", step.text)
		}
		r.inPod(step.dir, "fetch", "--quiet", "origin")
		r.mergeTaskInputs(step)
		if err := os.WriteFile(filepath.Join(r.local(r.key, step.dir), "b.txt"), []byte(text+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r.inPod(step.dir, "add", "b.txt")
		r.inPod(step.dir, "commit", "--quiet", "-m", text)
		head := r.pushTaskBranch(c, step)
		if !r.ancestor(r.lasts["a"], head) {
			t.Fatalf("b's remote head %s lacks a at %s", head, r.lasts["a"])
		}
		if number, opened := r.openTaskPullIfMissing(c, step); opened {
			r.waitProcessed(fmt.Sprintf("%s-pr-%d-opened", r.cfg.Project, number))
		}
		status, body := r.complete(c, api.HandoffCompleteRequest{Summary: text, Verdict: "pass", Commit: head})
		if status != http.StatusOK {
			t.Fatalf("the custom implementation's completion = %d %s, want 200", status, body)
		}
		c.endTurn()
		return head
	}
	builder, first := r.nextStep("b's custom implementation step")
	built := build(builder, first, "The first version of b")
	tester, check := r.nextStep("the check of b's first version")
	if check.task != "b" || check.place != 2 || tester.role != claim.RoleTester {
		t.Fatalf("b's first check went to %s: %+v", tester.token, check)
	}
	req := api.HandoffCompleteRequest{Summary: "b needs its repair.", Verdict: "fail", Commit: built, Report: r.report(tester.session, "test")}
	if status, body := r.complete(tester, req); status != http.StatusOK {
		t.Fatalf("b's failed check = %d %s, want 200", status, body)
	}
	tester.endTurn()

	fixer, returned := r.nextStep("b to return to its custom implementation step")
	if fixer.token != builder.token || fixer.session != builder.session || returned.place != 1 || returned.branch != first.branch {
		t.Fatalf("b returned to %s/%s at %+v, want %s/%s at step 1 on %s",
			fixer.token, fixer.session, returned, builder.token, builder.session, first.branch)
	}
	repaired := build(fixer, returned, "The repaired version of b")
	if built == repaired || !r.ancestor(built, repaired) {
		t.Fatalf("b's repair %s is not a new commit on top of %s", repaired, built)
	}
	r.walkOn(func() bool { return r.took("b", phase.Reviewing) == 1 })
	retroAgent, retro := r.stepWhere("b's retro", func(step taskStep) bool {
		return step.task == "b" && step.phase == string(phase.Retro)
	})
	if retroAgent.token != builder.token {
		t.Fatalf("b's retro went to %s, want the custom implementation claim %s", retroAgent.token, builder.token)
	}
	r.workStep(retroAgent, retro)
	r.walkOn(nil)
	if main := r.repo.Head(t, "main"); r.retroBy != builder.token || !r.ancestor(repaired, main) {
		t.Fatalf("b's retro completed on %s and main reached %s, want retro by %s and main containing %s",
			r.retroBy, main, builder.token, repaired)
	}
}

func (r *tasksRig) startedAfter(task string, needs ...string) {
	r.t.Helper()
	states, seen := r.firstRunning[task]
	if !seen {
		r.t.Fatalf("the walk never saw task %s run", task)
	}
	for _, need := range needs {
		if !states[need].StepsPassed() {
			r.t.Fatalf("task %s started before %s passed its own steps: it stood %q. The tasks when %s first ran: %v",
				task, need, states[need], task, states)
		}
	}
}

func (r *tasksRig) startsFrom(task string, from ...string) {
	r.t.Helper()
	branch := claim.TaskBranch(r.key, task)
	made, ok := r.copyOf(branch)
	if !ok {
		r.t.Fatalf("no `legion working-copy` made the working copy of %s on %s", task, branch)
	}
	head := made.start
	if prepared := r.preparedHeads[task]; prepared != "" {
		head = prepared
	}
	for _, need := range from {
		last := r.lasts[need]
		if last == "" {
			r.t.Fatalf("the implementer of %s pushed no commit", need)
		}
		if !r.ancestor(last, head) {
			r.t.Fatalf("the work of %s, in %s, started at %s, which lacks the last commit %s of %s", task, made.dir, head, last, need)
		}
	}
}

func (r *tasksRig) committedInItsCopy(task string) {
	r.t.Helper()
	branch := claim.IssueBranch(r.key)
	if task != "a" {
		branch = claim.TaskBranch(r.key, task)
	}
	want := r.copyFor(branch)
	if told := r.told[task]; told != want {
		r.t.Fatalf("task %s was told the working copy %+v, want %+v", task, told, want)
	}
	if head := r.inPod(want.dir, "rev-parse", "HEAD"); head != r.lasts[task] {
		r.t.Fatalf("the implementer of %s pushed %s, and the directory its task names, %s, stands at %s", task, r.lasts[task], want.dir, head)
	}
}

func (r *tasksRig) readsTheJoinedTree(also map[string]string) {
	r.t.Helper()
	want := map[string]string{}
	for _, task := range []string{"a", "b", "c", "d"} {
		want[task+".txt"] = r.workOf(task)[task+".txt"]
	}
	for path, content := range also {
		want[path] = content
	}
	for path, content := range want {
		if r.tested[path] != content {
			r.t.Fatalf("the tester of e read %s as %q, want %q: it reads the joined tree. It read %v", path, r.tested[path], content, r.tested)
		}
	}
}

func (r *tasksRig) examplePreparation() {
	r.t.Helper()
	prep, test := r.stepOf("e", phase.Implementing, 1), r.stepOf("e", phase.Testing, 1)
	if prep.place != 1 || test.place != 2 || r.indexOf(prep) >= r.indexOf(test) || prep.token == test.token {
		r.t.Fatalf("e must run its implementer and then its original tester in separate claims: %v", r.walkedLines())
	}
	branch := claim.TaskBranch(r.key, "e")
	d, head := r.lasts["d"], r.lasts["e"]
	remote, tested := r.repo.Head(r.t, branch), r.inPod(test.dir, "rev-parse", "HEAD")
	if d == "" || prep.branch != branch || test.branch != branch || head != d || remote != d || tested != d {
		r.t.Fatalf("e must prepare and test %s at d's passed head %q: prep on %s pushed %q, origin holds %q, tester on %s read %q",
			branch, d, prep.branch, head, remote, test.branch, tested)
	}
	wantOpener := "agent-of-" + string(prep.token)
	var seen int
	for _, pull := range r.repo.PullRequests() {
		if pull.Head != branch {
			continue
		}
		seen++
		if pull.Base != "main" || pull.OpenedWith != wantOpener {
			r.t.Fatalf("the pull request #%d of e is against %s, opened with %q: want against main, opened by %s", pull.Number, pull.Base, pull.OpenedWith, wantOpener)
		}
	}
	if seen != 1 {
		r.t.Fatalf("GitHub holds %d pull requests on %s, want one opened by %s", seen, branch, wantOpener)
	}
}

func (r *tasksRig) prepareTaskBranch(c *stepClaimant, step taskStep) int {
	r.t.Helper()
	r.inPod(step.dir, "fetch", "--quiet", "origin")
	r.inPod(step.dir, "merge", "--quiet", "--ff-only", "origin/"+step.branch)
	r.mergeTaskInputs(step)
	r.pushTaskBranch(c, step)
	wantOpener := "agent-of-" + string(c.token)
	number, opened := r.openTaskPullIfMissing(c, step)
	seen := 0
	for _, pull := range r.repo.PullRequests() {
		if pull.Head != step.branch || pull.State != "open" {
			continue
		}
		seen++
		if pull.Base != "main" || pull.OpenedWith != wantOpener {
			r.t.Fatalf("the pull request #%d of %s is against %s, opened with %q: want against main, opened by %s", pull.Number, step.task, pull.Base, pull.OpenedWith, wantOpener)
		}
	}
	if seen != 1 {
		r.t.Fatalf("GitHub holds %d open pull requests on %s, want one opened by %s", seen, step.branch, wantOpener)
	}
	if opened {
		r.waitProcessed(fmt.Sprintf("%s-pr-%d-opened", r.cfg.Project, number))
	}
	return number
}

func (r *tasksRig) inOnePod() {
	r.t.Helper()
	launches, creates := r.podLaunches()
	if len(creates) != 1 {
		r.t.Fatalf("the Kubernetes fake created the pods %v, want the one pod of %s", creates, r.key)
	}
	_, pod, _ := strings.Cut(creates[0], " ")
	for _, launch := range launches {
		if launch.pod != pod {
			r.t.Fatalf("%s of %s went into %s, not the one pod %s of the issue", launch.method, launch.claim, launch.pod, pod)
		}
	}
	for _, call := range r.rt.Calls() {
		if call.Method == "ReplacePod" || call.Method == "ReplaceIssuePod" || call.Method == "ReplaceRoundPodAtLaunch" {
			r.t.Fatalf("Legion asked the runtime for another pod: %s of %s", call.Method, call.PodUID)
		}
	}
}

var retainedInputOffer = regexp.MustCompile(`\{[^{}]*"comparisonId"\s*:\s*"[^"]+"[^{}]*\}`)

type retainedInputComparison struct {
	ID      string `json:"comparisonId"`
	Input   string `json:"inputHead"`
	BaseRef string `json:"baseRef"`
}

func (r *tasksRig) retainedInputBase(ref string) string {
	r.t.Helper()
	fullRef := "refs/heads/" + ref
	fields := strings.Fields(r.inPod(r.issueDir(), "ls-remote", "--exit-code", "origin", fullRef))
	if len(fields) != 2 || fields[1] != fullRef {
		r.t.Fatalf("reviewer's base read returned %v, want one commit at %s", fields, fullRef)
	}
	return fields[0]
}

func (r *tasksRig) reportChangedRetainedInput(c *stepClaimant, step taskStep, input string) {
	r.t.Helper()
	var offer retainedInputComparison
	if example := retainedInputOffer.FindString(step.text); example == "" {
		r.t.Fatal("the saved reviewer received no retained-input comparison offer")
	} else if err := json.Unmarshal([]byte(example), &offer); err != nil {
		r.t.Fatalf("decode the retained-input offer %q: %v", example, err)
	}
	if offer.Input != input || offer.BaseRef != "main" {
		r.t.Fatalf("comparison targets %+v, want input %s and base main", offer, input)
	}
	base := r.retainedInputBase(offer.BaseRef)
	sourceTree := r.inPod(r.issueDir(), "rev-parse", input+"^{tree}")
	baseTree := r.inPod(r.issueDir(), "rev-parse", base+"^{tree}")
	if sourceTree == baseTree {
		r.t.Fatalf("the changed input %s has the base tree %s", input, baseTree)
	}
	body := json.RawMessage(fmt.Sprintf(`{"grantId":%q,"comparisonId":%q,"inputHead":%q,"baseRef":%q,"baseHead":%q,"result":"changed"}`,
		c.grant(), offer.ID, input, offer.BaseRef, base))
	if status, answer := r.d.request(http.MethodPost, "/legion/v1/reviews/retained-input", body, false); status != http.StatusOK {
		r.t.Fatalf("report the changed input %s: HTTP %d %s", input, status, answer)
	}
}

func TestASavedReviewerUsesItsRetainedInput(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, ahead, path, result                       string
		checkStale, retry, stray, premature, failedRead bool
	}{
		{name: "one-ahead-empty", ahead: "1", result: "equal", checkStale: true},
		{name: "zero-ahead-exact-base", ahead: "0", result: "equal"},
		{name: "one-file-change", ahead: "1", path: "a.txt", result: "changed"},
		{name: "unreadable-then-retry", ahead: "1", result: "equal", retry: true},
		{name: "equal-after-stray-push", ahead: "1", result: "equal", stray: true},
		{name: "premature-open-then-changed", ahead: "1", path: "a.txt", result: "changed", premature: true},
		{name: "premature-open-then-transient-read-failure", ahead: "1", path: "a.txt", result: "changed", premature: true, failedRead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			seed := seedCurrentRetainedReview
			if !tc.premature {
				seed = func(t *testing.T, seedInput func(*tasksRig, string) string) (*tasksRig, string, int) {
					return seedMigratedReviewerJoin(t, false, seedInput)
				}
			}
			r, input, attempt := seed(t, func(r *tasksRig, branch string) string {
				switch {
				case tc.path != "":
					return r.repo.Commit(t, branch, map[string]string{"a.txt": "the input to the saved review\n"}, "one changed file")
				case tc.ahead == "1":
					return r.repo.Commit(t, branch, nil, "a distinct commit with the base tree")
				default:
					base := r.repo.Head(t, "main")
					r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+branch, base)
					return base
				}
			})
			trace := filepath.Join(t.TempDir(), "git-trace.jsonl")
			r.git = r.git.With("GIT_TRACE2_EVENT=" + trace)
			receivePack := regexp.MustCompile(`"name"\s*:\s*"receive-pack"`)
			pushCount := func() int {
				t.Helper()
				events, err := os.ReadFile(trace)
				if err != nil {
					t.Fatalf("read the Git transport trace: %v", err)
				}
				return len(receivePack.FindAllIndex(events, -1))
			}
			git := func(args ...string) string {
				t.Helper()
				return strings.TrimSpace(r.git.Run(r.repo.Dir(), append([]string{"git"}, args...)...))
			}
			const baseRef = "main"

			reviewer, merger := r.token(claim.RoleReviewer), r.token(claim.RoleMerger)
			branch := claim.TaskBranch(r.key, stepplan.TaskSlug("join"))
			beforeRefs := git("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/")
			beforePushes := pushCount()
			if r.repo.Head(t, branch) != "" || len(r.repo.PullRequests()) != 0 {
				t.Fatal("the saved reviewer fixture already has a remote task branch or pull request")
			}
			var watchReads atomic.Bool
			var branchLists, boundReads atomic.Int32
			if tc.premature {
				recordOutboxWrites(t, r.st.Pool())
				pullsPath := "/repos/" + liveRepo + "/pulls"
				r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
					if watchReads.Load() && req.Method == http.MethodGet {
						switch {
						case req.URL.Path == pullsPath && req.URL.Query().Get("head") == r.issueRepo().Owner()+":"+branch && req.URL.Query().Get("state") == "open":
							if branchLists.Add(1) == 1 && tc.failedRead {
								http.Error(w, "the first branch listing after the retained receipt is unavailable", http.StatusServiceUnavailable)
								return
							}
						case strings.HasPrefix(req.URL.Path, pullsPath+"/") && !strings.Contains(strings.TrimPrefix(req.URL.Path, pullsPath+"/"), "/"):
							boundReads.Add(1)
						}
					}
					r.serveGitHub(w, req)
				}})
			}

			r.boot()
			var c *stepClaimant
			var step taskStep
			for {
				agent, prompt := r.nextPrompt("the saved reviewer's step-2 brief")
				candidate, ok := taskStepOf(prompt)
				if !ok {
					r.passOver(agent, prompt)
					continue
				}
				c, step = agent, candidate
				if before, begun := c.begunAt(prompt); begun {
					c.awaitTurn(prompt, before)
				} else {
					c.answer()
					c.startTurn(prompt)
				}
				break
			}
			if c.token != reviewer || step.task != "join" || step.place != 2 || step.phase != "reviewing" || step.branch != branch {
				t.Fatalf("brief went to %s at %+v, want reviewer %s at join step 2 on %s", c.token, step, reviewer, branch)
			}
			var launch runtime.SpawnSpec
			for _, call := range r.rt.Calls() {
				if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == reviewer {
					launch = call.Spec
				}
			}
			workerGit := func(args ...string) string {
				t.Helper()
				return r.inPod(r.issueDir(), args...)
			}
			base := r.retainedInputBase(baseRef)
			if got := workerGit("rev-parse", input+"^{commit}"); got != input {
				t.Fatalf("saved input %q is not the full commit %q", input, got)
			}
			ahead := workerGit("rev-list", "--count", base+".."+input)
			paths := workerGit("diff", "--name-only", base, input)
			baseTree, inputTree := workerGit("rev-parse", base+"^{tree}"), workerGit("rev-parse", input+"^{tree}")
			result := "changed"
			if baseTree == inputTree {
				result = "equal"
			}
			if ahead != tc.ahead || paths != tc.path || result != tc.result || (input == base) != (tc.ahead == "0") {
				t.Fatalf("Git comparison of %s to %s = %s, %s ahead, paths %q; want %s, %s ahead, paths %q", input, base, result, ahead, paths, tc.result, tc.ahead, tc.path)
			}
			t.Logf("Git compared input %s (tree %s) to %s (tree %s) in the reviewer's working copy: %s, %s ahead, paths %q", input, inputTree, base, baseTree, result, ahead, paths)
			post := func(id, head, readBase, verdict string) (int, []byte) {
				t.Helper()
				body := json.RawMessage(fmt.Sprintf(`{"grantId":%q,"comparisonId":%q,"inputHead":%q,"baseRef":%q,"baseHead":%q,"result":%q}`,
					c.grant(), id, head, baseRef, readBase, verdict))
				return r.d.request(http.MethodPost, "/legion/v1/reviews/retained-input", body, false)
			}
			offer := retainedInputOffer.FindString(step.text)
			if offer == "" {
				workingBranch, from, offered := workingCopyStart(step.text)
				if status, body := post("missing-comparison-offer", input, base, result); status != http.StatusNotFound {
					t.Logf("dummy comparison ID returned HTTP %d %s", status, body)
				} else {
					t.Logf("dummy comparison ID confirmed HTTP 404: %s", body)
				}
				t.Fatalf("saved reviewer launched at step 2 without a comparison offer: PrepareBranch=%q, commit authority=%t, working-copy offer=%t on %q from %q",
					launch.PrepareBranch, launch.PhaseCommits.Commits, offered, workingBranch, from)
			}
			if launch.PrepareBranch != branch || !launch.PhaseCommits.Commits {
				t.Fatalf("the reviewer launched with preparation scope %q and commits=%t, want scoped preparation for %s",
					launch.PrepareBranch, launch.PhaseCommits.Commits, branch)
			}
			var comparison retainedInputComparison
			if err := json.Unmarshal([]byte(offer), &comparison); err != nil {
				t.Fatalf("decode retained-input comparison example %q: %v", offer, err)
			}
			if comparison.ID == "" || comparison.Input != input || comparison.BaseRef != baseRef {
				t.Fatalf("comparison offers id %q, input %q and base ref %q, want a comparison ID, %s and %s", comparison.ID, comparison.Input, comparison.BaseRef, input, baseRef)
			}

			type reviewRun struct {
				generation, place, start, entry int
				started                         time.Time
				mark, end, pullRepo             string
				pull                            int
			}
			readRun := func() reviewRun {
				t.Helper()
				var run reviewRun
				if err := r.st.Pool().QueryRow(t.Context(), `select generation, place, starts, entry, started_at, run, end_commit,
					coalesce(pr_repo, ''), coalesce(pr_number, 0)
					from step_starts where issue = $1 and task = 'join' and role = 'reviewer' and kind = 'step'
					order by generation desc, place desc, starts desc limit 1`, r.key).Scan(
					&run.generation, &run.place, &run.start, &run.entry, &run.started, &run.mark, &run.end, &run.pullRepo, &run.pull); err != nil {
					t.Fatal(err)
				}
				return run
			}
			initial := readRun()
			var keptAttempt int
			if err := r.st.Pool().QueryRow(t.Context(), `select join_attempt from plan_tasks
				where issue = $1 and generation = 1 and task = 'join'`, r.key).Scan(&keptAttempt); err != nil {
				t.Fatal(err)
			}
			if initial.generation != 1 || initial.place != 2 || initial.start != 1 || initial.entry != 1 || initial.started.IsZero() ||
				initial.mark != "open" || initial.end != "" || initial.pull != 0 || initial.pullRepo != "" || keptAttempt != attempt {
				t.Fatalf("initial saved review = %+v at join attempt %d, want the original unbound open step 2, start 1, entry 1, join attempt %d", initial, keptAttempt, attempt)
			}
			requireRun := func(mark, head, pullRepo string, pull int) {
				t.Helper()
				want := initial
				want.mark, want.end, want.pullRepo, want.pull = mark, head, pullRepo, pull
				if got := readRun(); got != want || launchesOfToken(r.rt, reviewer) != 1 {
					t.Fatalf("saved reviewer run = %+v with %d launches, want %+v with one launch", got, launchesOfToken(r.rt, reviewer), want)
				}
			}
			taskState := func() api.TaskView {
				t.Helper()
				status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
				var state api.State
				if status != http.StatusOK {
					t.Fatalf("GET state = %d %s, want 200", status, body)
				}
				if err := json.Unmarshal(body, &state); err != nil {
					t.Fatal(err)
				}
				for _, task := range state.Issues[r.key].Tasks {
					if task.ID == "join" {
						return task
					}
				}
				t.Fatalf("GET state has no join task for %s", r.key)
				return api.TaskView{}
			}
			wantRefs, wantPushes := beforeRefs, beforePushes
			requireNoDelivery := func() {
				t.Helper()
				if refs := git("for-each-ref", "--format=%(refname) %(objectname)", "refs/heads/"); refs != wantRefs {
					t.Fatalf("remote branch refs = %q, want %q", refs, wantRefs)
				}
				if got := pushCount(); got != wantPushes {
					t.Fatalf("Git receive-pack count = %d, want %d", got, wantPushes)
				}
				if pulls := r.repo.PullRequests(); len(pulls) != 0 {
					t.Fatalf("unexpected GitHub pull requests: %+v", pulls)
				}
				if rows := textRows(t, r.st.Pool(), `select kind from step_starts where issue = $1 and kind = 'merge'`, r.key); len(rows) != 0 || launchesOfToken(r.rt, merger) != 0 {
					t.Fatalf("unexpected merger starts %q or launches %d", rows, launchesOfToken(r.rt, merger))
				}
			}
			readPasses := func() []string {
				t.Helper()
				return textRows(t, r.st.Pool(), `select task || ' ' || attester || ' ' || source_head || ' ' || read_head
					from task_attestations where issue = $1 and generation = 1 and verdict = 'pass'`, r.key)
			}
			requireWait := func(wait string) {
				t.Helper()
				view := taskState()
				if view.Wait != wait || view.State != "running" || view.Position != 2 || view.PullRequest != nil {
					t.Fatalf("visible task = %+v, want the running unbound step 2 with wait %q", view, wait)
				}
				if passes := readPasses(); len(passes) != 0 {
					t.Fatalf("the open retained review recorded passes early: %q", passes)
				}
			}
			requirePost := func(id, head, readBase, verdict string, want int) {
				t.Helper()
				if status, body := post(id, head, readBase, verdict); status != want {
					t.Fatalf("POST retained input result %q = %d %s, want %d", verdict, status, body, want)
				}
			}
			handoff := api.HandoffCompleteRequest{
				Summary: "Reviewed the retained input.", Commit: input, Report: r.report(c.session, "review"),
			}
			requireRefusal := func(status int, body, want string) {
				t.Helper()
				var refusal struct{ Code string }
				if err := json.Unmarshal([]byte(body), &refusal); err != nil || status != http.StatusConflict || refusal.Code != want {
					t.Fatalf("request returned %d %s, want 409 %s", status, body, want)
				}
			}
			requireNoPullReview := func() {
				t.Helper()
				status, body := r.d.request(http.MethodPost, "/legion/v1/reviews/submit", api.ReviewSubmitRequest{
					GrantID: c.grant(), Head: input, Event: record.ReviewApprove, Body: "The retained input is present.",
				}, false)
				requireRefusal(status, string(body), "REVIEW_NO_PULL_REQUEST")
			}
			status, body := r.complete(c, handoff)
			requireRefusal(status, body, "RETAINED_REVIEW_PENDING")
			requireNoPullReview()
			requireWait("")
			requireRun("open", "", "", 0)
			id := comparison.ID
			requireNoDelivery()
			if tc.checkStale {
				requirePost(id, base, base, result, http.StatusConflict)
				requireWait("")
				requireRun("open", "", "", 0)
				requireNoDelivery()
				stale := id[:len(id)-1] + "0"
				if stale == id {
					stale = id[:len(id)-1] + "1"
				}
				requirePost(stale, input, "", "unreadable", http.StatusConflict)
				requireWait("")
				requireRun("open", "", "", 0)
				requireNoDelivery()
			}
			if tc.retry {
				unavailable := t.TempDir()
				r.git.Run(unavailable, "git", "init", "--quiet", "--bare")
				origin := workerGit("remote", "get-url", "origin")
				workerGit("remote", "set-url", "origin", unavailable)
				fullRef := "refs/heads/" + baseRef
				work := r.local(r.key, r.issueDir())
				if got, err := r.git.Try(work, "git", "ls-remote", "--exit-code", "origin", fullRef); err == nil {
					t.Fatalf("the reviewer read the unavailable base as %s", got)
				}
				requirePost(id, input, "", "unreadable", http.StatusOK)
				requireWait("retained-input-base")
				requireRun("open", "", "", 0)
				requireNoDelivery()
				workerGit("remote", "set-url", "origin", origin)
				if got := r.retainedInputBase(baseRef); got != base {
					t.Fatalf("the reviewer's retried base read = %s, want %s", got, base)
				}
			}
			var strayHead string
			if tc.stray {
				strayHead = workerGit("commit-tree", inputTree, "-p", input, "-m", "A stray push before the comparison")
				ref := "refs/heads/" + branch
				workerGit("push", "--quiet", "origin", strayHead+":"+ref)
				if head := r.repo.Head(t, branch); head != strayHead || head == input || pushCount() != beforePushes+1 {
					t.Fatalf("the control pushed %s at %s with %d receive-pack calls, want one push of a different head",
						branch, head, pushCount()-beforePushes)
				}
				refRows := append(strings.Split(beforeRefs, "\n"), ref+" "+strayHead)
				slices.Sort(refRows)
				wantRefs, wantPushes = strings.Join(refRows, "\n"), beforePushes+1
				payload, err := json.Marshal(map[string]string{
					"kind": "push", "repo": liveRepo, "ref": ref, "before": strings.Repeat("0", 40), "after": strayHead,
					"pusher": "legion-implement[bot]", "commit_count": "1", "head_subject": "A stray push before the comparison",
				})
				if err != nil {
					t.Fatal(err)
				}
				subject := intake.GitHubRepositoryPrefix(r.issueRepo()) + ".push.branch." + branch
				r.waitProcessed(r.publish(subject, "github", "stray-retained-push-"+strayHead, string(payload)))
				requireWait("")
				requireRun("open", "", "", 0)
				requireNoDelivery()
			}
			if tc.premature {
				r.startChange(c, step)
				if head := r.pushTaskBranch(c, step); head != input {
					t.Fatalf("premature pull branch head = %q, want %q", head, input)
				}
				requestBody, err := json.Marshal(map[string]string{
					"title": r.key + ": " + step.task, "head": branch, "base": baseRef, "body": "Dispatch: " + r.key,
				})
				if err != nil {
					t.Fatal(err)
				}
				collaborator := httptest.NewRequest(http.MethodPost, "/repos/"+liveRepo+"/pulls", bytes.NewReader(requestBody))
				collaborator.Header.Set("Authorization", strings.Join([]string{"Bearer", "independent-collaborator"}, " "))
				opened := httptest.NewRecorder()
				if !r.repo.Handler(opened, collaborator) || opened.Code != http.StatusCreated {
					t.Fatalf("independent collaborator opening the premature pull = %d %s", opened.Code, opened.Body)
				}
				number := r.openPullOf(branch)
				if number == 0 {
					t.Fatal("GitHub did not create the collaborator's premature pull request")
				}
				if err := r.announceOpened(opened.Body.Bytes()); err != nil {
					t.Fatal(err)
				}
				r.waitProcessed(fmt.Sprintf("%s-pr-%d-opened", r.cfg.Project, number))
				t.Logf("the independent collaborator opened pull #%d at %s and the daemon processed its event before the comparison", number, input)
				if got := readRun(); got != initial {
					t.Errorf("premature GitHub open bound the saved reviewer run: got %+v, want %+v", got, initial)
				}
				if view := taskState(); view.PullRequest != nil {
					t.Errorf("premature GitHub open recorded a task pull: %+v", view.PullRequest)
				}
				if rows := textRows(t, r.st.Pool(), `select number::text from pull_requests where issue = $1`, r.key); len(rows) != 0 {
					t.Errorf("premature GitHub open recorded pull %v before the receipt", rows)
				}
				requireNoPullReview()
				status, body := r.complete(c, handoff)
				var refusal struct{ Code string }
				if err := json.Unmarshal([]byte(body), &refusal); err != nil || status != http.StatusConflict || refusal.Code != "RETAINED_REVIEW_PENDING" {
					t.Errorf("completion after premature GitHub open returned %d %s, want 409 RETAINED_REVIEW_PENDING", status, body)
				}
				if after := readRun(); after.mark != "open" || after.end != "" {
					t.Errorf("completion after premature GitHub open changed the run: %+v", after)
				}
				if starts := textRows(t, r.st.Pool(), `select kind from step_starts where issue = $1 and kind = 'merge'`, r.key); len(starts) != 0 || launchesOfToken(r.rt, merger) != 0 {
					t.Errorf("premature GitHub open and completion started a merger: %v", starts)
				}
				if t.Failed() {
					return
				}
				const kind = record.OutboxKindPullRequestBranchRead
				if got := outboxWrites(t, r.st.Pool(), r.key, kind); got != 0 {
					t.Fatalf("branch read inserts before the receipt = %d, want none", got)
				}
				watchReads.Store(true)
				status, firstAnswer := post(id, input, base, result)
				if status != http.StatusOK {
					t.Fatalf("first changed receipt = %d %s, want 200", status, firstAnswer)
				}
				wantLists := int32(1)
				if tc.failedRead {
					wantLists = 2
					testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the first branch listing after the receipt to receive HTTP 503", func() bool {
						return branchLists.Load() >= 1
					})
					t.Logf("GitHub returned 503 on the first branch listing after the changed receipt for #%d", number)
				}
				defer func() {
					t.Logf("post-receipt GitHub calls: %d branch listings, %d numbered reads", branchLists.Load(), boundReads.Load())
				}()
				testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the same GitHub pull to bind after the changed comparison without another event or receipt", func() bool {
					return readRun().pull == number
				})
				if got := branchLists.Load(); got != wantLists {
					t.Fatalf("post-receipt branch listings = %d, want %d", got, wantLists)
				}
				requireRun("open", "", liveRepo, number)
				t.Logf("the changed receipt bound the same pull #%d without another opened event", number)
				if !tc.failedRead {
					testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the first task pull read to find the bound number", func() bool {
						return boundReads.Load() > 0
					})
					rowVersion := func() string {
						t.Helper()
						var version string
						err := r.st.Pool().QueryRow(t.Context(), `select xmin::text from step_starts
							where issue = $1 and generation = 1 and task = 'join' and kind = 'step' and place = 2 and starts = 1
							and retained_input_review->>'comparisonId' = $2 and retained_input_review->>'result' = 'changed'`, r.key, id).Scan(&version)
						if err != nil {
							t.Fatal(err)
						}
						return version
					}
					originalVersion, originalBoundReads := rowVersion(), boundReads.Load()
					originalLaunches := launchesOfToken(r.rt, reviewer)
					status, replayAnswer := post(id, input, base, result)
					if status != http.StatusOK || !bytes.Equal(replayAnswer, firstAnswer) {
						t.Fatalf("identical changed receipt after binding pull #%d returned %d %s, want 200 with the first answer %s", number, status, replayAnswer, firstAnswer)
					}
					status, refusal := post(id, input, base, "equal")
					requireRefusal(status, string(refusal), "RETAINED_REVIEW_NOT_CURRENT")
					status, refusal = post(id+"-stale", input, base, result)
					requireRefusal(status, string(refusal), "RETAINED_REVIEW_NOT_CURRENT")
					deadline := time.NewTimer(2 * time.Second)
					defer deadline.Stop()
					check := time.NewTicker(25 * time.Millisecond)
					defer check.Stop()
				awaitNoRepeat:
					for {
						select {
						case <-check.C:
							if got := branchLists.Load(); got != wantLists {
								t.Fatalf("identical receipt queued a branch listing after binding: got %d listings, want %d", got, wantLists)
							}
							if got := boundReads.Load(); got != originalBoundReads {
								t.Fatalf("identical receipt queued a redundant read of bound pull #%d: got %d numbered reads, want %d (branch listings stayed at %d)", number, got, originalBoundReads, wantLists)
							}
						case <-deadline.C:
							break awaitNoRepeat
						}
					}
					if got := rowVersion(); got != originalVersion {
						t.Fatalf("receipt replay rewrote the open review row: row version changed from %s to %s", originalVersion, got)
					}
					if got := launchesOfToken(r.rt, reviewer); got != originalLaunches {
						t.Fatalf("receipt replay started another reviewer: launches = %d, want %d", got, originalLaunches)
					}
					requireRun("open", "", liveRepo, number)
					t.Logf("identical receipt replay returned 200 %s without a repeat listing, numbered read, receipt write or reviewer launch", replayAnswer)
				}
				if got := outboxWrites(t, r.st.Pool(), r.key, kind); got != 1 {
					t.Fatalf("branch read inserts after the receipt and its retry or replay = %d, want one", got)
				}
				t.Log("the receipt and its retry or replay left exactly one branch read insert")
				answer := r.d.submitReview(api.ReviewSubmitRequest{
					GrantID: c.grant(), Head: input, Event: record.ReviewApprove, Body: "The retained input is present.",
				})
				if answer.Head != input {
					t.Fatalf("approval of pull #%d recorded head %s, want %s", number, answer.Head, input)
				}
				testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the approved review to finish and its attestation read to settle", func() bool {
					return readRun().mark == "ended" && r.taskRows()["join"].wait == record.StepWaitNone
				})
				if status, body := r.complete(c, handoff); status != http.StatusOK {
					t.Fatalf("complete the saved review of pull #%d: HTTP %d %s", number, status, body)
				}
				requireRun("ended", input, liveRepo, number)
				c.endTurn()
				testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the merger of the reviewed pull to start", func() bool {
					return launchesOfToken(r.rt, merger) > 0
				})
				if pulls := r.repo.PullRequests(); len(pulls) != 1 || pulls[0].Number != number {
					t.Fatalf("GitHub holds %+v, want only pull #%d", pulls, number)
				}
				t.Logf("approval and handoff completed the saved review on pull #%d and the merger started", number)
				return
			}
			requirePost(id, input, base, result, http.StatusOK)
			requireWait("")
			requireRun("open", "", "", 0)
			requireNoDelivery()
			if result == "changed" {
				r.startChange(c, step)
				number := r.prepareTaskBranch(c, step)
				if got := pushCount(); got <= beforePushes {
					t.Fatalf("the changed-input control made no Git receive-pack call: count %d before and %d after", beforePushes, got)
				}
				requireRun("open", "", liveRepo, number)
				if pulls := r.repo.PullRequests(); len(pulls) != 1 || pulls[0].Number != number || pulls[0].Head != branch || pulls[0].Base != baseRef {
					t.Fatalf("GitHub pulls = %+v, want only pull %d on %s against %s", pulls, number, branch, baseRef)
				}
				if head := r.repo.Head(t, branch); head != input {
					t.Fatalf("prepared remote branch %s = %q, want the retained input %s", branch, head, input)
				}
				c.endTurn()
				return
			}

			requireNoPullReview()
			if strayHead != "" {
				stray := handoff
				stray.Commit = strayHead
				status, body := r.complete(c, stray)
				requireRefusal(status, body, "RETAINED_REVIEW_NOT_CURRENT")
				requireRun("open", "", "", 0)
				requireNoDelivery()
			}
			if status, body := r.complete(c, handoff); status != http.StatusOK {
				t.Fatalf("complete the equal-tree retained review: %d %s", status, body)
			}
			c.endTurn()
			requireRun("ended", input, "", 0)
			if passes := readPasses(); len(passes) != 1 || passes[0] != "a join "+input+" "+input {
				t.Fatalf("passes = %q, want one pass of a by join with both heads %s", passes, input)
			}
			requireNoDelivery()
			if tc.stray {
				t.Logf("the ignored stray branch stayed at %s; the same run reviewed %s with no pull request, later push or merger", strayHead, input)
			}
		})
	}
}

func seedCurrentRetainedReview(t *testing.T, seedInput func(*tasksRig, string) string) (*tasksRig, string, int) {
	t.Helper()
	ctx := t.Context()
	proof := newLiveProofOn(t, workflowNATS(t))
	r := newTasksPodRig(t, &proof, false)
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, startScratchDispatchOn(t, scratchDispatchOptions{}), 0, config.Project{}, nil)
	const title = "Resume its saved review"
	status := workflow.PhaseStatus(phase.Reviewing)
	created, spec := r.approvedIssue(title)
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": status, "labels": []string{"legion"}}, http.StatusOK, &created)
	r.issues = append(r.issues, walkIssue{key: created.Key, title: title})
	r.on(created.Key)
	r.specs[r.key] = spec
	artifact := r.document("plan.md", r.planText(tasksPlan{
		order: []string{"a", "join"},
		needs: map[string][]string{"join": {"a"}},
		steps: map[string]string{"a": "implementer", "join": "planner reviewer"},
	}))
	inputBranch, joinBranch := claim.IssueBranch(r.key), claim.TaskBranch(r.key, stepplan.TaskSlug("join"))
	input := seedInput(r, inputBranch)
	now := time.Now().UTC()
	var attempt int
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		exec := func(query string, args ...any) error {
			_, err := tx.Exec(ctx, query, args...)
			return err
		}
		if err := exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			handed_over, dispatch_status, repo, default_branch, github_repo)
			values ($1, $1, $2, $3, 'reviewing', 1, 'in_progress', $4, $5, true, $6, $7, 'main', $7)`,
			r.key, r.cfg.Project, title, created.Rank, created.LastSeq, status, liveRepo); err != nil {
			return err
		}
		if err := exec(`insert into tree_lifecycles (project, tree, epoch, authority) values ($1, $2, 1, 'workflow')`, r.project, r.key); err != nil {
			return err
		}
		if err := exec(`insert into design_gates (issue, artifact_id, latest_version, approved_version, ever_opened, step)
			values ($1, $2, 1, 1, true, 'spec')`, r.key, spec); err != nil {
			return err
		}
		if err := exec(`insert into slots (issue, index, admitted_at) values ($1, 1, $2)`, r.key, now); err != nil {
			return err
		}
		if err := exec(`insert into run_retros (issue, generation, tree, started_at, retro_beside_merge, task_attestations)
			values ($1, 1, $1, $2, true, true)`, r.key, now); err != nil {
			return err
		}
		if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ($1, 1, 1, 'owner', $2, $3, $4)`, r.key, artifact, r.token(claim.RoleArchitect), now); err != nil {
			return err
		}
		if err := exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, merges, state, running_kind, position, branch, passed_head, joined_head)
			values ($1, 1, 'a', 1, '', '{}', false, 'passed', 'step', 1, $2, $4, $4),
			       ($1, 1, 'join', 1, '', '{a}', true, 'running', 'step', 2, $3, '', '')`,
			r.key, inputBranch, joinBranch, input); err != nil {
			return err
		}
		if err := exec(`insert into plan_steps (issue, generation, task, position, role, type, agent)
			values ($1, 1, 'a', 1, 'implementer', 'implementation', 'implementer'),
			       ($1, 1, 'join', 1, 'planner', 'planning', 'planner'),
			       ($1, 1, 'join', 2, 'reviewer', 'review', 'reviewer')`, r.key); err != nil {
			return err
		}
		if err := exec(`insert into plan_branches (issue, generation, branch, one_task) values ($1, 1, $2, false), ($1, 1, $3, false)`,
			r.key, inputBranch, joinBranch); err != nil {
			return err
		}
		if err := exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, branch, role)
			values ($1, 1, 'a', 'step', 1, 1, $2, $3, 'ended', 1, $4, 'implementer'),
			       ($1, 1, 'join', 'step', 1, 1, $5, $3, 'ended', 1, $6, 'planner')`,
			r.key, r.token(claim.RoleImplementer), now, inputBranch, r.token(claim.RolePlanner), joinBranch); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `update plan_tasks set step_wait = 'join', step_wait_since = $2,
			join_attempt = join_attempt + 1 where issue = $1 and generation = 1 and task = 'join'
			and state = 'running' returning join_attempt`, r.key, now).Scan(&attempt); err != nil {
			return err
		}
		saved := fmt.Sprintf("Working copy: branch %s, directory %s.\nContinue %s. Issue: %s. Phase: reviewing. Task: join. Step 2 of 2: reviewer. Keep the saved review instructions.",
			joinBranch, r.taskDir(joinBranch), title, r.key)
		return r.records.KeepWaitedStart(ctx, tx, r.key, 1, "join", record.WaitedStart{StartTask: saved, StepWaitFrom: phase.Reviewing})
	}); err != nil {
		t.Fatalf("seed the current reviewer: %v", err)
	}
	return r, input, attempt
}
