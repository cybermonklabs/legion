//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testgo"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testrollback"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	previousReleaseLegionEnv = "LEGION_TEST_PREVIOUS_RELEASE_LEGION"
	previousReleaseVersion   = "legion v34.1.0 commit 6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865"
	previousReleaseContract  = "411"
	previousReleaseMigration = 20261223125516
	previousReleaseStretch   = 3 * time.Minute
	previousReleaseSweep     = time.Minute
)

func TestAnEntryOwedAtARollbackIsStartedOnceAcrossThePreviousRelease(t *testing.T) {
	t.Parallel()
	legion := previousReleaseLegion(t)
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	r.test()
	r.review("CHANGES_REQUESTED", phase.Implementing)
	r.heldOutbox.hold(r.key, record.OutboxKindSupervise)
	r.implement()
	tester := r.worker(claim.RoleTester).token
	r.d.stop()
	r.heldOutbox.release(r.key)
	entry := r.testerBehindItsEntry(tester)

	testrollback.Run(t, previousReleaseMigration, 0, []string{r.cfg.Project}, func(block string) error {
		_, err := r.st.Pool().Exec(context.Background(), block)
		return err
	})
	r.runPreviousRelease(legion, tester, entry)
	r.rollForwardOverThePreviousRelease()

	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer} {
		r.workerOverItsSession(role)
	}
	relaunched := r.workerOverItsSession(claim.RoleTester)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/task",
		api.ClaimTaskRequest{ClaimToken: relaunched.token, SessionID: relaunched.session, Secret: relaunched.secret}, false); status != http.StatusOK {
		t.Fatalf("%s asking claims/task after the roll forward = %d %s, want 200", relaunched.token, status, body)
	}
	relaunched.take()
	if err := r.startedOnce(relaunched, entry, liveSettle); err != nil {
		t.Fatal(err)
	}
	r.finish(relaunched, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	r.waitSteps("testing's two runs across the previous release's run", func(got stepRecordsRead) error {
		id := func(count int64) string {
			return workflow.StepID(r.key, 1, record.StepPlace{Task: "default", Kind: "step", Place: 3}, count)
		}
		for attempt := range 2 {
			if run := got.find("step", 3, attempt+1); run.ID != id(int64(attempt+1)) || run.Result != "passed" || run.Agent != string(tester) {
				return fmt.Errorf("testing's run %d reads %+v, want the record %s of the tester %s, passed", attempt+1, run, id(int64(attempt+1)), tester)
			}
		}
		if third := got.find("step", 3, 3); third.ID != "" {
			return fmt.Errorf("testing holds a third run %+v", third)
		}
		return nil
	})
	if err := r.startedOnce(relaunched, entry, previousReleaseSweep+liveSettle); err != nil {
		t.Fatal(err)
	}

	t.Run("control", func(t *testing.T) {
		const again = "Test the change again."
		if status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(relaunched.token)+"/deliver",
			api.DeliverRequest{Task: again}, true); status != http.StatusOK && status != http.StatusAccepted {
			t.Fatalf("the operator's second delivery to %s = %d %s, want 200 or 202", relaunched.token, status, body)
		}
		if err := r.startedOnce(relaunched, entry, liveSettle); err == nil || !strings.Contains(err.Error(), again) {
			t.Fatalf("the check after a second delivery to the tester = %v, want an error naming %q", err, again)
		}
	})
}

func previousReleaseLegion(t *testing.T) string {
	t.Helper()
	path := os.Getenv(previousReleaseLegionEnv)
	if path == "" {
		t.Skipf("%s is unset: name the legion of %s, the release a rollback goes back to (the legion of its legion-linux-amd64.tar.gz)",
			previousReleaseLegionEnv, previousReleaseVersion)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("%s must name the binary by its absolute path, not %q", previousReleaseLegionEnv, path)
	}
	out, err := exec.Command(path, "version").CombinedOutput()
	if first, _, _ := strings.Cut(string(out), "\n"); err != nil || first != previousReleaseVersion {
		t.Fatalf("%s %s says %q (%v), want a first line %q", previousReleaseLegionEnv, path, out, err, previousReleaseVersion)
	}
	return path
}

func (r *stepRecordsRig) testerBehindItsEntry(token claim.Token) int64 {
	r.t.Helper()
	entry := roleEntryRun(r.t, r.st.Pool(), r.key, claim.RoleTester).Entry.Entry
	if given, starts, queued := r.givenEntry(token), r.testingStarts(), r.testerStartsQueued(); given >= entry || starts != 2 || queued != 1 {
		r.t.Fatalf("at the rollback the tester was given entry %d of %d, testing holds %d starts and the outbox %d starts of the tester, want it behind its entry with its run open and its one start queued: a rollback that leaves no entry owed proves nothing",
			given, entry, starts, queued)
	}
	return entry
}

func (r *stepRecordsRig) givenEntry(token claim.Token) int64 {
	r.t.Helper()
	var given int64
	if err := r.st.Pool().QueryRow(context.Background(), `select given_entry from claims where token = $1`, string(token)).Scan(&given); err != nil {
		r.t.Fatalf("read the entry the claim %s was given: %v", token, err)
	}
	return given
}

func (r *stepRecordsRig) testingStarts() int {
	r.t.Helper()
	return r.issueCount(`select count(*) from step_starts where issue = $1 and kind = 'step' and place = 3`)
}

func (r *stepRecordsRig) testerStartsQueued() int {
	r.t.Helper()
	return r.issueCount(`select count(*) from outbox where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = 'tester'`)
}

func (r *stepRecordsRig) issueCount(query string) int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(context.Background(), query, r.key).Scan(&n); err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (r *stepRecordsRig) startedOnce(tester *stepClaimant, entry int64, settle time.Duration) error {
	r.t.Helper()
	select {
	case again := <-tester.prompts:
		return fmt.Errorf("%s was prompted again after it took entry %d: %q (%s)", tester.token, entry, again.Message, again.ID)
	case <-time.After(settle):
	}
	if starts, given := r.testingStarts(), r.givenEntry(tester.token); starts != 2 || given != entry {
		return fmt.Errorf("testing of %s holds %d starts and its tester was given entry %d, want 2 starts and entry %d", r.key, starts, given, entry)
	}
	return nil
}

func (r *stepRecordsRig) runPreviousRelease(legion string, tester claim.Token, entry int64) {
	t := r.t
	t.Helper()
	home, stateDir := shortTempDir(t), shortTempDir(t)
	tmuxDir, tmuxPath := hosttool.LinkDir(t, "tmux")
	killTmux := func() {
		cmd := exec.Command(tmuxPath, "-L", "legion-"+strings.ToLower(r.cfg.Project), "kill-server")
		cmd.Env = append(os.Environ(), "TMUX_TMPDIR="+home)
		_ = cmd.Run()
	}
	t.Cleanup(killTmux)
	working, err := workspace.Location(stateDir, ghrepo.MustParse(liveRepo), r.key)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{working.Clone, filepath.Dir(working.Dir)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{{"git", "init"}, {"workspace", "add", "--name", filepath.Base(working.Dir), working.Dir}} {
		jj := exec.Command("jj", args...)
		jj.Dir, jj.Env = working.Clone, append(os.Environ(), "HOME="+home, "JJ_USER=step-records", "JJ_EMAIL=step-records@example.invalid")
		if out, err := jj.CombinedOutput(); err != nil {
			t.Fatalf("jj %q in %s: %v\n%s", args, working.Clone, err, out)
		}
	}
	standin := filepath.Join(t.TempDir(), "omp-standin")
	build := exec.Command("go", "build", "-o", standin, "./internal/runtime/tmux/testdata/omp-standin.go")
	build.Dir = filepath.Join("..", "..")
	if _, err := testgo.Output(build); err != nil {
		t.Fatalf("build the OMP stand-in: %v", err)
	}
	wrapper, standinLog := standinOMP(t, home, previousReleaseContract, standin)
	proxy, ca := loopbackGitHub(t, t.TempDir(), stepRecordsHead, r.previousReleaseGitHub())

	listen, port := heldSocket(t)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	app := func(role string) string {
		release := fmt.Sprintf(`{"installations":{"acme":{"installation_id":77,"token":"ghs_%s_fixture","expires_at":%q}}}`, role, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		return `printf '%s\n' ` + shellQuote(release)
	}
	config := rankWriteFile(t, "legion.yaml", fmt.Sprintf(`project: %s
bind: 127.0.0.1
port: %d
daemon_url: %q
postgres_dsn: %q
state_dir: %q
operator_token_file: %q
dispatch_url: %q
dispatch_token_file: %q
dispatch_token_broker: true
envoy_url: %q
nats_urls: [%q]
admission_cap: %d
worker_wakes_per_minute: 0
controller: operator
projects: {%s: {}}
omp_invocation: %q
github_apps:
  implement: {app_id: "1", token_command: %q}
  review: {app_id: "2", token_command: %q}
`, r.cfg.Project, port, base, r.cfg.PostgresDSN, stateDir, r.cfg.OperatorTokenFile, r.cfg.DispatchURL, r.cfg.DispatchTokenFile,
		r.cfg.EnvoyURL, r.cfg.NatsURLs[0], r.cfg.AdmissionCap, r.cfg.Project, wrapper, app("implement"), app("review")))
	env := sharedScratchBroker().withDaemonIdentity(archivedDaemonEnv(home, stateDir, tmuxDir, legion, wrapper, proxy, ca))

	logs := &syncBuffer{}
	cmd := exec.Command(legion, "start", "--config", config)
	cmd.Dir, cmd.Env, cmd.ExtraFiles, cmd.Stdout, cmd.Stderr = home, env, []*os.File{listen}, logs, logs
	from := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var exit error
	go func() { exit = cmd.Wait(); close(exited) }()
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			stopLegion(t, cmd, exited)
		}
	}
	t.Cleanup(func() {
		stop()
		if t.Failed() {
			t.Logf("%s's log:\n%s", previousReleaseVersion, logs.String())
			if out, err := os.ReadFile(standinLog); err == nil {
				t.Logf("the OMP stand-in's stderr under %s:\n%s", previousReleaseVersion, out)
			}
		}
	})
	serving := func() bool {
		select {
		case <-exited:
			t.Fatalf("%s exited: %v\n%s", previousReleaseVersion, exit, logs.String())
		default:
		}
		resp, err := pollClient.Get(base + "/healthz")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}
	if !testwait.Holds(time.Minute, 100*time.Millisecond, serving) {
		t.Fatalf("%s served no /healthz within a minute:\n%s", previousReleaseVersion, logs.String())
	}
	delivered := func() bool {
		var contract int
		var given int64
		var turned bool
		if err := r.st.Pool().QueryRow(context.Background(), `select plugin_contract, given_entry, coalesce(last_turn_start >= $2, false) from claims where token = $1`,
			string(tester), from).Scan(&contract, &given, &turned); err != nil {
			t.Fatalf("read the claim %s under %s: %v", tester, previousReleaseVersion, err)
		}
		return fmt.Sprint(contract) == previousReleaseContract && given >= entry && turned
	}
	if !testwait.Holds(previousReleaseStretch, time.Second, func() bool { return serving() && delivered() }) {
		t.Fatalf("within %s %s started no turn of the tester's entry %d on a process of its own plugin:\n%s", previousReleaseStretch, previousReleaseVersion, entry, logs.String())
	}
	r.oneSendThroughTheReleasesOwnSweep(base, tester, entry, serving, logs)
	stop()
	killTmux()
	t.Logf("%s ran over the store for %s and started the tester's entry %d on its own process", previousReleaseVersion, time.Since(from).Round(time.Second), entry)
}

func (r *stepRecordsRig) previousReleaseGitHub() func(http.ResponseWriter, *http.Request) bool {
	target, err := url.Parse(r.github.url)
	if err != nil {
		r.t.Fatal(err)
	}
	rig := httputil.NewSingleHostReverseProxy(target)
	return func(w http.ResponseWriter, req *http.Request) bool {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return true
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
		switch {
		case strings.HasPrefix(req.URL.Path, "/apps/"), strings.HasPrefix(req.URL.Path, "/users/"),
			req.URL.Path == "/installation/repositories", req.URL.Path == "/rate_limit",
			req.URL.Path == "/graphql" && bytes.Contains(body, []byte("viewer")):
			return false
		}
		req.Host = target.Host
		rig.ServeHTTP(w, req)
		return true
	}
}

func (r *stepRecordsRig) rollForwardOverThePreviousRelease() {
	r.t.Helper()
	for _, c := range r.claims {
		c.closeConn()
		c.exited.Store(true)
	}
	r.claims = map[claim.Token]*stepClaimant{}
	r.reboot()
}

func (r *stepRecordsRig) workerOverItsSession(role claim.Role) *stepClaimant {
	t := r.t
	t.Helper()
	token := r.token(role)
	r.awaitLaunch(token)
	launch := lastLaunch(t, r.rt, token)
	if launch.ResumeSessionFile == "" {
		return r.worker(role)
	}
	var session string
	if err := r.st.Pool().QueryRow(context.Background(), `select session from claims where token = $1`, string(token)).Scan(&session); err != nil {
		t.Fatalf("read the session the claim %s records: %v", token, err)
	}
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &stepClaimant{r: r, token: token, issue: r.key, tree: launch.Tree, role: role, session: session, model: stepRecordsModel,
		setModel: stepRecordsModel, bootToken: launch.BootToken, sh: dialCountingShim(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{BootToken: launch.BootToken, SessionID: session,
		OmpSessionFile: launch.ResumeSessionFile, AgentID: session, PluginContract: api.DaemonAPIVersion()}, false)
	var registered claim.RegisterResponse
	if status != http.StatusOK || json.Unmarshal(body, &registered) != nil {
		t.Fatalf("register %s over its session %s = %d %s, want 200", token, session, status, body)
	}
	c.secret = registered.Secret
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(launch.Generation)
	r.claims[token] = c
	return c
}

func (r *stepRecordsRig) sentToTheTester(tester claim.Token) (string, int) {
	r.t.Helper()
	var pending string
	if err := r.st.Pool().QueryRow(context.Background(),
		`select coalesce(string_agg(delivery_id, ' ' order by delivery_id), '') from pending_task_deliveries where claim_token = $1`,
		string(tester)).Scan(&pending); err != nil {
		r.t.Fatalf("read the task the claim %s holds: %v", tester, err)
	}
	return pending, r.testerStartsQueued() + r.testingStarts()
}

func (r *stepRecordsRig) oneSendThroughTheReleasesOwnSweep(base string, tester claim.Token, entry int64,
	serving func() bool, logs *syncBuffer,
) {
	t := r.t
	t.Helper()
	held, rows := r.sentToTheTester(tester)
	steady := func() (string, bool) {
		got, count := r.sentToTheTester(tester)
		switch {
		case got != held:
			return fmt.Sprintf("the claim holds the task %s, want the one it took, %s", got, held), false
		case count != rows:
			return fmt.Sprintf("its start rows and queued starts count %d, want the %d it took", count, rows), false
		case r.givenEntry(tester) != entry:
			return fmt.Sprintf("it was given entry %d, want %d", r.givenEntry(tester), entry), false
		}
		return "", true
	}
	window := previousReleaseSweep + liveSettle
	watched := window
	for over := time.Now().Add(window); time.Now().Before(over); time.Sleep(time.Second) {
		if !serving() {
			watched = window - time.Until(over)
			break
		}
		if why, ok := steady(); !ok {
			t.Fatalf("%s sent the tester its entry %d again over its own sweep: %s\n%s", previousReleaseVersion, entry, why, logs.String())
		}
	}
	if watched < window {
		t.Logf("%s stopped serving after %s of the %s window, so it sent the tester nothing more over that much of it",
			previousReleaseVersion, watched.Round(time.Second), window)
	} else {
		t.Logf("%s sent the tester nothing more over %s, its own sweep among it", previousReleaseVersion, window)
	}

	again := api.DeliverRequest{Task: "Test the change again, under the release before."}
	body, err := json.Marshal(again)
	if err != nil {
		t.Fatal(err)
	}
	token, err := os.ReadFile(r.cfg.OperatorTokenFile)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, base+"/legion/v1/operator/claims/"+string(tester)+"/deliver", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := pollClient.Do(req)
	if err != nil {
		t.Fatalf("plant a second delivery under %s: %v", previousReleaseVersion, err)
	}
	planted, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusAccepted {
		t.Fatalf("the second delivery to %s under %s = %d %s, want 200 or 202", tester, previousReleaseVersion, resp.StatusCode, planted)
	}
	caught := func() bool { _, ok := steady(); return !ok }
	if !testwait.Holds(liveSettle, 200*time.Millisecond, caught) {
		t.Fatalf("the count over %s's own window read the planted second delivery as no send at all; it can see none:\n%s",
			previousReleaseVersion, logs.String())
	}
	t.Logf("the planted second delivery under %s was read as a send, so the count above can fail", previousReleaseVersion)
}
