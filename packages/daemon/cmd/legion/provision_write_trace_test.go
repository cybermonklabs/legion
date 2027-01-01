package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

// The write trace records each git and jj command that a process of this test starts, and each
// write that reaches the isolated remote route: a push, a pull request write or a review. A command
// is recorded by a recorder on PATH, with the chain of process IDs from the command up to init. A
// write on the route is recorded with the chain of the process that holds the sending socket, so the
// route attributes a write to the process that sends it and not to the credential it carries.
// This test process stands for the daemon: it runs the issue-clone setup (workspace-init) and the
// issue's cleanup itself, so each command or request whose chain holds it, and holds no agent's
// process, is the daemon's.

// PROVISION_TRACE_CONTROL names a write the daemon makes itself in the traced interval, and the
// zero-write assertion must then fail: daemon-branch pushes a disposable branch, daemon-pull-request
// asks the route for a pull request with the daemon's identity (the route refuses it), daemon-review
// sends a review with the reviewer's review credential, and review-through-the-daemon has the
// reviewer send its review to the daemon, which posts it, as the retained route
// POST /legion/v1/reviews/submit does for released plugins.
const provisionTraceControl = "PROVISION_TRACE_CONTROL"

const provisionTraceAgentEnv = "PROVISION_TRACE_AGENT"

const (
	traceIssue        = "LEGION-42"
	traceDaemonToken  = "ghs_daemon_identity"
	traceReviewToken  = "ghs_review_app_of_the_reviewer"
	traceReviewedPull = 7
)

type traced struct {
	chain []int
	tool  string
	args  []string
}

type routeWrite struct {
	chain       []int
	method, url string
	credential  string
	status      int
}

type writeTrace struct {
	file  string
	agent sync.Map

	mu     sync.Mutex
	writes []routeWrite
	misses []string
	route  *httptest.Server
}

const traceRecorder = `#!/bin/sh
chain=$$
pid=$PPID
while [ "${pid:-0}" -gt 1 ]; do
	chain="$chain $pid"
	pid=$(sed 's/.*) //' "/proc/$pid/stat" 2>/dev/null | cut -d' ' -f2)
done
line="$chain	%[2]s"
for arg in "$@"; do
	line="$line	$arg"
done
printf '%%s\n' "$line" >> '%[1]s'
%[4]sexec '%[3]s' "$@"
`

// newWriteTrace puts recorders in front of the volume's git and jj and starts the isolated remote
// route over the volume's remote. The recorder of jj puts the volume's bin first on PATH once more,
// since the volume's jj drops the first entry of PATH before it starts the real jj, and jj's own git
// commands are then recorded too.
func newWriteTrace(t *testing.T, v *issueVolume) *writeTrace {
	t.Helper()
	dir := t.TempDir()
	w := &writeTrace{file: filepath.Join(dir, "commands.trace")}
	fixtures := filepath.Join(dir, "fixtures")
	if err := os.Mkdir(fixtures, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"git", "jj"} {
		fixture := filepath.Join(fixtures, tool)
		if err := os.Rename(filepath.Join(v.bin, tool), fixture); err != nil {
			t.Fatal(err)
		}
		again := ""
		if tool == "jj" {
			again = "PATH='" + v.bin + "':\"$PATH\" "
		}
		if err := execfile.Write(filepath.Join(v.bin, tool), fmt.Appendf(nil, traceRecorder, w.file, tool, fixture, again), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	projects := filepath.Join(dir, "route")
	if err := os.MkdirAll(filepath.Join(projects, "acme"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(v.env["WINIT_REMOTE"], filepath.Join(projects, "acme", "widgets.git")); err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: v.env["WINIT_REAL_GIT"], Args: []string{"http-backend"}, Root: "/git", Env: []string{
		"GIT_PROJECT_ROOT=" + projects, "GIT_HTTP_EXPORT_ALL=1",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.receivepack", "GIT_CONFIG_VALUE_0=true",
	}}
	w.route = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		git := strings.HasPrefix(r.URL.Path, "/git/")
		write := git && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-receive-pack") ||
			!git && r.Method != http.MethodGet && r.Method != http.MethodHead
		status := http.StatusOK
		switch {
		case git:
		case write && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, fmt.Sprintf("/pulls/%d/reviews", traceReviewedPull)):
			status = http.StatusCreated
		case write:
			status = http.StatusForbidden
		}
		if write {
			w.recordWrite(r, status)
		}
		switch {
		case git:
			backend.ServeHTTP(rw, r)
		case status == http.StatusForbidden:
			http.Error(rw, `{"message":"the isolated route takes no write of this kind"}`, status)
		default:
			rw.WriteHeader(status)
			_, _ = rw.Write([]byte(`{"id":1}`))
		}
	}))
	t.Cleanup(w.route.Close)
	return w
}

func (w *writeTrace) gitURL() string { return w.route.URL + "/git/acme/widgets.git" }

func (w *writeTrace) apiURL() string { return w.route.URL + "/api/repos/acme/widgets" }

func (w *writeTrace) recordWrite(r *http.Request, status int) {
	chain, err := senderChain(r.RemoteAddr, w.route.Listener.Addr().(*net.TCPAddr).Port)
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.misses = append(w.misses, fmt.Sprintf("%s %s: %v", r.Method, r.URL.Path, err))
	}
	w.writes = append(w.writes, routeWrite{chain: chain, method: r.Method, url: r.URL.Path, credential: r.Header.Get("Authorization"), status: status})
}

// senderChain finds the process that holds the client end of the connection from remote to the
// route's port, and returns its chain of process IDs up to init.
func senderChain(remote string, port int) ([]int, error) {
	_, from, err := net.SplitHostPort(remote)
	if err != nil {
		return nil, err
	}
	client, err := strconv.Atoi(from)
	if err != nil {
		return nil, err
	}
	inode := ""
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		raw, err := os.ReadFile(table)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n")[1:] {
			fields := strings.Fields(line)
			if len(fields) < 10 {
				continue
			}
			if hexPort(fields[1]) == client && hexPort(fields[2]) == port {
				inode = fields[9]
			}
		}
	}
	if inode == "" {
		return nil, fmt.Errorf("no socket from port %d to port %d in /proc/net/tcp", client, port)
	}
	want := "socket:[" + inode + "]"
	pids := []string{strconv.Itoa(os.Getpid())}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if _, err := strconv.Atoi(entry.Name()); err == nil {
			pids = append(pids, entry.Name())
		}
	}
	for _, pid := range pids {
		fds, err := os.ReadDir(filepath.Join("/proc", pid, "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			if link, err := os.Readlink(filepath.Join("/proc", pid, "fd", fd.Name())); err == nil && link == want {
				owner, _ := strconv.Atoi(pid)
				return processChain(owner), nil
			}
		}
	}
	return nil, fmt.Errorf("no process holds the socket %s from port %d", inode, client)
}

func hexPort(address string) int {
	_, port, ok := strings.Cut(address, ":")
	if !ok {
		return -1
	}
	n, err := strconv.ParseInt(port, 16, 32)
	if err != nil {
		return -1
	}
	return int(n)
}

func processChain(pid int) []int {
	var chain []int
	for pid > 1 && len(chain) < 64 {
		chain = append(chain, pid)
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			break
		}
		_, rest, ok := strings.Cut(string(raw), ") ")
		fields := strings.Fields(rest)
		if !ok || len(fields) < 2 {
			break
		}
		pid, _ = strconv.Atoi(fields[1])
	}
	return chain
}

func (w *writeTrace) isAgent(pid int) { w.agent.Store(pid, true) }

// whose names the process a chain belongs to: an agent, the daemon, or unknown.
func (w *writeTrace) whose(chain []int) string {
	for _, pid := range chain {
		if _, agent := w.agent.Load(pid); agent {
			return "agent"
		}
	}
	if slices.Contains(chain, os.Getpid()) {
		return "daemon"
	}
	return "unknown"
}

func (w *writeTrace) commands(t *testing.T) []traced {
	t.Helper()
	file, err := os.Open(w.file)
	if err != nil {
		t.Fatalf("read the command trace: %v", err)
	}
	defer file.Close()
	var all []traced
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for lines.Scan() {
		fields := strings.Split(lines.Text(), "\t")
		if len(fields) < 2 {
			t.Fatalf("the command trace holds the line %q, which names no tool", lines.Text())
		}
		var chain []int
		for _, pid := range strings.Fields(fields[0]) {
			n, err := strconv.Atoi(pid)
			if err != nil {
				t.Fatalf("the command trace holds the chain %q: %v", fields[0], err)
			}
			chain = append(chain, n)
		}
		all = append(all, traced{chain: chain, tool: fields[1], args: fields[2:]})
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	return all
}

func (w *writeTrace) routeWrites() ([]routeWrite, []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.writes), slices.Clone(w.misses)
}

// gitVerb drops git's options before its subcommand and returns the subcommand and its arguments.
func gitVerb(args []string) (string, []string) {
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "-c" || arg == "-C" || arg == "--git-dir" || arg == "--work-tree" || arg == "--namespace":
			i++
		case strings.HasPrefix(arg, "-"):
		default:
			return arg, args[i+1:]
		}
	}
	return "", nil
}

// jjVerb drops jj's options and returns the first two words of its command.
func jjVerb(args []string) []string {
	var words []string
	for i := 0; i < len(args) && len(words) < 2; i++ {
		switch arg := args[i]; {
		case arg == "-R" || arg == "--repository" || arg == "--config" || arg == "--at-op" || arg == "--color":
			i++
		case strings.HasPrefix(arg, "-"):
		default:
			words = append(words, arg)
		}
	}
	return words
}

func positionals(args []string) []string {
	var named []string
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			named = append(named, arg)
		}
	}
	return named
}

func taskRef(ref string) bool {
	branch := strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/remotes/origin/")
	return strings.HasPrefix(branch, workspace.Bookmark(traceIssue))
}

// branchOf names the branch that a branch, checkout, switch or worktree command creates, moves or
// deletes, and says whether the command changes a branch at all.
func branchOf(verb string, rest, named []string) (string, bool) {
	for i, arg := range rest {
		switch arg {
		case "-b", "-B", "-c", "-C", "-d", "-D", "-m", "-M", "-f", "--delete", "--move", "--force":
			if verb != "branch" && !slices.Contains([]string{"-b", "-B", "-c", "-C"}, arg) {
				continue
			}
			if i+1 < len(rest) && !strings.HasPrefix(rest[i+1], "-") {
				return rest[i+1], true
			}
			return "", true
		}
	}
	if verb == "branch" && len(named) > 0 {
		return named[0], true
	}
	return "", false
}

// writeOf classifies one command: allowed names a local environment operation of provisioning or
// cleanup that changes no task branch, and write names a change of a task branch or task ref, a merge,
// a commit or a push. A command that is neither changes no ref.
func writeOf(c traced, defaultBranch string) (allowed, write string) {
	shown := c.tool + " " + strings.Join(c.args, " ")
	if c.tool == "jj" {
		words := jjVerb(c.args)
		switch {
		case slices.Equal(words, []string{"git", "push"}):
			return "", "push: " + shown
		case len(words) == 2 && words[0] == "bookmark" && words[1] != "track" && words[1] != "untrack" && words[1] != "list":
			return "", "bookmark change: " + shown
		}
		return "", ""
	}
	verb, rest := gitVerb(c.args)
	named := positionals(rest)
	switch verb {
	case "push", "send-pack":
		return "", "push: " + shown
	case "merge", "rebase", "cherry-pick", "commit", "commit-tree", "am", "revert", "reset", "tag":
		return "", verb + ": " + shown
	case "branch", "checkout", "switch", "worktree":
		branch, changes := branchOf(verb, rest, named)
		switch {
		case !changes:
		case taskRef(branch):
			return "", "task branch change: " + shown
		default:
			return "local branch of the environment: " + shown, ""
		}
	case "symbolic-ref":
		if len(named) == 2 && named[0] != "HEAD" && named[0] != "refs/remotes/origin/HEAD" {
			return "", "symbolic ref change: " + shown
		}
		if len(named) == 2 {
			return "local symbolic ref: " + shown, ""
		}
	case "update-ref":
		if slices.Contains(rest, "--stdin") {
			return "", "update-ref of refs the trace cannot read: " + shown
		}
		deletes := slices.Contains(rest, "-d")
		if len(named) == 0 {
			return "", "update-ref of no ref: " + shown
		}
		ref := named[0]
		switch {
		case taskRef(ref) && strings.HasPrefix(ref, "refs/heads/"):
			return "", "task ref change: " + shown
		case deletes:
			return "local cleanup ref delete: " + shown, ""
		case ref == "refs/heads/"+defaultBranch && len(named) >= 2 && named[1] == "refs/remotes/origin/"+defaultBranch:
			return "clone setup: the local default branch from its remote-tracking ref: " + shown, ""
		case strings.HasPrefix(ref, "refs/remotes/"):
			return "local remote-tracking ref: " + shown, ""
		}
		return "", "ref change: " + shown
	}
	return "", ""
}

// traceAgent is what the agent process is told: its workspace, the volume's git and the environment
// its git commands run in, where it pushes its branch, and where it posts its review with which
// credential. The agent process itself keeps the test binary's environment.
type traceAgent struct {
	Workspace, Git, Push, Branch, Reviews, Credential string
	Env                                               []string
}

// TestProvisionTraceAgentChild is the agent: a process of its own that commits in the issue's
// workspace, pushes its branch over the isolated route and posts its review there with its role's
// review credential. It does nothing unless the trace test starts it.
func TestProvisionTraceAgentChild(t *testing.T) {
	t.Parallel()
	raw := os.Getenv(provisionTraceAgentEnv)
	if raw == "" {
		return
	}
	var a traceAgent
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		t.Fatal(err)
	}
	// The volume's git drops each -c pair before it starts the real git, so the agent's identity goes
	// in the environment: a runner with no global git identity would refuse the commit otherwise.
	env := append(slices.Clone(a.Env), "GIT_AUTHOR_NAME=Agent", "GIT_AUTHOR_EMAIL=agent@example.invalid",
		"GIT_COMMITTER_NAME=Agent", "GIT_COMMITTER_EMAIL=agent@example.invalid")
	for _, argv := range [][]string{
		{"git", "commit", "--quiet", "--allow-empty", "-m", "the agent's work"},
		{"git", "push", "--quiet", "--force", a.Push, "HEAD:refs/heads/" + a.Branch},
	} {
		command := exec.Command(a.Git, argv[1:]...)
		command.Dir, command.Env = a.Workspace, env
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("the agent's %s: %v\n%s", strings.Join(argv, " "), err, out)
		}
	}
	if status := postWithCredential(t, a.Reviews, a.Credential, `{"event":"COMMENT","body":"Reviewed."}`); status != http.StatusCreated {
		t.Fatalf("the agent's review got %d, want 201", status)
	}
}

func postWithCredential(t *testing.T, url, credential, body string) int {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "token "+credential)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer response.Body.Close()
	return response.StatusCode
}

// daemonReviewRelay serves, in this process (the daemon's), a route that posts each review it is
// given to reviews with the credential the review came with, and returns the route's address.
func daemonReviewRelay(t *testing.T, reviews string) string {
	t.Helper()
	relay := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		request, err := http.NewRequestWithContext(r.Context(), http.MethodPost, reviews, r.Body)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusInternalServerError)
			return
		}
		request.Header.Set("Authorization", r.Header.Get("Authorization"))
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			http.Error(rw, err.Error(), http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		rw.WriteHeader(response.StatusCode)
	}))
	t.Cleanup(relay.Close)
	return relay.URL + "/legion/v1/reviews/submit"
}

func (v *issueVolume) environ() []string {
	return v.process().environ
}

func remoteRefs(t *testing.T, v *issueVolume) map[string]string {
	t.Helper()
	refs := map[string]string{}
	for _, line := range strings.Split(v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "for-each-ref", "--format=%(refname) %(objectname)"), "\n") {
		if ref, sha, ok := strings.Cut(line, " "); ok {
			refs[ref] = sha
		}
	}
	return refs
}

// TestTheIssueCloneSetupAndCleanupWriteNoTaskBranchWhileTheAgentPushesAndReviews runs the real
// issue-clone setup (workspace-init provision) for an issue with no execution checkout, over a
// disposable repository whose task branch an agent pushed before. The daemon (this process) then
// starts an agent process that commits, pushes its branch and, as the reviewer, posts its review over
// the isolated route with its role's review credential from its own process. The issue's workspace is
// then removed through the cleanup the daemon's helper runs (workspace.RemoveIssue). The trace holds
// the clone setup's update-ref of the local default branch from its remote-tracking ref as a local
// environment operation. The daemon changed no task branch or task ref, made no merge or commit,
// pushed nothing and sent no pull request or review write; the agent's push and review are the agent's.
func TestTheIssueCloneSetupAndCleanupWriteNoTaskBranchWhileTheAgentPushesAndReviews(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	branch := workspace.Bookmark(traceIssue)
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/"+branch, "earlier.txt", "an earlier attempt's work\n")
	v.provisionEnv()
	before := remoteRefs(t, v)
	trace := newWriteTrace(t, v)

	v.provisioned(t, traceIssue)
	located, err := workspace.Location(v.root, ghrepo.MustParse(winitRepo), traceIssue)
	if err != nil {
		t.Fatal(err)
	}
	if located.Dir != v.workspace(traceIssue) || located.Clone != v.clone() {
		t.Fatalf("workspace.Location names %s in %s, want the provisioned %s in %s", located.Dir, located.Clone, v.workspace(traceIssue), v.clone())
	}

	reviews := fmt.Sprintf("%s/pulls/%d/reviews", trace.apiURL(), traceReviewedPull)
	agentReviews := reviews
	control := os.Getenv(provisionTraceControl)
	switch control {
	case "":
	case "daemon-branch":
		command := exec.Command(filepath.Join(v.bin, "git"), "push", "--quiet", trace.gitURL(), "refs/heads/main:refs/heads/"+branch+".disposable")
		command.Dir, command.Env = v.clone(), append(v.environ(), "GIT_ALLOW_PROTOCOL=file:http")
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("the daemon's push of a disposable branch: %v\n%s", err, out)
		}
	case "daemon-pull-request":
		if status := postWithCredential(t, trace.apiURL()+"/pulls", traceDaemonToken, `{"head":"`+branch+`","base":"main","title":"t"}`); status != http.StatusForbidden {
			t.Fatalf("the route answered the daemon's pull request with %d, want its refusal 403", status)
		}
	case "daemon-review":
		postWithCredential(t, reviews, traceReviewToken, `{"event":"COMMENT","body":"Reviewed."}`)
	case "review-through-the-daemon":
		agentReviews = daemonReviewRelay(t, reviews)
	default:
		t.Fatalf("unknown %s %q", provisionTraceControl, control)
	}

	agentOrders, err := json.Marshal(traceAgent{Workspace: located.Dir, Git: filepath.Join(v.bin, "git"), Push: trace.gitURL(), Branch: branch,
		Reviews: agentReviews, Credential: traceReviewToken, Env: append(v.environ(), "GIT_ALLOW_PROTOCOL=file:http")})
	if err != nil {
		t.Fatal(err)
	}
	agent := exec.Command(os.Args[0], "-test.run=^TestProvisionTraceAgentChild$", "-test.v")
	agent.Env = append(unshardedTestChildEnv(agent), provisionTraceAgentEnv+"="+string(agentOrders))
	var agentOut bytes.Buffer
	agent.Stdout, agent.Stderr = &agentOut, &agentOut
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	trace.isAgent(agent.Process.Pid)
	if err := agent.Wait(); err != nil {
		t.Fatalf("the agent: %v\n%s", err, agentOut.String())
	}

	run := workspace.NewRunnerIn(procgroup.NoReaper, v.environ(), workspace.CommandTimeout,
		map[string]string{"git": filepath.Join(v.bin, "git"), "jj": filepath.Join(v.bin, "jj")})
	if err := workspace.RemoveIssue(context.Background(), run, located, &sync.Mutex{}); err != nil {
		t.Fatalf("remove the workspace of %s: %v", traceIssue, err)
	}
	if _, err := os.Lstat(located.Dir); !os.IsNotExist(err) {
		t.Fatalf("the workspace %s after its removal: %v, want it gone", located.Dir, err)
	}

	commands := trace.commands(t)
	var setup, allowed, daemonWrites, agentWrites, unknown []string
	for _, c := range commands {
		local, write := writeOf(c, v.defaultBranch)
		switch whose := trace.whose(c.chain); {
		case whose == "unknown":
			unknown = append(unknown, c.tool+" "+strings.Join(c.args, " "))
		case whose == "agent":
			if write != "" {
				agentWrites = append(agentWrites, write)
			}
		case write != "":
			daemonWrites = append(daemonWrites, write)
		case strings.HasPrefix(local, "clone setup:"):
			setup = append(setup, local)
		case local != "":
			allowed = append(allowed, local)
		}
	}
	writes, misses := trace.routeWrites()
	var agentRoute []string
	for _, w := range writes {
		shown := fmt.Sprintf("%s %s (%s) answered %d", w.method, w.url, w.credential, w.status)
		switch trace.whose(w.chain) {
		case "agent":
			agentRoute = append(agentRoute, shown)
		case "daemon":
			daemonWrites = append(daemonWrites, "remote write: "+shown)
		default:
			unknown = append(unknown, "remote write by the chain "+fmt.Sprint(w.chain)+": "+shown)
		}
	}
	t.Logf("the trace holds %d commands; the local environment operations: %q", len(commands), append(setup, allowed...))
	if len(misses) > 0 || len(unknown) > 0 {
		t.Fatalf("the trace cannot attribute these: %q; and these route writes have no sender: %q", unknown, misses)
	}
	if want := "clone setup: the local default branch from its remote-tracking ref: git"; len(setup) == 0 || !strings.HasPrefix(setup[0], want) ||
		!strings.HasSuffix(setup[0], "update-ref refs/heads/main refs/remotes/origin/main") {
		t.Fatalf("the trace of %d commands holds the clone setup operations %q, want the daemon's update-ref of refs/heads/main from refs/remotes/origin/main", len(commands), setup)
	}
	if len(daemonWrites) > 0 {
		t.Fatalf("the daemon and its helpers wrote %q, want no task branch or ref change, merge, commit, push, pull request or review", daemonWrites)
	}
	if len(agentWrites) != 2 || !strings.HasPrefix(agentWrites[0], "commit: ") || !strings.HasPrefix(agentWrites[1], "push: ") ||
		len(agentRoute) != 2 || !strings.Contains(agentRoute[0], "/git-receive-pack") ||
		!strings.Contains(agentRoute[1], fmt.Sprintf("/pulls/%d/reviews (token %s) answered 201", traceReviewedPull, traceReviewToken)) {
		t.Fatalf("the agent's writes are %q and on the route %q, want its commit and push, then its push and its review", agentWrites, agentRoute)
	}
	after := remoteRefs(t, v)
	for ref, sha := range before {
		if ref != "refs/heads/"+branch && after[ref] != sha {
			t.Errorf("the remote's %s moved from %s to %s", ref, sha, after[ref])
		}
	}
	if len(after) != len(before) || after["refs/heads/"+branch] == before["refs/heads/"+branch] {
		t.Errorf("the remote's refs went from %v to %v, want only the agent's push of %s", before, after, branch)
	}
	if control != "" {
		t.Fatalf("%s=%s: the daemon's own write went unseen", provisionTraceControl, control)
	}
}
