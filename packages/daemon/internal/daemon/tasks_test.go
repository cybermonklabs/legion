// Whole-daemon tests of an example plan and its tester-only variant: tasks a and b
// `implementer:cd reviewer:r`, and e, which needs d, runs `implementer tester`.
// E's implementer prepares the branch and opens its pull request without changing the tree.
// Each test boots the daemon under the Kubernetes runtime's fake with a real git repository
// behind the fake GitHub, then walks the plan to its merge (tasksRig, tasks_rig_test.go).
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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

func seedMigratedReviewerJoin(t *testing.T, bound bool) (*tasksRig, string, int) {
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
	input := r.repo.Commit(t, inputBranch, map[string]string{"a.txt": "the input to the saved review\n"}, "a passed before the migration")
	var pull struct{ Number int }
	if bound {
		r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/"+joinBranch, input)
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
		var err error
		attempt, err = recordtest.SeedLegacyJoinWait(ctx, tx, r.key, 1, "join", now)
		if err != nil {
			return err
		}
		saved := fmt.Sprintf("Working copy: branch %s, directory %s.\nContinue %s. Issue: %s. Phase: reviewing. Task: join. Step 2 of 2: reviewer. Keep the saved review instructions.",
			joinBranch, r.taskDir(joinBranch), title, r.key)
		begin := record.WaitedStart{StartTask: saved, StepWaitFrom: phase.Reviewing}
		if bound {
			if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: r.key, Generation: 1, Task: "join",
				Repo: liveRepo, Number: pull.Number, Branch: joinBranch, Base: "main", State: record.PullRequestOpen,
				HeadSHA: input, MergeState: record.MergeStateClean, Failing: []string{}}); err != nil {
				return err
			}
		}
		if err := r.records.KeepWaitedStart(ctx, tx, r.key, 1, "join", begin); err != nil {
			return err
		}
		exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('task_branch', $1, jsonb_build_object('generation', 1, 'task', 'join', 'attempt', $2::integer), 0, $3, '')`,
			r.key, attempt, now)
		return nil
	}); err != nil {
		t.Fatalf("seed the previous release's waiting reviewer: %v", err)
	}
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
