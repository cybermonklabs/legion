package daemon

import (
	"bytes"
	"context"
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

// TestAMergeOfMainKeepsThePlannedRunsAndAMergeOfAnotherTasksHeadRunsThemAgain runs issue A on the
// default plan with the daemon, its controlled runtime and a scratch Dispatch whose check-states
// settler reads moved heads with the real conflict worker (cmd/merge-window) over the real
// repository. A's implementer delivers the pull request at H, whose only change is to a.go; the
// tester and the reviewer pass H, the architect accepts H, and the merger starts at H and waits.
// Each subtest then moves the pull request's head once and lets Dispatch settle the new head:
//
//   - case1_resolved, case2_b_go_changed and case3_c_go_left_out: main changes a.go, in conflict
//     with H, and c.go, and the head becomes a merge of main into H that resolves a.go and
//     otherwise equals git merge-tree --write-tree of the two parents, also changes b.go, or
//     leaves out main's change to c.go. Every planned pass stands, no task is ready, and the
//     runtime starts no tester, reviewer or acceptance again.
//   - case4_task_b_head: the head becomes a merge of another task's head into H. The implementer's
//     report goes stale and no planned pass stands; the implementer reports the new head, and the
//     tester, the reviewer and the architect's acceptance each run again, once, at it.
//
// Control: the conflict worker taking every two-parent merge as a forward merge of main keeps the
// passes at the merge of the other task's head, and case4_task_b_head fails.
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
			c := newConflictMergeRun(t)
			merge := c.mergeMain(row.changeB, row.keepC, row.differs)
			c.settle(merge)
			c.requireStanding(merge)
		})
	}
	t.Run("case4_task_b_head", func(t *testing.T) {
		t.Parallel()
		c := newConflictMergeRun(t)
		merge := c.mergeTaskB()
		c.settle(merge)
		c.requireStale(merge)
		c.requireRunAgain(merge)
	})
}

type conflictMergeRun struct {
	t        *testing.T
	r        *tasksRig
	client   *dispatch.HTTPClient
	provider *pgx.Conn
	pull     int
	base     string
	head     string
	work     report.Receipt
	passes   map[string]report.Receipt
	launches map[string]int
	starts   map[claim.Role]int
	github   *conflictMergeGitHub
	reads    int64
	logged   int
}

func newConflictMergeRun(t *testing.T) *conflictMergeRun {
	t.Helper()
	server := t.TempDir()
	worker := startConflictMergeWorker(t, server)
	github, githubURL := newConflictMergeGitHub(t)
	r, client := newConfiguredAttestationRig(t, func(r *tasksRig) {
		github.serve(t, r.githubURL)
		r.holdArchitectPrompt = func(p shimwire.Prompt) bool {
			line, _, _ := strings.Cut(p.Message, "\n")
			return strings.HasPrefix(line, "Work on task ") && strings.HasSuffix(line, " of "+r.key+" as acceptance.")
		}
	}, "DISPATCH_MERGE_WINDOW_WORKER_URL="+worker, "DISPATCH_GITHUB_API_BASE="+githubURL)
	if err := os.MkdirAll(filepath.Join(server, "acme"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for line := range strings.Lines(r.dispatch.output.String()) {
			if strings.Contains(line, "return a task delivery") || strings.Contains(line, "check states") || strings.Contains(line, "forward") || strings.Contains(line, "worker") {
				t.Log(strings.TrimSpace(line))
			}
		}
	})
	if err := os.Symlink(r.repo.Dir(), filepath.Join(server, filepath.FromSlash(liveRepo)+".git")); err != nil {
		t.Fatal(err)
	}
	r.git.Run(r.repo.Dir(), "git", "config", "uploadpack.allowFilter", "true")
	r.git.Run(r.repo.Dir(), "git", "config", "uploadpack.allowAnySHA1InWant", "true")
	c := &conflictMergeRun{t: t, r: r, client: client, github: github, passes: make(map[string]report.Receipt), launches: make(map[string]int), starts: make(map[claim.Role]int)}
	c.base = r.repo.Commit(t, "main", map[string]string{"a.go": conflictMergeBaseA, "b.go": conflictMergeBaseB, "c.go": conflictMergeBaseC}, "main holds a.go b.go and c.go")
	approveTypedPlan(r)
	planned := takeAttestationTask(r, client, "planner", claim.RolePlanner, "", 0)
	planned.submit(t, client, report.Facts{Summary: "Planned the change.", Body: "{}"})
	planned.worker.endTurn()

	work := takeAttestationTask(r, client, "implementer", claim.RoleImplementer, "", 0)
	c.head = r.repo.Commit(t, "work", map[string]string{"a.go": conflictMergeOwnA}, "A changes a.go")
	c.provider, c.pull = attestationPull(r, "work", c.head, c.base)
	c.recordBase(c.base)
	approveAttestationCheck(r)
	recordAttestationCheck(r, c.head, "pass")
	awaitAttestationCheck(r, client, c.head, "yes", "")
	c.work = work.submit(t, client, report.Facts{Summary: "Implemented the change.", Commit: c.head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: c.pull}})
	work.worker.endTurn()

	tested := takeAttestationTask(r, client, "tester", claim.RoleTester, c.head, 0)
	reviewed := takeAttestationTask(r, client, "reviewer", claim.RoleReviewer, c.head, c.pull)
	c.passes["tester"] = c.pass(tested, "The change passed testing.", c.head, "{}")
	c.passes["reviewer"] = c.pass(reviewed, "The change passed review.", c.head, "{}")
	accept := takeAttestationTask(r, client, "acceptance", "acceptance", "", 0)
	if accept.worker.token != r.token(claim.RoleArchitect) {
		t.Fatalf("acceptance went to %s, want the architect", accept.worker.token)
	}
	c.passes["acceptance"] = c.pass(accept, "The architect accepted the change.", c.head, "")
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "the merger and the retro to start after acceptance", func() bool {
		return taskRoleRuntimeStarts(r, claim.RoleMerger) != 0 && taskRoleRuntimeStarts(r, claim.RoleRetro) != 0
	})
	view := readTypedPlan(t, client, r.key)
	for _, role := range []claim.Role{claim.RoleMerger, claim.RoleRetro} {
		var ids []string
		for _, slot := range view.Tasks {
			if slot.Role == string(role) {
				ids = append(ids, slot.ID)
			}
		}
		if len(ids) != 1 {
			t.Fatalf("the default plan has %s tasks %v, want one", role, ids)
		}
		duty := takeAttestationTask(r, client, ids[0], role, c.head, c.pull)
		duty.worker.endTurn()
	}
	view = readTypedPlan(t, client, r.key)
	c.passes["implementer"] = c.work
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

func (c *conflictMergeRun) pass(task attestationTask, summary, head, body string) report.Receipt {
	c.t.Helper()
	passed := task.submit(c.t, c.client, report.Facts{Summary: summary, Commit: head, Verdict: "pass", Body: body})
	task.worker.endTurn()
	return passed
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
	c.base = main
	c.git("update-ref", "refs/heads/work", merge, c.head)
	c.mark()
	moveAttestationPull(c.r, c.provider, c.pull, c.head, merge)
	return merge
}

func (c *conflictMergeRun) mergeTaskB() string {
	t := c.t
	t.Helper()
	c.git("update-ref", "refs/heads/task-b", c.base)
	other := c.r.repo.Commit(t, "task-b", map[string]string{"task_b.go": "package b\n\nconst TaskB = true\n"}, "Task B's head")
	merge := mergeAttestationInput(c.r, "work", "task-b")
	if first, second := c.git("rev-parse", merge+"^1"), c.git("rev-parse", merge+"^2"); first != c.head || second != other {
		t.Fatalf("the merge %s has parents %s and %s; want H %s and task B's head %s", merge, first, second, c.head, other)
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
	if len(moved) != 0 || !equalStarts(starts, c.starts) || !c.pullAt(view, merge) {
		t.Fatalf("at the merge %s the planned runs did not stand: changed %q, runtime starts %v (before %v), pull at the merge=%t",
			merge, moved, starts, c.starts, c.pullAt(view, merge))
	}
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
	for _, id := range []string{"tester", "reviewer", "acceptance"} {
		if a := attestationAttempt(t, view, c.passes[id].Run); a.PassStands {
			t.Fatalf("the %s's pass %s still stands after the head moved to %s: %+v", id, c.passes[id].ID, merge, a)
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
	again := takeAttestationTask(r, client, "implementer", claim.RoleImplementer, "", 0, c.pull)
	if again.start.Run == c.work.Run {
		t.Fatalf("the implementer ran again on its old attempt %s", again.start.Run)
	}
	reported := again.submit(t, client, report.Facts{Summary: "Reported the moved head.", Commit: merge, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: liveRepo, Number: c.pull}})
	again.worker.endTurn()
	recordAttestationCheck(r, merge, "pass")
	awaitAttestationCheck(r, client, merge, "yes", "")
	tested := takeAttestationTask(r, client, "tester", claim.RoleTester, merge, 0)
	reviewed := takeAttestationTask(r, client, "reviewer", claim.RoleReviewer, merge, c.pull)
	rerun := map[string]report.Receipt{
		"tester":   c.pass(tested, "The merged head passed testing.", merge, "{}"),
		"reviewer": c.pass(reviewed, "The merged head passed review.", merge, "{}"),
	}
	accept := takeAttestationTask(r, client, "acceptance", "acceptance", "", 0)
	rerun["acceptance"] = c.pass(accept, "The architect accepted the merged head.", merge, "")
	view := readTypedPlan(t, client, r.key)
	requireAttestationInputs(t, view, tested.start.Run, []dispatch.WorkflowInput{{Attempt: reported.Run, Attests: true}})
	for id, receipt := range rerun {
		a := attestationAttempt(t, view, receipt.Run)
		attempts := taskAttempts(view, id)
		if receipt.Run == c.passes[id].Run || len(attempts) != 2 || !a.PassStands || a.Report == nil || a.Report.Commit != merge || len(a.Launches) != 1 {
			t.Fatalf("the %s's run at %s = %+v (%d attempts); want one new standing attempt, launched once, that passed there", id, merge, a, len(attempts))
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
