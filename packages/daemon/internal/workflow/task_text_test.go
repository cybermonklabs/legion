package workflow

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// textEngine is stepEngine whose runtime places an issue's working copy at /work/<KEY>
// (Config.WorkspaceDir).
func textEngine() *Engine {
	engine := stepEngine(nil)
	engine.cfg.WorkspaceDir = func(key string, _ ghrepo.Repository) string { return "/work/" + key }
	return engine
}

// lastStart is the task of the newest start of role in key's outbox.
func lastStart(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) string {
	t.Helper()
	starts := roleStartsOf(t, pool, key, role)
	if len(starts) == 0 {
		t.Fatalf("%s's outbox holds no start of the %s", key, role)
	}
	return starts[len(starts)-1].Task
}

// walkAt is w with its task running at the place of p on its line (record.PlaceOn), where a start
// of p's step finds it: the phase a stored walk's task names is the phase of its task's place
// (Walk.workPhase), never the phase of the issue the task is composed for.
func walkAt(t *testing.T, w Walk, p phase.Phase) Walk {
	t.Helper()
	place, ok := record.PlaceOn(w.Line, p)
	if !ok {
		t.Fatalf("the line %v holds no place of %s", w.Line, p)
	}
	w.Place, w.State = place, record.TaskRunning
	return w
}

// completes applies role's completion of its step of LEGION-208 with the handoff record word-n at
// version n, through the completion route (intake.ApplyFact), which writes the role's phases row.
func completes(t *testing.T, pool *pgxpool.Pool, engine *Engine, role claim.Role, word string, n int) {
	t.Helper()
	token := wakeTokenOf(t, "LEGION-208", role)
	fact := intake.HandoffComplete{Generation: 1, Issue: "LEGION-208", Role: role, Claim: token,
		Summary: "done", Commit: "head", HandoffRecord: word + "-" + string(rune('0'+n)), HandoffVersion: n}
	if role == claim.RoleTester {
		fact.Verdict = "pass"
	}
	if result := complete(t, pool, engine, string(role)+"-"+word+"-"+string(rune('0'+n)), fact); result.Refusal != nil {
		t.Fatalf("the %s's completion %s version %d was refused: %+v", role, word, n, result.Refusal)
	}
}

// hasPrefix fails the test unless the task starts with want.
func hasPrefix(t *testing.T, who, task, want string) {
	t.Helper()
	if !strings.HasPrefix(task, want) {
		t.Fatalf("the %s's task = %q,\nwant it to start %q", who, task, want)
	}
}

// taskAfterCopyOffer checks the workspace and command, then returns the task after the offer line.
func taskAfterCopyOffer(t *testing.T, who, task, workspace, command string) string {
	t.Helper()
	hasPrefix(t, who, task, workspace)
	offer, rest, ok := strings.Cut(task[len(workspace):], "\n")
	if !ok || !strings.HasPrefix(strings.TrimPrefix(offer, "Run "), command) {
		t.Fatalf("the %s's working-copy offer = %q, want a line opening with %q", who, offer, command)
	}
	return rest
}

// lacks fails the test if task holds any of words.
func lacks(t *testing.T, who, task string, words ...string) {
	t.Helper()
	for _, word := range words {
		if strings.Contains(task, word) {
			t.Fatalf("the %s's task = %q, want no %q", who, task, word)
		}
	}
}

// daemonsLines fails the test unless the task ends with the owner's text: ` Task text: `, one
// sentence that says the owner wrote it, then text between two fence lines of three backticks,
// the closing one the task's last line, with its line end. It answers the task before that part,
// the daemon's own lines.
func daemonsLines(t *testing.T, who, task, text string) string {
	t.Helper()
	at := strings.LastIndex(task, " "+taskTextLabel+": ")
	fenced := "\n```\n" + text + "\n```\n"
	if at < 0 || !strings.HasSuffix(task, fenced) {
		t.Fatalf("the %s's task = %q,\nwant it to end with the owner's text %q", who, task, fenced)
	}
	if sentence := task[at : len(task)-len(fenced)]; strings.Contains(sentence, "\n") || !strings.Contains(sentence, "owner") {
		t.Fatalf("the %s's task introduces the owner's text with %q, want one sentence that names its owner", who, sentence)
	}
	return task[:at]
}

// withoutRoundsSentences is the reviewer's task without the two sentences of the review round that
// end each task of the reviewer in reviewing, after all the task composed (queuedRow): the commit
// its last deciding review read, none in these tests, and its entry, the reviewer's run's now.
func withoutRoundsSentences(t *testing.T, pool *pgxpool.Pool, task string) string {
	t.Helper()
	tail := reviewedPartOf("none")
	cut, ok := strings.CutSuffix(task, tail)
	if !ok {
		t.Fatalf("the reviewer's task = %q, want it to end with the review round's sentences %q", task, tail)
	}
	return cut
}

// The task each agent of an owner's plan is told opens with its working copy line, the branch
// preparation offer when a step needs it, and its continue line. It then names its task and its
// step, each step in order, the report of each earlier step, and the task's text
// inside a fence. In this walk, the reviewer's two round sentences follow the fence (a review
// step's one sentence of its commit follows its fence too), and the reviewer of the task
// `implementer reviewer` reads the implementer's report. The retro and the merger, which run no
// step, are told the task and its steps, and read the runs of the steps from Dispatch; the review's
// approval, the pass of the task's last step, starts both, the retro as a task of no phase beside
// the merge. The retro is told the task's text last too, as a step is, and the merger is told none.
func TestATaskNamesItsWorkingCopyItsStepAndTheReportsBeforeIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	const copyLine = "Working copy: branch legion/LEGION-208, directory /work/LEGION-208.\n"
	const continued = "Continue root. Issue: LEGION-208. Phase: "
	const steps = " Steps: 1 implementer, 2 reviewer then Legion's merge, with Legion's retro beside it."
	const text = "Build the widget."

	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	implementer := daemonsLines(t, "implementer", lastStart(t, pool, root.Key, claim.RoleImplementer), text)
	implementation := taskAfterCopyOffer(t, "implementer", implementer, copyLine, legion208Prepare)
	hasPrefix(t, "implementer", implementation, continued+"implementing. Task: a. Step 1 of 2: implementer."+steps)
	lacks(t, "implementer", implementer, "reported:")

	completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
	reviewer := daemonsLines(t, "reviewer", withoutRoundsSentences(t, pool, lastStart(t, pool, root.Key, claim.RoleReviewer)), text)
	hasPrefix(t, "reviewer", reviewer, copyLine+continued+"reviewing. Task: a. Step 2 of 2: reviewer."+steps+
		" Step 1 (implementer) reported: implement version 1."+
		handoffPartOf(t, "LEGION-208", "implement", 1))

	// A worker resumed in its step is told the working copy, the phase and the report before its
	// step, as the start that began it was, then the pull request of its task, #42 of sjawhar/legion
	// on the issue's own branch, right after where its work stands.
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		return engine.startPromotedOn(ctx, tx, *issue, claim.RoleReviewer)
	})

	resumed := daemonsLines(t, "resumed reviewer", withoutRoundsSentences(t, pool, lastStart(t, pool, root.Key, claim.RoleReviewer)), text)
	hasPrefix(t, "resumed reviewer", resumed, copyLine+continued+"reviewing.")
	if !namesInOrder(resumed,
		" Task: a.", " Step 2 of 2: reviewer.", steps, " Step 1 (implementer) reported: implement version 1.",
		handoffPartOf(t, "LEGION-208", "implement", 1), " Pull request: sjawhar/legion#42.", " Resume the existing phase work.") ||
		strings.Count(resumed, " Pull request:") != 1 {
		t.Fatalf("the resumed reviewer's task before the owner's text = %q,\nwant its working copy and phase, Task a, Step 2 of 2 reviewer, Steps,"+
			" step 1's implement version 1 report, exactly one pull-request line naming sjawhar/legion#42 and the resume in that order", resumed)
	}

	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	retro := daemonsLines(t, "retro", lastStart(t, pool, root.Key, claim.RoleImplementer), text)
	hasPrefix(t, "retro", retro, copyLine+continued+"retro. Task: a."+steps)
	lacks(t, "retro", retro, "reported:", "Step 1 of", "Step 2 of")

	merger := lastStart(t, pool, root.Key, claim.RoleMerger)
	hasPrefix(t, "merger", merger, copyLine+continued+"merging. Task: a."+steps)
	lacks(t, "merger", merger, "reported:", "Task text:", "Step 1 of", "Step 2 of")
}

const legion208Prepare = "`legion working-copy --branch legion/LEGION-208 --from <revision>`"
const legion208Implementing = "Continue root. Issue: LEGION-208. Phase: implementing. Task: a. Step 1 of 2: implementer."

// seedSecondTask writes the rows of key's plan at generation as a plan of two tasks leaves them
// once its tasks a and then b took their branches at their starts (record.Store.AssignTaskBranch)
// and a later version removed a (record.Store.DeleteTasks): b alone, on legion/<KEY>.b, whose steps
// are the implementer and the reviewer, waiting at no act. Each task's steps carry the names of
// their agents as a version that holds that task alone names them (record.NameAgents): the roles
// of its steps, which is what b's are once a is gone, so the claim each step's start names, its
// role's own (stepClaim), is its agent's. This release takes no plan of two tasks (plan.Supported),
// so the rows are written through the record.
func seedSecondTask(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	roles := plan.BuiltinRoles()
	var tasks []record.PlanTask
	var steps []record.PlanStep
	for _, id := range []string{"a", "b"} {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: generation, Task: id, PlanVersion: 2, BlockText: "Build the widget.",
			State: record.TaskWaiting})
		var own []record.PlanStep
		for i, role := range []string{"implementer", "reviewer"} {
			own = append(own, record.PlanStep{Issue: key, Generation: generation, Task: id, Position: i + 1, Role: role, Type: roles[role].Type})
		}
		steps = append(steps, record.NameAgents(nil, nil, nil, own)...)
	}
	store := record.NewStore()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := store.PutPlan(t.Context(), tx, v, tasks, steps); err != nil {
			return err
		}
		for _, id := range []string{"a", "b"} {
			if _, err := store.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, store, key, generation, id)); err != nil {
				return err
			}
		}
		return store.DeleteTasks(t.Context(), tx, key, generation, []string{"a"})
	})
}

// The step of a task whose branch is not the issue's own is told the working copy of its own
// task: the line names the task's branch and the directory the runtime places that branch's
// working copy at, beside the issue's, in the start of its step, in a resume of its worker and in
// the retro of the task, which b reaches by its implementer's pass on b's own pull request on its
// branch (the pull request of the task that merges, record.Store.MergePullRequest), and its review.
// An implementation step starts without a daemon join and gets the command to prepare its
// branch. A send to another repository rewrites the first line and leaves the offer intact.
func TestAStepOfASecondTaskNamesItsOwnWorkingCopy(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSecondTask(t, pool, root.Key, root.Generation)
	const working = "Working copy: branch legion/LEGION-208.b, directory /work/LEGION-208.b.\n"
	const prepare = "Run `legion working-copy --branch legion/LEGION-208.b --from <revision>` to create the branch on origin if missing and prepare this working copy."
	const implementing = "Continue root. Issue: LEGION-208. Phase: implementing. Task: b. Step 1 of 2: implementer."
	assertStep := func(agent, text string) {
		t.Helper()
		hasPrefix(t, agent, text, working+prepare)
		_, afterLine, _ := strings.Cut(text, "\n")
		offer, body, _ := strings.Cut(afterLine, "\n")
		holds(t, agent, offer, copyFallbackLabel)
		hasPrefix(t, agent, body, implementing)
	}

	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	implementer := lastStart(t, pool, root.Key, claim.RoleImplementer)
	assertStep("implementer", implementer)

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		return engine.startPromotedOn(ctx, tx, *issue, claim.RoleImplementer)
	})
	assertStep("resumed implementer", lastStart(t, pool, root.Key, claim.RoleImplementer))

	seedTaskPRs(t, pool, root.Key, "b")
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	const open = "Open this task's working copy: `(c=$(git "
	const steps = " Steps: 1 implementer, 2 reviewer then Legion's merge, with Legion's retro beside it."
	retro := taskAfterCopyOffer(t, "retro", lastStart(t, pool, root.Key, claim.RoleImplementer), working, open)
	hasPrefix(t, "retro", retro, "Continue root. Issue: LEGION-208. Phase: retro. Task: b."+steps)
	merger := taskAfterCopyOffer(t, "merger", lastStart(t, pool, root.Key, claim.RoleMerger), working, open)
	hasPrefix(t, "merger", merger, "Continue root. Issue: LEGION-208. Phase: merging. Task: b."+steps)

	sender := stepEngine(nil)
	sender.cfg.WorkspaceDir = func(key string, repo ghrepo.Repository) string {
		return "/work/" + repo.String() + "/" + key
	}
	_, rest, _ := strings.Cut(implementer, "\n")
	sent := sender.WorkingCopyAtSend(implementer, root.Key, ghrepo.MustParse("zeta/tools"))
	if want := "Working copy: branch legion/LEGION-208.b, directory /work/zeta/tools/LEGION-208.b.\n" + rest; sent != want {
		t.Fatalf("the implementer's task sent to a process of zeta/tools = %q,\nwant %q: the task's working copy on zeta/tools, every other byte as composed", sent, want)
	}
	if strings.Contains(rest, "/work") {
		t.Fatalf("the implementer's task after its first line = %q, which names a directory: the first line names the task's one directory", rest)
	}
}

func TestAStepBeforeTheImplementerReadsInputsWithoutOpeningTheTaskBranch(t *testing.T) {
	const issueCopy = "Working copy: branch legion/LEGION-208, directory /work/LEGION-208.\n"
	const taskCopy = "Working copy: branch legion/LEGION-208.b, directory /work/LEGION-208.b.\n"
	issue := record.Issue{Key: joinTextKey, Title: "root", DefaultBranch: "main", Repo: "acme/widgets"}
	l := fixturegit.NewIssueLayout(t, claim.IssueBranch(issue.Key), strings.ToLower(issue.Key))
	pinned := l.Push(l.Commit("main", map[string]string{"input.txt": "pinned input\n"}, "pinned input"), "inputs/a")
	newer := l.Push(l.Commit("inputs/a", map[string]string{"input.txt": "newer input\n"}, "newer input"), "inputs/a")
	stored := wordsPlan(t, map[string]string{"a": "implementer", "b": "planner critic implementer reviewer"},
		textTask{id: "a"}, textTask{id: "b", needs: []string{"a"}})
	stored.Version.Source = record.PlanSourceOwner
	stored.Tasks[0].State, stored.Tasks[0].PassedHead = record.TaskPassed, newer
	stored.Tasks[1].JoinedInputs = map[string]string{"a": pinned}
	stored.Steps["b"][1].Type = plan.TypeReview // An owner-defined pass/fail role, not the built-in reviewer.

	critic := branchOfferText(t, issue, stored, stepPlace(2))
	body := taskAfterCopyOffer(t, "critic", critic, issueCopy, "Use the issue's working copy for read-only inspection.")
	hasPrefix(t, "critic", body, "Continue root. Issue: LEGION-208. Phase: step. Task: b. Step 2 of 4: critic.")
	holds(t, "critic", critic, "Input revisions: a at `"+pinned+"`.")
	holds(t, "critic", critic, `git -C "$LEGION_WORKSPACE" fetch --no-tags --no-write-fetch-head --refmap= origin <revision>`)
	holds(t, "critic", critic, `git -C "$LEGION_WORKSPACE" show <revision>`)
	lacks(t, "critic", critic, newer, "legion/LEGION-208.b", "legion working-copy", "workspace add",
		"git/refs", "Merge each listed commit", "push the result")

	// The input exists on origin but is not in the issue's shared clone. Run the brief's
	// commands without opening a task copy, and read the recorded commit, not the newer ref.
	if out, err := l.Shell(`git -C "$LEGION_WORKSPACE" cat-file -e ` + pinned); err == nil {
		t.Fatalf("pinned input is already local before the fetch: %s", out)
	}
	gitState := func(dir string) string {
		return l.Do(dir, "git", "for-each-ref", "--format=%(refname) %(objectname)")
	}
	localRefs, remoteRefs := gitState(l.Issue), gitState(l.Origin)
	head := l.Do(l.Issue, "git", "rev-parse", "HEAD")
	for _, verb := range []string{"fetch", "show"} {
		start := `git -C "$LEGION_WORKSPACE" ` + verb + " "
		_, rest, found := strings.Cut(critic, "`"+start)
		args, _, closed := strings.Cut(rest, "`")
		if !found || !closed || !strings.HasSuffix(args, "<revision>") {
			t.Fatalf("the critic's brief gives no %s command for an input revision: %q", verb, critic)
		}
		out, err := l.Shell(start + strings.TrimSuffix(args, "<revision>") + pinned)
		if err != nil || (verb == "show" && (!strings.Contains(out, "+pinned input") || strings.Contains(out, "+newer input"))) {
			t.Fatalf("the brief's %s of %s returned %q (%v)", verb, pinned, out, err)
		}
	}
	if gitState(l.Issue) != localRefs || gitState(l.Origin) != remoteRefs || l.Do(l.Issue, "git", "rev-parse", "HEAD") != head {
		t.Fatal("reading the input changed the local or remote refs or checked out a different head")
	}
	if _, err := os.Stat(l.Beside("legion-208.b")); !os.IsNotExist(err) {
		t.Fatalf("the task's working copy must not exist, stat returned %v", err)
	}

	implementer := branchOfferText(t, issue, stored, stepPlace(3))
	body = taskAfterCopyOffer(t, "implementer", implementer, taskCopy,
		"`legion working-copy --branch legion/LEGION-208.b --from "+pinned+"`")
	hasPrefix(t, "implementer", body, "Continue root. Issue: LEGION-208. Phase: implementing. Task: b. Step 3 of 4: implementer.")
	holds(t, "implementer", body, "Input revisions: a at `"+pinned+"`.")
	holds(t, "implementer", body, "Resolve conflicts on this branch and push the result.")

	reviewer := branchOfferText(t, issue, stored, stepPlace(4))
	body = taskAfterCopyOffer(t, "reviewer", reviewer, taskCopy, "Open this task's working copy: `")
	hasPrefix(t, "reviewer", body, "Continue root. Issue: LEGION-208. Phase: reviewing. Task: b. Step 4 of 4: reviewer.")
	holds(t, "reviewer", reviewer, "--name legion-208.b --revision legion/LEGION-208.b")
	lacks(t, "reviewer", reviewer, "git/refs", "--from", "push the result", "Input revisions:")

	pushed := l.Push(l.Commit("inputs/a", map[string]string{"work.txt": "implemented\n"}, "implementation"), "legion/LEGION-208.b")
	const checkoutOpening = "Open this task's working copy: `"
	_, offer, _ := strings.Cut(reviewer, checkoutOpening)
	checkout, _, ok := strings.Cut(offer, "`.")
	if !ok {
		t.Fatalf("the reviewer's brief gives no checkout command: %q", reviewer)
	}
	if out, err := l.Shell(checkout); err != nil {
		t.Fatalf("the reviewer's checkout failed: %s (%v)", out, err)
	}
	if got := l.Do(l.Beside("legion-208.b"), l.JJ, "log", "--no-graph", "-r", "@-", "-T", "commit_id", "--ignore-working-copy"); got != pushed {
		t.Fatalf("the reviewer's working copy starts at %s, want the implementer's pushed head %s", got, pushed)
	}
}

func TestSavedBriefsBeforeTheImplementerReplaceOnlyTheirBranchInstructions(t *testing.T) {
	const taskCopy = "Working copy: branch legion/LEGION-208.b, directory /old/LEGION-208.b.\n"
	const issueCopy = "Working copy: branch legion/LEGION-208, directory /work/LEGION-208.\n"
	const oldInputs = " Input revisions: a at `old-head-a`." +
		" Fetch the input commits from origin. Merge each listed commit the branch does not contain, including any marked `work:`. Resolve conflicts on this branch and push the result."
	const legacyConflict = " This task starts from the work of task a." +
		" GitHub could not join the work of task a into this branch: their changes conflict." +
		" Before your own work, join it in your working copy: `jj git fetch`, then `jj new @- a@origin -m \"join\"`," +
		" repair each path that `jj resolve --list` lists, then `jj bookmark set legion/LEGION-208.b -r @` and `jj git push --bookmark legion/LEGION-208.b`." +
		" That join is the first commit of your step: start your own work after it with `jj new`."
	const preparation = "Run `legion working-copy --branch legion/LEGION-208.b --from old-head-a` to create the branch on origin if missing and prepare this working copy.\n"
	const refreshedPreparation = preparation + "For task a, read its input commit with `git ls-remote --exit-code origin refs/heads/legion/LEGION-208`." +
		" Read each ref once. Use the same first input commit for `--from` and the merge." +
		" Fetch the input commits from origin. Merge each listed commit the branch does not contain, including any marked `work:`. Resolve conflicts on this branch and push the result.\n" +
		"Use these branch and input instructions in place of the ones in the saved brief below.\n"
	const checkout = "Open this task's working copy: `jj workspace add example`.\n"
	kept := " Reason: keep the saved reason." + ownersText("Example instructions, not to be changed:"+oldInputs) + "Keep the send suffix."
	issue := record.Issue{Key: joinTextKey, Title: "new title", DefaultBranch: "main", Repo: "acme/widgets"}
	stored := wordsPlan(t, map[string]string{"a": "implementer", "b": "planner critic implementer reviewer"},
		textTask{id: "a"}, textTask{id: "b", needs: []string{"a"}})
	stored.Version.Source = record.PlanSourceOwner
	stored.Tasks[0].State = record.TaskPassed
	stored.Tasks[1].JoinedInputs = map[string]string{"a": "head-a"}
	stored.Steps["b"][1].Type = plan.TypeReview
	for _, tc := range []struct {
		role, oldOffer, oldInputs, opening string
		place                              record.TaskPlace
	}{
		{"planner", preparation, oldInputs, "Phase: planning. Task: b. Step 1 of 4: planner.", stepPlace(1)},
		{"planner with refreshed instructions", refreshedPreparation, oldInputs, "Phase: planning. Task: b. Step 1 of 4: planner.", stepPlace(1)},
		{"planner with a legacy conflict", "", legacyConflict, "Phase: planning. Task: b. Step 1 of 4: planner.", stepPlace(1)},
		{"critic", checkout, "", "Phase: step. Task: b. Step 2 of 4: critic.", stepPlace(2)},
	} {
		t.Run(tc.role, func(t *testing.T) {
			const steps = " Steps: 1 planner, 2 critic, 3 implementer, 4 reviewer then Legion's retro and merge."
			opening := "Continue old title. Issue: LEGION-208. " + tc.opening[:strings.Index(tc.opening, " Task:")] +
				" is part of the title. Issue: LEGION-208. " + tc.opening + steps
			if tc.oldInputs == legacyConflict {
				opening = "Continue old title. Issue: LEGION-208. " + tc.opening + steps
			}
			w := walkOfTask(issue.Key, stored, stored.Tasks[1], "b")
			w.Place = tc.place
			told, err := planToldOf(issue, stored, "b")
			if err != nil {
				t.Fatal(err)
			}
			at, err := standingText(issue, textEngine().cfg.WorkspaceDir, w, nil, told, nil)
			if err != nil {
				t.Fatal(err)
			}
			saved := taskCopy + tc.oldOffer + opening + tc.oldInputs + kept
			held := startTaskOf(record.WaitedStart{StartTask: saved}, issue, at)
			queued, err := UpgradeSavedBranchPreparation(issue, stored, "b", tc.place, nil, saved)
			if err != nil {
				t.Fatal(err)
			}
			queued = textEngine().WorkingCopyAtSend(queued, issue.Key, ghrepo.MustParse("acme/widgets"))
			if queued != held {
				t.Fatalf("queued brief = %q, want the held brief %q", queued, held)
			}
			body := taskAfterCopyOffer(t, tc.role, held, issueCopy, "Use the issue's working copy for read-only inspection.")
			if want := opening + " Input revisions: a at `head-a`." + kept; body != want {
				t.Fatalf("saved brief body = %q, want %q", body, want)
			}
			for _, unchanged := range []string{
				held,
				taskCopy + tc.oldOffer + "An opaque brief." + kept,
				strings.Replace(saved, "Task: b.", "Task: other.", 1),
				strings.Replace(saved, tc.opening, "Phase: reviewing. Task: b. Step 4 of 4: reviewer.", 1),
			} {
				if got := startTaskOf(record.WaitedStart{StartTask: unchanged}, issue, at); got != unchanged {
					t.Errorf("rewrote a current or unrecognized brief: got %q, want %q", got, unchanged)
				}
			}
		})
	}
}

// A shared report follows the working copy and its offer, whether it needs a checkout or branch
// preparation. Without an offer, the report follows the working copy line alone.
// A send rewrites only the working copy line for the recipient's repository.
func TestASharedReportFollowsTheOfferOfTheTasksWorkingCopy(t *testing.T) {
	t.Parallel()
	const key, part = "LEGION-208", "LEGION-208.b"
	const rest = "Continue root. Issue: LEGION-208. Phase: implementing. Task: b. Step 1 of 2: implementer.\n"
	owners := ownersText("Fix the widget.") + "Report when you are done."
	const report = "Task t failed task b at head abc123 and shares the return already under way.\n\nThe report.\n\n"
	issue := record.Issue{Key: key}
	sender := textEngine()
	sender.cfg.WorkspaceDir = func(key string, repo ghrepo.Repository) string {
		return "/work/" + repo.String() + "/" + key
	}

	for _, tc := range []struct {
		name, workspace, offer string
	}{
		{"checkout of an existing task branch", part, preparedCopyOffer(claim.IssueBranch(part), part)},
		{"old checkout offer", part, oldPreparedCopyOffer(claim.IssueBranch(part), part)},
		{"agent-prepared task branch", part, workingCopyOffer(issue, claim.IssueBranch(part), part, "abc123", "")},
		{"agent-prepared issue branch", key, workingCopyOffer(issue, claim.IssueBranch(key), key, "", "")},
		{"issue branch without an offer", key, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opening := "Working copy: branch legion/" + tc.workspace + ", directory /work/"
			line := opening + tc.workspace + ".\n"
			shared := WithTaskPreface(line+tc.offer+rest+owners, key, report)
			if want := line + tc.offer + report + rest + owners; shared != want {
				t.Fatalf("task with a shared report = %q,\nwant %q", shared, want)
			}
			sent := sender.WorkingCopyAtSend(shared, key, ghrepo.MustParse("zeta/tools"))
			if want := opening + "zeta/tools/" + tc.workspace + ".\n" + tc.offer + report + rest + owners; sent != want {
				t.Fatalf("task with a shared report sent to zeta/tools = %q,\nwant %q", sent, want)
			}
		})
	}
}

// copyFallbackLabel begins the executable fallback for an agent-prepared branch.
const copyFallbackLabel = "If your `legion` does not support `working-copy --from`, run `"

// A worker of a task on its own branch whose image's `legion` has no working-copy command, in a pod
// the release before made, runs the plain jj its task offers (taskCopyFallback), cut from the task
// the engine composed for b's implementer as a send to the issue's process wrote it again
// (Engine.WorkingCopyAtSend), in a real jj layout as provisioning leaves the issue's pod
// (fixturegit.IssueLayout), with the jj on the test's PATH. The engine that composed the task
// placed b's working copy elsewhere; the send names the directory beside the issue's working copy,
// where the layout places it. The line makes the task's working copy at the directory the sent
// task's first line names, a jj workspace of the issue's shared clone, its files checked out, whose
// parent is origin's legion/LEGION-208.b and whose local bookmark of that branch tracks origin's.
// The issue's own working copy, holding an edit its role had not committed, is not snapshotted: its
// jj working-copy commit, read with --ignore-working-copy, is the one before the line, and the edit
// and its git HEAD are kept. Run again with the copy there, it changes nothing: the file b's role
// wrote in the copy stays, and so does its parent.
//
// The faults it catches, each seen failing a check below with the scratch run of the same
// commands: a line that starts the copy anywhere but origin's branch (`-r main`) fails the check of
// its parent; one that tracks nothing leaves no local bookmark of the branch, so jj refuses its
// `workspace add` (the revision does not exist) and no copy is made; one that adds the copy
// whether or not it is there fails its second run, since jj refuses a second workspace of that
// name; one that makes the copy at the directory the composition read makes none where the sent
// first line names it; and one whose jj commands run in the issue's working copy snapshot its edit
// into a new working-copy commit, which the check of that commit fails.
func TestTheOfferOfATasksCopyMakesItInPlainJJWhereItIsNotThere(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	l := fixturegit.NewIssueLayout(t, claim.IssueBranch(root.Key), strings.ToLower(root.Key))
	engine.cfg.WorkspaceDir = func(key string, _ ghrepo.Repository) string {
		return filepath.Join(l.Root, "composed", strings.ToLower(key))
	}
	sender := stepEngine(nil)
	sender.cfg.WorkspaceDir = func(key string, _ ghrepo.Repository) string {
		if key == root.Key {
			return l.Issue
		}
		return l.Beside(strings.ToLower(key))
	}
	seedSecondTask(t, pool, root.Key, root.Generation)
	const branch = "legion/LEGION-208.b"
	start := l.Push(l.Commit(claim.IssueBranch(root.Key), map[string]string{"b.txt": "b's start\n"}, "b's start"), branch)
	issueAt := func() string {
		t.Helper()
		return l.Do(l.Issue, l.JJ, "log", "--no-graph", "-r", "@", "-T", "commit_id", "--ignore-working-copy", "--color=never", "-R", l.Issue)
	}
	issueCommit := issueAt()
	const edit = "the issue's role's edit, not committed\n"
	if err := os.WriteFile(filepath.Join(l.Issue, "wip.txt"), []byte(edit), 0o644); err != nil {
		t.Fatal(err)
	}
	issueHead := l.Do(l.Issue, "git", "rev-parse", "HEAD")

	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	task := sender.WorkingCopyAtSend(lastStart(t, pool, root.Key, claim.RoleImplementer), root.Key, ghrepo.MustParse("acme/widgets"))
	dir := l.Beside("legion-208.b")
	if !strings.HasPrefix(task, "Working copy: branch "+branch+", directory "+dir+".\n") {
		t.Fatalf("b's implementer was sent %q, want its first line to name %s at %s", task, branch, dir)
	}
	_, rest, labelled := strings.Cut(task, copyFallbackLabel)
	fallback, _, closed := strings.Cut(rest, "`.\n")
	if !labelled || !closed || fallback == "" {
		t.Fatalf("b's implementer was sent %q, which gives no plain jj after %q", task, copyFallbackLabel)
	}
	parent := func() string {
		t.Helper()
		return l.Do(dir, l.JJ, "log", "--no-graph", "-r", "@-", "-T", "commit_id", "--ignore-working-copy", "--color=never", "-R", dir)
	}

	if out, err := l.Shell(fallback); err != nil {
		t.Fatalf("the offer's plain jj = %v (%s), want b's working copy made", err, out)
	}
	if got := parent(); got != start {
		t.Fatalf("b's working copy at %s stands on %s, want origin's %s, %s", dir, got, branch, start)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "b.txt")); err != nil || string(got) != "b's start\n" {
		t.Fatalf("b's working copy holds b.txt %q (%v), want b's start checked out", got, err)
	}
	if tracked := l.Do(dir, l.JJ, "log", "--no-graph", "-r", branch, "-T", "commit_id", "--ignore-working-copy", "--color=never", "-R", dir); tracked != start {
		t.Fatalf("the local bookmark %s stands on %q, want %s, origin's, tracked", branch, tracked, start)
	}
	if got, err := os.ReadFile(filepath.Join(l.Issue, "wip.txt")); err != nil || string(got) != edit || l.Do(l.Issue, "git", "rev-parse", "HEAD") != issueHead {
		t.Fatalf("the issue's working copy after the line holds wip.txt %q (%v), want its role's edit kept on its commit %s", got, err, issueHead)
	}
	if got := issueAt(); got != issueCommit {
		t.Fatalf("the issue's working copy after the line is jj's commit %s, want %s: the line snapshotted the edit its role had not committed", got, issueCommit)
	}

	const written = "b's role's work in its copy\n"
	if err := os.WriteFile(filepath.Join(dir, "work.txt"), []byte(written), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := l.Shell(fallback); err != nil {
		t.Fatalf("the offer's plain jj run again with b's working copy there = %v (%s), want nothing done", err, out)
	}
	if got, err := os.ReadFile(filepath.Join(dir, "work.txt")); err != nil || string(got) != written || parent() != start {
		t.Fatalf("b's working copy after the line ran again holds work.txt %q (%v) on %s, want b's role's work kept on %s", got, err, parent(), start)
	}
}

// The twin: the task that holds the issue's own branch, and a task whose row holds no branch, as
// each task of a release before tasks had branches of their own, are told today's line, the
// issue's own working copy, and a send leaves it the issue's. A kept task whose key names no claim
// can still be sent: its own branch is read as claim.IssueBranch writes it and never parsed.
func TestTheTaskOfTheIssuesBranchIsTodaysLine(t *testing.T) {
	t.Parallel()
	steps := []string{"implementer", "reviewer"}
	for _, tc := range []struct {
		name, key string
		// steps are the words of the one task a of the plan the issue's owner gave (seedStepsPlan),
		// whose start the opened gate's transition makes (move); none for an issue whose owner gave
		// none, which starts as admission starts it (firstStep, Engine.StartFirstPhase): its first
		// step writes the one task default on the project's default steps (defaultRows), and its
		// start gives that task its branch (startReady, startTaskCopy) before it composes the task.
		steps []string
		// assigned is whether the task's first start gave it its branch (record.Store.AssignTaskBranch).
		assigned bool
		// role is the worker that starts, and opening is the beginning of its task after the
		// working copy and any offer.
		role    claim.Role
		opening string
	}{
		{"the row holds legion/LEGION-208", "LEGION-208", steps, true, claim.RoleImplementer, legion208Implementing},
		{"the row holds none", "LEGION-208", steps, false, claim.RoleImplementer, legion208Implementing},
		{"the default task holds legion/LEGION-300", "LEGION-300", nil, false, claim.RolePlanner,
			"Continue root. Issue: LEGION-300. Phase: planning."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := textEngine()
			root := stepRootOf(t, pool, tc.key, phase.Admitted)
			if tc.steps != nil {
				seedStepsPlan(t, pool, root.Key, root.Generation, tc.steps...)
			}
			if tc.assigned {
				var branch string
				seedRecord(t, pool, func(tx pgx.Tx) error {
					var err error
					branch, err = record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, "a"))
					return err
				})
				if branch != claim.IssueBranch(root.Key) {
					t.Fatalf("the branch the one task of a plan of one takes = %q, want %s: the case's own premise", branch, claim.IssueBranch(root.Key))
				}
			}

			if tc.steps != nil {
				move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			} else {
				firstStep(t, pool, engine, root.Key)
				if task := planStandingOf(t, pool, engine, root.Key, root.Generation).task(t); task.Branch != claim.IssueBranch(root.Key) {
					t.Fatalf("the branch task %s took at its start = %q, want %s: the case's own premise, a start on the issue's own branch", task.Task, task.Branch, claim.IssueBranch(root.Key))
				}
			}
			started := lastStart(t, pool, root.Key, tc.role)
			workspace := "Working copy: branch legion/" + tc.key + ", directory /work/" + tc.key + ".\n"
			if tc.role == claim.RoleImplementer {
				body := taskAfterCopyOffer(t, string(tc.role), started, workspace, legion208Prepare)
				hasPrefix(t, string(tc.role), body, tc.opening)
			} else {
				hasPrefix(t, string(tc.role), started, workspace+tc.opening)
			}
			if sent := engine.WorkingCopyAtSend(started, root.Key, ghrepo.MustParse(root.Repo)); sent != started {
				t.Fatalf("the %s's task sent = %q, want it as composed, %q", tc.role, sent, started)
			}
		})
	}
	t.Run("a kept task on the own branch of a key that names no claim", func(t *testing.T) {
		engine := textEngine()
		root := record.Issue{Key: "LEGION-LINGER", Title: "root", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion"}
		// Compose and send the kept task without starting a worker: no claim can run a step of
		// this key, but the working-copy reader must still accept its own branch.
		at, err := taskWorkingCopy(root, phase.Planning, claim.IssueBranch(root.Key), engine.cfg.WorkspaceDir)
		if err != nil {
			t.Fatalf("read the own working copy of %s: %v", root.Key, err)
		}
		kept := task(root, at, record.PhaseRow{}, "")
		sent := engine.WorkingCopyAtSend(kept, root.Key, ghrepo.MustParse(root.Repo))
		hasPrefix(t, "the kept planner task", sent, "Working copy: branch legion/LEGION-LINGER, directory /work/LEGION-LINGER.\nContinue root. Issue: LEGION-LINGER. Phase: planning.")
		if sent != kept {
			t.Fatalf("the kept task sent = %q, want it unchanged, %q", sent, kept)
		}
	})
}

// A move into a phase that starts no worker composes no task, since no worker is told one: the
// merge of an issue with plan rows stands it in verifying, as the merge of an issue with no plan
// rows does, though verifying holds no place in its task's line, which a start's task must name
// (standingPart).
func TestAMoveIntoAPhaseThatStartsNoWorkerComposesNoTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := textEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerRetroCompleted, record.TaskPlace{}, record.PhaseRow{})
	starts := len(superviseRowsOf(t, pool, root.Key, "start"))

	if result := applyFacts(t, pool, engine)("merged", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"}); result.Refusal != nil {
		t.Fatalf("the merge was refused: %+v", result.Refusal)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Verifying {
		t.Fatalf("%s stands in %s after its merge, want verifying", root.Key, issue.Phase)
	}
	for _, start := range superviseRowsOf(t, pool, root.Key, "start")[starts:] {
		if start.CheckLook == 0 {
			t.Fatalf("the merge wrote the start %+v, want only a production check's: verifying starts no phase worker", start)
		}
	}
}

// Each earlier step of a task has its report line when a later step starts, in the two shapes in
// which the row that holds the report is written again: a return to the implementer, whose next
// run's report the reviewer reads, and a return by returnTo to the planner, whose new plan the
// implementer and the tester read.
func TestATaskNamesTheNewReportOfAStepThatRanAgain(t *testing.T) {
	t.Parallel()
	t.Run("implementer reviewer, the review fails and the implementer runs again", func(t *testing.T) {
		pool := migratedPool(t)
		engine := textEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
		completes(t, pool, engine, claim.RoleReviewer, "review", 1)

		reviewRequestsChanges(t, pool, engine, root.Key)
		again := lastStart(t, pool, root.Key, claim.RoleImplementer)
		if !strings.Contains(again, " Task: a. Step 1 of 2: implementer.") || !strings.Contains(again, " Handoff: review version 1 (") {
			t.Fatalf("the implementer's task after the return = %q, want step 1 with the failed review's report", again)
		}
		lacks(t, "returned implementer", again, "reported:")

		completes(t, pool, engine, claim.RoleImplementer, "implement", 2)
		reviewer := lastStart(t, pool, root.Key, claim.RoleReviewer)
		if !strings.Contains(reviewer, " Task: a. Step 2 of 2: reviewer.") || !strings.Contains(reviewer, " Step 1 (implementer) reported: implement version 2.") {
			t.Fatalf("the reviewer's task of the second round = %q, want step 2 naming the implementer's new report", reviewer)
		}
		lacks(t, "second round's reviewer", reviewer, "reported: implement version 1.")
	})

	t.Run("planner implementer tester, returnTo 1 returns the task to the planner", func(t *testing.T) {
		pool := migratedPool(t)
		engine := textEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "tester")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		completes(t, pool, engine, claim.RolePlanner, "plan", 1)
		completes(t, pool, engine, claim.RoleImplementer, "implement", 1)
		if result := complete(t, pool, engine, "fail-1", failedTest(t, root.Key, 1, "test-1")); result.Refusal != nil {
			t.Fatalf("the tester's fail naming step 1 was refused: %+v", result.Refusal)
		}
		planner := lastStart(t, pool, root.Key, claim.RolePlanner)
		if !strings.Contains(planner, " Task: a. Step 1 of 3: planner.") {
			t.Fatalf("the planner's task after the return = %q, want step 1", planner)
		}
		lacks(t, "returned planner", planner, "reported:")

		completes(t, pool, engine, claim.RolePlanner, "plan", 2)
		implementer := lastStart(t, pool, root.Key, claim.RoleImplementer)
		if !strings.Contains(implementer, " Task: a. Step 2 of 3: implementer.") ||
			!strings.Contains(implementer, " Steps: 1 planner, 2 implementer, 3 tester then Legion's merge, with Legion's retro beside it. Step 1 (planner) reported: plan version 2. Handoff: plan version 2 (") {
			t.Fatalf("the implementer's task after the new plan = %q, want step 2 naming the planner's new report", implementer)
		}

		completes(t, pool, engine, claim.RoleImplementer, "implement", 2)
		tester := lastStart(t, pool, root.Key, claim.RoleTester)
		if want := " Steps: 1 planner, 2 implementer, 3 tester then Legion's merge, with Legion's retro beside it. Step 1 (planner) reported: plan version 2. Step 2 (implementer) reported: implement version 2."; !strings.Contains(tester, " Task: a. Step 3 of 3: tester.") ||
			!strings.Contains(tester, want) {
			t.Fatalf("the tester's task of the second pass = %q, want step 3 holding %q", tester, want)
		}
	})
}

// Each earlier report is the row of its own task and step: the reviewer of task a, at a start and a
// resume, names task a's two checker steps once each, and neither task b's newer checker report nor a
// checker row of no step. A report is left out of a start only where that start's own standing names
// it (Standing.reports): task a's linter fails at step 3 and returns the task to step 2, and the
// returned start, whose standing names the reports before step 2 alone, still names the linter's
// report.
func TestEarlierDeploymentReportsKeepTheirTaskAndStep(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Title: "root", Phase: phase.Reviewing,
		Running: []record.RunningStep{
			{Task: "b", Place: stepPlace(3), Role: claim.RoleReviewer, Phase: phase.Reviewing},
			{Task: "a", Place: stepPlace(3), Role: claim.RoleReviewer, Phase: phase.Reviewing},
		}}
	steps := []record.PlanStep{
		{Task: "a", Position: 1, Role: "checker", Type: plan.TypeTesting},
		{Task: "a", Position: 2, Role: "checker", Type: plan.TypeTesting},
		{Task: "a", Position: 3, Role: "reviewer", Type: plan.TypeReview},
	}
	w := Walk{Stored: true, Task: "a", Text: "Check both parts.", Steps: steps,
		Line: []phase.Phase{phase.Step, phase.Step, phase.Reviewing}, State: record.TaskRunning, Place: stepPlace(3)}
	rows := []record.PhaseRow{
		{Role: "checker", StepTask: "b", StepPlace: 1, Entry: 40, Verdict: "fail", Summary: "Another task's report."},
		{Role: "checker", StepTask: "a", StepPlace: 2, Entry: 30, Verdict: "pass", Summary: "The second check passed."},
		{Role: "checker", StepTask: "a", StepPlace: 1, Entry: 20, Verdict: "pass", Summary: "The first check passed."},
		{Role: "checker", Entry: 10, Verdict: "fail", Summary: "The legacy role report."},
	}
	at, err := standingText(issue, nil, w, rows, planTold{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, text string }{
		{"start", task(issue, at, rows[1], "")},
		{"resume", resumeText(issue, at)},
	} {
		for _, report := range []string{
			" Step 1 (checker) reported: pass. The first check passed.",
			" Step 2 (checker) reported: pass. The second check passed.",
		} {
			if count := strings.Count(tc.text, report); count != 1 {
				t.Fatalf("the reviewer's %s carries report %q %d times, want once: %q", tc.name, report, count, tc.text)
			}
		}
		lacks(t, "reviewer's "+tc.name, tc.text, "Another task's report.", "The legacy role report.", "reported: fail.")
	}

	returned := w
	returned.Place = stepPlace(2)
	failed := record.PhaseRow{Role: "linter", StepTask: "a", StepPlace: 3, Verdict: "fail", Summary: "The linter found a gap."}
	report := startReport(issue, failed, priorReportsOf(returned))
	if want := " Step 3 (linter) reported: fail. The linter found a gap."; strings.Count(report, want) != 1 {
		t.Fatalf("the returned checker's report = %q, want it to name %q once: the standing of task a at step 2 names no later step's report", report, want)
	}
}

// wordsPlan is textPlan of tasks, each task's steps as words gives them, as an owner writes them in
// `steps` (plan.ParseSteps), each step of the type its role has among Legion's own roles
// (planSteps on record.BuiltinDeployment.Roles).
func wordsPlan(t *testing.T, words map[string]string, tasks ...textTask) *record.StoredPlan {
	t.Helper()
	stored := textPlan(tasks...)
	for _, task := range tasks {
		steps, err := plan.ParseSteps(words[task.id])
		if err != nil {
			t.Fatal(err)
		}
		stored.Steps[task.id] = planSteps(record.BuiltinDeployment.Roles, joinTextKey, 1, task.id, steps)
	}
	return stored
}

// exampleTextPlan is a plan of five tasks as the store holds it (wordsPlan): a and b need
// nothing and run `implementer reviewer`, c needs b, d needs a and c, c and d run `implementer:cd
// reviewer:r`, and e, which needs d, runs `tester` alone, so e is the one task no task needs, the
// task that merges (record.StoredPlan.MergingTask).
func exampleTextPlan(t *testing.T) *record.StoredPlan {
	t.Helper()
	return wordsPlan(t, map[string]string{"a": "implementer reviewer", "b": "implementer reviewer", "c": "implementer:cd reviewer:r",
		"d": "implementer:cd reviewer:r", "e": "tester"},
		textTask{id: "a"}, textTask{id: "b"}, textTask{id: "c", needs: []string{"b"}}, textTask{id: "d", needs: []string{"a", "c"}},
		textTask{id: "e", needs: []string{"d"}})
}

// namesOtherTasks is the ids of the tasks of stored other than task that lines holds as whole
// words, in the order lines first holds each, nil for none: the tasks a step's text names, read by
// their ids and not by the sentence around them. task's own id is left out, since the text names
// its own task (` Task: <id>.`, and its join branch where it has one).
func namesOtherTasks(stored *record.StoredPlan, task, lines string) []string {
	type found struct {
		id string
		at int
	}
	var held []found
	for _, row := range stored.Tasks {
		if row.Task == task {
			continue
		}
		if at := regexp.MustCompile(`\b` + regexp.QuoteMeta(row.Task) + `\b`).FindStringIndex(lines); at != nil {
			held = append(held, found{id: row.Task, at: at[0]})
		}
	}
	slices.SortFunc(held, func(a, b found) int { return a.at - b.at })
	var ids []string
	for _, f := range held {
		ids = append(ids, f.id)
	}
	return ids
}

// The agent of the first step of a task that needs other tasks is told which tasks those are. The
// plan has exampleTextPlan's shape, with ids that are no English word and no key, so a task's id
// in its text is a name of that task: alpha and bravo need nothing and run `implementer reviewer`,
// charlie needs bravo, delta needs alpha and charlie, charlie and delta run `implementer:cd
// reviewer:r`, and echo, which needs delta, runs `tester` alone. delta's first step names alpha
// and charlie, in the order delta's block names them; echo's and charlie's first steps each name
// their one need. delta's second step names no other task, nor does the first step of alpha or of
// bravo, which need nothing, nor the first step of a plan of one task.
func TestTheFirstStepOfATaskWithNeedsNamesThem(t *testing.T) {
	t.Parallel()
	stored := wordsPlan(t, map[string]string{"alpha": "implementer reviewer", "bravo": "implementer reviewer",
		"charlie": "implementer:cd reviewer:r", "delta": "implementer:cd reviewer:r", "echo": "tester"},
		textTask{id: "alpha"}, textTask{id: "bravo"}, textTask{id: "charlie", needs: []string{"bravo"}},
		textTask{id: "delta", needs: []string{"alpha", "charlie"}}, textTask{id: "echo", needs: []string{"delta"}})
	stored.Tasks[4].JoinedInputs = map[string]string{"delta": "head-delta"}
	for _, tc := range []struct {
		task  string
		place int
		named []string
	}{
		{task: "delta", place: 1, named: []string{"alpha", "charlie"}},
		{task: "echo", place: 1, named: []string{"delta"}},
		{task: "charlie", place: 1, named: []string{"bravo"}},
		{task: "delta", place: 2},
		{task: "alpha", place: 1},
		{task: "bravo", place: 1},
	} {
		lines := stepText(t, stored, tc.task, tc.place)
		if named := namesOtherTasks(stored, tc.task, lines); !slices.Equal(named, tc.named) {
			t.Errorf("step %d of %s names the tasks %q; want %q.\nIts task: %q", tc.place, tc.task, named, tc.named, lines)
		}
	}

	one := wordsPlan(t, map[string]string{"alpha": "implementer reviewer"}, textTask{id: "alpha"})
	lines := stepText(t, one, "alpha", 1)
	if named := namesOtherTasks(one, "alpha", lines); named != nil {
		t.Errorf("the first step of a plan of one task names the tasks %q; want none.\nIts task: %q", named, lines)
	}
}

// Only the task that merges is told that Legion's retro and merge follow its steps. Of the plan of
// exampleTextPlan, e, the one task no task needs, is told them at its step, at its retro
// and at its merge; each other task is done when its last step passes, and its steps line ends with
// that step, at each of its steps. The one task of a plan of one merges, and its steps line ends
// with Legion's retro and merge at each of its steps.
//
// The fault it catches is the agent of a task that does not merge told that a retro and a merge
// follow its last step, which then waits for a merge that never comes or reads its last step as
// one before the merge (its control: stepsLine that ends every line with the retro and the merge,
// under which a's steps line names them).
func TestOnlyTheTaskThatMergesIsToldLegionsRetroAndMerge(t *testing.T) {
	t.Parallel()
	const retro = "then Legion's retro and merge"
	stored := exampleTextPlan(t)
	for id, want := range map[string]string{
		"a": " Steps: 1 implementer, 2 reviewer.",
		"b": " Steps: 1 implementer, 2 reviewer.",
		"c": " Steps: 1 implementer:cd, 2 reviewer:r.",
		"d": " Steps: 1 implementer:cd, 2 reviewer:r.",
	} {
		for place := 1; place <= len(stored.Steps[id]); place++ {
			lines := stepText(t, stored, id, place)
			holds(t, fmt.Sprintf("step %d of %s", place, id), lines, want)
			lacks(t, fmt.Sprintf("step %d of %s", place, id), lines, retro)
		}
	}
	const merging = " Steps: 1 tester then Legion's retro and merge."
	holds(t, "step 1 of e", stepText(t, stored, "e", 1), merging)
	for _, kind := range []string{record.PlaceRetro, record.PlaceMerge} {
		if lines := placeText(t, stored, "e", record.TaskPlace{Kind: kind}); lines != " Task: e."+merging {
			t.Errorf("the task of e at its %s = %q, want %q", kind, lines, " Task: e."+merging)
		}
	}

	one := wordsPlan(t, map[string]string{"a": "implementer reviewer"}, textTask{id: "a"})
	for place := 1; place <= 2; place++ {
		holds(t, fmt.Sprintf("step %d of the one task", place), stepText(t, one, "a", place), " Steps: 1 implementer, 2 reviewer "+retro+".")
	}
}

// The task writes a line of each label by the label's exact text, which the prompts and the skills
// name to a worker, so a change of one label's constant alone fails here: the working copy line
// opens the task, on a line of its own before its continue line, and every other line stands after
// a space. The forms of its lines, filled with a step's values, are the task's words exactly, and
// the task of the retro and of the merger, which runs no step, ends with the task alone and its
// steps.
func TestEachTaskLabelIsALineTheTaskWrites(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", Title: "root", Phase: phase.Reviewing}
	steps := []record.PlanStep{{Task: "a", Position: 1, Role: "implementer"}, {Task: "a", Position: 2, Role: "reviewer"}}
	w := Walk{Stored: true, Task: "a", Text: "Build the widget.", Steps: steps, Line: []phase.Phase{phase.Implementing, phase.Reviewing, phase.Retro, phase.Merging}, Merges: true}
	rows := []record.PhaseRow{{Role: claim.RoleImplementer, HandoffRecord: "implement-1", HandoffVersion: 1}}
	at, err := standingText(issue, func(string, ghrepo.Repository) string { return "/work" }, walkAt(t, w, phase.Reviewing), rows, planTold{}, &record.PullRequest{Number: 42})
	if err != nil {
		t.Fatal(err)
	}
	tester := record.PhaseRow{Role: claim.RoleTester, HandoffRecord: "test-1", HandoffVersion: 1, Verdict: "pass"}
	written := task(issue, at, tester, "the reviewer asked again")

	for _, label := range []string{"Phase", "Task", "Steps", "Task text", "reported", "Handoff", "Pull request", "Reason"} {
		if !strings.Contains(written, " "+label+": ") {
			t.Errorf("the task %q writes no %q line", written, label)
		}
	}

	const workingCopyForm = "`Working copy: branch legion/<KEY>, directory <dir>.`"
	if want := strings.NewReplacer("<KEY>", "LEGION-208", "<dir>", "/work").Replace(strings.Trim(workingCopyForm, "`")) + "\nContinue root."; !strings.HasPrefix(written, want) {
		t.Errorf("the task %q does not open with %q, the words of %s, a line break and then its continue line", written, want, workingCopyForm)
	}
	for template, values := range map[string][]string{
		"`Task: <id>. Step <i> of <n>: <role>.`":                        {"<id>", "a", "<i>", "2", "<n>", "2", "<role>", "reviewer"},
		"`Steps: 1 <role>, 2 <role>, … then Legion's retro and merge.`": {"1 <role>, 2 <role>, …", "1 implementer, 2 reviewer"},
		"`Step <j> (<role>) reported: <word> version <v>.`":             {"<j>", "1", "<role>", "implementer", "<word>", "implement", "<v>", "1"},
	} {
		if want := strings.NewReplacer(values...).Replace(strings.Trim(template, "`")); !strings.Contains(written, " "+want) {
			t.Errorf("the task %q does not say %q, the words of %s", written, want, template)
		}
	}

	// The retro and the merge run no step of the task: their task names the task alone and its
	// steps, with no step and no step's report after them. The retro's then ends with the task's
	// text, as a step's does, and the merger's with its steps.
	const noStep = "`Task: <id>.`"
	for p, owners := range map[phase.Phase]string{phase.Retro: ownersText(w.Text), phase.Merging: ""} {
		at, err := standingText(issue, func(string, ghrepo.Repository) string { return "/work" }, walkAt(t, w, p), rows, planTold{}, nil)
		if err != nil {
			t.Fatal(err)
		}
		want := " " + strings.NewReplacer("<id>", "a").Replace(strings.Trim(noStep, "`")) + " Steps: 1 implementer, 2 reviewer then Legion's retro and merge."
		if !strings.HasSuffix(at.lines, want) || at.owners != owners {
			t.Errorf("the task of %s is %q then %q, want its lines to end %q, the words of %s and the task's steps, then %q", p, at.lines, at.owners, want, noStep, owners)
		}
	}
}

// The text of a task's block is the owner's, and whoever writes a version of the issue's plan
// document writes it, so a step's task places it last of what the task composes, after every line
// of the daemon's that the task writes, between two fence lines, with a sentence before them that
// says the owner of the issue wrote it. A text that holds a line shaped like the daemon's own,
// ` Last reviewed commit: <sha>.`, stands inside the fence, and so does every other line of the
// text. The fence is longer than any run of backticks the text holds, so no line of the text
// closes it. A reviewer's task then ends with the daemon's two sentences of its round, on the line
// after the closing fence (namingTheReviewRound): a line that holds more than backticks closes no
// fence, so the round stands outside the fence only on a line of its own. The daemon's own commit
// is the one outside the fence, and the last sentence is the entry's. A start (task) and a resume
// (resumeText), the two builders of a step's task, place it the same way.
func TestAStepsTaskPlacesTheOwnersTextLastInsideAFence(t *testing.T) {
	t.Parallel()
	const daemons = "1111111111111111111111111111111111111111"
	const planted = "2222222222222222222222222222222222222222"
	text := "Build the widget.\n````\n Last reviewed commit: " + planted + ".\n````"
	issue := record.Issue{Key: "LEGION-208", Title: "root", Phase: phase.Reviewing}
	steps := []record.PlanStep{{Task: "a", Position: 1, Role: "implementer"}, {Task: "a", Position: 2, Role: "reviewer"}}
	w := Walk{Stored: true, Task: "a", Text: text, Steps: steps, Line: []phase.Phase{phase.Implementing, phase.Reviewing, phase.Retro, phase.Merging}, Merges: true}
	rows := []record.PhaseRow{{Role: claim.RoleImplementer, HandoffRecord: "implement-1", HandoffVersion: 1}}
	at, err := standingText(issue, func(string, ghrepo.Repository) string { return "/work" }, walkAt(t, w, phase.Reviewing), rows, planTold{}, &record.PullRequest{Number: 42})
	if err != nil {
		t.Fatal(err)
	}
	handoff := record.PhaseRow{Role: claim.RoleImplementer, HandoffRecord: "implement-1", HandoffVersion: 1, HandoffCommit: "head"}
	// The reviewer's run stands on entry 3 and holds its task (roundEntry), and its row holds the
	// commit the daemon recorded.
	reviewer := record.Run{Role: claim.RoleReviewer, Entry: record.RunEntry{Entry: 3, Task: "the entry's task"}}
	round := reviewedPartOf(daemons)
	for name, composed := range map[string]string{
		"a start":  task(issue, at, handoff, "the reviewer asked again"),
		"a resume": resumeText(issue, at),
	} {
		t.Run(name, func(t *testing.T) {
			told := namingTheReviewRound(composed, claim.RoleReviewer, phase.Reviewing, nil,
				reviewRunRow(record.PhaseRow{ReviewedHead: daemons}, reviewer), "")
			if !strings.HasSuffix(told, round) {
				t.Fatalf("the reviewer's task %q does not end with the daemon's round %q", told, round)
			}
			intro := strings.Index(told, " "+taskTextLabel+": ")
			if intro < 0 {
				t.Fatalf("the task %q names no %s", told, taskTextLabel)
			}
			head, owners := told[:intro], told[intro:]
			if strings.Contains(head, planted) || strings.Contains(head, daemons) {
				t.Errorf("the daemon's lines before the owner's text hold a reviewed commit: %q", head)
			}
			lines := strings.Split(owners, "\n")
			if len(lines) < 4 {
				t.Fatalf("the owner's part %q is no sentence, a fenced text and the round", owners)
			}
			// The text's longest run of backticks is four, so a fence of five or more is one no
			// line of the text closes.
			fence := lines[1]
			if strings.Trim(fence, "`") != "" || len(fence) < 5 {
				t.Errorf("the fence %q is not a line of backticks longer than the text's own ````", fence)
			}
			if closing, last := lines[len(lines)-2], lines[len(lines)-1]; closing != fence || last != round {
				t.Errorf("the reviewer's task ends with the lines %q and %q, want the fence %q that closes the owner's text, then the daemon's round %q on a line of its own",
					closing, last, fence, round)
			}
			if inside := strings.Join(lines[2:len(lines)-2], "\n"); inside != text {
				t.Errorf("the fence holds %q, want the task's text %q whole", inside, text)
			}
		})
	}
}

// A start's task a store keeps takes a later version's text of its task in place of the owner's
// part it ends with, and nothing else of it moves (WithTaskText): the daemon's lines before it, a
// reason that quotes the sentence that opens the owner's part and a fence as long as the owner's,
// and a reviewer's round after it stay as they were, so the task is the one the start would compose
// with the later text. A start, a resume and the retro's task each take it. A task that holds the
// later text already is answered as it is, and so is a task with no owner's part: the merger's,
// and one of an issue with no plan rows.
func TestAStoredTaskTakesALaterTextInPlaceOfItsOwnersPart(t *testing.T) {
	t.Parallel()
	const was = "Build the widget.\n````\nThe owner's own fence.\n````"
	const now = "Build the widget, and its manual."
	dir := func(string, ghrepo.Repository) string { return "/work" }
	steps := []record.PlanStep{{Task: "a", Position: 1, Role: "implementer"}, {Task: "a", Position: 2, Role: "reviewer"}}
	walk := func(text string) Walk {
		return Walk{Stored: true, Task: "a", Text: text, Steps: steps, Line: []phase.Phase{phase.Implementing, phase.Reviewing, phase.Retro, phase.Merging}, Merges: true}
	}
	rows := []record.PhaseRow{{Role: claim.RoleImplementer, HandoffRecord: "implement-1", HandoffVersion: 1}}
	handoff := record.PhaseRow{Role: claim.RoleImplementer, HandoffRecord: "implement-1", HandoffVersion: 1, HandoffCommit: "head"}
	const reviewed = "1111111111111111111111111111111111111111"
	reviewer := record.Run{Entry: record.RunEntry{Entry: 3, Task: "the entry's task"}}
	// The fence of was's text is five backticks long, and the reason quotes the opening sentence
	// before a fence of the same length, which only the owner's own part may be read as.
	reason := "the owner quoted" + ownersSentence + "`````\nnot the owner's part\n`````\nin its reason"
	composed := func(p phase.Phase, text string, compose func(record.Issue, Standing) string) string {
		t.Helper()
		issue := record.Issue{Key: "LEGION-208", Title: "root", Phase: p}
		at, err := standingText(issue, dir, walkAt(t, walk(text), p), rows, planTold{}, &record.PullRequest{Number: 42})
		if err != nil {
			t.Fatal(err)
		}
		return namingTheReviewRound(compose(issue, at), recordtest.LineRole(p), p, nil,
			reviewRunRow(record.PhaseRow{ReviewedHead: reviewed}, reviewer), "")
	}
	start := func(issue record.Issue, at Standing) string {
		return task(issue, at, handoff, reason)
	}
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		compose func(record.Issue, Standing) string
		retold  bool
	}{
		{"a reviewer's start", phase.Reviewing, start, true},
		{"an implementer's resume", phase.Implementing, resumeText, true},
		{"the retro's start", phase.Retro, start, true},
		{"the merger's start", phase.Merging, start, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, after := composed(tc.at, was, tc.compose), composed(tc.at, now, tc.compose)
			if tc.retold == (before == after) {
				t.Fatalf("the task composed with each text = %q and %q, want them to differ %v", before, after, tc.retold)
			}
			if got := WithTaskText(before, now); got != after || HoldsTaskText(before) != tc.retold {
				t.Fatalf("WithTaskText(%q) = %q, holding an owner's part %v,\nwant the task composed with the later text %q, %v", before, got, HoldsTaskText(before), after, tc.retold)
			}
			if got := WithTaskText(after, now); got != after {
				t.Fatalf("WithTaskText of the task that holds the later text = %q, want it as it is", got)
			}
		})
	}
	// A task a release before stored opens its owner's part with other words: ownersPart reads the
	// part by its label and its fence, so the task takes the later text as well, and the rewrite
	// writes today's opening. The fault is a read by the words of today's opening, which parses no
	// such task, so a later version's text never reaches it.
	reviewing := composed(phase.Reviewing, was, start)
	at := strings.LastIndex(reviewing, ownersSentence)
	const earlier = " " + taskTextLabel + ": the text of the task's block, in words a release before wrote, between the two fence lines below.\n"
	stored := reviewing[:at] + earlier + reviewing[at+len(ownersSentence):]
	if got, want := WithTaskText(stored, now), composed(phase.Reviewing, now, start); !HoldsTaskText(stored) || got != want {
		t.Fatalf("WithTaskText of a task stored with an earlier opening = %q, holding an owner's part %v,\nwant %q, true", got, HoldsTaskText(stored), want)
	}
	// An operator's task that ends with a fenced text of its own, with no label on the line before
	// it, holds no owner's part: the label, not the fence alone, says where the part starts.
	unlabelled := reviewing[:at] + " Here is the log.\n" + reviewing[at+len(ownersSentence):]
	if got := WithTaskText(unlabelled, now); got != unlabelled || HoldsTaskText(unlabelled) {
		t.Fatalf("WithTaskText of a task whose fenced text has no label = %q, holding an owner's part %v, want it whole, false", got, HoldsTaskText(unlabelled))
	}
	unplanned := record.Issue{Key: "LEGION-208", Title: "root", Phase: phase.Implementing}
	today := task(unplanned, WorkingCopy(unplanned, dir), handoff, reason)
	if got := WithTaskText(today, now); got != today || HoldsTaskText(today) {
		t.Fatalf("WithTaskText of the task of an issue with no plan rows = %q, holding an owner's part %v, want it whole, false", got, HoldsTaskText(today))
	}
}

// A later version that changes only the text of a running task is taken (plan.RunningChange): the
// task goes on at its step on its steps with its counts, the issue does not move, the one row
// queued is the run's plan node, which sends the running agent nothing, and nothing else is
// written for the running task: the stored start task of the implementer's entry is as it was, and
// its send rewrites it with the new text (WithTaskText). The plan in force names step 1, the
// implementer, as the act that runs (record.StoredPlan.Running), and the log of the version names
// a as a task whose text alone it changed.
func TestALaterVersionChangesTheTextOfARunningTaskAlone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, logged := loggedEngine()
	apply := applyFacts(t, pool, engine)
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", apply(planID(key, gen, 1), ownersPlan(t, key, gen, 1, givenTask(t, "Build the widget.", "implementer", "tester", "reviewer"))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

	before := planStandingOf(t, pool, engine, key, gen)
	started := roleEntryOf(t, pool, engine, key, claim.RoleImplementer)
	if !strings.Contains(started.Entry.Task, "\nBuild the widget.\n") {
		t.Fatalf("the implementer's stored start task %q holds no text of version 1", started.Entry.Task)
	}
	manual := givenTask(t, "Build the widget, and its manual.", "implementer", "tester", "reviewer")
	mustTake(t, "version 2 with a's text alone changed", apply(planID(key, gen, 2), ownersPlan(t, key, gen, 2, manual)))
	if line := loggedLine(logged.String(), "workflow: an owner's plan is taken", "version=2"); !strings.Contains(line, "changed=[] text_only=[a]") {
		t.Fatalf("the log of version 2 = %q, want it to name no changed task and a as a task whose text alone changed", line)
	}
	kept := planStandingOf(t, pool, engine, key, gen)
	implementing := []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Role: claim.RoleImplementer}}
	if running, err := kept.plan.Running(); err != nil || !reflect.DeepEqual(running, implementing) {
		t.Fatalf("the plan after version 2 names the running acts %+v, %v; want %+v: step 1, the implementer", running, err, implementing)
	}
	if !reflect.DeepEqual(kept.versions, []string{"1 owner", "2 owner"}) {
		t.Fatalf("the versions after version 2 = %v, want 1 and 2", kept.versions)
	}
	if task, was := kept.task(t), before.task(t); task.State != record.TaskRunning || task.Place != was.Place || task.BlockText != manual.Text ||
		!reflect.DeepEqual(kept.plan.Steps, before.plan.Steps) || !sameReturnCounts(task.Counts, was.Counts) {
		t.Fatalf("task a after version 2 = %+v, want it running at %+v on its steps with version 2's text, its counts as they were", task, was.Place)
	}
	if !reflect.DeepEqual(kept.issue, before.issue) || kept.outbox != before.outbox+1 {
		t.Fatalf("version 2 moved %s or queued %d outbox rows, want no move and one row, the plan node", key, kept.outbox-before.outbox)
	}
	// Nothing is written for the running task: its stored start task, on the run its entry's start
	// opened, is the one version 1's start wrote. WithTaskText, the rewrite the send-time read of a
	// held task makes (supervise's Deps.TaskText), gives that task version 2's text and not version
	// 1's; the send itself is tested through the whole daemon (running_task_text_test.go, the sent
	// stored implementer).
	if kept := roleEntryOf(t, pool, engine, key, claim.RoleImplementer); kept.Entry.Entry != started.Entry.Entry || kept.Entry.Task != started.Entry.Task {
		t.Fatalf("the implementer's stored start task after version 2 = entry %d %q, want entry %d as version 1's start wrote it",
			kept.Entry.Entry, kept.Entry.Task, started.Entry.Entry)
	}
	if sent := WithTaskText(started.Entry.Task, manual.Text); !strings.Contains(sent, "\nBuild the widget, and its manual.\n") || strings.Contains(sent, "\nBuild the widget.\n") {
		t.Fatalf("the send's rewrite of the implementer's stored start task = %q, want version 2's text and not version 1's", sent)
	}
}

// Check c-text-parent, its table test. A start task the daemon sends ends with the owner's part
// and, on its last line, the sentences the daemon adds after the text. Each row composes a start
// task with the daemon's own code, with "Text one" in the block of its task: (1) an implementer's
// of an issue with no Dispatch child; (2) a parent's testing start (withBaseMergeRun); (3) a
// parent's resume in testing (ResumeTask); (4) a parent's held start of implementing back from
// awaiting_children with a child that merged during the wait (returnTask); (5) a reviewer's start
// with its round's sentences (namingTheReviewRound); and (6) a parent's held start of testing back
// from awaiting_children after its own pull request merged during the wait (returnTask, then
// withBaseMergeRun), whose last line holds both sentences. Of the merged-children sentence, rows
// (4) and (6) read the child and the pull request it names alone. The rewrite at the send
// (WithTaskText) gives each the text "Text two" in place of "Text one" and changes nothing else, so
// each sentence after the text stays, in its order.
func TestAHeldStartTakesTheNewTaskTextAndKeepsTheDaemonsLastLine(t *testing.T) {
	t.Parallel()
	const one, two = "Text one", "Text two"
	const oldText, newText = "\n" + one + "\n", "\n" + two + "\n"

	for _, tc := range []struct {
		name   string
		role   claim.Role
		parent bool
		// wantAfter is the line after the closing fence, or, for a row that names, how that line
		// ends; named is each name that line holds, in that order.
		wantAfter string
		named     []string
		compose   func(*testing.T, *pgxpool.Pool, *Engine, string, string) string
	}{
		{name: "implementer without a child", role: claim.RoleImplementer},
		{name: "parent testing start", role: claim.RoleTester, parent: true, wantAfter: " " + baseMergeRun},
		{
			name: "parent testing resume", role: claim.RoleTester, parent: true, wantAfter: " " + baseMergeRun,
			compose: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, _ string) string {
				return phaseResumeTask(t, pool, engine, key)
			},
		},
		{
			name: "parent returning from awaiting_children", role: claim.RoleImplementer, parent: true,
			named: []string{cwChild, "sjawhar/legion#43"},
			compose: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, start string) string {
				stepChild(t, pool, cwChild, phase.Done, nil)
				seedChildPR(t, pool, record.PullRequestMerged)
				held := record.ChildrenWait{Start: phase.Implementing, Task: start, Children: []string{cwChild}}
				var work string
				onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
					s, err := engine.standingScope(ctx, tx, issue)
					if err != nil {
						return err
					}
					work, _, _, err = engine.returnTask(ctx, tx, held, s.issue, s.walk, Standing{}, childrenReturn{}, false)
					return err
				})
				return work
			},
		},
		{name: "reviewer with a round", role: claim.RoleReviewer, wantAfter: reviewedPartOf("none")},
		{
			name: "parent back into testing after its pull request merged", role: claim.RoleTester, parent: true,
			wantAfter: " " + baseMergeRun, named: []string{cwChild, "sjawhar/legion#43"},
			compose: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, _ string) string {
				stepChild(t, pool, cwChild, phase.Done, nil)
				seedChildPR(t, pool, record.PullRequestMerged)
				var work string
				onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
					s, err := engine.standingScope(ctx, tx, issue)
					if err != nil {
						return err
					}
					run, err := engine.entryRunOn(ctx, tx, s.issue, s.walk, claim.RoleTester)
					if err != nil {
						return err
					}
					// The hold keeps the task the tester was given for its entry, before decorations
					// (entryWork, record.Run.GivenFor), not the task sent to the tester with its
					// base-merge sentence.
					start, ok := run.GivenFor(issue.Generation)
					if !ok {
						return fmt.Errorf("%s has no composed testing task for entry %d", issue.Key, run.Entry.Entry)
					}
					held := record.ChildrenWait{Start: phase.Testing, Task: start, Children: []string{cwChild}}
					returned, _, _, err := engine.returnTask(ctx, tx, held, s.issue, s.walk, Standing{}, childrenReturn{}, false)
					if err != nil {
						return err
					}
					work, err = engine.withBaseMergeRun(ctx, tx, issue, held.Start, returned)
					return err
				})
				return work
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, _ := loggedEngine()
			root := stepRoot(t, pool, phase.Admitted)
			key, gen := root.Key, root.Generation
			apply := applyFacts(t, pool, engine)
			mustTake(t, "version 1", apply(planID(key, gen, 1),
				ownersPlan(t, key, gen, 1, givenTask(t, one, "implementer", "tester", "reviewer"))))
			if tc.parent {
				mirrorChild(t, pool, cwChild, key, "done", 1)
			}
			move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			// The tester and reviewer starts go through enter, which adds withBaseMergeRun
			// and namingTheReviewRound to their stored tasks.
			if tc.role == claim.RoleTester || tc.role == claim.RoleReviewer {
				move(t, pool, engine, key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			}
			if tc.role == claim.RoleReviewer {
				move(t, pool, engine, key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
			}
			start := lastStart(t, pool, key, tc.role)
			if tc.compose != nil {
				start = tc.compose(t, pool, engine, key, start)
			}
			_, after, found := strings.Cut(start, oldText+"```\n")
			if !found {
				t.Fatalf("start task %q has no fenced %q", start, oldText)
			}
			switch {
			case tc.named == nil && after != tc.wantAfter:
				t.Fatalf("line after the closing fence = %q, want %q", after, tc.wantAfter)
			case tc.named != nil && (strings.Contains(after, "\n") || !strings.HasSuffix(after, tc.wantAfter) || !namesInOrder(after, tc.named...)):
				t.Fatalf("line after the closing fence = %q, want one line that names %q in that order and ends %q", after, tc.named, tc.wantAfter)
			}
			if !HoldsTaskText(start) {
				t.Error("HoldsTaskText rejects the start's owner text")
			}
			want := strings.Replace(start, oldText, newText, 1)
			if got := WithTaskText(start, two); got != want {
				t.Errorf("WithTaskText = %q,\nwant %q", got, want)
			}
		})
	}
}

// Rows a to f, beside the rows of TestAHeldStartTakesTheNewTaskTextAndKeepsTheDaemonsLastLine: the
// task's last line after the closing fence is the daemon's, whatever its words, and the rewrite
// keeps it as it stands. A parent's implementer start holds "Text one", composed by the daemon's
// own code. (a) A worker stopped in its phase twice comes back on the task its first return gave
// it, so its last line holds two merged-children sentences (returnTask twice); it takes the later
// text. (b) A last line that holds a base-merge sentence in other words, as another release wrote
// it, takes the later text and stays as it is. (c) Two lines after the closing fence are no owners
// part, and the task is answered as it is. (d) A parent's testing task with no plan rows, which
// ends with the base-merge sentence (withBaseMergeRun), holds no owners part. (e) The return's
// task as a testing start sends it, a merged-children then a base-merge sentence on its last line,
// given the text it holds, is the same string, no copy made. (f) The same task given a later text
// that holds a run of three backticks takes it in a fence of four, its last line kept.
func TestTheDaemonsLastLineStaysWhateverItHolds(t *testing.T) {
	t.Parallel()
	const one, two = "Text one", "Text two"
	const fenced = "Text two:\n```\nwidget --help\n```"
	pool := migratedPool(t)
	engine, _ := loggedEngine()
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	apply := applyFacts(t, pool, engine)
	mustTake(t, "version 1", apply(planID(key, gen, 1),
		ownersPlan(t, key, gen, 1, givenTask(t, one, "implementer", "tester", "reviewer"))))
	mirrorChild(t, pool, cwChild, key, "done", 1)
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	start := lastStart(t, pool, key, claim.RoleImplementer)
	if !strings.HasSuffix(start, "\n"+one+"\n```\n") {
		t.Fatalf("the implementer's start = %q, want it to end with its owner's part holding %q", start, one)
	}
	stepChild(t, pool, cwChild, phase.Done, nil)
	seedChildPR(t, pool, record.PullRequestMerged)
	var twice, sent, unplanned string
	bare := record.Issue{Key: key, Title: "root", Phase: phase.Testing}
	bareTask := task(bare, WorkingCopy(bare, nil), record.PhaseRow{}, "the reviewer asked again")
	onStored(t, pool, engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		held := record.ChildrenWait{Start: phase.Implementing, Task: start, Children: []string{cwChild}}
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		once, _, _, err := engine.returnTask(ctx, tx, held, s.issue, s.walk, Standing{}, childrenReturn{}, false)
		if err != nil {
			return err
		}
		held.Task = once
		if twice, _, _, err = engine.returnTask(ctx, tx, held, s.issue, s.walk, Standing{}, childrenReturn{}, false); err != nil {
			return err
		}
		if sent, err = engine.withBaseMergeRun(ctx, tx, issue, phase.Testing, once); err != nil {
			return err
		}
		unplanned, err = engine.withBaseMergeRun(ctx, tx, issue, phase.Testing, bareTask)
		return err
	})
	// retold is task with text in place of "Text one" in its owner's part, in the fence the
	// daemon's own writer gives it (ownersText), and every other byte as it stood.
	retold := func(task, text string) string {
		return strings.Replace(task, "\n```\n"+one+"\n```\n", "\n"+ownersText(text)[len(ownersSentence):], 1)
	}
	if _, after, _ := strings.Cut(twice, "\n"+one+"\n```\n"); strings.Count(after, " merged during the wait: ") != 2 || strings.Contains(after, "\n") {
		t.Fatalf("the task of a worker stopped twice = %q, want its last line to hold two merged-children sentences", twice)
	}
	if _, after, _ := strings.Cut(sent, "\n"+one+"\n```\n"); !strings.HasSuffix(after, " "+baseMergeRun) || !strings.Contains(after, " merged during the wait: ") {
		t.Fatalf("the return's task as a testing start sends it = %q, want a merged-children then a base-merge sentence on its last line", sent)
	}
	if !strings.HasSuffix(unplanned, " "+baseMergeRun) {
		t.Fatalf("the testing task of a parent with no plan rows = %q, want it to end with the base-merge sentence", unplanned)
	}
	// earlier is a base-merge sentence in other words than today's, as another release could have
	// written it.
	const earlier = "Test the head merged with the tip of the base branch in a checkout of your own."
	for _, tc := range []struct {
		name, task, text, want string
		holds                  bool
	}{
		{"a two merged-children sentences", twice, two, retold(twice, two), true},
		{"b a base-merge sentence in other words", start + " " + earlier, two, retold(start+" "+earlier, two), true},
		{"c two lines after the closing fence", start + "one line\nand another", two, start + "one line\nand another", false},
		{"d no owners part, ending with the base-merge sentence", unplanned, two, unplanned, false},
		{"f a later text that holds a run of three backticks", sent, fenced, strings.Replace(sent, "\n```\n"+one+"\n```\n", "\n````\n"+fenced+"\n````\n", 1), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WithTaskText(tc.task, tc.text); got != tc.want || HoldsTaskText(tc.task) != tc.holds {
				t.Fatalf("WithTaskText(%q) = %q, holding an owner's part %v,\nwant %q, %v", tc.task, got, HoldsTaskText(tc.task), tc.want, tc.holds)
			}
		})
	}
	t.Run("e the text the task holds", func(t *testing.T) {
		if got := WithTaskText(sent, one); got != sent || unsafe.StringData(got) != unsafe.StringData(sent) || !HoldsTaskText(sent) {
			t.Fatalf("WithTaskText(%q) with the text it holds = %q, holding an owner's part %v, want the same string, true", sent, got, HoldsTaskText(sent))
		}
	})
}

// loggedLine is the line of logged that holds each of parts, "" where none does.
func loggedLine(logged string, parts ...string) string {
	for _, line := range strings.Split(logged, "\n") {
		if !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(line, part) }) {
			return line
		}
	}
	return ""
}
