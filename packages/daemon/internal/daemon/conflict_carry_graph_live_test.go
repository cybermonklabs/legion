package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// newWorkWhy is the workflow core's reason for an approval that Dispatch's answer reset: a commit
// that is no merge of main alone leads from the approved head to the pull request's head.
const newWorkWhy = "the head changed without a forward merge of main"

// A repeat merge of main is a two-parent commit whose second parent, main, the approved head
// already holds. When that commit also edits the task, it merges nothing and brings unreviewed
// work. Whether a moved head keeps its approval is Dispatch's answer alone. Here the real Dispatch
// conflict worker reads the commit and answers that it does not carry. So the daemon must hold the
// merger at the new head, store that answer, reset the approval and run the stale steps again.
//
// This test is TestDispatchRejectsARepeatMergeOfMainThatEditsTheTask of cybermonklabs/legion#11844
// (its fixture commit 8b79bdf5), moved onto this line. Three checks differ, because this line's core
// differs from #11844's:
//   - This line tells the merger to hold at the move, before Dispatch answers. So the test waits for
//     the stored answer rather than reading it once after the hold.
//   - This line runs the tester (2) and the reviewer (3) again for new work at the merge, not the
//     owner's acceptance (4) too. So the stale steps are 2 and 3.
//   - This line's core has no STALE_STEPS_PENDING refusal of a merger's completion: the merger
//     merges on GitHub, and the daemon's hold is what tells it not to. So the last check is that the
//     merger's completion while the stale steps are owed moves nothing: the task stays at its merge
//     with steps 2 and 3 owed, and the merger is still told to hold.
func TestDispatchRejectsARepeatMergeOfMainThatEditsTheTask(t *testing.T) {
	r := newConflictCarryGraph(t)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer tester reviewer acceptance:owner"}})
	r.openGate(phase.Implementing)
	worker, a := r.takeStep("a", phase.Implementing)
	r.writeFile(r.local(r.key, a.dir), "a.go", "task A\n")
	r.implement(worker, a)
	passed := r.lasts["a"]
	number, merger, _ := r.acceptA(a.branch, passed)
	base := r.repo.Head(t, "main")
	if base == passed || !r.ancestor(base, passed) {
		t.Fatalf("the accepted head %s must already contain main %s", passed, base)
	}

	// Use commit-tree because an ordinary merge would report that the branch is up to date.
	root := t.TempDir()
	work := filepath.Join(root, "repeat")
	r.git.Run(root, "git", "clone", "--quiet", "--branch", a.branch, r.repo.Dir(), work)
	r.writeFile(work, "a.go", "unreviewed work\n")
	r.git.Run(work, "git", "add", "--", "a.go")
	tree := r.git.Run(work, "git", "write-tree")
	head := r.git.Run(work, "git", "commit-tree", tree, "-p", passed, "-p", base, "-m", "Repeat merge with an edit")
	r.git.Run(work, "git", "push", "--quiet", "origin", head+":refs/heads/"+a.branch)
	if diff := r.git.Run(work, "git", "diff", "--name-only", passed, head); diff != "a.go" {
		t.Fatalf("the repeat merge changed %q, want the unreviewed edit to a.go", diff)
	}

	var answer dispatch.ForwardMergeAnswer
	r.person(http.MethodGet, fmt.Sprintf("/api/v2/repositories/%s/forward-merge?base=main&from=%s&to=%s", liveRepo, passed, head),
		nil, http.StatusOK, &answer)
	if carries, decided := answer.Carries(); !decided || carries || answer.From != passed || answer.To != head {
		t.Fatalf("Dispatch answered %+v, want a decided no-carry answer for the repeat merge", answer)
	}

	r.publishPull(number, "synchronize", a.branch, passed, head, "")
	r.passRequiredCheck(number, head, 2)
	if decision := r.awaitMergeDecision(number, head); decision != "hold@"+head {
		t.Errorf("daemon decision at %s = %q, want hold after Dispatch refused carry", head, decision)
	}
	saved := r.awaitCarryAnswer(number, head)
	if carries, decided := saved.Carries(); !decided || carries || saved.From != passed || saved.To != head {
		t.Errorf("daemon recorded %+v, want Dispatch's decided no-carry answer", saved)
	}
	r.awaitTaskAtMerge(2, 3)
	if approval := r.approvalCommitPull(number).Approval; approval == nil || approval.Yes || approval.ResetWhy != newWorkWhy ||
		approval.MergerTold != "hold@"+head {
		t.Errorf("the approval after Dispatch refused carry = %+v, want no, reset because %q, and the merger told to hold at %s",
			approval, newWorkWhy, head)
	}
	code, body := r.complete(merger, api.HandoffCompleteRequest{Summary: "ready to merge", Commit: head})
	if code >= http.StatusInternalServerError {
		t.Fatalf("merger completion while stale steps are owed = %d %s, want an answer that moves nothing", code, body)
	}
	r.requireTaskAtMerge(2, 3)
	if decision := r.mergeDecision(number, head); decision != "hold@"+head {
		t.Fatalf("after the merger's completion (%d %s) the daemon decision at %s = %q, want hold while stale steps 2 and 3 are owed",
			code, body, head, decision)
	}
}

// A clean merge of main is a merge commit of the approved head and a newer main, with no edit of
// its own. The real Dispatch conflict worker answers that only merges of main lead to it, so the
// approval carries and no step runs again. The merger is told to merge the new head only once that
// answer is stored: the daemon writes the answer and the merger's mark in one transaction, so a
// merge@ mark seen with no stored answer means the merger was released before Dispatch answered.
// This is the control of TestDispatchRejectsARepeatMergeOfMainThatEditsTheTask: the same rig, the
// same Dispatch, and a commit that does carry.
func TestDispatchCarriesACleanMergeOfMainAndOnlyThenReleasesTheMerger(t *testing.T) {
	r := newConflictCarryGraph(t)
	r.giveTasksPlan(tasksPlan{order: []string{"a"}, steps: map[string]string{"a": "implementer tester reviewer acceptance:owner"}})
	r.openGate(phase.Implementing)
	worker, a := r.takeStep("a", phase.Implementing)
	r.writeFile(r.local(r.key, a.dir), "a.go", "task A\n")
	r.implement(worker, a)
	passed := r.lasts["a"]
	number, merger, before := r.acceptA(a.branch, passed)

	main := r.repo.Commit(t, "main", map[string]string{"c.go": "new main\n"}, "main changes c.go")
	root := t.TempDir()
	work := filepath.Join(root, "merge")
	r.git.Run(root, "git", "clone", "--quiet", "--branch", a.branch, r.repo.Dir(), work)
	r.git.Run(work, "git", "merge", "--quiet", "--no-ff", "--no-edit", main)
	moved := r.git.Run(work, "git", "rev-parse", "HEAD")
	if parents := r.git.Run(work, "git", "show", "-s", "--format=%P", moved); parents != passed+" "+main {
		t.Fatalf("merge %s has parents %s, want %s then %s", moved, parents, passed, main)
	}
	r.git.Run(work, "git", "push", "--quiet", "origin", "HEAD:refs/heads/"+a.branch)

	var answer dispatch.ForwardMergeAnswer
	r.person(http.MethodGet, fmt.Sprintf("/api/v2/repositories/%s/forward-merge?base=main&from=%s&to=%s", liveRepo, passed, moved),
		nil, http.StatusOK, &answer)
	if carries, decided := answer.Carries(); !decided || !carries || answer.From != passed || answer.To != moved {
		t.Fatalf("Dispatch answered %+v, want a decided carry answer for the clean merge of main", answer)
	}

	r.publishPull(number, "synchronize", a.branch, passed, moved, "")
	r.passRequiredCheck(number, moved, 2)
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the daemon's merge@"+moved+" after Dispatch carried the approval", func() bool {
		return r.mergeDecision(number, moved) == "merge@"+moved
	})
	pr := r.approvalCommitPull(number)
	if pr.ForwardRead == nil || pr.ForwardRead.Answer == nil {
		t.Fatalf("the daemon told the merger to merge %s with no stored answer of Dispatch's (read %+v)", moved, pr.ForwardRead)
	}
	if saved := pr.ForwardRead.Answer; saved.From != passed || saved.To != moved {
		t.Fatalf("the daemon told the merger to merge %s on Dispatch's answer %+v, want the answer from %s to %s", moved, saved, passed, moved)
	} else if carries, decided := saved.Carries(); !decided || !carries {
		t.Fatalf("the daemon told the merger to merge %s on Dispatch's answer %+v, want a decided carry", moved, saved)
	}
	if approval := pr.Approval; approval == nil || !approval.Yes || approval.Head != passed {
		t.Fatalf("the approval after Dispatch carried it = %+v, want yes at the approved head %s", approval, passed)
	}
	r.requireTaskAtMerge()
	after := r.runsOfA()
	for place, run := range before {
		if after[place].Ref != run.Ref {
			t.Fatalf("task a reran %v after a clean merge of main Dispatch carried: %v replaced by %v", place, run.Ref, after[place].Ref)
		}
	}
	r.awaitMergerPermit(merger.token, moved)
}

type conflictCarryGraph struct {
	*tasksRig
	checks sync.Map // head SHA of each passing run of the required check
}

const conflictCarryRequiredCheck = "build"

func newConflictCarryGraph(t *testing.T) *conflictCarryGraph {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	r := &conflictCarryGraph{tasksRig: newTasksPodRig(t, &proof, false)}
	r.repo.Commit(t, "main", map[string]string{"a.go": "base\n", "b.go": "unchanged\n", "c.go": "old main\n"}, "starting tree")
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: r.serve})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, r.startCarryDispatch(t), 1, config.Project{}, nil)
	r.boot()
	r.registerArchitects()
	owner := r.worker(claim.RoleArchitect)
	r.notices.holds(string(owner.token), owner.session)
	r.keepSessionFile(r.key, owner.session)
	return r
}

func (r *conflictCarryGraph) startCarryDispatch(t *testing.T) *scratchDispatch {
	t.Helper()
	bare := r.repo.Dir()
	r.git.Run(bare, "git", "config", "uploadpack.allowFilter", "true")
	r.git.Run(bare, "git", "config", "uploadpack.allowAnySHA1InWant", "true")
	origin := t.TempDir()
	link := filepath.Join(origin, liveRepo+".git")
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(bare, link); err != nil {
		t.Fatal(err)
	}
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		repo := map[string]any{"id": 1, "full_name": liveRepo, "default_branch": "main"}
		switch req.Method + " " + req.URL.Path {
		case "GET /app":
			fmt.Fprint(w, `{"id":1,"slug":"dispatch-carry"}`)
		case "GET /app/installations":
			fmt.Fprint(w, `[]`)
		case "GET /repos/" + liveRepo + "/installation", "GET /app/installations/1":
			fmt.Fprint(w, `{"id":1,"permissions":{"contents":"read","metadata":"read"}}`)
		case "GET /repos/" + liveRepo:
			_ = json.NewEncoder(w).Encode(repo)
		case "POST /app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": "installation-token", "expires_at": time.Now().Add(time.Hour),
				"permissions":  map[string]string{"contents": "read", "metadata": "read"},
				"repositories": []any{repo},
			})
		default:
			if !r.repo.Handler(w, req) {
				http.NotFound(w, req)
			}
		}
	}})
	return startScratchDispatchOn(t, scratchDispatchOptions{github: github,
		env: []string{"DISPATCH_MERGE_WINDOW_WORKER_URL=" + startFixtureConflictWorker(t, origin)}})
}

func startFixtureConflictWorker(t *testing.T, origin string) string {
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
		"MERGE_WINDOW_GIT_DIR=" + t.TempDir(), "MERGE_WINDOW_ORIGIN=file://" + origin, "MERGE_WINDOW_PARALLEL=2"}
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
			<-exited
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

func (r *conflictCarryGraph) takeStep(task string, at phase.Phase) (*stepClaimant, taskStep) {
	r.t.Helper()
	return r.stepWhere(task+" at "+string(at), func(step taskStep) bool {
		return step.task == task && step.phase == string(at)
	})
}

func (r *conflictCarryGraph) acceptA(branch, head string) (int, *stepClaimant, map[record.StepPlace]record.Run) {
	r.t.Helper()
	number := r.openPullOf(branch)
	if number == 0 {
		r.t.Fatalf("task a has no pull request on %s", branch)
	}
	tester, step := r.takeStep("a", phase.Testing)
	r.test(tester, step)
	r.reviewAt(number, head)
	r.waitPhase(phase.Accepting)
	r.signOffA()
	r.waitPhase(phase.Merging)
	retro, retrospective := r.takeStep("a", phase.Retro)
	r.retroOf(retro, retrospective)
	merger, _ := r.takeStep("a", phase.Merging)
	r.notices.holds(string(merger.token), merger.session)
	merger.endTurn()
	before := r.runsOfA()
	r.awaitPasses(before, head, 1, 2, 3, 4)
	r.passRequiredCheck(number, head, 1)
	return number, merger, before
}

func (r *conflictCarryGraph) reviewAt(number int, head string) {
	r.t.Helper()
	reviewer, step := r.takeStep("a", phase.Reviewing)
	if head != r.repo.Head(r.t, step.branch) || number != r.openPullOf(step.branch) {
		r.t.Fatalf("the reviewer did not take pull request #%d at %s", number, head)
	}
	r.review(reviewer, step)
}

// signOffA is the owner's sign-off of task a, which on this line names no head: the owner signs
// off the head the task stands at.
func (r *conflictCarryGraph) signOffA() {
	r.t.Helper()
	owner := r.worker(claim.RoleArchitect)
	owner.ownTurn()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", api.SignOffRequest{
		GrantID: owner.grant(), Issue: r.key, Task: "a",
	}, false); status != http.StatusOK {
		r.t.Fatalf("owner sign-off of task a = %d %s, want 200", status, body)
	}
}

// taskAtMerge is nil where task a runs at its original merge owing exactly reruns, else why not.
func (r *conflictCarryGraph) taskAtMerge(reruns ...int64) error {
	return store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, r.key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("issue %s is missing", r.key)
		}
		plan, err := r.records.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return err
		}
		if plan == nil {
			return fmt.Errorf("issue %s has no plan", issue.Key)
		}
		task, ok := plan.TaskOf("a")
		if !ok || task.State != record.TaskRunning || task.Place.Kind != record.PlaceMerge {
			return fmt.Errorf("task a = %s at %+v, want running at its original merge", task.State, task.Place)
		}
		if !slices.Equal(task.Reruns, reruns) {
			return fmt.Errorf("task a at the merge has stale steps %v, want %v", task.Reruns, reruns)
		}
		return nil
	})
}

func (r *conflictCarryGraph) requireTaskAtMerge(reruns ...int64) {
	r.t.Helper()
	if err := r.taskAtMerge(reruns...); err != nil {
		r.t.Fatal(err)
	}
}

// awaitTaskAtMerge waits until task a runs at its original merge owing exactly reruns.
func (r *conflictCarryGraph) awaitTaskAtMerge(reruns ...int64) {
	r.t.Helper()
	var last error
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		last = r.taskAtMerge(reruns...)
		return last == nil
	}) {
		r.t.Fatalf("task a never stood at its merge owing %v: %v", reruns, last)
	}
}

func (r *conflictCarryGraph) runsOfA() map[record.StepPlace]record.Run {
	r.t.Helper()
	runs := make(map[record.StepPlace]record.Run)
	if err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		all, err := r.records.Runs(ctx, tx, []string{r.key})
		for _, run := range all {
			if place := run.Ref.Place(); place.Task == "a" {
				runs[place] = run
			}
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return runs
}

func (r *conflictCarryGraph) awaitPasses(runs map[record.StepPlace]record.Run, head string, positions ...int) {
	r.t.Helper()
	want := make(map[record.StepPlace]int64, len(positions))
	for _, position := range positions {
		kind := record.PlaceStep
		if position == 0 {
			kind = record.PlaceMerge
		}
		place := record.StepPlace{Task: "a", Kind: kind, Place: position}
		run := runs[place]
		if run.Mark != record.RunEnded || run.EndCommit != head {
			r.t.Fatalf("task a %s %d has run %+v, want an ended run at %s", kind, position, run, head)
		}
		want[place] = run.Ref.Starts()
	}
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, fmt.Sprintf("Dispatch's passes of task a at %s for %v", head, positions), func() bool {
		var result stepRecordsRead
		r.person(http.MethodGet, "/api/v1/issues/"+r.key+"/steps", nil, http.StatusOK, &result)
		found := 0
		for _, step := range result.records() {
			place := record.StepPlace{Task: step.Task, Kind: step.Kind, Place: step.Step}
			if want[place] == int64(step.Attempt) && step.Attempt > 0 && step.Result == "passed" && step.EndCommit != nil && *step.EndCommit == head {
				found++
			}
		}
		return found == len(want)
	})
}

func (r *conflictCarryGraph) awaitMergerPermit(merger claim.Token, head string) {
	r.t.Helper()
	topic := notify.RoleTopicPrefix + string(merger)
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the merger's instruction to merge "+head, func() bool {
		for _, notice := range r.notices.acceptedOn(topic) {
			if strings.Contains(notice.Message, head) && strings.Contains(notice.Message, "merge that head only") {
				return true
			}
		}
		return false
	})
}

func (r *conflictCarryGraph) mergeDecision(number int, head string) string {
	r.t.Helper()
	var decision string
	if err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		pr, err := r.records.PullRequestByNumber(ctx, tx, liveRepo, number)
		if pr != nil && pr.HeadSHA == head && pr.Approval != nil && strings.HasSuffix(pr.Approval.MergerTold, "@"+head) {
			decision = pr.Approval.MergerTold
		}
		return err
	}); err != nil {
		r.t.Fatal(err)
	}
	return decision
}

func (r *conflictCarryGraph) awaitMergeDecision(number int, head string) string {
	r.t.Helper()
	var decision string
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the daemon's merge decision at "+head, func() bool {
		decision = r.mergeDecision(number, head)
		return decision != ""
	})
	return decision
}

func (r *conflictCarryGraph) writeFile(dir, name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *conflictCarryGraph) publishPull(number int, action, branch, before, head, merge string) {
	r.t.Helper()
	r.pullEvent(number, action, branch, before, head, merge, "legion-implement[bot]")
}

func (r *conflictCarryGraph) pullEvent(number int, action, branch, before, head, merge, sender string) {
	r.t.Helper()
	fields := map[string]string{"kind": "pr", "action": action, "repo": liveRepo, "number": strconv.Itoa(number),
		"before": before, "sender": sender, "head_sha": head, "base_ref": "main", "head_ref": branch,
		"head_repo": liveRepo, "updated_at": time.Now().UTC().Format(time.RFC3339Nano)}
	if merge != "" {
		fields["merged"], fields["merge_commit_sha"] = "true", merge
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d", r.githubSubjectPrefix(), number)
	r.waitProcessed(r.publish(subject, "github", "conflict-carry-"+action+"-"+head, string(payload)))
}

func (r *conflictCarryGraph) passRequiredCheck(number int, head string, attempt int) {
	r.t.Helper()
	id := number*1000 + attempt
	r.checks.Store(head, id)
	group := func(names ...string) map[string]any {
		return map[string]any{"count": len(names), "checks": append([]string{}, names...)}
	}
	payload, err := json.Marshal(map[string]any{
		"kind": "checks", "repo": liveRepo, "number": strconv.Itoa(number), "sha": head,
		"check_runs": []map[string]any{{"name": conflictCarryRequiredCheck, "id": id}},
		"generation": 0, "snapshot": "build-" + head, "settled_at": time.Now().UnixMilli(), "failing_checks": []string{},
		"passed": group(conflictCarryRequiredCheck), "failed": group(), "cancelled": group(), "running": group(), "queued": group(), "skipped": group(),
	})
	if err != nil {
		r.t.Fatal(err)
	}
	subject := fmt.Sprintf("%s.pr.%d.checks", r.githubSubjectPrefix(), number)
	r.waitProcessed(r.publish(subject, "github", "conflict-carry-build-"+head, string(payload)))
}

// serve is the rig's GitHub. It answers GitHub's compare of two heads with each commit's parents as
// GitHub sends them. No daemon of this line asks it: only a daemon that reads commit parents itself
// to decide whether a head merges main, as the red run's plant does, reads it.
func (r *conflictCarryGraph) serve(w http.ResponseWriter, req *http.Request) {
	path := strings.TrimPrefix(req.URL.Path, "/repos/"+liveRepo)
	switch {
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/compare/"):
		r.compare(w, req, strings.TrimPrefix(path, "/compare/"))
	case req.Method == http.MethodGet && (path == "/rules/branches/main" || path == "/rules/branches/release"):
		_ = json.NewEncoder(w).Encode([]map[string]any{{"type": "required_status_checks", "parameters": map[string]any{
			"required_status_checks": []map[string]string{{"context": conflictCarryRequiredCheck}}, "strict_required_status_checks_policy": false,
		}}})
	case req.Method == http.MethodGet && (path == "/branches/main" || path == "/branches/release"):
		_ = json.NewEncoder(w).Encode(map[string]any{"name": strings.TrimPrefix(path, "/branches/"), "protected": false})
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/commits/") && strings.HasSuffix(path, "/check-runs"):
		head := strings.TrimSuffix(strings.TrimPrefix(path, "/commits/"), "/check-runs")
		runs := []map[string]any{}
		if id, ok := r.checks.Load(head); ok {
			runs = append(runs, map[string]any{"id": id, "name": conflictCarryRequiredCheck, "head_sha": head, "status": "completed", "conclusion": "success"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": runs})
	default:
		r.serveGitHub(w, req)
	}
}

func conflictCarryCommit(fields []string) map[string]any {
	parents := make([]map[string]string, 0, len(fields)-1)
	for _, parent := range fields[1:] {
		parents = append(parents, map[string]string{"sha": parent})
	}
	return map[string]any{"sha": fields[0], "parents": parents}
}

func (r *conflictCarryGraph) compare(w http.ResponseWriter, req *http.Request, pair string) {
	answer := httptest.NewRecorder()
	r.repo.Handler(answer, req)
	if answer.Code != http.StatusOK {
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
		return
	}
	var body map[string]any
	if err := json.Unmarshal(answer.Body.Bytes(), &body); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	base, head, _ := strings.Cut(pair, "...")
	out, err := r.git.Try(r.repo.Dir(), "git", "rev-list", "--reverse", "--parents", "--end-of-options", head, "^"+base, "--")
	if err != nil {
		http.Error(w, out, http.StatusInternalServerError)
		return
	}
	commits := make([]map[string]any, 0)
	for line := range strings.Lines(out) {
		commits = append(commits, conflictCarryCommit(strings.Fields(line)))
	}
	body["commits"] = commits
	_ = json.NewEncoder(w).Encode(body)
}

func (r *conflictCarryGraph) approvalCommitPull(number int) record.PullRequest {
	r.t.Helper()
	pr, err := store.ReadOnly(r.t.Context(), r.st.Pool(), "read approval commit pull request", func(ctx context.Context, tx pgx.Tx) (*record.PullRequest, error) {
		return r.records.PullRequestRowByNumber(ctx, tx, liveRepo, number)
	})
	if err != nil || pr == nil {
		r.t.Fatalf("read pull request %d: %v (%v)", number, pr, err)
	}
	return *pr
}

// awaitCarryAnswer waits until pull request number holds an answer of Dispatch's to a read of
// whether only merges of main lead to head, and returns that answer.
func (r *conflictCarryGraph) awaitCarryAnswer(number int, head string) dispatch.ForwardMergeAnswer {
	r.t.Helper()
	var read *record.ForwardRead
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		read = r.approvalCommitPull(number).ForwardRead
		return read != nil && read.Answer != nil && read.Head == head
	}) {
		r.t.Fatalf("the daemon did not record the carry answer of %s: its forward read is %+v", head, read)
	}
	return *read.Answer
}
