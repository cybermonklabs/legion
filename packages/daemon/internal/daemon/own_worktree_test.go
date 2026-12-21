package daemon

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestEachTaskSessionWorksInItsOwnWorktree drives the three tasks of the worktree check through
// the whole daemon, its Kubernetes runtime fake and real Git. B takes its step with A's writer
// still running. Both of C's joined steps take their turns before either is allowed to report.
func TestEachTaskSessionWorksInItsOwnWorktree(t *testing.T) {
	t.Parallel()

	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a", "b", "c"},
		needs: map[string][]string{"b": {"a"}, "c": {"a", "b"}},
		steps: map[string]string{"a": "implementer", "b": "implementer", "c": "tester+reviewer"}})
	r.openGate(phase.Implementing)

	a, aStep := r.nextStep("A's implementation")
	aCopy := readOwnWorktree(t, r, a, aStep)
	if aStep.task != "a" || aStep.place != 1 || a.role != claim.RoleImplementer {
		t.Fatalf("first start = %s step %d by %s; want A's implementer", aStep.task, aStep.place, a.role)
	}
	writer := startOwnWorktreeWriter(t, aCopy.dir)
	running := claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}
	if err := r.d.reportActivity(a.token, a.session, a.secret, running); err != nil {
		t.Fatal(err)
	}
	aHead := pushOwnWorktreeImplementation(t, r, aStep)
	before := writer.ticks(t)
	reported := time.Now()
	completeOwnWorktreeStep(t, r, a, "implement", aHead, "")
	endOwnWorktreeTurnWithWriter(a)

	// Let a blocked B eventually take the very same step, so the restored hand-over gate can
	// fail on the lost overlap rather than on a missing prompt. A normal B does not wait here.
	settleWriter := sync.OnceValue(func() error {
		if err := writer.stop(); err != nil {
			return fmt.Errorf("wait for A's writer: %w", err)
		}
		return r.d.reportActivity(a.token, a.session, a.secret, claim.BackgroundWork{})
	})
	release := time.AfterFunc(30*time.Second, func() { _ = settleWriter() })
	defer func() {
		release.Stop()
		if err := settleWriter(); err != nil {
			t.Errorf("settle A's writer: %v", err)
		}
	}()
	b, bStep := r.nextStep("B's implementation after A passed")
	bCopy := readOwnWorktree(t, r, b, bStep)
	if bStep.task != "b" || bStep.place != 1 || b.role != claim.RoleImplementer || r.taskStates()["a"] != record.TaskPassed {
		t.Fatalf("second start = %s step %d by %s; tasks %v; want B's implementer after A passed", bStep.task, bStep.place, b.role, r.taskStates())
	}
	select {
	case <-writer.done:
		t.Fatal("B started only after A's background writer stopped")
	default:
	}
	t.Logf("B started %s after A reported, while writer pid %d was running", time.Since(reported).Round(time.Millisecond), writer.cmd.Process.Pid)
	if aCopy.dir == bCopy.dir || a.session == b.session || bCopy.common != aCopy.common {
		t.Fatalf("A and B did not start in distinct sessions and worktrees of one repository: A=%+v B=%+v", aCopy, bCopy)
	}
	if bCopy.head != aHead {
		t.Fatalf("B started at %s; want the exact commit A pushed, %s", bCopy.head, aHead)
	}
	if status := r.inPod(bStep.dir, "status", "--porcelain", "--untracked-files=all", "--ignored"); status != "" {
		t.Fatalf("B's starting worktree has more than A's pushed commit: %s", status)
	}
	if _, err := os.Lstat(filepath.Join(bCopy.dir, ownWorktreeWriterFile)); !os.IsNotExist(err) {
		t.Fatalf("A's unpushed writer file is not absent from B: %v", err)
	}
	atB := writer.ticks(t)
	if atB < before || !testwait.Holds(4*time.Second, 50*time.Millisecond, func() bool { return writer.ticks(t) > atB }) {
		t.Fatalf("A's writer did not keep writing across B's start (before A's report %d, at B's start %d)", before, atB)
	}
	t.Logf("A's unpushed writer grew past %d writes after B started; B was clean at %s", atB, bCopy.head)
	release.Stop()
	if err := settleWriter(); err != nil {
		t.Fatalf("settle A's writer: %v", err)
	}

	bHead := pushOwnWorktreeImplementation(t, r, bStep)
	completeOwnWorktreeStep(t, r, b, "implement", bHead, "")
	b.endTurn()

	first, firstStep := r.nextStep("the first of C's joined tester and reviewer")
	firstCopy := readOwnWorktree(t, r, first, firstStep)
	second, secondStep := r.nextStep("the other of C's joined tester and reviewer, before either reports")
	secondCopy := readOwnWorktree(t, r, second, secondStep)
	if firstStep.task != "c" || secondStep.task != "c" || first.session == second.session || first.token == second.token {
		t.Fatalf("C did not give two joined steps to distinct sessions: %+v, %+v", firstCopy, secondCopy)
	}
	members := map[claim.Role]int{first.role: firstStep.place, second.role: secondStep.place}
	if members[claim.RoleTester] != 1 || members[claim.RoleReviewer] != 2 {
		t.Fatalf("C's joined steps = %v; want tester at 1 and reviewer at 2", members)
	}
	if firstCopy.dir == secondCopy.dir {
		t.Fatalf("C's joined tester and reviewer share one working directory: %s", firstCopy.dir)
	}
	if firstCopy.dir == aCopy.dir || firstCopy.dir == bCopy.dir || secondCopy.dir == aCopy.dir || secondCopy.dir == bCopy.dir ||
		firstCopy.common != aCopy.common || secondCopy.common != aCopy.common || firstCopy.head != secondCopy.head {
		t.Fatalf("C's sessions did not start in two new worktrees of the same repository at one head: %+v, %+v", firstCopy, secondCopy)
	}
	joined := firstCopy.head
	if got := r.repo.Head(t, firstStep.branch); got != joined || firstStep.branch != secondStep.branch {
		t.Fatalf("C did not start at its joined branch head: %s and %s, GitHub at %s, checked out %s", firstStep.branch, secondStep.branch, got, joined)
	}
	for _, dir := range []string{firstStep.dir, secondStep.dir} {
		for _, input := range []string{aHead, bHead} {
			r.inPod(dir, "merge-base", "--is-ancestor", input, joined)
		}
		for _, task := range []string{"a", "b"} {
			if got, err := os.ReadFile(filepath.Join(r.local(r.key, dir), task+".txt")); err != nil || string(got) != "task "+task+"\n" {
				t.Fatalf("C's worktree %s read input %s as %q: %v", dir, task, got, err)
			}
		}
	}
	tester, reviewer := first, second
	if tester.role != claim.RoleTester {
		tester, reviewer = second, first
	}
	completeOwnWorktreeStep(t, r, tester, "test", joined, "pass")
	tester.endTurn()
	pull := r.openPullOf(firstStep.branch)
	if pull == 0 {
		t.Fatalf("C's joined branch %s has no pull request", firstStep.branch)
	}
	r.waitProcessed(r.personReviews(pull, "APPROVED", joined))
	completeOwnWorktreeStep(t, r, reviewer, "review", joined, "")
	reviewer.endTurn()
	assertOwnWorktreeAttestations(t, r, aHead, bHead, joined)
	r.inOnePod()
}

const ownWorktreeWriterFile = "unpublished-writer.log"

type ownWorktreeStart struct {
	dir, head, common string
}

// The simulated session runs in the directory the daemon assigned and the pod actually made.
// Read its CWD and HEAD with real commands, not the rig's cached copy or start metadata.
func readOwnWorktree(t *testing.T, r *tasksRig, agent *stepClaimant, step taskStep) ownWorktreeStart {
	t.Helper()
	if step.dir == "" || agent.session == "" {
		t.Fatalf("task %s step %d gave %s no working directory or session", step.task, step.place, agent.token)
	}
	cwd, err := r.git.Try(r.local(r.key, step.dir), "pwd", "-P")
	if err != nil {
		t.Fatalf("read CWD of task %s step %d session %s: %v (%s)", step.task, step.place, agent.session, err, cwd)
	}
	start := ownWorktreeStart{dir: strings.TrimSpace(cwd), head: r.inPod(step.dir, "rev-parse", "HEAD"),
		common: r.inPod(step.dir, "rev-parse", "--path-format=absolute", "--git-common-dir")}
	listed := r.inPod(step.dir, "worktree", "list", "--porcelain")
	t.Logf("task %s step %d %s session %s cwd %s at %s, common git dir %s\n%s",
		step.task, step.place, agent.role, agent.session, start.dir, start.head, start.common, listed)
	if start.dir == "" || start.head == "" || start.common == "" || !strings.Contains("\n"+listed+"\n", "\nworktree "+start.dir+"\nHEAD "+start.head+"\n") {
		t.Fatalf("session %s's starting directory and commit are missing from git worktree list", agent.session)
	}
	return start
}

func pushOwnWorktreeImplementation(t *testing.T, r *tasksRig, step taskStep) string {
	t.Helper()
	file := step.task + ".txt"
	if err := os.WriteFile(filepath.Join(r.local(r.key, step.dir), file), []byte("task "+step.task+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.inPod(step.dir, "add", "--", file)
	r.inPod(step.dir, "commit", "--quiet", "-m", "Implement task "+step.task)
	r.inPod(step.dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+step.branch)
	head := r.inPod(step.dir, "rev-parse", "HEAD")
	if remote := r.repo.Head(t, step.branch); remote != head {
		t.Fatalf("task %s pushed %s, GitHub holds %s", step.task, head, remote)
	}
	if r.openPullOf(step.branch) == 0 {
		base := "main"
		if named := pullBasePattern.FindStringSubmatch(step.text); named != nil {
			base = named[1]
		}
		r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/pulls", map[string]string{
			"title": r.key + ": " + step.task, "head": step.branch, "base": base, "body": "Dispatch: " + r.key,
		}, http.StatusCreated, nil)
	}
	return head
}

func completeOwnWorktreeStep(t *testing.T, r *tasksRig, agent *stepClaimant, word, head, verdict string) {
	t.Helper()
	req := api.HandoffCompleteRequest{Summary: "passed at " + head, Commit: head, Verdict: verdict, Report: r.report(agent.session, word)}
	if status, body := r.complete(agent, req); status != http.StatusOK {
		t.Fatalf("%s completion at %s = %d %s; want 200", word, head, status, body)
	}
}

func endOwnWorktreeTurnWithWriter(agent *stepClaimant) {
	// The normal endTurn sends a blank activity report first, which would hide a running writer.
	agent.mu.Lock()
	ended := agent.open
	agent.open = nil
	agent.mu.Unlock()
	agent.send(shimwire.AgentEnd{})
	for _, id := range ended {
		agent.send(shimwire.PromptResult{ID: id, AgentInvoked: true, Status: "completed"})
	}
}

type ownWorktreeWriter struct {
	cmd  *exec.Cmd
	file string
	done chan struct{}
	err  error // written before done is closed
	stop func() error
}

func startOwnWorktreeWriter(t *testing.T, dir string) *ownWorktreeWriter {
	t.Helper()
	// The shell is a separate process in A's worktree. A gate file outside the repository ends
	// the writer without touching its unpushed log or killing a sleep subprocess.
	stop := filepath.Join(t.TempDir(), "stop-writer")
	writer := &ownWorktreeWriter{file: filepath.Join(dir, ownWorktreeWriterFile), done: make(chan struct{})}
	writer.cmd = exec.CommandContext(t.Context(), "sh", "-ec", `while [ ! -e "$1" ]; do printf 'tick\n' >> "$2"; sleep 1; done`, "sh", stop, ownWorktreeWriterFile)
	writer.cmd.Dir = dir
	if err := writer.cmd.Start(); err != nil {
		t.Fatalf("start A's writer: %v", err)
	}
	go func() {
		writer.err = writer.cmd.Wait()
		close(writer.done)
	}()
	writer.stop = sync.OnceValue(func() error {
		if err := os.WriteFile(stop, nil, 0o600); err != nil {
			return err
		}
		<-writer.done
		return writer.err
	})
	t.Cleanup(func() { _ = writer.stop() })
	if !testwait.Holds(4*time.Second, 50*time.Millisecond, func() bool { return writer.ticks(t) > 0 }) {
		t.Fatal("A's writer produced no tick in its working directory")
	}
	return writer
}

func (w *ownWorktreeWriter) ticks(t *testing.T) int {
	t.Helper()
	p, err := os.ReadFile(w.file)
	if os.IsNotExist(err) {
		return 0
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Count(string(p), "\n")
}

func assertOwnWorktreeAttestations(t *testing.T, r *tasksRig, aHead, bHead, joined string) {
	t.Helper()
	for _, input := range []struct{ task, head string }{{"a", aHead}, {"b", bHead}} {
		for _, place := range []int{1, 2} {
			var pushed, read, verdict string
			err := r.st.Pool().QueryRow(t.Context(), `select source_head, read_head, verdict from task_attestations
				where issue = $1 and task = $2 and attester = 'c' and position = $3`, r.key, input.task, place).Scan(&pushed, &read, &verdict)
			if err != nil || pushed != input.head || read != joined || verdict != "pass" {
				t.Fatalf("C step %d attests %s at %s from %s as %q (%v); want %s from join %s as pass", place, input.task, pushed, read, verdict, err, input.head, joined)
			}
			t.Logf("C step %d passed input %s at %s from joined head %s", place, input.task, pushed, read)
		}
	}
}
