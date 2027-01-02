package daemon

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	conflictMergeBaseA     = "package a\n\nconst Base = true\n"
	conflictMergeOwnA      = "package a\n\nconst Mine = true\n"
	conflictMergeMainA     = "package a\n\nconst Main = true\n"
	conflictMergeResolvedA = "package a\n\nconst Mine = true\n\nconst Main = true\n"
	conflictMergeBaseB     = "package b\n\nconst Changed = false\n"
	conflictMergeChangedB  = "package b\n\nconst Changed = true\n"
	conflictMergeBaseC     = "package c\n\nconst Main = false\n"
	conflictMergeMainC     = "package c\n\nconst Main = true\n"
)

// TestAMergeOfMainKeepsThePlannedRunsAndAMergeOfAnotherTasksHeadRunsThemAgain runs issue A with the
// daemon, its controlled runtime and a scratch Dispatch whose check-states settler reads moved heads
// with the real conflict worker (cmd/merge-window) over the real repository. The pull request at H
// changes a.go alone; the tester and the reviewer pass H, the architect accepts H, and A waits at its
// merge. Each subtest then moves the pull request's head once and lets Dispatch settle the new head:
//
//   - case1_resolved, case2_b_go_changed and case3_c_go_left_out run a joined plan, with
//     DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on and the before_merge checks proof and rerun passed
//     at H: a reports H, join delivers the pull request at H, review and test attest both, and the
//     architect's accept needs the two; the merger then starts at H. Main changes a.go, in conflict
//     with H, and c.go, and the head becomes a merge of main into H that resolves a.go and otherwise
//     equals git merge-tree --write-tree of the two parents, also changes b.go, or leaves out main's
//     change to c.go. Every planned pass stands, no task is ready, and the runtime starts no tester,
//     reviewer or acceptance again. Dispatch holds both results at the merge and approves no joined
//     head there until the merger, with its own session credential, records why proof's pass at H
//     still holds and then rerun's pass at the merge, which it runs there and at its negative
//     control. A signed GitHub webhook of the merge then reaches Dispatch through a real Envoy
//     listener: Dispatch finalizes the protected merge head, records the pull request merged with
//     its merge commit, delivers join's work, and accepts the merger's report of the merge. Where the
//     planned runs do not stand, the subtest lets the runtime run join, review, test and accept
//     again at the merge and then fails on them.
//   - case4_task_b_head runs a plan in which A needs task B. B reports its own head, A takes B's
//     attempt as its input and reports H without B's head, and no merger starts while A's pull
//     request lacks it. The head becomes a merge of B's head into H. A's report goes stale and no
//     planned pass stands; A reports the new head, and the tester, the reviewer and the architect's
//     acceptance each run again, once, at it.
//
// Controls: the conflict worker taking every two-parent merge as a forward merge of main keeps the
// passes at the merge of B's head, and case4_task_b_head fails. Dispatch requiring every path
// outside the conflicts to equal git's merge of the parents ends the passes in case2_b_go_changed
// and case3_c_go_left_out; the runtime runs join, review, test and accept again at the merge, and
// both subtests fail.
func TestAMergeOfMainKeepsThePlannedRunsAndAMergeOfAnotherTasksHeadRunsThemAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		changeB, keepC bool
		differs        []string
	}{
		{name: "case1_resolved", differs: []string{"a.go"}},
		{name: "case2_b_go_changed", changeB: true, differs: []string{"a.go", "b.go"}},
		{name: "case3_c_go_left_out", keepC: true, differs: []string{"a.go", "c.go"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := newConflictMergeRun(t, true)
			merge := c.mergeMain(row.changeB, row.keepC, row.differs)
			c.settle(merge)
			c.requireStanding(merge)
			c.decide(merge)
			c.finalize(merge)
		})
	}
	t.Run("case4_task_b_head", func(t *testing.T) {
		t.Parallel()
		c := newConflictMergeRun(t, false)
		merge := c.mergeTaskB()
		c.settle(merge)
		c.requireStale(merge)
		c.requireRunAgain(merge)
	})
}

var conflictMergeChecks = []string{"proof", "rerun"}

type conflictMergeRun struct {
	t        *testing.T
	r        *tasksRig
	client   *dispatch.HTTPClient
	provider *pgx.Conn
	pull     int
	base     string
	main     string
	head     string
	producer string
	work     report.Receipt
	other    report.Receipt
	differs  []string
	passes   map[string]report.Receipt
	launches map[string]int
	starts   map[claim.Role]int
	github   *conflictMergeGitHub
	reads    int64
	logged   int
	listener *idleRigListener
	merger   attestationTask
}

func newConflictMergeRun(t *testing.T, finalizes bool) *conflictMergeRun {
	t.Helper()
	server := t.TempDir()
	worker := startConflictMergeWorker(t, server)
	github, githubURL := newConflictMergeGitHub(t)
	var listener *idleRigListener
	env := []string{"DISPATCH_MERGE_WINDOW_WORKER_URL=" + worker, "DISPATCH_GITHUB_API_BASE=" + githubURL}
	if finalizes {
		env = append(env, "DISPATCH_FORWARD_MERGE_MANUAL_RESULTS=on")
	}
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		github.serve(t, r.githubURL)
		if finalizes {
			listener = startIdleRigListener(t, r.cfg.NatsURLs[0], "conflict-merge", "ENVOY_WEBHOOKS=github",
				"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
		}
		r.holdArchitectPrompt = func(p shimwire.Prompt) bool {
			line, _, _ := strings.Cut(p.Message, "\n")
			return strings.HasPrefix(line, "Work on task ") && strings.HasSuffix(line, " of "+r.key+" as acceptance.")
		}
	}, env...)
	if err := os.MkdirAll(filepath.Join(server, "acme"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for line := range strings.Lines(r.dispatch.output.String()) {
			if strings.Contains(line, "return a task delivery") || strings.Contains(line, "forward") || strings.Contains(line, "worker") ||
				strings.Contains(line, `"WARNING"`) || strings.Contains(line, `"ERROR"`) || strings.Contains(line, "joined") || strings.Contains(line, "finaliz") {
				t.Log(strings.TrimSpace(line))
			}
		}
	})
	if err := os.Symlink(r.repo.Dir(), filepath.Join(server, filepath.FromSlash(liveRepo)+".git")); err != nil {
		t.Fatal(err)
	}
	r.git.Run(r.repo.Dir(), "git", "config", "uploadpack.allowFilter", "true")
	r.git.Run(r.repo.Dir(), "git", "config", "uploadpack.allowAnySHA1InWant", "true")
	c := &conflictMergeRun{t: t, r: r, client: client, github: github, listener: listener,
		passes: make(map[string]report.Receipt), launches: make(map[string]int), starts: make(map[claim.Role]int)}
	c.base = r.repo.Commit(t, "main", map[string]string{"a.go": conflictMergeBaseA, "b.go": conflictMergeBaseB, "c.go": conflictMergeBaseC}, "main holds a.go b.go and c.go")
	if finalizes {
		c.joinedSetup()
		c.startDuties()
	} else {
		c.dependentSetup()
		c.requireMergeWaits()
	}
	view := readTypedPlan(t, client, r.key)
	c.passes[c.producer] = c.work
	for id, receipt := range c.passes {
		a := attestationAttempt(t, view, receipt.Run)
		if !a.PassStands || a.Report == nil || a.Report.Commit != c.head {
			t.Fatalf("%s did not pass at H %s before the merge: %+v", id, c.head, a)
		}
		c.launches[id] = len(a.Launches)
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer, claim.RoleImplementer} {
		c.starts[role] = taskRoleRuntimeStarts(r, role)
	}
	return c
}

func (c *conflictMergeRun) duties(view dispatch.WorkflowSnapshot, role claim.Role) []string {
	var ids []string
	for _, slot := range view.Tasks {
		if slot.Role == string(role) {
			ids = append(ids, slot.ID)
		}
	}
	return ids
}

func (c *conflictMergeRun) startDuties() {
	t, r, client := c.t, c.r, c.client
	t.Helper()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the merger and the retro to start after acceptance", func() bool {
		return taskRoleRuntimeStarts(r, claim.RoleMerger) != 0 && taskRoleRuntimeStarts(r, claim.RoleRetro) != 0
	})
	view := readTypedPlan(t, client, r.key)
	for _, role := range []claim.Role{claim.RoleMerger, claim.RoleRetro} {
		ids := c.duties(view, role)
		if len(ids) != 1 {
			t.Fatalf("the plan has %s tasks %v, want one", role, ids)
		}
		duty := takeAttestationTask(r, client, ids[0], role, c.head, c.pull)
		if role == claim.RoleMerger {
			c.merger = duty
			continue
		}
		duty.worker.endTurn()
	}
}

func (c *conflictMergeRun) requireMergeWaits() {
	t := c.t
	t.Helper()
	view := readTypedPlan(t, c.client, c.r.key)
	if ids, started := c.duties(view, claim.RoleMerger), taskRoleRuntimeStarts(c.r, claim.RoleMerger); len(ids) != 0 || started != 0 {
		t.Fatalf("A's merge has tasks %v and %d merger starts while A's pull request at H lacks B's head; want it waiting", ids, started)
	}
}

func (c *conflictMergeRun) register(markdown string) {
	c.t.Helper()
	if status, body := c.r.registerPlan(c.r.document("plan.md", markdown), 1); status != http.StatusOK {
		c.t.Fatalf("register the plan = %d %s", status, body)
	}
	approveTypedPlan(c.r)
}

func (c *conflictMergeRun) joinedSetup() {
	t, r, client := c.t, c.r, c.client
	t.Helper()
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	c.register(fmt.Sprintf(`:::plan_task{#a role="implementer" merges="false" workspace="worktree"}
Change a.go.
:::

:::plan_task{#join role="joiner" needs=%[1]q merges="true" workspace="worktree"}
Join A into one head.
:::

:::plan_task{#review role="reviewer" needs=%[2]q attests=%[2]q}
Review the joined head.
:::

:::plan_task{#test role="tester" needs=%[2]q attests=%[2]q}
Test the joined head.
:::

:::plan_task{#accept role="acceptance" agent="owner" needs=%[3]q}
Accept the joined head.
:::
`, block+"a", block+"a "+block+"join", block+"review "+block+"test"))
	c.producer = "join"
	a := takeAttestationTask(r, client, "a", claim.RoleImplementer, c.base, 0)
	c.head = r.repo.Commit(t, "work", map[string]string{"a.go": conflictMergeOwnA}, "A changes a.go")
	c.passes["a"] = a.submit(t, client, report.Facts{Summary: "Changed a.go.", Commit: c.head, Body: "{}"})
	a.worker.endTurn()
	join := takeAttestationTask(r, client, "join", "joiner", c.base, 0)
	c.provider, c.pull = attestationPull(r, "work", c.head, c.base)
	c.recordBase(c.base)
	id := r.document("verification.md", `:::check{#proof when="before_merge" surface="cli" run="test -e a.go" negative_control="Delete a.go and require a failure."}
The pull request head holds a.go.
:::

:::check{#rerun when="before_merge" surface="cli" run="git show HEAD:a.go" negative_control="Take main's a.go alone and require a failure."}
The pull request head's a.go keeps A's change beside every change of main that it merges.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	for _, check := range conflictMergeChecks {
		r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]string{
			"check": check, "verdict": "pass", "commit": c.head, "observed": "The check passed at H.",
			"negative_control": "The broken revision failed the check.",
		}, http.StatusCreated, nil)
	}
	c.awaitChecks(c.head, "yes", "yes")
	c.work = join.submit(t, client, report.Facts{Summary: "Joined A.", Commit: c.head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: c.pull}})
	join.worker.endTurn()
	c.attest()
}

func (c *conflictMergeRun) dependentSetup() {
	t, r, client := c.t, c.r, c.client
	t.Helper()
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	c.register(fmt.Sprintf(`:::plan_task{#b role="implementer" merges="false" workspace="worktree"}
Add task_b.go.
:::

:::plan_task{#a role="implementer" needs=%[1]q merges="true" workspace="worktree"}
Change a.go.
:::

:::plan_task{#review role="reviewer" needs=%[2]q attests=%[2]q}
Review A.
:::

:::plan_task{#test role="tester" needs=%[2]q attests=%[2]q}
Test A.
:::

:::plan_task{#accept role="acceptance" agent="owner" needs=%[3]q}
Accept A.
:::
`, block+"b", block+"a", block+"review "+block+"test"))
	c.producer = "a"
	b := takeAttestationTask(r, client, "b", claim.RoleImplementer, c.base, 0)
	c.git("update-ref", "refs/heads/task-b", c.base)
	other := r.repo.Commit(t, "task-b", map[string]string{"task_b.go": "package b\n\nconst TaskB = true\n"}, "Task B's head")
	c.other = b.submit(t, client, report.Facts{Summary: "Added task_b.go.", Commit: other, Body: "{}"})
	b.worker.endTurn()
	a := takeAttestationTask(r, client, "a", claim.RoleImplementer, c.base, 0)
	requireAttestationInputs(t, readTypedPlan(t, client, r.key), a.start.Run, []dispatch.WorkflowInput{{Attempt: c.other.Run}})
	c.head = r.repo.Commit(t, "work", map[string]string{"a.go": conflictMergeOwnA}, "A changes a.go")
	if r.ancestor(other, c.head) {
		t.Fatalf("H %s already holds B's head %s", c.head, other)
	}
	c.provider, c.pull = attestationPull(r, "work", c.head, c.base)
	c.recordBase(c.base)
	approveAttestationCheck(r)
	recordAttestationCheck(r, c.head, "pass")
	awaitAttestationCheck(r, client, c.head, "yes", "")
	c.work = a.submit(t, client, report.Facts{Summary: "Changed a.go.", Commit: c.head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: c.pull}})
	a.worker.endTurn()
	c.attest()
}

func (c *conflictMergeRun) attest() {
	t, r, client := c.t, c.r, c.client
	t.Helper()
	reviewed := takeAttestationTask(r, client, "review", claim.RoleReviewer, c.head, c.pull)
	tested := takeAttestationTask(r, client, "test", claim.RoleTester, c.head, 0)
	c.passes["review"] = c.pass(reviewed, "The head passed review.", c.head, "{}")
	c.passes["test"] = c.pass(tested, "The head passed testing.", c.head, "{}")
	accept := takeAttestationTask(r, client, "accept", "acceptance", "", 0)
	if accept.worker.token != r.token(claim.RoleArchitect) {
		t.Fatalf("acceptance went to %s, want the architect", accept.worker.token)
	}
	c.passes["accept"] = c.pass(accept, "The architect accepted the head.", c.head, "")
}

func (c *conflictMergeRun) pass(task attestationTask, summary, head, body string) report.Receipt {
	c.t.Helper()
	passed := task.submit(c.t, c.client, report.Facts{Summary: summary, Commit: head, Verdict: "pass", Body: body})
	task.worker.endTurn()
	return passed
}

func (c *conflictMergeRun) checksAt(head string) map[string]string {
	c.t.Helper()
	states := make(map[string]string)
	for _, set := range readTypedPlan(c.t, c.client, c.r.key).Checks {
		if !strings.EqualFold(set.Repository, liveRepo) || set.Head != head || !set.Current || set.Serial == 0 {
			continue
		}
		for _, check := range set.Checks {
			if slices.Contains(conflictMergeChecks, check.ID) && check.Cursor > 0 {
				states[check.ID] = check.State
			}
		}
	}
	return states
}

func (c *conflictMergeRun) awaitChecks(head, proof, rerun string) {
	c.t.Helper()
	testwait.WithinPolling(c.t, stepRecordsWait, testwait.Poll, fmt.Sprintf("proof %s and rerun %s at %s", proof, rerun, head), func() bool {
		states := c.checksAt(head)
		return states["proof"] == proof && states["rerun"] == rerun
	})
}

func (c *conflictMergeRun) recordBase(base string) {
	c.t.Helper()
	if _, err := c.provider.Exec(c.t.Context(), `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now()) on conflict (repo) do update set base_sha = excluded.base_sha, read_at = now()`, liveRepo, base); err != nil {
		c.t.Fatalf("record main's head %s: %v", base, err)
	}
}

func (c *conflictMergeRun) git(args ...string) string {
	c.t.Helper()
	return strings.TrimSpace(c.r.git.Run(c.r.repo.Dir(), append([]string{"git", "-c", "user.name=Conflict merge", "-c", "user.email=conflict@example.test"}, args...)...))
}

func (c *conflictMergeRun) mergeMain(changeB, keepC bool, differs []string) string {
	t := c.t
	t.Helper()
	main := c.r.repo.Commit(t, "main", map[string]string{"a.go": conflictMergeMainA, "c.go": conflictMergeMainC}, "main changes a.go and c.go")
	out, err := c.r.git.Try(c.r.repo.Dir(), "git", "merge-tree", "--write-tree", "--name-only", c.head, main)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("git merge-tree --write-tree %s %s = %v, want a conflict:\n%s", c.head, main, err, out)
	}
	tree, rest, _ := strings.Cut(out, "\n")
	names, _, _ := strings.Cut(rest, "\n\n")
	if conflicted := strings.Fields(names); !slices.Equal(conflicted, []string{"a.go"}) {
		t.Fatalf("git's merge of H %s and main %s conflicts in %q; want a.go alone", c.head, main, conflicted)
	}
	gitMerge := strings.TrimSpace(tree)
	c.git("update-ref", "refs/heads/resolution", c.git("commit-tree", gitMerge, "-p", c.head, "-m", "git's merge of the parents"))
	files := map[string]string{"a.go": conflictMergeResolvedA}
	if keepC {
		files["c.go"] = conflictMergeBaseC
	}
	if changeB {
		files["b.go"] = conflictMergeChangedB
	}
	resolved := c.r.repo.Commit(t, "resolution", files, "Resolve a.go")
	merge := c.git("commit-tree", resolved+"^{tree}", "-p", c.head, "-p", main, "-m", "Merge main, resolving a.go")
	if got := strings.Fields(c.git("diff", "--name-only", gitMerge, merge)); !slices.Equal(got, differs) {
		t.Fatalf("the merge %s differs from git's merge of its parents in %q; want %q", merge, got, differs)
	}
	c.recordBase(main)
	c.base, c.main, c.differs = main, main, differs
	c.git("update-ref", "refs/heads/work", merge, c.head)
	c.mark()
	moveAttestationPull(c.r, c.provider, c.pull, c.head, merge)
	return merge
}

func (c *conflictMergeRun) mergeTaskB() string {
	t := c.t
	t.Helper()
	merge := mergeAttestationInput(c.r, "work", "task-b")
	first, second := c.git("rev-parse", merge+"^1"), c.git("rev-parse", merge+"^2")
	if first != c.head || second != c.other.Commit {
		t.Fatalf("the merge %s has parents %s and %s; want H %s and B's reported head %s", merge, first, second, c.head, c.other.Commit)
	}
	if b := attestationAttempt(t, readTypedPlan(t, c.client, c.r.key), c.other.Run); b.Report == nil || b.Report.Commit != second || !b.PassStands {
		t.Fatalf("B's attempt %s is %+v; want its standing pass at the head %s merged into H", c.other.Run, b, second)
	}
	c.mark()
	moveAttestationPull(c.r, c.provider, c.pull, c.head, merge)
	return merge
}

func (c *conflictMergeRun) retryMarks() int64 {
	c.t.Helper()
	var marks int64
	if err := c.provider.QueryRow(c.t.Context(), `select count(*) from check_states_owed where issue_key = $1 and due_at > now() and failures > 0`,
		c.r.key).Scan(&marks); err != nil {
		c.t.Fatalf("read the retry marks of %s: %v", c.r.key, err)
	}
	return marks
}

func (c *conflictMergeRun) mark() {
	c.reads = c.github.branchReads.Load()
	c.logged = len(c.r.dispatch.output.String())
}

func (c *conflictMergeRun) returnFailure() string {
	for line := range strings.Lines(c.r.dispatch.output.String()[c.logged:]) {
		if strings.Contains(line, "return a task delivery whose head moved") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func (c *conflictMergeRun) settle(merge string) {
	c.t.Helper()
	testwait.WithinPolling(c.t, 30*time.Second, testwait.Poll, "Dispatch to read the pull request's move to "+merge, func() bool {
		if c.returnFailure() != "" {
			return true
		}
		view := readTypedPlan(c.t, c.client, c.r.key)
		return slices.ContainsFunc(view.Checks, func(set dispatch.WorkflowCheckSet) bool {
			return strings.EqualFold(set.Repository, liveRepo) && set.Head == merge && set.Current && set.Serial > 0
		}) && c.github.branchReads.Load() > c.reads && c.retryMarks() == 0
	})
	if failure := c.returnFailure(); failure != "" {
		c.t.Fatalf("Dispatch could not decide the move to %s: %s", merge, failure)
	}
}

func (c *conflictMergeRun) pullAt(view dispatch.WorkflowSnapshot, head string) bool {
	return slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
		return strings.EqualFold(p.Repository, liveRepo) && p.Number == c.pull && p.State == "open" && p.Head == head
	})
}

func (c *conflictMergeRun) requireStanding(merge string) {
	t := c.t
	t.Helper()
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(testwait.Poll) {
		moved, starts, stands := c.standing(merge)
		if stands {
			return
		}
		view := readTypedPlan(t, c.client, c.r.key)
		if attestationAttempt(t, view, c.work.Run).Decision == "stale" {
			reran := c.runAgainAt(merge)
			t.Fatalf("the merge %s differs from git's merge of its parents in %q, and the planned runs that did not stand (%q) ran again on it: %q; want the planned passes kept with no new run",
				merge, c.differs, moved, reran)
		}
		if time.Now().After(deadline) {
			t.Fatalf("at the merge %s the planned runs did not stand: changed %q, runtime starts %v (before %v), pull at the merge=%t",
				merge, moved, starts, c.starts, c.pullAt(view, merge))
		}
	}
}

func (c *conflictMergeRun) standing(merge string) ([]string, map[claim.Role]int, bool) {
	t := c.t
	t.Helper()
	view := readTypedPlan(t, c.client, c.r.key)
	var moved []string
	for id, receipt := range c.passes {
		a := attestationAttempt(t, view, receipt.Run)
		slot := typedPlanSlot(t, view, id)
		if !a.PassStands || a.Decision != "pass" || slot.Attempt != receipt.Run || slot.Ready || slot.LaunchReady ||
			len(taskAttempts(view, id)) != 1 || len(a.Launches) != c.launches[id] {
			moved = append(moved, fmt.Sprintf("%s (stands=%t decision=%q attempts=%d launches=%d)", id, a.PassStands, a.Decision, len(taskAttempts(view, id)), len(a.Launches)))
		}
	}
	slices.Sort(moved)
	starts := make(map[claim.Role]int)
	for role := range c.starts {
		starts[role] = taskRoleRuntimeStarts(c.r, role)
	}
	return moved, starts, len(moved) == 0 && equalStarts(starts, c.starts) && c.pullAt(view, merge)
}

func (c *conflictMergeRun) runAgainAt(merge string) []string {
	t, r, client := c.t, c.r, c.client
	t.Helper()
	again := takeAttestationTask(r, client, c.producer, "joiner", "", 0, c.pull)
	again.submit(t, client, report.Facts{Summary: "Joined A at the merge.", Commit: merge, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: c.pull}})
	again.worker.endTurn()
	for _, check := range conflictMergeChecks {
		r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]string{
			"check": check, "verdict": "pass", "commit": merge, "observed": "The check passed at the merge.",
			"negative_control": "The broken revision failed the check.",
		}, http.StatusCreated, nil)
	}
	reviewed := takeAttestationTask(r, client, "review", claim.RoleReviewer, "", 0, c.pull)
	tested := takeAttestationTask(r, client, "test", claim.RoleTester, "", 0, c.pull)
	c.pass(reviewed, "The merge passed review.", merge, "{}")
	c.pass(tested, "The merge passed testing.", merge, "{}")
	c.pass(takeAttestationTask(r, client, "accept", "acceptance", "", 0, c.pull), "The architect accepted the merge.", merge, "")
	view := readTypedPlan(t, client, r.key)
	var reran []string
	for id := range c.passes {
		if len(taskAttempts(view, id)) > 1 {
			reran = append(reran, id)
		}
	}
	slices.Sort(reran)
	return reran
}

func equalStarts(a, b map[claim.Role]int) bool {
	if len(a) != len(b) {
		return false
	}
	for role, n := range a {
		if b[role] != n {
			return false
		}
	}
	return true
}

func (c *conflictMergeRun) requireStale(merge string) {
	t := c.t
	t.Helper()
	view := readTypedPlan(t, c.client, c.r.key)
	if a := attestationAttempt(t, view, c.work.Run); a.Decision != "stale" || a.PassStands {
		t.Fatalf("the implementer's report %s is %q after the head moved to %s; want stale", c.work.ID, a.Decision, merge)
	}
	for _, id := range []string{"test", "review", "accept"} {
		if a := attestationAttempt(t, view, c.passes[id].Run); a.PassStands {
			t.Fatalf("the %s pass %s still stands after the head moved to %s: %+v", id, c.passes[id].ID, merge, a)
		}
	}
	if !c.pullAt(view, merge) {
		t.Fatalf("Dispatch does not hold the pull request at %s: %+v", merge, view.PullRequests)
	}
}

func (c *conflictMergeRun) requireRunAgain(merge string) {
	t := c.t
	t.Helper()
	r, client := c.r, c.client
	again := takeAttestationTask(r, client, "a", claim.RoleImplementer, "", 0, c.pull)
	if again.start.Run == c.work.Run {
		t.Fatalf("the implementer ran again on its old attempt %s", again.start.Run)
	}
	reported := again.submit(t, client, report.Facts{Summary: "Reported the moved head.", Commit: merge, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: c.pull}})
	again.worker.endTurn()
	recordAttestationCheck(r, merge, "pass")
	awaitAttestationCheck(r, client, merge, "yes", "")
	tested := takeAttestationTask(r, client, "test", claim.RoleTester, merge, 0)
	reviewed := takeAttestationTask(r, client, "review", claim.RoleReviewer, merge, c.pull)
	rerun := map[string]report.Receipt{
		"test":   c.pass(tested, "The merged head passed testing.", merge, "{}"),
		"review": c.pass(reviewed, "The merged head passed review.", merge, "{}"),
	}
	accept := takeAttestationTask(r, client, "accept", "acceptance", "", 0)
	rerun["accept"] = c.pass(accept, "The architect accepted the merged head.", merge, "")
	view := readTypedPlan(t, client, r.key)
	requireAttestationInputs(t, view, tested.start.Run, []dispatch.WorkflowInput{{Attempt: reported.Run, Attests: true}})
	for id, receipt := range rerun {
		a := attestationAttempt(t, view, receipt.Run)
		attempts := taskAttempts(view, id)
		if receipt.Run == c.passes[id].Run || len(attempts) != 2 || !a.PassStands || a.Report == nil || a.Report.Commit != merge || len(a.Launches) != 1 {
			t.Fatalf("the %s run at %s = %+v (%d attempts); want one new standing attempt, launched once, that passed there", id, merge, a, len(attempts))
		}
	}
}

func startConflictMergeWorker(t *testing.T, server string) string {
	t.Helper()
	binary := testbuild.EnvoyBinary(t, "./cmd/merge-window")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	cmd := exec.Command(binary)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "MERGE_WINDOW_LISTEN=" + address,
		"MERGE_WINDOW_GIT_DIR=" + t.TempDir(), "MERGE_WINDOW_ORIGIN=file://" + server, "MERGE_WINDOW_PARALLEL=2"}
	logs := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			testwait.Receive(t, "the conflict worker to exit after its kill", exited)
		}
		if t.Failed() {
			t.Logf("conflict worker log:\n%s", logs.String())
		}
	})
	url := "http://" + address
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		resp, err := pollClient.Get(url + "/livez")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}) {
		t.Fatalf("the conflict worker did not serve %s:\n%s", url, logs.String())
	}
	return url
}

type conflictMergeAsked struct{}

type conflictMergeMint struct {
	Permissions   map[string]string `json:"permissions"`
	RepositoryIDs []int64           `json:"repository_ids"`
}

type conflictMergeGitHub struct {
	upstream    atomic.Pointer[url.URL]
	ready       chan struct{}
	branchReads atomic.Int64
}

func newConflictMergeGitHub(t *testing.T) (*conflictMergeGitHub, string) {
	t.Helper()
	g := &conflictMergeGitHub{ready: make(chan struct{})}
	proxy := &httputil.ReverseProxy{
		Rewrite:        func(p *httputil.ProxyRequest) { p.SetURL(g.upstream.Load()) },
		ModifyResponse: g.scope,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		select {
		case <-g.ready:
		default:
			http.Error(w, `{"message":"Service Unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		if req.Method == http.MethodGet && req.URL.Path == "/repos/"+liveRepo+"/git/ref/heads/main" {
			g.branchReads.Add(1)
		}
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/access_tokens") {
			body, err := io.ReadAll(req.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			req.Body = io.NopCloser(bytes.NewReader(body))
			var asked conflictMergeMint
			if json.Unmarshal(body, &asked) == nil && len(asked.Permissions) != 0 {
				req = req.WithContext(context.WithValue(req.Context(), conflictMergeAsked{}, asked))
			}
		}
		proxy.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	return g, server.URL
}

func (g *conflictMergeGitHub) serve(t *testing.T, upstream string) {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatal(err)
	}
	g.upstream.Store(target)
	close(g.ready)
}

func (g *conflictMergeGitHub) scope(resp *http.Response) error {
	asked, ok := resp.Request.Context().Value(conflictMergeAsked{}).(conflictMergeMint)
	if !ok || resp.StatusCode != http.StatusCreated {
		return nil
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return err
	}
	var answer map[string]any
	if json.Unmarshal(body, &answer) == nil {
		answer["permissions"] = asked.Permissions
		if len(asked.RepositoryIDs) != 0 {
			var repositories []map[string]any
			for _, id := range asked.RepositoryIDs {
				repositories = append(repositories, map[string]any{"id": id, "full_name": liveRepo})
			}
			answer["repository_selection"], answer["repositories"] = "selected", repositories
		}
		if body, err = json.Marshal(answer); err != nil {
			return err
		}
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	resp.Header.Set("Content-Length", strconv.Itoa(len(body)))
	return nil
}

func (c *conflictMergeRun) approvals(merge string) (int, int) {
	c.t.Helper()
	var carried, approved int
	if err := c.provider.QueryRow(c.t.Context(), `select count(*), count(*) filter (where joined_approvals -> -1 ->> 'tree' is not null
		and joined_approvals -> -1 ->> 'ended_at' is null) from workflow_task_carried_heads where issue_key = $1 and head_sha = $2`,
		c.r.key, merge).Scan(&carried, &approved); err != nil {
		c.t.Fatal(err)
	}
	return carried, approved
}

func (c *conflictMergeRun) requireHeld(merge, stage string) {
	t := c.t
	t.Helper()
	_, approved := c.approvals(merge)
	view := readTypedPlan(t, c.client, c.r.key)
	if work := attestationAttempt(t, view, c.work.Run); approved != 0 || work.Delivered || !c.pullAt(view, merge) {
		t.Fatalf("%s: Dispatch holds %d joined approvals at the merge %s, delivered=%t, pull at the merge=%t; want the merge held for the merger",
			stage, approved, merge, work.Delivered, c.pullAt(view, merge))
	}
}

func (c *conflictMergeRun) asMerger(path string, body any) conflictMergeResult {
	t := c.t
	t.Helper()
	status, answer := (&provenSessionsRun{stepRecordsRig: c.r.stepRecordsRig}).provenAs(c.merger.worker.session, http.MethodPost, path, body)
	var recorded struct {
		Result conflictMergeResult `json:"result"`
	}
	if status != http.StatusCreated || json.Unmarshal(answer, &recorded) != nil {
		t.Fatalf("the merger's POST %s = %d %s, want 201", path, status, answer)
	}
	return recorded.Result
}

type conflictMergeResult struct {
	Commit          string  `json:"commit_sha"`
	Verdict         string  `json:"verdict"`
	Session         string  `json:"session"`
	CarriedFrom     *string `json:"carried_from"`
	NegativeControl string  `json:"negative_control"`
	Observed        string  `json:"observed"`
}

func (c *conflictMergeRun) rerun(commit string) (bool, string) {
	content := c.git("show", commit+":a.go")
	mine, main := strings.Contains(content, "const Mine = true"), strings.Contains(content, "const Main = true")
	return mine && main, fmt.Sprintf("git show %s:a.go declares Mine=%t and Main=%t", commit, mine, main)
}

func (c *conflictMergeRun) decide(merge string) {
	t, r := c.t, c.r
	t.Helper()
	c.awaitChecks(merge, "no", "no")
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to carry join's receipt to the merge for the merger", func() bool {
		carried, _ := c.approvals(merge)
		return carried != 0
	})
	c.requireHeld(merge, "both results withheld at the merge")

	reason := "proof tests only that a.go is present, and the merge differs from git's merge of its parents in " + strings.Join(c.differs, " and ") + "."
	carried := c.asMerger("/api/v1/issues/"+r.key+"/result-carries", map[string]string{"check": "proof", "commit": merge, "carried_from": c.head, "reason": reason})
	if carried.Commit != merge || carried.Verdict != "pass" || carried.Session != c.merger.worker.session || carried.CarriedFrom == nil || *carried.CarriedFrom != c.head {
		t.Fatalf("the merger's carry of proof is %+v; want a pass at %s carried from %s by %s", carried, merge, c.head, c.merger.worker.session)
	}
	var read struct {
		Checks []struct {
			BlockID string                `json:"block_id"`
			Results []conflictMergeResult `json:"results"`
		} `json:"checks"`
	}
	r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/results", nil, http.StatusOK, &read)
	var atMerge []conflictMergeResult
	for _, check := range read.Checks {
		for _, result := range check.Results {
			if check.BlockID == "proof" && result.Commit == merge {
				atMerge = append(atMerge, result)
			}
		}
	}
	if want := "carried from " + c.head + ": " + reason; len(atMerge) != 1 || atMerge[0].Observed != want {
		t.Fatalf("proof's results at the merge %s read back as %+v; want the carry observed as %q", merge, atMerge, want)
	}
	c.awaitChecks(merge, "yes", "no")
	c.requireHeld(merge, "rerun withheld after the carry of proof")

	passed, observed := c.rerun(merge)
	c.git("update-ref", "refs/heads/control", merge)
	broken := c.r.repo.Commit(t, "control", map[string]string{"a.go": conflictMergeMainA}, "Take main's a.go")
	control := c.git("commit-tree", broken+"^{tree}", "-p", c.head, "-p", c.main, "-m", "The merge with main's a.go")
	failed, controlled := c.rerun(control)
	if !passed || failed {
		t.Fatalf("rerun passed=%t at the merge (%s) and passed=%t at its control %s (%s); want a pass and a fail", passed, observed, failed, control, controlled)
	}
	rerun := c.asMerger("/api/v1/issues/"+r.key+"/results", map[string]string{"check": "rerun", "verdict": "pass", "commit": merge,
		"observed": observed, "negative_control": controlled})
	if rerun.Commit != merge || rerun.Verdict != "pass" || rerun.Session != c.merger.worker.session || rerun.NegativeControl != controlled {
		t.Fatalf("rerun's result is %+v; want a pass at %s with its control, by %s", rerun, merge, c.merger.worker.session)
	}
	c.awaitChecks(merge, "yes", "yes")
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to approve the joined head at the merge after the merger's decisions", func() bool {
		_, approved := c.approvals(merge)
		return approved != 0
	})
	if moved, starts, stands := c.standing(merge); !stands {
		t.Fatalf("after the merger's decisions at %s the planned runs did not stand: changed %q, runtime starts %v (before %v)", merge, moved, starts, c.starts)
	}
}

func (c *conflictMergeRun) finalize(merge string) {
	t, r := c.t, c.r
	t.Helper()
	pullPath := fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, c.pull)
	var pull map[string]any
	r.hub("merge", http.MethodGet, pullPath, nil, http.StatusOK, &pull)
	merged := mergeAttestationInput(r, "main", "work")
	r.hub("merge", http.MethodPatch, pullPath, map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[c.pull] = merged
	r.githubMu.Unlock()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	pull["state"], pull["merged"], pull["merge_commit_sha"] = "closed", true, merged
	pull["merged_at"], pull["closed_at"], pull["updated_at"] = now, now, now
	pull["user"] = map[string]any{"login": "fixture-worker", "type": "User"}
	payload, err := json.Marshal(map[string]any{
		"action": "closed", "number": c.pull, "pull_request": pull,
		"repository": map[string]any{"id": attestationRepositoryID, "full_name": liveRepo,
			"name": "widgets", "default_branch": "main", "owner": map[string]string{"login": "acme"}},
		"installation": map[string]int{"id": 77}, "sender": map[string]string{"login": "fixture-worker", "type": "User"},
	})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(findingWebhookSecret))
	mac.Write(payload)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, c.listener.url+"/webhook/github", bytes.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", "pull_request")
	request.Header.Set("X-GitHub-Delivery", "conflict-merge-"+r.key)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the listener took the webhook of the merged pull request #%d with %d %s", c.pull, response.StatusCode, body)
	}
	var finalized bool
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to finalize the merged pull request from the webhook", func() bool {
		for _, event := range scratchEventsOf(t, r.dispatch.base, r.key) {
			if event.Type != "pull_request.finalized" {
				continue
			}
			var final struct {
				Number    int    `json:"number"`
				Head      string `json:"head"`
				Merge     string `json:"merge"`
				Protected bool   `json:"protected"`
			}
			if err := json.Unmarshal(event.Payload, &final); err != nil {
				t.Fatal(err)
			}
			if final.Number == c.pull && final.Merge == merged {
				finalized = final.Head == merge && final.Protected
				if !finalized {
					t.Fatalf("Dispatch finalized pull request #%d as %s; want the merge head %s protected", c.pull, event.Payload, merge)
				}
				return true
			}
		}
		return false
	})
	var view dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver A's work through the merge", func() bool {
		view = readTypedPlan(t, c.client, r.key)
		return attestationAttempt(t, view, c.work.Run).Delivered
	})
	work := attestationAttempt(t, view, c.work.Run)
	landed := slices.ContainsFunc(view.PullRequests, func(p dispatch.WorkflowPull) bool {
		return strings.EqualFold(p.Repository, liveRepo) && p.Number == c.pull && p.State == "merged" && p.Head == merge && p.Merge == merged && p.Protected
	})
	if !landed || !work.PassStands || work.Report == nil || work.Report.Commit != c.head || work.Report.PullRequest == nil || work.Report.PullRequest.Number != c.pull {
		t.Fatalf("A's work %s is %+v and the pull requests are %+v; want it delivered through #%d merged at %s as %s",
			c.work.ID, work, view.PullRequests, c.pull, merge, merged)
	}
	reported := c.merger.submit(t, c.client, report.Facts{Summary: "Merged the change.", Commit: merge,
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: c.pull, MergeCommit: merged}})
	c.merger.worker.endTurn()
	merger := attestationAttempt(t, readTypedPlan(t, c.client, r.key), reported.Run)
	if merger.Report == nil || merger.Report.ID != reported.ID || merger.Report.Status != report.Accepted || merger.Report.Commit != merge ||
		merger.Report.PullRequest == nil || merger.Report.PullRequest.MergeCommit != merged {
		t.Fatalf("the merger's report %s reads back as %+v; want it accepted at %s with the merge commit %s", reported.ID, merger.Report, merge, merged)
	}
}
