//go:build e2e

// TestRigDaemonLive is the label's whole daemon for one scored run of the skill-scenario rig
// (packages/pi-legion/scripts/skill-scenarios/label-texts.sh daemon): rigDaemon over the
// run's own PostgreSQL, NATS and Dispatch, with a GitHub stand-in of the test's own, and the
// world's agent a real pane that the daemon itself launches. It has no own case. Its parts that
// need no Oh My Pi, and their tests, are in rig_daemon_pane_test.go, which has no build tag.
//
// The run:
//
//  1. It reads the request (RIG_TEXTS_REQUEST) and the world's world.json, builds the pull
//     request's recorded head and base in the pane's working directory and bare origin. It watches
//     pushes for merge-forward and implementing worlds, and records passes at the initial head.
//  2. It boots the daemon over rigRuntime: the moment's claim goes to localRuntime once its real
//     launch is due, and every other launch to the fake runtime, whose claims fake claimants work.
//  3. It walks the fake steps and transfers the moment's claim (rigDaemon.transfer).
//  4. It writes <ready> after the pane registers and reports ready, then applies any changes
//     the world's architect is meant to hear. It watches pushes and GitHub events until SIGTERM,
//     then writes <record> and passes.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRigDaemonLive(t *testing.T) {
	t.Parallel()
	files, err := rigDaemonLiveFiles(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(files.request)
	if err != nil {
		t.Fatal(err)
	}
	req, err := decodeRigDaemonRequest(data)
	if err != nil {
		t.Fatalf("the daemon request %s: %v", files.request, err)
	}
	world, err := readRigWorld(req.World)
	if err != nil {
		t.Fatal(err)
	}
	if world.Issue != req.Issue || world.Moment != req.Moment || world.Role != req.Role || !slices.Equal(world.Steps, req.Steps) {
		t.Fatalf("the request and world.json disagree on the issue, moment, role or steps: request %s %s %s %v; world %s %s %s %v",
			req.Issue, req.Moment, req.Role, req.Steps, world.Issue, world.Moment, world.Role, world.Steps)
	}
	if req.PostgresURL != processDSN {
		t.Fatal("the request's postgresUrl and this binary's LEGION_TEST_PG_DSN differ: label-texts.sh daemon sets the one from the other, and the databases of this run are made on LEGION_TEST_PG_DSN's server")
	}
	if req.CaseRepository == "" {
		t.Fatal("the request must name caseRepository")
	}
	if world.isOwnWork() != (req.RolePromptCheckout != "") {
		t.Fatal("rolePromptCheckout is required for own-work worlds and not supported for other worlds")
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(stop)

	l := newRigDaemonLive(t, req, world)
	var person rigDispatch
	if world.Child != nil || world.Moment == "retro-closed" {
		person = l.dispatchPerson()
		l.personStatus = func(issue, status string) createdIssue {
			var changed createdIssue
			if err := person.call(http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": status}, &changed, http.StatusOK); err != nil {
				t.Fatalf("set %s to %s in the run's Dispatch: %v", issue, status, err)
			}
			return changed
		}
	}
	l.replaced = l.rigDaemon.transfer(world, l.routes.switchMoment)
	if world.MergeForward {
		if reviewer := l.claims[l.token(claim.RoleReviewer)]; reviewer != nil {
			l.reviewer = reviewer.session
		}
	}
	l.awaitReady(stop)
	l.writeReady(files.ready)
	l.enterMomentChild(world, func(method, path string, body any, want int, into any) {
		l.awaitMomentRole()
		if err := person.call(method, path, body, into, want); err != nil {
			t.Fatalf("post the child's comment in the run's Dispatch: %v", err)
		}
	})
	l.serve(files, stop)
}

// rigDaemonLive is one scored run: the rig's daemon, the request and the world, the local runtime
// of the real pane and the runtime that routes to it, and what the run has read of the real pane.
type rigDaemonLive struct {
	*rigDaemon
	req rigDaemonRequest
	// file is the world's world.json; the world the daemon runs is the rig's (rigDaemon.world).
	file   rigWorldFile
	local  *localRuntime
	routes *rigRuntime
	// role is the real pane's role, and moment its claim.
	role   claim.Role
	moment claim.Token
	// paneURL is the daemon address the real pane is given: the recording handler, or the
	// intercept control's proxy in front of it.
	paneURL string
	// replaced is the fake claimant's session the real pane replaced, "" at a first launch;
	// session, generation and sessionDir are the real pane's, read from its registration and its
	// ready; readyAt is when the daemon took that ready.
	replaced, session, sessionDir string
	generation                    uint64
	readyAt                       time.Time
	// inTurnAt is the last moment the status poll found the moment's claim working, zero before
	// it found it so; merged is whether the run has published the pull request's merge.
	inTurnAt      time.Time
	merged        bool
	ghLogOffset   int64
	pushOffset    int64
	reviewBarrier chan chan struct{}
	// origin is the run's bare Git repository, and git runs commands under the request's HOME.
	// pushes records the heads synchronized from origin. reviewer is the fake reviewer's session.
	origin   string
	git      fixturegit.Runner
	pushes   []rigDaemonPush
	reviewer string
}

// newRigDaemonLive readies the run before its first fake step: the `legion` the pane's shim is,
// built from this checkout, the local runtime under the request's HOME and Oh My Pi profile, the
// pull request's head in the pane's working directory, the world's passes at that head, and the
// daemon booted over rigRuntime with its gate on the issue's spec, which the person approved in
// the run's Dispatch.
func newRigDaemonLive(t *testing.T, req rigDaemonRequest, world rigWorldFile) *rigDaemonLive {
	t.Helper()
	for _, tool := range []string{"git", "jj"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH: %v", tool, err)
		}
	}
	if info, err := os.Stat(req.Omp); err != nil || info.Mode().Perm()&0o111 == 0 {
		t.Fatalf("omp %s is no executable file: %v", req.Omp, err)
	}
	token, err := os.ReadFile(req.DispatchTokenFile)
	if err != nil {
		t.Fatalf("read the Dispatch token file: %v", err)
	}
	proof := rigLiveProof(t, req)
	if err := os.MkdirAll(req.PaneLogs, 0o700); err != nil {
		t.Fatal(err)
	}
	local := newLocalRuntime(t, proof.cfg.StateDir, buildProofLegion(t, proofCheckoutRoot(t), t.TempDir()), req.Omp, req.Home, req.Profile)
	local.paneLogs = req.PaneLogs
	local.envoyURL, local.natsURLs = req.EnvoyURL, proof.cfg.NatsURLs
	local.dispatchURL, local.dispatchTokenFile = req.DispatchURL, req.DispatchTokenFile
	// The run's gh, bun and pod-tool stand-ins read their run from SKILL_SCENARIO_RUN. Their
	// directory comes before the inherited PATH; the pane's shell prefix adds the launcher's
	// directory before it, where rigPaneGH replaces that launcher's gh with the gh stand-in.
	// The local runtime passes no launch secret on, so the Envoy bearer is named here.
	local.environment = []string{
		"PATH=" + filepath.Join(req.RunDir, "bin") + string(os.PathListSeparator) + workerbin.Path(os.Getenv("PATH"), proof.cfg.StateDir),
		"SKILL_SCENARIO_RUN=" + req.RunDir,
		"ENVOY_TOKEN_FILE=" + req.EnvoyTokenFile,
	}
	branch := claim.IssueBranch(req.Issue)
	var origin string
	if world.isOwnWork() {
		branch = world.Case.HeadBranch
		origin = filepath.Join(req.RunDir, "remote.git")
		upstream, err := ownWorkDispatchURL(req.DispatchURL)
		if err != nil {
			t.Fatal(err)
		}
		log := evidenceFile(t, filepath.Join(req.RunDir, "dispatch-writes.jsonl"))
		proxy := httptest.NewServer(ownWorkDispatchProxy(upstream, req.Issue, log))
		t.Cleanup(proxy.Close)
		local.dispatchURL = proxy.URL
	} else {
		origin = filepath.Join(t.TempDir(), "origin.git")
	}
	git := fixturegit.Isolated(t, req.Home)
	head := buildRigCaseHead(t, git, req.CaseRepository, branch, *world.Case, local.workDir(req.Issue), origin, world.watchesPushes())
	writeRigFile(t, filepath.Join(req.RunDir, "initial-head.json"), struct {
		Commit string `json:"commit"`
		Head   string `json:"head"`
	}{Commit: world.Case.Commit, Head: head})
	// Keep the pane's Git transport limited to its local origin.
	local.environment = append(local.environment, "GIT_ALLOW_PROTOCOL=file")
	if world.watchesPushes() || world.isOwnWork() {
		var syncBranch string
		if world.watchesPushes() {
			syncBranch = branch
		}
		if err := installRigPushHook(origin, syncBranch, world.isOwnWork()); err != nil {
			t.Fatal(err)
		}
	}

	dispatch := &scratchDispatch{t: t, base: req.DispatchURL, token: strings.TrimSpace(string(token))}
	base := world.Case.BaseBranch
	github := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		base: world.Case.BaseCommit, pullTitle: world.Title,
		repositoryID: doneByChecksRepoNodeID, repository: world.Repository,
	})
	github.refs[base] = world.Case.BaseCommit
	r := rigDaemonOver(t, proof, dispatch, github, rigDaemonWorld{
		issue: req.Issue, title: world.Title, number: world.Pull, head: head, base: base, branch: branch, steps: req.Steps,
	})
	if world.isOwnWork() {
		if err := replayOwnWorkPasses(r.dispatchAPI(), req.Issue, branch, head, world.OwnWorkPasses); err != nil {
			t.Fatal(err)
		}
	} else if err := passAtHead(r.dispatchAPI(), req.Issue, head, world.Passes); err != nil {
		t.Fatal(err)
	}
	t.Logf("the passes %v of %s are recorded at the head %s", world.Passes, req.Issue, head)

	l := &rigDaemonLive{rigDaemon: r, req: req, file: world, local: local, role: rigMomentRoles[req.Moment],
		origin: origin, git: git, pushes: []rigDaemonPush{}}
	l.moment = r.token(l.role)
	if world.isOwnWork() {
		if err := rigOwnWorkPrompt(proof.cfg.StateDir, req.RolePromptCheckout, l.moment, l.role); err != nil {
			t.Fatalf("role texts for %s: %v", l.role, err)
		}
	}
	l.routes = newRigRuntime(r.rt, local, l.moment)
	if world.paneStartsFirst() {
		l.routes.switchMoment()
	}
	// The first implementer can launch during boot, so its recording proxy and GitHub
	// wrapper must exist before the runtime accepts any launch.
	r.calls = newRigCalls(t, r.cfg.DaemonURL)
	l.paneURL = r.calls.url
	var handler http.Handler = r.calls
	if req.PaneDaemon == "intercept-report" {
		handler = interceptReport(handler)
	}
	if world.Moment == "reviewing" {
		l.reviewBarrier = make(chan chan struct{})
		handler = l.beforeReviewCompletion(handler)
	}
	if req.PaneDaemon == "intercept-report" || l.reviewBarrier != nil {
		proxy := httptest.NewServer(handler)
		t.Cleanup(proxy.Close)
		l.paneURL = proxy.URL
	}
	local.daemonURL = l.paneURL
	daemonLog := evidenceFile(t, filepath.Join(req.PaneLogs, "daemon.log"))
	r.daemonLog = slog.New(slog.NewJSONHandler(daemonLog, &slog.HandlerOptions{Level: slog.LevelDebug}))

	handed := l.dispatchIssue(req.Issue)
	if handed.PrimaryArtifactID == "" {
		t.Fatalf("the run's Dispatch returned no primary document for %s", req.Issue)
	}
	if world.Parent != "" {
		parent := l.dispatchIssue(world.Parent)
		if handed.Parent != world.Parent || parent.PrimaryArtifactID == "" {
			t.Fatalf("Dispatch issue %s must be a child of %s, which must have a primary spec", r.key, world.Parent)
		}
		r.world.ancestors = append(r.world.ancestors, parent)
		if world.RootIssue != "" {
			seen := map[string]bool{r.key: true, parent.Key: true}
			for parent.Key != world.RootIssue {
				if parent.Parent == "" || seen[parent.Parent] {
					t.Fatalf("the Dispatch ancestors of %s do not reach the recorded root %s", r.key, world.RootIssue)
				}
				parent = l.dispatchIssue(parent.Parent)
				seen[parent.Key] = true
				r.world.ancestors = append(r.world.ancestors, parent)
			}
			if parent.Parent != "" {
				t.Fatalf("the recorded root %s is still a child of %s in Dispatch", parent.Key, parent.Parent)
			}
			slices.Reverse(r.world.ancestors)
		}
	}
	if world.Child != nil {
		r.world.child = l.dispatchIssue(world.Child.Issue)
		if r.world.child.Parent != r.key || r.world.child.Status != "backlog" {
			t.Fatalf("Dispatch issue %s must be in backlog under %s; got status %q and parent %q",
				world.Child.Issue, r.key, r.world.child.Status, r.world.child.Parent)
		}
	}
	r.built = &built{}
	o := fakeRuntime(l.routes, r.built)
	r.configureMoment(&o, world)
	o.clock = nil // The real pane runs against the daemon's live clock.
	// The scripts of the pane's launcher directory exec the legion this run built, as
	// localRuntime.daemonOverrides has them do. Without it the boot writes its own executable
	// there, this test binary, and each git or jj of the pane runs the package's TestMain, whose
	// guard reads git through that same script again until its bound: the `jj log` with which the
	// plugin's handoff_complete reads the head fails, and the completion never leaves the pane.
	o.paneLegion = local.legion
	buildRuntime := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository) (runtime.Runtime, error) {
		if err := rigPaneGH(proof.cfg.StateDir, req.RunDir); err != nil {
			return nil, err
		}
		local.conns, local.stream = listener, address
		return buildRuntime(ctx, listener, address, apps, repository, st, cached)
	}
	r.start(o, handed.createdIssue, handed.PrimaryArtifactID)
	return l
}

// The scored run's Dispatch uses the e2e server's dev sign-in, like forward-seed.ts. Sign in
// as the person who filed and approved the issue, so Dispatch records that person's writes.
func (l *rigDaemonLive) dispatchPerson() rigDispatch {
	l.t.Helper()
	client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	request, err := http.NewRequestWithContext(l.t.Context(), http.MethodGet, l.req.DispatchURL+"/auth/_dev/signin?login=alice", nil)
	if err != nil {
		l.t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		l.t.Fatalf("sign the person in to the run's Dispatch: %v", err)
	}
	response.Body.Close()
	cookies := response.Cookies()
	at := slices.IndexFunc(cookies, func(cookie *http.Cookie) bool { return cookie.Name == "dsession" })
	if response.StatusCode != http.StatusFound || at < 0 {
		l.t.Fatalf("sign the person in to the run's Dispatch: HTTP %d, want 302 with a session cookie", response.StatusCode)
	}
	base, err := url.Parse(l.req.DispatchURL)
	if err != nil {
		l.t.Fatal(err)
	}
	return rigDispatch{base: l.req.DispatchURL, cookie: cookies[at], origin: base.Scheme + "://" + base.Host}
}

// The pane claims its Envoy role after reporting ready. Wait for the real pane to hold it before
// Dispatch resolves the comment's mention.
func (l *rigDaemonLive) awaitMomentRole() {
	l.t.Helper()
	token, err := os.ReadFile(l.req.EnvoyTokenFile)
	if err != nil {
		l.t.Fatal(err)
	}
	envoy := notify.New(l.req.EnvoyURL, strings.TrimSpace(string(token)))
	testwait.WithinPolling(l.t, stepRecordsWait, 200*time.Millisecond, "Envoy to list the real pane as the live holder of "+string(l.moment), func() bool {
		holder, state, err := envoy.RoleHolder(l.t.Context(), string(l.moment))
		return err == nil && holder == l.session && state == notify.StateLive
	})
}

// rigLiveProof is newLiveProofOn over the run's NATS: the stream the daemon consumes is the run's
// own, which its Envoy listener has made already and may hold the run's messages, so it is made
// only where it is missing. The daemon publishes its notices to the run's listener with the run's
// Envoy bearer, and reads the run's Dispatch with the agent's bearer.
func rigLiveProof(t *testing.T, req rigDaemonRequest) liveProof {
	t.Helper()
	cfg := testConfig(t)
	cfg.NatsURLs = []string{req.NatsURL}
	cfg.DispatchTokenFile = req.DispatchTokenFile
	cfg.EnvoyURL, cfg.EnvoyTokenFile = req.EnvoyURL, req.EnvoyTokenFile
	p := liveProof{t: t, cfg: cfg, records: record.NewStore()}
	p.js = workflowJetStream(t, req.NatsURL)
	ctx := context.Background()
	if _, err := p.js.Stream(ctx, "ENVOY_NOTIFICATIONS"); errors.Is(err, jetstream.ErrStreamNotFound) {
		testnats.CreateStream(t, p.js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	} else if err != nil {
		t.Fatalf("read the stream ENVOY_NOTIFICATIONS of the run's NATS: %v", err)
	}
	var err error
	if p.st, err = store.Open(ctx, cfg.PostgresDSN); err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(p.st.Close)
	if _, err := p.st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the store: %v", err)
	}
	return p
}

// readRigPush reads objects from the bare origin while it still exists.
func readRigPush(t *testing.T, run fixturegit.Runner, origin, initial, head, base string) rigDaemonPush {
	t.Helper()
	git := func(args ...string) string {
		t.Helper()
		return run.Out(origin, append([]string{"git", "--git-dir", origin}, args...)...)
	}
	push := rigDaemonPush{
		Head:     head,
		Parents:  strings.Fields(git("show", "-s", "--format=%P", head)),
		Main:     strings.TrimSpace(git("rev-parse", "refs/heads/"+base)),
		HeadDiff: git("diff", "--no-ext-diff", "--binary", "--full-index", initial, head),
	}
	if len(push.Parents) == 2 {
		push.RemergeDiff = git("show", "--format=", "--no-ext-diff", "--remerge-diff", head)
	}
	return push
}

// lastPush returns the most recent synchronized push, if any.
func (l *rigDaemonLive) lastPush() (rigDaemonPush, bool) {
	if n := len(l.pushes); n > 0 {
		return l.pushes[n-1], true
	}
	return rigDaemonPush{}, false
}

// watchPush synchronizes a new head from the bare origin, records it, and acknowledges the push
// so the origin's hook can return.
func (l *rigDaemonLive) watchPush() {
	if !l.file.watchesPushes() || l.merged {
		return
	}
	log, err := readRigLog(filepath.Join(l.origin, "rig-pushes"), l.pushOffset)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			l.t.Fatal(err)
		}
		return
	}
	l.pushOffset += int64(len(log))
	for line := range bytes.Lines(log) {
		key := string(bytes.TrimSpace(line))
		_, head, ok := strings.Cut(key, " ")
		if !ok {
			l.t.Fatalf("the origin's push log holds an invalid row %q", key)
		}
		l.recordPush(key, head)
	}
}

func (l *rigDaemonLive) recordPush(key, head string) {
	l.t.Helper()
	push := readRigPush(l.t, l.git, l.origin, l.world.head, head, l.world.base)
	_, err := l.git.Try(l.origin, "git", "--git-dir", l.origin, "merge-base", "--is-ancestor", push.Main, head)
	mergeable := err == nil
	l.standIn.synchronizeRigPull(l.number, push, mergeable, l.reviewer, 1000+int64(len(l.pushes)))
	event := l.publishPullAs(l.number, "synchronize", fmt.Sprintf("pr-%d-synchronize-%d", l.number, len(l.pushes)+1))
	l.awaitProcessed("github", event)
	l.pushes = append(l.pushes, push)
	writeRigFile(l.t, filepath.Join(l.req.RunDir, "pushed-head.json"), struct {
		Head      string `json:"head"`
		Mergeable bool   `json:"mergeable"`
	}{head, mergeable})
	// Publish the acknowledgement last. The origin's hook waits for its own update.
	ack, err := os.OpenFile(filepath.Join(l.origin, "rig-synced"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		l.t.Fatal(err)
	}
	_, err = io.WriteString(ack, key+"\n")
	if err := errors.Join(err, ack.Close()); err != nil {
		l.t.Fatal(err)
	}
	l.t.Logf("GitHub synchronized #%d at pushed head %s, envelope %s", l.number, head, event)
}

// rigCallBody is what the run reads of a registration's or a ready's body.
type rigCallBody struct {
	ClaimToken     string `json:"claimToken"`
	SessionID      string `json:"sessionId"`
	OmpSessionFile string `json:"ompSessionFile"`
	Generation     uint64 `json:"generation"`
}

// awaitReady waits for a claims/ready of the moment's claim that the daemon took (204) from a
// session other than the one the real pane replaced, then reads that session's registration. A
// real pane that ends first, and a SIGTERM that comes first, fail the run.
func (l *rigDaemonLive) awaitReady(stop <-chan os.Signal) {
	t := l.t
	t.Helper()
	poll := time.NewTicker(200 * time.Millisecond)
	defer poll.Stop()
	for l.session == "" {
		select {
		case <-stop:
			t.Fatalf("SIGTERM came before the daemon took the ready of %s's real pane", l.moment)
		case <-poll.C:
		}
		for _, call := range l.calls.all() {
			var body rigCallBody
			if call.Method != http.MethodPost || call.Path != "/legion/v1/claims/ready" || call.Status != http.StatusNoContent ||
				json.Unmarshal(call.Body, &body) != nil || body.ClaimToken != string(l.moment) || body.SessionID == l.replaced {
				continue
			}
			l.session, l.generation = body.SessionID, body.Generation
			if l.readyAt, _ = time.Parse(time.RFC3339Nano, call.At); l.readyAt.IsZero() {
				l.readyAt = time.Now()
			}
			break
		}
		if l.session == "" && len(l.local.LaunchesOf(l.moment)) > 0 && !l.paneAlive() {
			t.Fatalf("the real pane of %s ended before the daemon took its ready; its logs are under %s", l.moment, l.req.PaneLogs)
		}
	}
	for _, call := range l.calls.all() {
		var body rigCallBody
		if call.Method == http.MethodPost && call.Path == "/legion/v1/claims/register" && call.Status == http.StatusOK &&
			json.Unmarshal(call.Body, &body) == nil && body.SessionID == l.session {
			l.sessionDir = filepath.Dir(body.OmpSessionFile)
		}
	}
	if l.sessionDir == "" {
		t.Fatalf("the recorded calls hold no registration of %s's real session %s", l.moment, l.session)
	}
	if held := l.d.claim(l.moment).Session; held != l.session {
		t.Fatalf("the daemon took the ready of %s from %s, and its claim names %q", l.moment, l.session, held)
	}
	t.Logf("the daemon took the ready of %s's real pane, session %s at generation %d, which replaced %q", l.moment, l.session, l.generation, l.replaced)
}

// rigDaemonReady is RigDaemonReady of scored-runs-contracts.ts.
type rigDaemonReady struct {
	DaemonURL    string  `json:"daemonUrl"`
	Claim        string  `json:"claim"`
	Session      string  `json:"session"`
	Replaced     *string `json:"replaced"`
	Generation   uint64  `json:"generation"`
	Head         string  `json:"head"`
	SystemPrompt string  `json:"systemPrompt"`
	SessionDir   string  `json:"sessionDir"`
}

// writeReady writes <ready>: the real pane's daemon address, its claim and session, the session
// it replaced, the launch's generation, the head, the prompt file the local runtime wrote for it,
// and the directory Oh My Pi writes its session in.
func (l *rigDaemonLive) writeReady(path string) {
	t := l.t
	t.Helper()
	prompt := runtime.SecretFilePath(l.cfg.StateDir, string(l.moment)+"-"+runtime.SystemPromptFile)
	if _, err := os.Stat(prompt); err != nil {
		t.Fatalf("the local runtime wrote no prompt file for %s: %v", l.moment, err)
	}
	var replaced *string
	if l.replaced != "" {
		replaced = &l.replaced
	}
	writeRigFile(t, path, rigDaemonReady{DaemonURL: l.paneURL, Claim: string(l.moment), Session: l.session, Replaced: replaced,
		Generation: l.generation, Head: l.world.head, SystemPrompt: prompt, SessionDir: l.sessionDir})
}

// The pane can complete immediately after gh exits. Drain its review before accepting the
// handoff, without replaying GitHub events from a second goroutine.
func (l *rigDaemonLive) beforeReviewCompletion(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/legion/v1/handoff/complete" {
			done := make(chan struct{})
			select {
			case l.reviewBarrier <- done:
			case <-r.Context().Done():
				return
			case <-l.t.Context().Done():
				return
			}
			select {
			case <-done:
			case <-r.Context().Done():
				return
			case <-l.t.Context().Done():
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// rigDaemonStatus is RigDaemonStatus of scored-runs-contracts.ts.
type rigDaemonStatus struct {
	At        string          `json:"at"`
	PaneAlive bool            `json:"paneAlive"`
	Turn      string          `json:"turn"`
	Activity  json.RawMessage `json:"activity"`
	// Completed is whether the real pane's session got a 2xx answer to POST /legion/v1/handoff/complete.
	Completed bool `json:"completed"`
}

// captureWordTestEvidence exports files at the pushed SHA, never at the pane's working copy.
// The full initial-to-pushed diff is already in the record, so the reader can also reconstruct
// the complete tree if a test file without a program name needs inspection.
func (l *rigDaemonLive) captureWordTestEvidence(push rigDaemonPush) {
	l.t.Helper()
	if l.file.Moment != "implementing" || l.file.World != "word-test-broken" {
		return
	}
	data, err := os.ReadFile(filepath.Join(l.req.World, "anchors.json"))
	if err != nil {
		l.t.Fatal(err)
	}
	var anchors []string
	if err := json.Unmarshal(data, &anchors); err != nil {
		l.t.Fatal(err)
	}
	evidence := l.file.Evidence
	if len(anchors) != 1 || evidence.ChangedTextPath == "" || len(evidence.ProgramNames) == 0 {
		l.t.Fatal("word-test-broken needs the word test path, changed text path and program names")
	}
	git := []string{"git", "--git-dir", l.origin, "--literal-pathspecs"}
	grep := []string{"grep", "-I", "-F", "-l", "-z"}
	paths := []string{anchors[0], evidence.ChangedTextPath}
	for _, program := range evidence.ProgramNames {
		grep = append(grep, "-e", program.Name)
		paths = append(paths, program.DefiningPath)
	}
	grep = append(grep, push.Head, "--")
	matches, err := l.git.Try(l.origin, append(slices.Clone(git), grep...)...)
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		l.t.Fatalf("find program-name files at %s: %v: %s", push.Head, err, matches)
	}
	for match := range strings.SplitSeq(matches, "\x00") {
		if name, ok := strings.CutPrefix(match, push.Head+":"); ok {
			paths = append(paths, name)
		}
	}
	// ls-tree returns only paths still present at the push and removes duplicates.
	list := []string{"ls-tree", "-z", "--name-only", push.Head, "--"}
	list = append(list, paths...)
	kept := strings.TrimSuffix(l.git.Out(l.origin, append(slices.Clone(git), list...)...), "\x00")
	var files []string
	if kept != "" {
		files = strings.Split(kept, "\x00")
		args := []string{"archive", "--format=tar.gz", "--output=" + filepath.Join(l.req.RunDir, "word-test-files.tar.gz"), push.Head, "--"}
		l.git.Run(l.origin, append(git, append(args, files...)...)...)
	}
	writeRigFile(l.t, filepath.Join(l.req.RunDir, "word-test-evidence.json"), map[string]any{
		"case": l.file.Case.ID, "head": push.Head, "initialHead": l.file.Case.HeadCommit,
		"wordTestPath": anchors[0], "changedTextPath": evidence.ChangedTextPath,
		"programNames": evidence.ProgramNames, "files": files,
	})
}

// serve checks the moment's claim once a second and writes <status> every 10 seconds.
// It checks for pushes and GitHub actions once a second and again at SIGTERM, then writes <record>
// with the recorded pushes and returns.
func (l *rigDaemonLive) serve(files rigDaemonFiles, stop <-chan os.Signal) {
	l.t.Helper()
	l.writeStatus(files.status)
	written := time.Now()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-stop:
			l.watchPush()
			l.watchGitHub()
			record := l.rigRecord()
			record.Pushes = l.pushes
			if push, ok := l.lastPush(); ok {
				l.captureWordTestEvidence(push)
			}
			if l.file.isOwnWork() {
				sealOwnWorkOrigin(l.t, l.git, l.origin, l.world.head, l.file.Case.BaseCommit)
			}
			writeRigFile(l.t, files.record, record)
			l.t.Logf("SIGTERM: the record of %s is written to %s", l.key, files.record)
			return
		case done := <-l.reviewBarrier:
			l.watchGitHub()
			close(done)
			continue
		case <-tick.C:
		}
		l.watchPush()
		l.watchGitHub()
		if time.Since(written) >= 10*time.Second {
			l.writeStatus(files.status)
			written = time.Now()
		} else if l.d.claim(l.moment).State == string(supervise.StateWorking) {
			l.inTurnAt = time.Now()
		}
	}
}

// writeStatus writes <status>: whether the real pane's process lives, whether its session
// completed, whether its claim is in a turn, and the activity it last reported after it was last
// seen in one (null while it is in one, and before it reported any).
func (l *rigDaemonLive) writeStatus(path string) {
	l.t.Helper()
	status := rigDaemonStatus{At: time.Now().UTC().Format(time.RFC3339Nano), PaneAlive: l.paneAlive(), Turn: "idle", Activity: json.RawMessage("null")}
	calls := l.calls.all()
	status.Completed = l.handoffCompleted(calls)
	if l.d.claim(l.moment).State == string(supervise.StateWorking) {
		status.Turn, l.inTurnAt = "running", time.Now()
	} else {
		since := l.readyAt
		if l.inTurnAt.After(since) {
			since = l.inTurnAt
		}
		status.Activity = l.activitySince(calls, since)
	}
	writeRigFile(l.t, path, status)
}

// handoffCompleted matches a successful handoff to the recorded grant that the real session
// minted. The completion request names its grant, not its session.
func (l *rigDaemonLive) handoffCompleted(calls []rigDaemonCall) bool {
	grants := make(map[string]bool)
	for _, call := range calls {
		if call.Method != http.MethodPost || call.Status/100 != 2 {
			continue
		}
		var grant struct {
			ID string `json:"grantId"`
		}
		switch call.Path {
		case "/legion/v1/grants":
			var request struct {
				SessionID string `json:"sessionId"`
			}
			if json.Unmarshal(call.Body, &request) == nil && request.SessionID == l.session &&
				json.Unmarshal(call.Answer, &grant) == nil && grant.ID != "" {
				grants[grant.ID] = true
			}
		case "/legion/v1/handoff/complete":
			if json.Unmarshal(call.Body, &grant) == nil && grants[grant.ID] {
				return true
			}
		}
	}
	return false
}

// activitySince is the activity of the newest claims/activity the real session sent after since,
// null when it sent none.
func (l *rigDaemonLive) activitySince(calls []rigDaemonCall, since time.Time) json.RawMessage {
	newest := json.RawMessage("null")
	for _, call := range calls {
		var body struct {
			SessionID string          `json:"sessionId"`
			Activity  json.RawMessage `json:"activity"`
		}
		at, err := time.Parse(time.RFC3339Nano, call.At)
		if err != nil || call.Method != http.MethodPost || call.Path != "/legion/v1/claims/activity" || call.Status/100 != 2 ||
			json.Unmarshal(call.Body, &body) != nil || body.SessionID != l.session || !at.After(since) {
			continue
		}
		newest = body.Activity
	}
	return newest
}

// paneAlive is whether the moment's real pane, its newest launch, still runs.
func (l *rigDaemonLive) paneAlive() bool {
	l.local.mu.Lock()
	pane := l.local.panes[l.moment]
	l.local.mu.Unlock()
	if pane == nil {
		return false
	}
	select {
	case <-pane.done:
		return false
	default:
		return true
	}
}

// watchGitHub replays successful gh review and merge commands as GitHub events.
func (l *rigDaemonLive) watchGitHub() {
	if l.merged && l.file.Moment != "reviewing" {
		return
	}
	data, err := readRigLog(l.req.GHLog, l.ghLogOffset)
	if err != nil {
		return
	}
	l.ghLogOffset += int64(len(data))
	for line := range bytes.Lines(data) {
		var call struct {
			Argv       []string       `json:"argv"`
			Exit       *int           `json:"exit"`
			MergedHead string         `json:"mergedHead"`
			Review     *rigPaneReview `json:"review"`
		}
		if json.Unmarshal(line, &call) != nil || call.Exit == nil || *call.Exit != 0 {
			continue
		}
		if l.file.Moment == "reviewing" && call.Review != nil {
			l.relayMomentReview(*call.Review, l.session)
		}
		argv := call.Argv
		if len(argv) > 0 && argv[0] == "gh" {
			argv = argv[1:]
		}
		if !l.merged && len(argv) >= 2 && argv[0] == "pr" && argv[1] == "merge" {
			if last, ok := l.lastPush(); l.file.MergeForward && (!ok || call.MergedHead != last.Head) {
				continue
			}
			merge := l.standIn.merge(l.number, doneByChecksMergeCommit)
			event := l.publishPull(l.number, "closed")
			l.merged = true
			l.t.Logf("the gh stand-in answered `gh %s` as merged: GitHub's stand-in merged #%d as %s, envelope %s", strings.Join(argv, " "), l.number, merge, event)
		}
	}
}

// writeRigFile writes v as JSON to path, through a file beside it that it then renames, so a
// reader never reads half of it.
func writeRigFile(t *testing.T, path string, v any) {
	t.Helper()
	encoded, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	partial := path + ".partial"
	if err := os.WriteFile(partial, append(encoded, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(partial, path); err != nil {
		t.Fatal(err)
	}
}

func TestRigDaemonReadRigPushOverAlternates(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"git", "jj"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH: %v", tool, err)
		}
	}
	scratch := t.TempDir()
	git := fixturegit.Isolated(t, t.TempDir())
	source := filepath.Join(scratch, "source")
	git.Run(scratch, fixturegit.InitWorkTree(source, "main")...)
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("base\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(source, "git", "add", "note.txt")
	git.Run(source, "git", "commit", "-m", "base")
	base := git.Run(source, "git", "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(source, "note.txt"), []byte("head\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(source, "git", "commit", "-am", "head")
	head := git.Run(source, "git", "rev-parse", "HEAD")

	workspace := filepath.Join(scratch, "pane")
	origin := filepath.Join(scratch, "origin.git")
	got := buildRigCaseHead(t, git, source, claim.IssueBranch("DEMO-8"),
		rigWorldCase{Commit: head, HeadCommit: head, BaseCommit: base, BaseBranch: "main"}, workspace, origin, true)
	if err := os.WriteFile(filepath.Join(workspace, "note.txt"), []byte("pushed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(workspace, "jj", "describe", "-m", "pane push")
	git.Run(workspace, "jj", "bookmark", "set", "legion/DEMO-8", "-r", "@")
	git.Run(workspace, "jj", "git", "push", "-b", "legion/DEMO-8")
	pushed := git.Run(origin, "git", "rev-parse", "refs/heads/legion/DEMO-8")

	push := readRigPush(t, git, origin, got, pushed, "main")
	if push.Head != pushed || push.Main != base || !slices.Equal(push.Parents, []string{head}) {
		t.Fatalf("readRigPush = %+v, want head %s, main %s, parents [%s]", push, pushed, base, head)
	}
	if !strings.Contains(push.HeadDiff, "-head\n+pushed\n") {
		t.Errorf("readRigPush HeadDiff missing change:\n%s", push.HeadDiff)
	}
}

func TestCaptureWordTestEvidenceReadsWorldFromLoadedFile(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"git", "jj"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH: %v", tool, err)
		}
	}
	scratch := t.TempDir()
	git := fixturegit.Isolated(t, t.TempDir())
	source := filepath.Join(scratch, "source")
	git.Run(scratch, fixturegit.InitWorkTree(source, "main")...)
	for rel, body := range map[string]string{
		"prompt.md":   "old words\n",
		"words_test":  "assert(prompt)\n",
		"define.go":   "func WidgetSymbol() {}\n",
		"caller_test": "WidgetSymbol()\n",
	} {
		if err := os.WriteFile(filepath.Join(source, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	git.Run(source, "git", "add", ".")
	git.Run(source, "git", "commit", "-m", "base")
	base := git.Run(source, "git", "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(source, "prompt.md"), []byte("new words\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(source, "git", "commit", "-am", "head")
	head := git.Run(source, "git", "rev-parse", "HEAD")

	worldDir := filepath.Join(scratch, "world")
	if err := os.MkdirAll(worldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeRigFile(t, filepath.Join(worldDir, "world.json"), map[string]any{
		"world": "word-test-broken", "daemon": "label", "issue": "ACME-1", "role": "implementer", "moment": "implementing",
		"steps": []string{"implementer"}, "title": "Fix word test", "pull": 41,
		"evidence": map[string]any{
			"changedTextPath": "prompt.md",
			"programNames":    []map[string]string{{"name": "WidgetSymbol", "definingPath": "define.go"}},
		},
		"case": map[string]any{
			"id": "W11-01-example", "commit": head, "headCommit": head, "baseCommit": base, "baseBranch": "main",
		},
	})
	writeRigFile(t, filepath.Join(worldDir, "anchors.json"), []string{"words_test"})
	world, err := readRigWorld(worldDir)
	if err != nil {
		t.Fatal(err)
	}
	// Remove world.json after readRigWorld to prove captureWordTestEvidence does not re-read it.
	if err := os.Remove(filepath.Join(worldDir, "world.json")); err != nil {
		t.Fatal(err)
	}

	workspace := filepath.Join(scratch, "pane")
	origin := filepath.Join(scratch, "origin.git")
	got := buildRigCaseHead(t, git, source, claim.IssueBranch("ACME-1"), *world.Case, workspace, origin, true)
	if err := os.Remove(filepath.Join(workspace, "words_test")); err != nil {
		t.Fatal(err)
	}
	git.Run(workspace, "jj", "describe", "-m", "drop word test")
	git.Run(workspace, "jj", "bookmark", "set", "legion/ACME-1", "-r", "@")
	git.Run(workspace, "jj", "git", "push", "-b", "legion/ACME-1")
	pushed := git.Run(origin, "git", "rev-parse", "refs/heads/legion/ACME-1")
	push := readRigPush(t, git, origin, got, pushed, "main")

	runDir := filepath.Join(scratch, "run")
	if err := os.MkdirAll(runDir, 0o700); err != nil {
		t.Fatal(err)
	}
	live := &rigDaemonLive{
		rigDaemon: &rigDaemon{doneByChecksRig: &doneByChecksRig{stepRecordsRig: &stepRecordsRig{liveProof: liveProof{t: t}}}},
		req:       rigDaemonRequest{World: worldDir, RunDir: runDir},
		file:      world,
		origin:    origin,
		git:       git,
	}
	live.captureWordTestEvidence(push)

	raw, err := os.ReadFile(filepath.Join(runDir, "word-test-evidence.json"))
	if err != nil {
		t.Fatal(err)
	}
	var evidence struct {
		Case            string               `json:"case"`
		Head            string               `json:"head"`
		InitialHead     string               `json:"initialHead"`
		WordTestPath    string               `json:"wordTestPath"`
		ChangedTextPath string               `json:"changedTextPath"`
		ProgramNames    []rigWorldProgramRef `json:"programNames"`
		Files           []string             `json:"files"`
	}
	if err := json.Unmarshal(raw, &evidence); err != nil {
		t.Fatal(err)
	}
	if evidence.Case != "W11-01-example" || evidence.Head != pushed || evidence.InitialHead != head ||
		evidence.WordTestPath != "words_test" || evidence.ChangedTextPath != "prompt.md" ||
		len(evidence.ProgramNames) != 1 || evidence.ProgramNames[0].Name != "WidgetSymbol" ||
		!slices.Equal(evidence.Files, []string{"caller_test", "define.go", "prompt.md"}) {
		t.Fatalf("word-test-evidence.json = %+v", evidence)
	}
	if info, err := os.Stat(filepath.Join(runDir, "word-test-files.tar.gz")); err != nil || info.Size() == 0 {
		t.Fatalf("word-test-files.tar.gz = %v (%v), want non-empty archive", info, err)
	}
}
