//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestR1RigDaemonAPIProxySmokeLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	ageText := os.Getenv("LEGION_E2E_R1_LISTENER_SESSION_AGE")
	age, err := time.ParseDuration(ageText)
	if err != nil || age <= 0 {
		t.Fatalf("LEGION_E2E_R1_LISTENER_SESSION_AGE=%q must name the current production age read with the listener/grants pins", ageText)
	}
	source := strings.TrimSpace(os.Getenv("LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE"))
	if source == "" {
		t.Fatal("LEGION_E2E_R1_LISTENER_SESSION_AGE_SOURCE must name where the current production listener age was read")
	}
	boots := make(chan struct{}, 8)
	r := startRig(t, rigOptions{
		script: "scripts/e2e/daemon-wait-fast.sh", model: rigModelStandin,
		listenerSessionAge: age, daemonAPIProxy: true, sandboxLocators: true,
	})
	health := r.listenerHealth()
	actualAge, ageErr := time.ParseDuration(fmt.Sprint(health["session_max_age"]))
	if health["status"] != "healthy" || ageErr != nil || actualAge != age {
		t.Fatalf("the pinned listener's health %v does not match the production session age %s read from %s", health, age, source)
	}
	ageEvidence, err := json.MarshalIndent(map[string]any{
		"listener_session_age": age.String(), "listener_session_age_source": source, "listener_health": health,
		"listener_release": testenvoy.PinnedRelease, "listener_revision": testenvoy.PinnedRevision,
		"grants_release": testenvoy.PinnedGrantsRelease, "grants_revision": testenvoy.PinnedGrantsRevision,
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	writeProofFile(t, filepath.Join(r.evidence, "r1-listener-session-age.json"), string(ageEvidence)+"\n")
	t.Logf("listener session age %s from %s; health %v; listener %s (%s), grants %s (%s)", age, source, health,
		testenvoy.PinnedRelease, testenvoy.PinnedRevision, testenvoy.PinnedGrantsRelease, testenvoy.PinnedGrantsRevision)
	key, other := r.cfg.Project+"-1", r.cfg.Project+"-2"
	token, reviewer := r.token(key, claim.RoleImplementer), r.token(key, claim.RoleReviewer)
	second := r.token(other, claim.RoleTester)
	r.seed(
		rigSeed{issue: key, phase: phase.Implementing, role: claim.RoleImplementer, task: rigSmokeTask},
		rigSeed{issue: other, phase: phase.Testing, role: claim.RoleTester, task: rigSmokeTask},
	)
	pull := &reviewRangeIssue{key: key, number: 1, first: headCommit(key, "review head")}
	github := newReviewRangeGitHub(t, pull)
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: key, Repo: liveRepo, Number: pull.number,
			Branch: claim.IssueBranch(key), HeadSHA: pull.first, Base: "main", Failing: []string{},
		})
	}); err != nil {
		t.Fatalf("record the reviewer's pull request: %v", err)
	}
	r.opts.bootOverrides = func(o *overrides) {
		o.githubAPI = github.url
		o.beforeServingLatched = func(context.Context) { boots <- struct{}{} }
	}
	r.admitLaunching(key, claim.RoleReviewer)
	writePrompt(t, r.cfg, reviewer)
	r.cfg.ControllerLaunch = config.ControllerLaunchDaemon
	controller := claim.ControllerToken(r.project)
	pod := r.rt.podUIDFor(token)
	if r.rt.podUIDFor(reviewer) != pod || r.rt.podUIDFor(second) == pod || r.rt.podUIDFor(controller) == pod {
		t.Fatal("simulated pod identities do not deduplicate issue roles or isolate the controller")
	}
	model := newCompletionStandin(t, rigModelProvider, runtime.BackendOmp)
	writeProofFile(t, filepath.Join(r.home, ".omp", "profiles", r.profile, "agent", "models.yml"),
		"providers:\n"+standinProviderEntry(rigModelProvider, model.url, true))
	r.rt.claimEnvironment = func(claim.Token) []string { return []string{"LEGION_DAEMON_URL=http://127.0.0.1:1"} }
	register := r.apiProxy.armClaim(token, pod, "/legion/v1/claims/register", w1APIRequest, w1APIForward)
	registered := r.apiProxy.armClaim(token, pod, "/legion/v1/claims/register", w1APIUpstream, w1APIForward)
	ready := r.apiProxy.armClaim(token, pod, "/legion/v1/claims/ready", w1APIUpstream, w1APIDropAnswer)
	hello := r.relay.armHelloAck(token)
	t.Cleanup(hello.resume)
	r.boot()
	w1SmokeBoot(t, boots)
	select {
	case connection := <-hello.reached:
		if connection.claim != token || !connection.ackAt.IsZero() {
			t.Fatalf("hello boundary did not precede the original claim's hello_ack: %+v", connection)
		}
	case <-time.After(paneReady):
		t.Fatal("the original worker shim never reached the hello_ack barrier")
	}
	// The register gate already exists before the shim can release the plugin's session start.
	hello.resume()
	first := register.await(t)
	if !first.ForwardedAt.IsZero() || r.claim(first.Claim).Session != "" {
		t.Fatalf("registration applied before the request barrier: %+v", first)
	}
	original := w1SmokeProcess(t, r, token)
	t.Logf("original %s generation %d: shim %d start %d, OMP %d start %d, launch %s",
		token, original.pane.spec.Generation, original.pane.pid, original.shimTicks, original.omp, original.ompTicks,
		original.pane.started.UTC().Format(time.RFC3339Nano))
	stopped := r.stopDaemonAPI(rigAPIPortHeld)
	for _, exchange := range r.apiProxy.records() {
		if exchange.Claim == token && exchange.Route == "/legion/v1/claims/register" && !exchange.ForwardedAt.IsZero() && !exchange.ForwardedAt.After(stopped) {
			t.Fatalf("register reached the daemon before the controlled stop: %+v", exchange)
		}
	}
	t.Logf("register exchange %d remained unapplied through stop at %s", first.ID, clockAt(stopped))
	w1SmokeHeldPort(t, r)
	oneBoot := make(chan struct{}, 1)
	r.bootWith(func(o *overrides) {
		persistent := o.beforeServingLatched
		o.beforeServingLatched = func(ctx context.Context) { persistent(ctx); oneBoot <- struct{}{} }
	})
	w1SmokeBoot(t, boots)
	w1SmokeBoot(t, oneBoot)
	register.resume()
	answer := registered.await(t)
	if answer.UpstreamStatus != http.StatusOK || answer.ForwardedAt.IsZero() || answer.Session == "" {
		t.Fatalf("the real registration did not apply after restart: %+v", answer)
	}
	registered.resume()
	lost := ready.await(t)
	if lost.UpstreamStatus != http.StatusNoContent || lost.ForwardedAt.IsZero() {
		t.Fatalf("ready never reached the actual daemon: %+v", lost)
	}
	applied := r.claim(lost.Claim)
	if applied.Session != lost.Session || (applied.State != string(supervise.StateReady) && applied.State != string(supervise.StateIdle) && applied.State != string(supervise.StateWorking)) {
		t.Fatalf("the ready answer was not gated after its application: %+v", applied)
	}
	retry := r.apiProxy.armClaim(token, pod, "/legion/v1/claims/ready", w1APIUpstream, w1APIForward)
	ready.resume()
	if again := retry.await(t); again.UpstreamStatus != http.StatusNoContent || again.Session != lost.Session || again.Generation != lost.Generation {
		t.Fatalf("the original plugin did not retry its applied-but-unread ready: %+v", again)
	}
	retry.resume()
	for _, token := range []claim.Token{token, reviewer, second, controller} {
		r.awaitReady(token)
		pane := r.rt.current(token)
		if err := pane.locator.Validate(); err != nil || pane.locator.Sandbox == nil {
			t.Fatalf("%s has no valid sandbox-shaped locator: %+v (%v)", token, pane.locator, err)
		}
		if observed, err := r.rt.Probe(context.Background(), pane.locator); err != nil || observed.Kind != runtime.Alive {
			t.Fatalf("sandbox locator did not observe the real process: %+v (%v)", observed, err)
		}
		want := "LEGION_DAEMON_URL=" + r.apiProxy.workerURL(pane.locator.Sandbox.PodUID)
		if !w1SmokeHasEnvironment(pane, want) {
			t.Fatalf("%s did not launch with its pod URL after PaneVariables: want %s", token, want)
		}
		seen := false
		for _, exchange := range r.apiProxy.records() {
			seen = seen || (exchange.Claim == token && exchange.Pod == pane.locator.Sandbox.PodUID && exchange.UpstreamStatus == http.StatusOK)
		}
		if !seen {
			t.Fatalf("%s never used its simulated pod endpoint against the actual daemon", token)
		}
	}
	w1SmokeSameProcess(t, r, token, original, lost.Session)
	if !testwait.Holds(time.Second, 10*time.Millisecond, func() bool {
		for _, exchange := range r.apiProxy.records() {
			if exchange.ID == lost.ID {
				return exchange.Answer == "dropped-after-upstream" && !exchange.AnswerAt.IsZero()
			}
		}
		return false
	}) {
		t.Fatal("the applied ready's lost answer was not recorded")
	}
	w1CoreIdle(r, token)
	marker := "R1-RIG-READ-" + randomSuffix(t)
	call := model.arm(marker, map[string]any{"op": "read_record"}, false)
	r.legionClaims("deliver", "--claim", string(token), "--task", marker+": use legion read_record, then wait.")
	call.awaitReached(t, 2*time.Minute)
	if result := call.awaitResult(t, 2*time.Minute); result.isError || !strings.Contains(result.text, key) {
		t.Fatalf("the real late-loaded Legion tool failed to read the issue: error=%v text=%s", result.isError, result.text)
	}
	owed := r.apiProxy.armClaim(token, pod, "/legion/v1/claims/owed", w1APIUpstream, w1APIForward)
	for {
		read := owed.await(t)
		if read.LeasePresent && read.Lease && read.UpstreamStatus == http.StatusOK {
			owed.resume()
			break
		}
		next := r.apiProxy.armClaim(token, pod, "/legion/v1/claims/owed", w1APIUpstream, w1APIForward)
		owed.resume()
		owed = next
	}
	w1SmokeHTTPFaults(t, r, pod)
	oldURL, oldPort, oldBoot := r.cfg.DaemonURL, r.cfg.Port, r.boots
	r.stopDaemonAPI(rigAPIPortClosed)
	address := net.JoinHostPort(r.cfg.Bind, fmt.Sprint(r.cfg.Port))
	if conn, err := net.DialTimeout("tcp", address, time.Second); !errors.Is(err, syscall.ECONNREFUSED) {
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatalf("the closed daemon port did not physically refuse a connection: %v", err)
	}
	if thief, err := net.Listen("tcp", address); !errors.Is(err, syscall.EADDRINUSE) {
		if thief != nil {
			_ = thief.Close()
		}
		t.Fatalf("the closed daemon address was not reserved: %v", err)
	}
	r.boot()
	w1SmokeBoot(t, boots)
	select {
	case <-oneBoot:
		t.Fatal("the previous boot's one-shot override survived restart")
	default:
	}
	if r.boots != oldBoot+1 || r.cfg.Port != oldPort || r.cfg.DaemonURL != oldURL {
		t.Fatal("restart changed the port, proxy URL or boot sequence")
	}
	r.awaitReady(token)
	w1SmokeSameProcess(t, r, token, original, lost.Session)
	if !testwait.Holds(paneReady, 100*time.Millisecond, func() bool {
		for _, exchange := range r.apiProxy.records() {
			if exchange.Claim == token && exchange.RequestedAt.After(r.booted) && exchange.UpstreamStatus == http.StatusOK {
				return true
			}
		}
		return false
	}) {
		t.Fatal("the original plugin did not use its proxy URL after daemon restart")
	}
	previousReviewer := r.rt.current(reviewer)
	r.legionClaims("suspend", "--claim", string(reviewer))
	r.await(string(reviewer)+" to be suspended with its process stopped", 2*time.Minute, func() bool {
		return r.claim(reviewer).State == string(supervise.StateSuspended) && !previousReviewer.running()
	})
	r.legionClaims("resume", "--claim", string(reviewer))
	r.await(string(reviewer)+" to resume in a new process", paneReady, func() bool {
		current := r.rt.current(reviewer)
		return current != previousReviewer && current.running()
	})
	r.awaitReady(reviewer)
	if relaunched := r.rt.current(reviewer); relaunched.locator.Sandbox.PodUID != pod || relaunched.spec.Generation <= previousReviewer.spec.Generation {
		t.Fatal("a role resume rotated its issue PodUID or kept its process generation")
	}
	// The daemon keeps running so replacement and its displaced relaunches use the runtime's lock.
	replaced := map[claim.Token]*localPane{token: r.rt.current(token), reviewer: r.rt.current(reviewer)}
	known := runtime.Known{Claim: token, Locator: &replaced[token].locator}
	refusal := errors.New("replacement is no longer due")
	if err := r.rt.ReplacePod(context.Background(), known, func(context.Context) error { return refusal }); !errors.Is(err, refusal) ||
		!replaced[token].running() || !replaced[reviewer].running() || r.rt.podUIDFor(token) != pod {
		t.Fatalf("a refused replacement changed the actual pod or process: %v", err)
	}
	if err := r.rt.ReplacePod(context.Background(), known, func(context.Context) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for token, pane := range replaced {
		if pane.running() {
			t.Fatalf("ReplacePod left %s's actual process running", token)
		}
		if observed, err := r.rt.Probe(context.Background(), pane.locator); err != nil || observed.Kind != runtime.Gone {
			t.Fatalf("the replaced real process was not observed gone: %+v (%v)", observed, err)
		}
	}
	replacement := r.rt.podUIDFor(token)
	if replacement == pod || replacement != r.rt.podUIDFor(reviewer) {
		t.Fatal("ReplacePod did not rotate the shared issue PodUID")
	}
	if r.rt.podUIDFor(second) != r.rt.current(second).locator.Sandbox.PodUID {
		t.Fatal("replacing one issue changed another issue's pod")
	}
	for _, token := range []claim.Token{token, reviewer} {
		r.await(string(token)+" to run again in the replacement pod", paneReady, func() bool {
			pane := r.rt.current(token)
			if pane == nil || !pane.running() || pane.locator.Sandbox.PodUID != replacement {
				return false
			}
			held := r.claim(token)
			return held.Locator != nil && held.Locator.Incarnation == pane.locator.Incarnation &&
				(held.State == string(supervise.StateReady) || held.State == string(supervise.StateIdle))
		})
	}
	r.persistSessions()
	session := r.claim(token).SessionFile
	sessionBody, err := os.ReadFile(session)
	if err != nil || !strings.Contains(string(sessionBody), marker) {
		t.Fatalf("the original session lost its real tool-call transcript: %v", err)
	}
	copied := false
	err = filepath.WalkDir(filepath.Join(r.evidence, "sessions"), func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.IsDir() && entry.Name() == filepath.Base(session) {
			body, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			copied = copied || strings.Contains(string(body), marker)
		}
		return nil
	})
	if err != nil || !copied {
		t.Fatalf("required real session evidence was not persisted before teardown: copied=%v err=%v", copied, err)
	}
	if len(r.daemon.matching(func(record loggedRecord) bool { return record.Attrs["rig_boot"] == float64(r.boots) })) == 0 {
		t.Fatal("the append-only daemon log has no records of its final rig boot")
	}
	t.Logf("short rig smoke: real registration, lost ready answer, tool read, contact lease, three boots and sandbox replacement; evidence %s", r.evidence)
}

type w1SmokeIdentity struct {
	pane                *localPane
	omp                 int
	shimTicks, ompTicks uint64
}

func w1SmokeProcess(t *testing.T, r *rig, token claim.Token) w1SmokeIdentity {
	t.Helper()
	pane := r.rt.current(token)
	if pane == nil || !pane.running() {
		t.Fatal("the original worker process is absent")
	}
	omp := rigChildRunning(pane.pid, r.omp)
	shimTicks, shimLive, shimErr := startTicks(pane.pid)
	ompTicks, ompLive, ompErr := startTicks(omp)
	if omp == 0 || !shimLive || !ompLive || shimErr != nil || ompErr != nil {
		t.Fatalf("the shim has no live OMP child: %d %d %v %v", pane.pid, omp, shimErr, ompErr)
	}
	return w1SmokeIdentity{pane: pane, omp: omp, shimTicks: shimTicks, ompTicks: ompTicks}
}

func w1SmokeSameProcess(t *testing.T, r *rig, token claim.Token, original w1SmokeIdentity, session string) {
	t.Helper()
	now := w1SmokeProcess(t, r, token)
	if now != original || r.claim(token).Session != session {
		t.Fatalf("the original shim, OMP child, start ticks or session changed: before %+v after %+v", original, now)
	}
}

func w1SmokeHasEnvironment(pane *localPane, pair string) bool {
	name, _, _ := strings.Cut(pair, "=")
	last := ""
	for _, value := range pane.cmd.Env {
		if strings.HasPrefix(value, name+"=") {
			last = value
		}
	}
	return last == pair
}

func w1SmokeBoot(t *testing.T, boot <-chan struct{}) {
	t.Helper()
	select {
	case <-boot:
	case <-time.After(time.Second):
		t.Fatal("the persistent boot override did not execute")
	}
}

func w1SmokeHeldPort(t *testing.T, r *rig) {
	t.Helper()
	address := net.JoinHostPort(r.cfg.Bind, fmt.Sprint(r.cfg.Port))
	conn, err := net.DialTimeout("tcp", address, time.Second)
	if err != nil {
		t.Fatalf("the held daemon port did not accept a TCP connection: %v", err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(conn, "GET /healthz HTTP/1.1\r\nHost: rig\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	var answer [1]byte
	_, err = conn.Read(answer[:])
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("the held daemon port answered or closed instead of staying silent: %v", err)
	}
}

func w1SmokeHTTPFaults(t *testing.T, r *rig, pod string) {
	t.Helper()
	transport := &http.Transport{DisableKeepAlives: true}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: 2 * time.Second}
	read := func(base, route string) error {
		response, err := client.Get(base + route)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		_, err = io.Copy(io.Discard, response.Body)
		if err == nil && response.StatusCode != http.StatusOK {
			err = fmt.Errorf("HTTP %d", response.StatusCode)
		}
		return err
	}
	if err := read(r.apiProxy.workerURL(pod), "/healthz"); err != nil {
		t.Fatal(err)
	}
	r.apiProxy.set(pod, "/healthz", w1APIRefuse)
	if err := read(r.apiProxy.workerURL(pod), "/healthz"); err == nil || errors.Is(err, syscall.ECONNREFUSED) {
		t.Fatalf("a route refusal was not an HTTP connection close: %v", err)
	}
	r.apiProxy.set(pod, "/healthz", w1APIForward)
	held := r.apiProxy.arm(pod, "/healthz", w1APIRequest, w1APIHold)
	r.apiProxy.set(pod, "/healthz", w1APIHold)
	answer := make(chan error, 1)
	go func() { answer <- read(r.apiProxy.workerURL(pod), "/healthz") }()
	exchange := held.await(t)
	if !exchange.ForwardedAt.IsZero() {
		t.Fatal("a held request reached the upstream daemon")
	}
	r.apiProxy.set(pod, "/healthz", w1APIForward)
	held.resume()
	if err := <-answer; err != nil {
		t.Fatal(err)
	}
	r.apiProxy.set(w1WitnessPod, "/healthz", w1APIDropAnswer)
	if err := read(r.cfg.DaemonURL, "/healthz"); err == nil {
		t.Fatal("the advertised witness path ignored its fault")
	}
	if err := read(r.diagnosticURL, "/healthz"); err != nil {
		t.Fatalf("advertised health fault changed direct diagnostics: %v", err)
	}
	r.apiProxy.set(w1WitnessPod, "/healthz", w1APIForward)
	if err := read(r.cfg.DaemonURL, "/healthz"); err != nil {
		t.Fatal(err)
	}
	response, err := client.Get(r.apiProxy.base + "/not-a-pod/healthz")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusNotFound {
		t.Fatalf("an invalid proxy endpoint returned %s", response.Status)
	}
	if _, err := os.Stat(filepath.Join(r.evidence, "daemon-api.jsonl")); err != nil {
		t.Fatal(err)
	}
}
