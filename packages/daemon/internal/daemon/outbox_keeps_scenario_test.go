package daemon

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const outboxKeepsAgentEnv = "OUTBOX_KEEPS_AGENT"

const keepsRecorder = `#!/bin/sh
tab=$(printf '\t')
chain=$$
pid=$PPID
while [ "${pid:-0}" -gt 1 ]; do
	chain="$chain $pid"
	pid=$(sed 's/.*) //' "/proc/$pid/stat" 2>/dev/null | cut -d' ' -f2)
done
line="$chain${tab}%[2]s"
for arg in "$@"; do
	line="$line$tab$arg"
done
printf '%%s\n' "$line" >> '%[1]s'
exec '%[3]s' "$@"
`

var keepsGitWriteKinds = []string{"issue_branch", "task_branch", "task_pull_requests_close", "task_copy_remove",
	"ready_merge", "auto_merge_disable", "merge_queue_publish", "merge_queue_removal", "merge_forward", "conflict_confirm"}

var keepsBranchLine = regexp.MustCompile("Your task's branch is `([^`]+)`")

// TestTheAgentsWorkAcrossADaemonRestartWhileTheDaemonWritesNoBranchPullRequestOrReview runs one
// daemon against a real Dispatch, a real PostgreSQL, the real Envoy listener and the fake runtime,
// with its agents as processes of their own. Recorders in front of git and jj trace each command
// that the daemon, its helpers and the agents run, with the chain of process IDs of the command, and
// an isolated route over a disposable repository and the GitHub stand-in records each remote Git or
// pull request write with the chain of the process that holds its socket. A trigger copies each
// outbox row the daemon writes. The implementer agent takes its branch from its task brief, commits
// and pushes it. The architect assigns an isolated pull request through the daemon's review route,
// and the reviewer agent, a process of its own, comments on that pull request with the review App's
// token and hands Dispatch its report. The implementer declares a wait, the daemon records
// the wait's deadline as its outbox row, and the test restarts the daemon before the deadline. The
// implementer agent then receives the deadline through Envoy once, and the outbox holds no row of
// it. The branch and the assignment read the same after the restart, and the implementer goes on
// with its build where it stopped: it commits, pushes and reports to Dispatch. Over the whole run
// the daemon and its helpers moved no ref of the task, merged, committed or pushed nothing, and sent
// no remote Git, pull request or review write, and the outbox took no branch, merge or pull request row.
func TestTheAgentsWorkAcrossADaemonRestartWhileTheDaemonWritesNoBranchPullRequestOrReview(t *testing.T) {
	// Not parallel: the command recorders go first on PATH, which t.Setenv sets for the whole test process.
	trace := newKeepsTrace(t)
	r := newKeepsRig(t, "Outbox keeps a branch run")
	listener := startIdleRigListener(t, r.cfg.NatsURLs[0], "outbox-keeps")
	r.cfg.EnvoyURL = listener.url
	trace.owners.Store(r.board.command.Process.Pid, "dispatch")
	trace.owners.Store(listener.cmd.Process.Pid, "envoy")
	r.github.servePull(liveRepo, keepsReviewedPull, keepsReviewedHead)
	r.o.githubAPI = trace.startRoute(t, r.github)
	issue := r.issue("Agents build and review across a daemon restart")
	r.plan(issue,
		dispatch.WorkflowTask{ID: "build", Role: "implementer", Type: "implementation", Agent: "implementer", Needs: []string{}, Merges: new(false)},
		dispatch.WorkflowTask{ID: "review", Role: "reviewer", Type: "review", Agent: "reviewer", Needs: []string{}, Merges: new(false)},
		dispatch.WorkflowTask{ID: "verify", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{"build"}, Attests: []string{"build"}, Merges: new(false)},
	)
	r.boot()
	r.watchOutbox()
	r.status(issue, "todo")
	architect := r.answerArchitect(issue)
	worker := r.startTask(issue, "build")
	reviewer := r.startTask(issue, "review")
	dir := t.TempDir()

	building := r.keepsOrders(t, worker, "implementer", dir, listener.url)
	building.Brief, building.Remote, building.Proceed = worker.prompt.Message, trace.gitURL(), filepath.Join(dir, "proceed")
	implementer := trace.startAgent(t, building)
	branch := implementer.await(t, "the implementer to take its branch from its brief", "branch", 1)[0][2]
	first := implementer.await(t, "the implementer to push its first commit", "pushed", 1)[0][2]
	if at := trace.remoteRef(t, branch); at != first {
		t.Fatalf("the remote holds %s at %s, want the implementer's pushed commit %s", branch, at, first)
	}

	if status, body := r.d.request(http.MethodPost, "/legion/v1/reviews/assign", api.ReviewAssignRequest{
		GrantID: sessionGrants(t, r.d, architect.session, architect.secret, issue)(), Issue: issue, Repo: liveRepo,
		PullRequest: keepsReviewedPull, Head: keepsReviewedHead,
	}, false); status != http.StatusOK {
		t.Fatalf("the architect assigns %s#%d to the reviewer = %d %s, want 200", liveRepo, keepsReviewedPull, status, body)
	}
	lease, err := r.o.workflowTokens.Token(t.Context(), appauth.Review, "acme")
	if err != nil {
		t.Fatal(err)
	}
	const text = "The isolated change reads well."
	reviewing := r.keepsOrders(t, reviewer, "reviewer", dir, listener.url)
	reviewing.Reviews = trace.route.URL + "/repos/" + liveRepo + "/pulls/" + strconv.Itoa(keepsReviewedPull) + "/reviews"
	reviewing.Credential, reviewing.Head, reviewing.Review = lease.Token, keepsReviewedHead, text
	reviewAgent := trace.startAgent(t, reviewing)
	reviewAgent.ended(t, "the reviewer agent")
	reviewReceipt := reviewAgent.await(t, "the reviewer to record its report", "reported", 1)[0][2]
	testwait.Eventually(t, "Dispatch to hold the reviewer's report", func() bool {
		attempt := keepsAttempt(t, r.client, issue, reviewer.launch.Attempt)
		return attempt.Report != nil && attempt.Report.ID == reviewReceipt
	})
	if posted := r.github.reviewsOf(liveRepo, keepsReviewedPull); len(posted) != 1 || !strings.HasPrefix(posted[0].body, text) ||
		posted[0].token != lease.Token || posted[0].head != keepsReviewedHead {
		t.Fatalf("the pull request holds the reviews %+v, want one comment %q on %s made with the review App's token", posted, text, keepsReviewedHead)
	}

	spawns := len(launchesOf(r.rt, worker.token))
	wakeAt := time.Now().UTC().Truncate(time.Second).Add(keepsWaitAhead)
	waitID := worker.declareWait("the review of the build task", wakeAt)
	wake := "The time of your wait " + waitID + " came."
	var row int64
	testwait.Eventually(t, "the daemon to record the deadline of wait "+waitID+" as its outbox row", func() bool {
		var count int
		r.sql(`select count(*) from outbox where kind = $1 and issue = $2 and payload->>'id' = $3`, []any{&count},
			record.OutboxKindWaitDue, issue, waitID)
		return count == 1
	})
	r.sql(`select id from outbox where kind = $1 and issue = $2 and payload->>'id' = $3`, []any{&row}, record.OutboxKindWaitDue, issue, waitID)
	r.restart(func() {
		if heard := implementer.naming(t, wake); len(heard) != 0 {
			t.Fatalf("the implementer agent received the deadline of wait %s before the restart: %q", waitID, heard)
		}
		if !time.Now().Before(wakeAt) {
			t.Fatalf("the daemon stopped at %s, after the deadline %s: the cut must come before the message", time.Now().UTC(), wakeAt)
		}
	})
	worker.reconnect()

	var heard [][]string
	if !testwait.Holds(time.Until(wakeAt)+20*time.Second, 100*time.Millisecond, func() bool {
		heard = implementer.naming(t, wake)
		return len(heard) > 0
	}) {
		t.Fatalf("the implementer agent never received the deadline of wait %s through Envoy after the restart; it received %q", waitID, implementer.notes(t, "message"))
	}
	if at, err := time.Parse(time.RFC3339Nano, heard[0][0]); err != nil || at.Before(wakeAt) {
		t.Fatalf("the implementer agent received the deadline of wait %s at %s (%v), before its time %s", waitID, heard[0][0], err, wakeAt)
	}
	var left int
	testwait.Eventually(t, "the outbox to hold no row of wait "+waitID+" once the agent received it", func() bool {
		r.sql(`select count(*) from outbox where issue = $1 and (id = $2 or payload::text like '%' || $3 || '%')`, []any{&left}, issue, row, waitID)
		return left == 0
	})
	time.Sleep(time.Second)
	if again := implementer.naming(t, wake); len(again) != 1 {
		t.Fatalf("the implementer agent received the deadline of wait %s %d times through Envoy, want once: %q", waitID, len(again), again)
	}

	if at := trace.remoteRef(t, branch); at != first {
		t.Fatalf("after the restart the remote holds %s at %s, want the implementer's commit %s", branch, at, first)
	}
	assigned := r.taskLaunch(issue, "build")
	if assigned.TaskLaunch != worker.launch.TaskLaunch || assigned.Claim != worker.token || assigned.Session != worker.session ||
		assigned.BindingID != worker.launch.BindingID {
		t.Fatalf("after the restart the build task's assignment reads %+v, want the launch %+v of claim %s on session %s with binding %s",
			assigned.TaskLaunch, worker.launch.TaskLaunch, worker.token, worker.session, worker.launch.BindingID)
	}
	if err := os.WriteFile(building.Proceed, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	implementer.ended(t, "the implementer agent")
	pushed := implementer.notes(t, "pushed")
	if len(pushed) != 2 {
		t.Fatalf("the implementer agent pushed %q, want its first commit and then its second", pushed)
	}
	second := pushed[1][2]
	receipt := implementer.await(t, "the implementer to record its report", "reported", 1)[0][2]
	testwait.Eventually(t, "Dispatch to hold the implementer's report", func() bool {
		attempt := keepsAttempt(t, r.client, issue, worker.launch.Attempt)
		return attempt.Report != nil && attempt.Report.ID == receipt
	})
	if attempt := keepsAttempt(t, r.client, issue, worker.launch.Attempt); attempt.Report.Commit != second ||
		!attempt.Report.ForLaunch(issue, worker.launch.Attempt, worker.launch.Launch, worker.session) {
		t.Fatalf("Dispatch holds the implementer's report %+v, want commit %s on attempt %s launch %d of session %s",
			attempt.Report, second, worker.launch.Attempt, worker.launch.Launch, worker.session)
	}
	if head, parent := trace.remoteRef(t, branch), trace.git(t, "--git-dir="+trace.bare, "rev-parse", second+"^"); head != second || parent != first {
		t.Fatalf("the remote holds %s at %s with parent %s, want the implementer's second commit %s on its first %s", branch, head, parent, second, first)
	}
	accepted := map[string]int{}
	for _, event := range postEvents(t, r.board.base, r.board.token, issue) {
		if event.Type == "workflow.report.accepted" {
			accepted[event.Actor.Kind+" "+event.Actor.ID]++
		}
	}
	if len(accepted) != 2 || accepted["session "+worker.session] != 1 || accepted["session "+reviewer.session] != 1 {
		t.Fatalf("Dispatch accepted the reports %v, want one from the implementer's session %s and one from the reviewer's session %s",
			accepted, worker.session, reviewer.session)
	}
	if now := len(launchesOf(r.rt, worker.token)); now != spawns {
		t.Fatalf("the daemon launched the build task's claim %s %d times, %d before the restart: the agent kept its launch", worker.token, now, spawns)
	}

	time.Sleep(time.Second)
	trace.heldByTheAgents(t, branch, lease.Token)
	r.outboxTookNoGitWrite(t, row)
}

// TestOutboxKeepsAgentChild is an agent process of
// TestTheAgentsWorkAcrossADaemonRestartWhileTheDaemonWritesNoBranchPullRequestOrReview: it takes its
// session's messages from the Envoy listener, and as the implementer it commits, pushes and reports
// on the branch of its brief, or as the reviewer it posts its review and reports. It does nothing
// unless that test starts it.
func TestOutboxKeepsAgentChild(t *testing.T) {
	t.Parallel()
	raw := os.Getenv(outboxKeepsAgentEnv)
	if raw == "" {
		return
	}
	a := &keepsActor{t: t, seen: map[uint64]bool{}}
	if err := json.Unmarshal([]byte(raw), &a.o); err != nil {
		t.Fatal(err)
	}
	a.listen()
	switch a.o.Role {
	case "implementer":
		a.implement()
	case "reviewer":
		a.review()
	default:
		t.Fatalf("the agent was given the role %q, want implementer or reviewer", a.o.Role)
	}
}

type keepsOrders struct {
	Role, Log, Dir, Session, NATS, Listener, Dispatch string
	Issue, Attempt, BindingID, Token                  string
	Launch                                            uint64
	Key                                               []byte
	Bin, Brief, Remote, Proceed                       string
	Reviews, Credential, Head, Review                 string
}

func (r *keepsRig) keepsOrders(t *testing.T, a *keepsAgent, role, dir, listener string) keepsOrders {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return keepsOrders{
		Role: role, Log: filepath.Join(dir, role+".log"), Dir: filepath.Join(dir, role), Session: a.session,
		NATS: strings.Join(r.cfg.NatsURLs, ","), Listener: listener, Dispatch: r.board.base,
		Issue: a.launch.Issue, Attempt: a.launch.Attempt, Launch: a.launch.Launch, BindingID: a.launch.BindingID,
		Token: sharedScratchBroker().mint(a.session, r.cfg.Project, false, keyThumbprint(t, key)), Key: der,
	}
}

func (r *keepsRig) watchOutbox() {
	r.t.Helper()
	r.sql(`create table outbox_keeps_seen (seen_at timestamptz not null default clock_timestamp(), op text not null,
		id bigint not null, kind text not null, issue text, payload jsonb)`, nil)
	r.sql(`create function outbox_keeps_seen() returns trigger language plpgsql as $$
		begin
			insert into outbox_keeps_seen (op, id, kind, issue, payload) values (tg_op, new.id, new.kind::text, new.issue::text, new.payload::jsonb);
			return null;
		end $$`, nil)
	r.sql(`create trigger outbox_keeps_seen after insert or update on outbox for each row execute function outbox_keeps_seen()`, nil)
}

func (r *keepsRig) outboxTookNoGitWrite(t *testing.T, waitRow int64) {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select op, id, kind, coalesce(issue, ''), coalesce(payload::text, '') from outbox_keeps_seen order by seen_at`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var writes, unknown []string
	seen, sawWait := 0, false
	for rows.Next() {
		var op, kind, issue, payload string
		var id int64
		if err := rows.Scan(&op, &id, &kind, &issue, &payload); err != nil {
			t.Fatal(err)
		}
		seen++
		shown := fmt.Sprintf("%s %d %s %s %s", op, id, kind, issue, payload)
		switch {
		case slices.Contains(keepsGitWriteKinds, kind):
			writes = append(writes, shown)
		case record.LaneOf(record.OutboxKind(kind)) == "":
			unknown = append(unknown, shown)
		}
		sawWait = sawWait || id == waitRow && kind == string(record.OutboxKindWaitDue)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("the outbox took %d row writes over the run", seen)
	if !sawWait {
		t.Fatalf("the outbox trace of %d row writes holds no row %d of the wait's deadline: it did not watch the outbox over the run", seen, waitRow)
	}
	if len(writes) != 0 {
		t.Fatalf("the outbox took the branch, merge or pull request rows %q over the run, want none", writes)
	}
	if len(unknown) != 0 {
		t.Fatalf("the outbox took the rows %q, whose kinds are in no lane of the current outbox, want only current kinds", unknown)
	}
	var live int
	r.sql(`select count(*) from outbox where kind::text = any($1)`, []any{&live}, keepsGitWriteKinds)
	if live != 0 {
		t.Fatalf("the live outbox has %d branch, merge or pull request rows at the end of the run, want none", live)
	}
}

type keepsTraced struct {
	chain []int
	tool  string
	args  []string
}

type keepsRouteWrite struct {
	chain                    []int
	method, path, credential string
	status                   int
}

type keepsTrace struct {
	file, realGit, bare, bin string
	owners                   sync.Map
	mu                       sync.Mutex
	writes                   []keepsRouteWrite
	misses                   []string
	route                    *httptest.Server
	port                     int
}

func newKeepsTrace(t *testing.T) *keepsTrace {
	t.Helper()
	dir := t.TempDir()
	k := &keepsTrace{file: filepath.Join(dir, "commands.trace"), bin: filepath.Join(dir, "bin")}
	bin := k.bin
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"git", "jj"} {
		found, err := exec.LookPath(tool)
		if err == nil {
			found, err = filepath.Abs(found)
		}
		if err != nil {
			if tool == "git" {
				t.Fatalf("find git on PATH: %v", err)
			}
			continue
		}
		if tool == "git" {
			k.realGit = found
		}
		if err := execfile.Write(filepath.Join(bin, tool), fmt.Appendf(nil, keepsRecorder, k.file, tool, found), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return k
}

func (k *keepsTrace) git(t *testing.T, args ...string) string {
	t.Helper()
	command := exec.Command(k.realGit, args...)
	command.Env = append(os.Environ(), "GIT_AUTHOR_NAME=Outbox Keeps", "GIT_AUTHOR_EMAIL=outbox-keeps@example.invalid",
		"GIT_COMMITTER_NAME=Outbox Keeps", "GIT_COMMITTER_EMAIL=outbox-keeps@example.invalid")
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func (k *keepsTrace) startRoute(t *testing.T, github *keepsGitHub) string {
	t.Helper()
	dir := t.TempDir()
	k.bare = filepath.Join(dir, "remote.git")
	k.git(t, "init", "--quiet", "--bare", k.bare)
	k.git(t, "--git-dir="+k.bare, "symbolic-ref", "HEAD", "refs/heads/main")
	tree := k.git(t, "--git-dir="+k.bare, "mktree")
	k.git(t, "--git-dir="+k.bare, "update-ref", "refs/heads/main", k.git(t, "--git-dir="+k.bare, "commit-tree", tree, "-m", "The default branch"))
	projects := filepath.Join(dir, "route")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(projects, liveRepo)), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(k.bare, filepath.Join(projects, liveRepo+".git")); err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: k.realGit, Args: []string{"http-backend"}, Root: "/git", Env: []string{
		"GIT_PROJECT_ROOT=" + projects, "GIT_HTTP_EXPORT_ALL=1",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.receivepack", "GIT_CONFIG_VALUE_0=true",
	}}
	k.route = httptest.NewServer(k.handler(t, github, backend))
	t.Cleanup(k.route.Close)
	k.port = k.route.Listener.Addr().(*net.TCPAddr).Port
	return k.route.URL
}

func (k *keepsTrace) gitURL() string { return k.route.URL + "/git/" + liveRepo + ".git" }

func (k *keepsTrace) remoteRef(t *testing.T, branch string) string {
	t.Helper()
	return k.git(t, "--git-dir="+k.bare, "rev-parse", "--verify", "refs/heads/"+branch)
}

func (k *keepsTrace) handler(t *testing.T, github *keepsGitHub, backend http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		git := strings.HasPrefix(r.URL.Path, "/git/")
		var write bool
		switch {
		case git:
			write = r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-receive-pack")
		case r.URL.Path == "/graphql":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			write = bytes.Contains(body, []byte("mutation"))
		default:
			write = strings.HasPrefix(r.URL.Path, "/repos/") && r.Method != http.MethodGet && r.Method != http.MethodHead
		}
		var chain []int
		var unattributed error
		if write {
			chain, unattributed = keepsSenderChain(r.RemoteAddr, k.port)
		}
		answer := &keepsStatusWriter{ResponseWriter: w, status: http.StatusOK}
		if git {
			backend.ServeHTTP(answer, r)
		} else {
			w.Header().Set("Content-Type", "application/json")
			github.serve(t, "route", answer, r)
		}
		if !write {
			return
		}
		credential := strings.TrimPrefix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "token ")
		k.mu.Lock()
		defer k.mu.Unlock()
		if unattributed != nil {
			k.misses = append(k.misses, r.Method+" "+r.URL.Path+": "+unattributed.Error())
		}
		k.writes = append(k.writes, keepsRouteWrite{chain: chain, method: r.Method, path: r.URL.Path, credential: credential, status: answer.status})
	})
}

type keepsStatusWriter struct {
	http.ResponseWriter
	status int
}

func (w *keepsStatusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *keepsStatusWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func keepsSenderChain(remote string, port int) ([]int, error) {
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
			if len(fields) >= 10 && keepsHexPort(fields[1]) == client && keepsHexPort(fields[2]) == port {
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
				return keepsProcessChain(owner), nil
			}
		}
	}
	return nil, fmt.Errorf("no process holds the socket %s from port %d", inode, client)
}

func keepsHexPort(address string) int {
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

func keepsProcessChain(pid int) []int {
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

func (k *keepsTrace) whose(chain []int) string {
	for _, pid := range chain {
		if owner, ok := k.owners.Load(pid); ok {
			return owner.(string)
		}
	}
	if slices.Contains(chain, os.Getpid()) {
		return "daemon"
	}
	return "unknown"
}

func (k *keepsTrace) commands(t *testing.T) []keepsTraced {
	t.Helper()
	raw, err := os.ReadFile(k.file)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the command trace: %v", err)
	}
	var all []keepsTraced
	for _, line := range strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n") {
		fields := strings.Split(line, "\t")
		chain, ok := keepsChainOf(fields[0])
		switch {
		case ok && len(fields) >= 2:
			all = append(all, keepsTraced{chain: chain, tool: fields[1], args: fields[2:]})
		case len(all) == 0 || len(all[len(all)-1].args) == 0:
			t.Fatalf("the command trace holds the line %q, which names no command", line)
		default:
			last := &all[len(all)-1]
			last.args[len(last.args)-1] += "\n" + fields[0]
			last.args = append(last.args, fields[1:]...)
		}
	}
	return all
}

func keepsChainOf(field string) ([]int, bool) {
	var chain []int
	for _, pid := range strings.Fields(field) {
		n, err := strconv.Atoi(pid)
		if err != nil {
			return nil, false
		}
		chain = append(chain, n)
	}
	return chain, len(chain) > 0
}

func (k *keepsTrace) heldByTheAgents(t *testing.T, branch, reviewCredential string) {
	t.Helper()
	k.mu.Lock()
	writes, misses := slices.Clone(k.writes), slices.Clone(k.misses)
	k.mu.Unlock()
	var daemonWrites, agentWrites, others []string
	for _, w := range writes {
		shown := w.method + " " + w.path + " (" + w.credential + ") answered " + strconv.Itoa(w.status)
		switch whose := k.whose(w.chain); whose {
		case "agent":
			agentWrites = append(agentWrites, shown)
		case "daemon":
			daemonWrites = append(daemonWrites, "daemon: "+shown)
		default:
			others = append(others, whose+" "+fmt.Sprint(w.chain)+": "+shown)
		}
	}
	if len(daemonWrites) != 0 {
		t.Fatalf("the daemon sent the GitHub writes %q over the isolated route, by the process that holds each sending socket, want none: the agents push and review from their own processes", daemonWrites)
	}
	commands := k.commands(t)
	var changed, agentCommands, local, unattributed, readOnly []string
	for _, c := range commands {
		allowed, write := keepsWriteOf(c, branch)
		switch whose := k.whose(c.chain); {
		case whose == "unknown":
			unattributed = append(unattributed, fmt.Sprint(c.chain)+": "+c.tool+" "+strings.Join(c.args, " "))
		case whose == "agent":
			if write != "" {
				agentCommands = append(agentCommands, write)
			}
		case write != "":
			changed = append(changed, whose+": "+write)
		case allowed != "":
			local = append(local, whose+": "+allowed)
		default:
			readOnly = append(readOnly, whose+": "+c.tool+" "+strings.Join(c.args, " "))
		}
	}
	t.Logf("the trace holds %d commands and %d remote writes; the daemon and its helpers ran the local operations %q and the commands that change no ref %q", len(commands), len(writes), local, readOnly)
	if len(misses) != 0 || len(others) != 0 || len(unattributed) != 0 {
		t.Fatalf("the route found no sender of the writes %q, these writes came from processes that are neither an agent nor the daemon: %q, and the trace cannot attribute the commands %q", misses, others, unattributed)
	}
	if len(changed) != 0 {
		t.Fatalf("the daemon and its helpers changed %q over the run through the restart, want no change to the task's refs and no merge, commit or push", changed)
	}
	receives, reviews := 0, 0
	for _, w := range agentWrites {
		if strings.HasSuffix(w, "/git-receive-pack () answered 200") {
			receives++
		}
		if strings.HasSuffix(w, fmt.Sprintf("/pulls/%d/reviews (%s) answered 200", keepsReviewedPull, reviewCredential)) {
			reviews++
		}
	}
	commits, pushes := 0, 0
	for _, c := range agentCommands {
		switch {
		case strings.HasPrefix(c, "commit: "):
			commits++
		case strings.HasPrefix(c, "push: "):
			pushes++
		}
	}
	if len(agentWrites) != 3 || receives != 2 || reviews != 1 || commits != 2 || pushes != 2 {
		t.Fatalf("the agents wrote %q on the route and ran the writes %q, want the implementer's two commits and two pushes of %s and the reviewer's review with the review credential", agentWrites, agentCommands, branch)
	}
}

func keepsGitVerb(args []string) (string, []string) {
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

func keepsJJVerb(args []string) []string {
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

func keepsPositionals(args []string) []string {
	var named []string
	for _, arg := range args {
		if !strings.HasPrefix(arg, "-") {
			named = append(named, arg)
		}
	}
	return named
}

func keepsTaskRef(ref, taskBranch string) bool {
	branch := strings.TrimPrefix(strings.TrimPrefix(ref, "refs/heads/"), "refs/remotes/origin/")
	return branch == taskBranch || strings.HasPrefix(branch, "legion/")
}

func keepsBranchOf(verb string, rest, named []string) (string, bool) {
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

func keepsWriteOf(c keepsTraced, taskBranch string) (allowed, write string) {
	shown := c.tool + " " + strings.Join(c.args, " ")
	if c.tool == "jj" {
		words := keepsJJVerb(c.args)
		switch {
		case slices.Equal(words, []string{"git", "push"}):
			return "", "push: " + shown
		case len(words) == 2 && words[0] == "bookmark" && words[1] != "track" && words[1] != "untrack" && words[1] != "list":
			return "", "bookmark change: " + shown
		}
		return "", ""
	}
	verb, rest := keepsGitVerb(c.args)
	named := keepsPositionals(rest)
	switch verb {
	case "push", "send-pack":
		return "", "push: " + shown
	case "merge", "rebase", "cherry-pick", "commit", "commit-tree", "am", "revert", "reset", "tag":
		return "", verb + ": " + shown
	case "branch", "checkout", "switch", "worktree":
		branch, changes := keepsBranchOf(verb, rest, named)
		switch {
		case !changes:
		case keepsTaskRef(branch, taskBranch):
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
		if len(named) == 0 {
			return "", "update-ref of no ref: " + shown
		}
		ref := named[0]
		switch {
		case keepsTaskRef(ref, taskBranch) && strings.HasPrefix(ref, "refs/heads/"):
			return "", "task ref change: " + shown
		case slices.Contains(rest, "-d"):
			return "local cleanup ref delete: " + shown, ""
		case ref == "refs/heads/main" && len(named) >= 2 && named[1] == "refs/remotes/origin/main":
			return "clone setup: main set from origin/main: " + shown, ""
		case strings.HasPrefix(ref, "refs/remotes/"):
			return "local remote-tracking ref: " + shown, ""
		}
		return "", "ref change: " + shown
	}
	return "", ""
}

type keepsChild struct {
	cmd      *exec.Cmd
	log, out string
	finished chan struct{}
	err      error
}

func (k *keepsTrace) startAgent(t *testing.T, orders keepsOrders) *keepsChild {
	t.Helper()
	if err := os.MkdirAll(orders.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	orders.Bin = k.bin
	encoded, err := json.Marshal(orders)
	if err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := &keepsChild{log: orders.Log, out: orders.Log + ".out", finished: make(chan struct{})}
	out, err := os.Create(c.out)
	if err != nil {
		t.Fatal(err)
	}
	c.cmd = exec.Command(self, "-test.run=^TestOutboxKeepsAgentChild$", "-test.v", "-test.count=1")
	c.cmd.Env = append(keepsChildEnv(), outboxKeepsAgentEnv+"="+string(encoded), "LEGION_TEST_PG_DSN=")
	c.cmd.Stdout, c.cmd.Stderr = out, out
	if err := c.cmd.Start(); err != nil {
		_ = out.Close()
		t.Fatalf("start the %s agent: %v", orders.Role, err)
	}
	k.owners.Store(c.cmd.Process.Pid, "agent")
	go func() {
		c.err = c.cmd.Wait()
		_ = out.Close()
		close(c.finished)
	}()
	t.Cleanup(func() {
		select {
		case <-c.finished:
		default:
			_ = c.cmd.Process.Kill()
			<-c.finished
		}
		if t.Failed() {
			t.Logf("the %s agent (pid %d):\n%s", orders.Role, c.cmd.Process.Pid, c.output())
		}
	})
	return c
}

func keepsChildEnv() []string {
	return slices.DeleteFunc(os.Environ(), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return name == "XML_OUTPUT_FILE" || name == "TEST_TIMEOUT" || name == "TEST_PREMATURE_EXIT_FILE" ||
			name == "GO_TEST_RUN_FROM_BAZEL" || strings.HasPrefix(name, "TESTBRIDGE_")
	})
}

func (c *keepsChild) output() string {
	log, _ := os.ReadFile(c.log)
	out, _ := os.ReadFile(c.out)
	return "its notes:\n" + string(log) + "its output:\n" + string(out)
}

func (c *keepsChild) notes(t *testing.T, kind string) [][]string {
	t.Helper()
	raw, err := os.ReadFile(c.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(raw), "\n")
	var found [][]string
	for _, line := range lines[:len(lines)-1] {
		if fields := strings.Split(line, "\t"); len(fields) >= 3 && fields[1] == kind {
			found = append(found, fields)
		}
	}
	return found
}

func (c *keepsChild) naming(t *testing.T, text string) [][]string {
	t.Helper()
	var found [][]string
	for _, fields := range c.notes(t, "message") {
		if strings.Contains(strings.Join(fields[2:], "\t"), text) {
			found = append(found, fields)
		}
	}
	return found
}

func (c *keepsChild) await(t *testing.T, what, kind string, count int) [][]string {
	t.Helper()
	deadline := time.Now().Add(45 * time.Second)
	for {
		if found := c.notes(t, kind); len(found) >= count {
			return found
		}
		select {
		case <-c.finished:
			if found := c.notes(t, kind); len(found) >= count {
				return found
			}
			t.Fatalf("the agent ended (%v) before %s; %s", c.err, what, c.output())
		case <-time.After(50 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen in 45s; %s", what, c.output())
		}
	}
}

func (c *keepsChild) ended(t *testing.T, what string) {
	t.Helper()
	select {
	case <-c.finished:
	case <-time.After(45 * time.Second):
		t.Fatalf("%s had not ended after 45s; %s", what, c.output())
	}
	if c.err != nil {
		t.Fatalf("%s: %v; %s", what, c.err, c.output())
	}
}

type keepsActor struct {
	t    *testing.T
	o    keepsOrders
	mu   sync.Mutex
	seen map[uint64]bool
	bus  *nats.Conn
}

func (a *keepsActor) note(kind string, fields ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	line := strings.Join(append([]string{time.Now().UTC().Format(time.RFC3339Nano), kind}, fields...), "\t") + "\n"
	file, err := os.OpenFile(a.o.Log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err == nil {
		_, err = file.WriteString(line)
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
	}
	if err != nil {
		a.t.Errorf("note %q in %s: %v", line, a.o.Log, err)
	}
}

func (a *keepsActor) listen() {
	t := a.t
	bus, err := nats.Connect(a.o.NATS, nats.Name("outbox-keeps-"+a.o.Session))
	if err != nil {
		t.Fatalf("connect to %s: %v", a.o.NATS, err)
	}
	t.Cleanup(bus.Close)
	a.bus = bus
	if _, err := bus.Subscribe(idleRigDeliverSubjectPrefix+a.o.Session, a.relayed); err != nil {
		t.Fatalf("subscribe to the relay subject of %s: %v", a.o.Session, err)
	}
	if err := bus.Flush(); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{
		"session_id": a.o.Session, "dir": a.o.Dir, "topics": []string{}, "host": "127.0.0.1", "title": a.o.Role,
		"self_subscribed": true, "capabilities": []string{"prompt_async"}, "plugin": "outbox-keeps", "plugin_version": "0",
		"delivery": map[string]any{"consumer": true, "epoch": fmt.Sprintf("outbox-keeps-%d-%d", os.Getpid(), time.Now().UnixNano())},
	})
	if err != nil {
		t.Fatal(err)
	}
	var status int
	var answer []byte
	deadline := time.Now().Add(15 * time.Second)
	for {
		response, err := http.Post(a.o.Listener+"/v1/interests/subscribe", "application/json", bytes.NewReader(body))
		if err == nil {
			status = response.StatusCode
			answer, err = io.ReadAll(response.Body)
			_ = response.Body.Close()
		}
		if err == nil && status < http.StatusInternalServerError || time.Now().After(deadline) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	var registered struct {
		Delivery *struct {
			Mode    string `json:"mode"`
			Subject string `json:"subject"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal(answer, &registered); status != http.StatusOK || err != nil || registered.Delivery == nil ||
		registered.Delivery.Mode != idleRigDeliveryConsumer || registered.Delivery.Subject != idleRigDeliverSubjectPrefix+a.o.Session {
		t.Fatalf("the listener registered %s with %d %s (%v), want its own consumer on %s", a.o.Session, status, answer, err, idleRigDeliverSubjectPrefix+a.o.Session)
	}
	a.note("registered", a.o.Session)
}

func (a *keepsActor) relayed(msg *nats.Msg) {
	if msg.Header.Get(idleRigProbeHeader) == "1" {
		if msg.Reply != "" {
			a.reply(msg, idleRigRelayDone)
		}
		return
	}
	sequence, err := strconv.ParseUint(msg.Header.Get(idleRigStreamSeqHeader), 10, 64)
	if err != nil || msg.Reply == "" {
		a.note("unreadable", strconv.Quote(msg.Header.Get(idleRigStreamSeqHeader)), strconv.Quote(msg.Reply))
		return
	}
	a.reply(msg, idleRigRelayReceived)
	a.mu.Lock()
	first := !a.seen[sequence]
	a.seen[sequence] = true
	a.mu.Unlock()
	if first {
		a.note("message", strconv.FormatUint(sequence, 10), strconv.Quote(string(msg.Data)))
	}
	a.reply(msg, idleRigRelayDone)
}

func (a *keepsActor) reply(msg *nats.Msg, word string) {
	if err := a.bus.Publish(msg.Reply, []byte(word)); err != nil {
		a.note("unanswered", word, err.Error())
	}
}

func (a *keepsActor) git(dir string, args ...string) string {
	a.t.Helper()
	command := exec.Command(filepath.Join(a.o.Bin, "git"), args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "PATH="+a.o.Bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"HOME="+a.o.Dir, "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=http",
		"GIT_AUTHOR_NAME=Implementer", "GIT_AUTHOR_EMAIL=implementer@example.invalid",
		"GIT_COMMITTER_NAME=Implementer", "GIT_COMMITTER_EMAIL=implementer@example.invalid")
	out, err := command.CombinedOutput()
	if err != nil {
		a.t.Fatalf("the agent's git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (a *keepsActor) commit(work, file, text string) string {
	a.t.Helper()
	if err := os.WriteFile(filepath.Join(work, file), []byte(text+"\n"), 0o600); err != nil {
		a.t.Fatal(err)
	}
	a.git(work, "add", file)
	a.git(work, "commit", "--quiet", "-m", text)
	return a.git(work, "rev-parse", "HEAD")
}

func (a *keepsActor) implement() {
	t := a.t
	branch := ""
	for _, pattern := range []*regexp.Regexp{keepsBranchLine, workingCopyLinePattern} {
		if found := pattern.FindStringSubmatch(a.o.Brief); found != nil && branch == "" {
			branch = found[1]
		}
	}
	if branch == "" {
		t.Fatalf("the brief names no branch of the task:\n%s", a.o.Brief)
	}
	a.note("branch", branch)
	work := filepath.Join(a.o.Dir, "work")
	a.git(a.o.Dir, "clone", "--quiet", a.o.Remote, work)
	a.git(work, "checkout", "--quiet", "-b", branch)
	first := a.commit(work, "first.txt", "The first part of the build.")
	a.git(work, "push", "--quiet", "origin", branch)
	a.note("pushed", first)
	for deadline := time.Now().Add(45 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(a.o.Proceed); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the test did not let the implementer go on within 45s")
		}
	}
	a.git(work, "fetch", "--quiet", "origin")
	if at := a.git(work, "rev-parse", "refs/remotes/origin/"+branch); at != first {
		t.Fatalf("after the restart the remote holds %s at %s, want the agent's commit %s", branch, at, first)
	}
	second := a.commit(work, "second.txt", "The rest of the build.")
	a.git(work, "push", "--quiet", "origin", branch)
	a.note("pushed", second)
	a.note("reported", a.report(report.Facts{Summary: "Built the task on " + branch + ".", Commit: second, Body: `{"note":"The build is pushed."}`}))
}

func (a *keepsActor) review() {
	t := a.t
	body, err := json.Marshal(map[string]string{"commit_id": a.o.Head, "event": "COMMENT", "body": a.o.Review})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, a.o.Reviews, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+a.o.Credential)
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("the reviewer posts its review: %v", err)
	}
	answer, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the reviewer posts its review = %s %s, want 200", response.Status, answer)
	}
	a.note("reviewed", strconv.Itoa(response.StatusCode))
	a.note("reported", a.report(report.Facts{Summary: "Reviewed the isolated pull request.", Verdict: "pass", Body: `{"review":"` + a.o.Review + `"}`}))
}

func (a *keepsActor) report(facts report.Facts) string {
	t := a.t
	parsed, err := x509.ParsePKCS8PrivateKey(a.o.Key)
	if err != nil {
		t.Fatal(err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok {
		t.Fatalf("the agent's key is a %T, want an ECDSA key", parsed)
	}
	client := &http.Client{Timeout: 10 * time.Second, Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)}
	path := "/api/v2/issues/" + a.o.Issue + "/runs/" + a.o.Attempt + "/reports"
	status, body := dispatchAnswerWithClient(t, client, a.o.Dispatch, http.MethodPut, path,
		report.Submission{Launch: a.o.Launch, BindingID: a.o.BindingID, Facts: facts}, func(request *http.Request) {
			request.Header.Set("Authorization", "DPoP "+a.o.Token)
			request.Header.Set("Idempotency-Key", uuid.NewString())
		})
	var receipt report.Receipt
	if err := json.Unmarshal(body, &receipt); status != http.StatusOK || err != nil || receipt.Status != report.Accepted ||
		!receipt.ForLaunch(a.o.Issue, a.o.Attempt, a.o.Launch, a.o.Session) {
		t.Fatalf("the %s reports to Dispatch = %d %s (%v), want an accepted receipt for attempt %s launch %d of session %s",
			a.o.Role, status, body, err, a.o.Attempt, a.o.Launch, a.o.Session)
	}
	return receipt.ID
}
