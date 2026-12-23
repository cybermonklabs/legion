//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/hosttool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// statesReleaseBefore is the commit the release whose testing move follows Dispatch's check states
// was cut from: the release before it, whose daemon the rollback row boots on the database the
// ways back left (serialRollback).
const statesReleaseBefore = "e6d6f70756c332e16af9e10268b509ab3ee97457"

// statesOldBoot is how long the release before's daemon gets to serve /healthz on the database the
// ways back left: its boot reads that whole database and Dispatch before it serves.
const statesOldBoot = 90 * time.Second

// statesOldRestart is how long the release before's daemon gets, once it serves, to give the
// reopened tester its testing task: a relaunch of the tester's process, the provisioning of its
// workspace from the fixture repository and the stand-in's registration come first.
const statesOldRestart = 3 * time.Minute

// buildReleaseBefore archives statesReleaseBefore from this checkout into a directory of its own, a
// second checkout of that commit, and builds its legion there. It reads the daemon API contract
// that build speaks from that checkout (scripts/daemon-contract.sh), and builds this checkout's omp
// stand-in and the fixture seed the old daemon's repository serves (rankStandinAndSeed).
func (r *statesProof) buildReleaseBefore() rankDaemonBuild {
	t := r.t
	t.Helper()
	started := time.Now()
	root := proofCheckoutRoot(t)
	if out, err := exec.Command("git", "-C", root, "cat-file", "-e", statesReleaseBefore+"^{commit}").CombinedOutput(); err != nil {
		t.Fatalf("the checkout %s holds no commit %s, the release before: %v %s", root, statesReleaseBefore, err, out)
	}
	work := t.TempDir()
	tree := filepath.Join(work, "release-before")
	if err := os.Mkdir(tree, 0o700); err != nil {
		t.Fatal(err)
	}
	rankRunLong(t, root, "bash", "-o", "pipefail", "-c", `git archive "$1" | tar -xf - -C "$2"`, "archive", statesReleaseBefore, tree)
	build := rankDaemonBuild{legion: filepath.Join(work, "legion")}
	rankGo(t, filepath.Join(tree, "packages", "daemon"), nil, "build", "-o", build.legion, "./cmd/legion")
	build.contract = rankRun(t, tree, "bash", "scripts/daemon-contract.sh")
	build.standin, build.seedRepo, build.seedSHA = rankStandinAndSeed(t, root, work)
	r.note("archived %.12s into a checkout of its own, built its legion, which speaks daemon API contract %s, and this checkout's omp stand-in in %s",
		statesReleaseBefore, build.contract, time.Since(started).Round(time.Second))
	return build
}

// startReleaseBefore runs build's legion (`legion start`) on the run's database, state directory,
// Dispatch, broker and notice listener, under the tmux runtime on a tmux server of its own, and
// answers its stop, which a second call makes nothing of, and its log, once its /healthz answers
// 200. A daemon that exits first, or does not serve within statesOldBoot, fails the row at
// old-boots.
//
// The old daemon runs the repository's omp stand-in (standinOMP) declaring that build's contract,
// not real Oh My Pi: e6d6f707's boot gate refuses a pi-legion whose manifest names any daemon API
// contract but its own (bootgate.go:577-600), and this checkout packs the plugins of this
// release's contract. That release has no setting for its GitHub address (the workflow's GitHub
// root is a test override, daemon_configuration.go:194), so it reaches api.github.com and
// github.com through a loopback CONNECT proxy to a TLS stand-in, which HTTPS_PROXY and
// SSL_CERT_FILE name in its environment (loopbackGitHub). The stand-in serves the fixture
// repository over Git, with the branch of each issue of branched at the fixture's seed, so the
// workspace of that issue's relaunched worker starts on it, and hands each read of a pull request
// to the run's GitHub stand-in, which answers it as it answers this release's daemon.
//
// The run's own runtime made each issue's workspace directory itself and holds no jj workspace
// there (localRuntime.workDir), which the tmux runtime refuses to read, so those directories go
// before the old daemon starts, and it provisions each workspace it launches a worker in.
func (r *statesProof) startReleaseBefore(build rankDaemonBuild, branched ...*statesIssue) (func(), *syncBuffer) {
	t := r.t
	t.Helper()
	repo, err := ghrepo.Parse("the proof's repository", liveRepo)
	if err != nil {
		t.Fatal(err)
	}
	for _, issues := range r.issues {
		for _, issue := range issues {
			dir, err := tmux.WorkspaceDir(r.cfg.StateDir, repo, issue.key)
			if err != nil {
				t.Fatalf("the workspace of %s: %v", issue.key, err)
			}
			if err := os.RemoveAll(dir); err != nil {
				t.Fatalf("remove the run's own workspace directory %s: %v", dir, err)
			}
		}
	}
	home := shortTempDir(t)
	wrapper, standinLog := standinOMP(t, home, build.contract, build.standin)
	gitRoot := filepath.Join(home, "git")
	local := filepath.Join(gitRoot, liveRepo)
	if err := os.MkdirAll(filepath.Dir(local), 0o700); err != nil {
		t.Fatal(err)
	}
	git := fixturegit.Isolated(t, home).With("GIT_ALLOW_PROTOCOL=file")
	git.Run(home, fixturegit.InitBare(local, "main")...)
	git.Run(local, "git", "fetch", "--depth=1", build.seedRepo, "refs/heads/main:refs/heads/main")
	for _, issue := range branched {
		git.Run(local, "git", "update-ref", "refs/heads/"+claim.IssueBranch(issue.key), build.seedSHA)
	}
	pulls := "/repos/" + liveRepo + "/pulls"
	proxy, ca := loopbackGitHub(t, gitRoot, build.seedSHA, func(w http.ResponseWriter, req *http.Request) bool {
		if req.URL.Path != pulls && !strings.HasPrefix(req.URL.Path, pulls+"/") {
			return false
		}
		r.github.serve(w, req)
		return true
	})
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	listener := ln.(*net.TCPListener)
	defer listener.Close()
	fd, err := listener.File()
	if err != nil {
		t.Fatal(err)
	}
	defer fd.Close()
	host, port, _ := net.SplitHostPort(listener.Addr().String())
	base := "http://" + listener.Addr().String()
	// Tokens the run's GitHub stand-in reads as the daemon's (workflowAppToken), and the fixture's
	// GraphQL as the review App's where they carry ghs_review.
	app := func(role string) string {
		release := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"%s-ghs_%s","expires_at":%q}}}`,
			workflowAppToken, role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return `printf '%s\n' ` + shellQuote(release)
	}
	broker := ""
	if archivedRefusesTheSharedBearer(t, build.legion) {
		broker = "dispatch_token_broker: true\n"
	}
	var nats []string
	for _, url := range r.cfg.NatsURLs {
		nats = append(nats, fmt.Sprintf("%q", url))
	}
	cfg := rankWriteFile(t, "legion.yaml", fmt.Sprintf(`project: %s
bind: %s
port: %s
daemon_url: %q
postgres_dsn: %q
state_dir: %q
operator_token_file: %q
dispatch_url: %q
dispatch_token_file: %q
%senvoy_url: %q
nats_urls: [%s]
admission_cap: %d
worker_wakes_per_minute: 0
projects: {%s: {}}
omp_invocation: %q
github_apps:
  implement: {app_id: "1", token_command: %q}
  review: {app_id: "2", token_command: %q}
`, r.cfg.Project, host, port, base, r.cfg.PostgresDSN, r.cfg.StateDir, r.cfg.OperatorTokenFile, r.cfg.DispatchURL, r.cfg.DispatchTokenFile,
		broker, r.cfg.EnvoyURL, strings.Join(nats, ", "), r.cfg.AdmissionCap, r.cfg.Project, wrapper, app("implement"), app("review")))
	tmuxLinkDir, tmuxPath := hosttool.LinkDir(t, "tmux")
	env := archivedDaemonEnv(home, r.cfg.StateDir, tmuxLinkDir, build.legion, wrapper, proxy, ca)
	if broker != "" {
		env = sharedScratchBroker().withDaemonIdentity(env)
	}
	logs := &syncBuffer{}
	var out io.Writer = logs
	if daemonLog := os.Getenv(liveDaemonLogEnv); daemonLog != "" {
		file := evidenceFile(t, filepath.Join(filepath.Dir(daemonLog), "release-before.log"))
		out = io.MultiWriter(logs, file)
	}
	cmd := exec.Command(build.legion, "start", "--config", cfg)
	cmd.Dir = home
	cmd.Env = env
	cmd.ExtraFiles = []*os.File{fd}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the release before's legion %s: %v", build.legion, err)
	}
	exited := make(chan struct{})
	var exit error
	go func() { exit = cmd.Wait(); close(exited) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			stopLegion(t, cmd, exited)
			cleanup := exec.Command(tmuxPath, "-L", "legion-"+strings.ToLower(r.cfg.Project), "kill-server")
			cleanup.Env = env
			_ = cleanup.Run()
		})
	}
	t.Cleanup(stop)
	t.Cleanup(func() {
		if t.Failed() {
			if body, err := os.ReadFile(standinLog); err == nil {
				t.Logf("the release before's omp stand-in stderr:\n%s", body)
			}
		}
	})
	started := time.Now()
	served := testwait.Holds(statesOldBoot, 100*time.Millisecond, func() bool {
		select {
		case <-exited:
			return true
		default:
		}
		resp, err := pollClient.Get(base + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	})
	select {
	case <-exited:
		r.fail("old-boots", "the release before's legion exited before it served: %v\n%s", exit, logTail(logs.String(), 60))
	default:
	}
	if !served {
		r.fail("old-boots", "the release before's legion did not serve /healthz at %s within %s\n%s", base, statesOldBoot, logTail(logs.String(), 60))
	}
	r.note("read back: the release before's legion (%.12s), under the tmux runtime with the omp stand-in on contract %s, serves %s at %s on the database the ways back left, %s after its start",
		statesReleaseBefore, build.contract, r.cfg.Project, base, time.Since(started).Round(time.Millisecond))
	return stop, logs
}

// restartsTester holds that the release before's daemon gives issue's tester its testing task
// again at entry raised, the entry of the last task its claim was queued (claims.given_entry), and
// that the session the tester's relaunched process registered takes that task: the claim holds a
// session, and either its worker already served that entry (claims.served_entry) or its pending
// task of testing is of that entry and the old daemon's log holds the turn that delivery started
// (statesOldTurnStarted). A turn of the omp stand-in leaves that release's pending task with no
// delivered_at, so the turn is read from the log. It reads the old daemon's own record, in the
// schema the ways back left, for up to statesOldRestart, and fails the row at old-restarts with
// what it read last and the end of the old daemon's log otherwise.
func (r *statesProof) restartsTester(issue *statesIssue, raised int64, logs *syncBuffer) {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue.key, claim.RoleTester)
	if err != nil {
		r.t.Fatal(err)
	}
	var given, served, entry int64
	var session, delivery, of string
	var read error
	restarted := func() bool {
		read = r.st.Pool().QueryRow(context.Background(), `select c.given_entry, c.served_entry, c.session, coalesce(d.delivery_id, ''), coalesce(d.entry, 0),
			coalesce(d.phase, '') from claims c left join pending_task_deliveries d on d.claim_token = c.token where c.token = $1`, string(token)).
			Scan(&given, &served, &session, &delivery, &entry, &of)
		if read != nil || given != raised || session == "" {
			return false
		}
		return served == raised || entry == raised && of == "testing" && oldTurnStarted(logs.String(), token, delivery)
	}
	if !testwait.Holds(statesOldRestart, 500*time.Millisecond, restarted) {
		r.fail("old-restarts", "after %s the release before's daemon left %s's tester claim given entry %d, served entry %d, session %q, and its pending task %q of %q at entry %d, a turn of it logged %t (read error %v); want its testing task given at entry %d and taken by a turn of its registered session\n%s",
			statesOldRestart, issue.key, given, served, session, delivery, of, entry, oldTurnStarted(logs.String(), token, delivery), read, raised, logTail(logs.String(), 60))
	}
	r.note("read back: the release before's daemon gave %s's tester its testing task again at entry %d, which the way back raised, and a turn of the session %s its relaunched process registered took it (delivery %q)",
		issue.key, raised, session, delivery)
}

// statesOldTurnStarted is the line the release before's daemon logs when a turn of a claim's
// worker starts on a delivery (supervise's turn start, at e6d6f707).
const statesOldTurnStarted = "supervise: a turn started"

// oldTurnStarted says whether the release before's log holds a turn of token's worker that started
// on delivery.
func oldTurnStarted(log string, token claim.Token, delivery string) bool {
	if delivery == "" {
		return false
	}
	for line := range strings.Lines(log) {
		var record struct {
			Msg      string `json:"msg"`
			Claim    string `json:"claim"`
			Delivery string `json:"delivery"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == statesOldTurnStarted && record.Claim == string(token) && record.Delivery == delivery {
			return true
		}
	}
	return false
}

// logTail is the last n lines of text.
func logTail(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
