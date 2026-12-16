//go:build e2e

package daemon

import (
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
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The part of the check states proof's rig that a case of the testing move needs, which reads the
// states the rest of the rig proves Dispatch publishes: a tester that records its results with the
// real `dispatch result`, writes its test record with the real `dispatch handoff-write`, and
// completes testing with no verdict, and a daemon that moves the issue by the states alone.
//
// Each such tester is a real `omp --mode rpc` under the real `legion worker-shim`, started by
// localruntime_live_test.go's runtime with this checkout's `@sjawhar/pi-envoy` and
// `@sjawhar/pi-legion` in an Oh My Pi profile of the run's own. Its model is
// late_completion_live_test.go's completionStandin, which answers the turn a case arms with one
// `tool_use` block calling the `legion` tool's handoff_complete, so the completion the daemon
// answers is the request the shipped plugin builds. One issue of serial-less-completion's refusal
// has the driver itself register as the tester instead, over the daemon's own routes, as
// step_models_live_test.go's architect is (statesPlayedTester), and post the completion a client of
// the route's own builds, beside the same refusal shown to a real pane on the row's other issue.
// Every other claim of the run, the implementer, the reviewer and the architect among them, runs a
// placeholder process the runtime observes, stops and reaps as it does a pane's (standsIn), so the
// daemon's start of a worker is its launch of that process, and a task the daemon queues for one
// stays pending, where a case reads it.
//
// The daemon reaches Dispatch through a proxy the driver runs (statesDaemonProxy), which logs the
// method and the route of each request it forwards, and each pane and the driver's `dispatch`
// command reach Dispatch directly, so the proxy's log is what the daemon sent Dispatch.

// statesLegionBinEnv names a prebuilt `legion` of this checkout for the run's panes; unset, the
// driver builds ./cmd/legion itself (buildProofLegion).
const statesLegionBinEnv = "CHECK_STATES_LEGION_BIN"

// statesBrokerPIDEnv names the pid of the run's own nats-server: the variable
// scripts/e2e/lib/live-daemon-proof.sh holds it in, which scripts/e2e/check-states.sh exports
// before the run starts, so the driver stops exactly the broker the run started and no other.
const statesBrokerPIDEnv = "nats_pid"

// statesTesterProvider is the provider name of the testers' model stand-in in the run's models.yml.
const statesTesterProvider = "statestester"

// statesTester is who an issue's tester is: none the run drives (the ci-results-from-record group,
// whose tester the daemon starts as a placeholder), a real pane, or the driver registered as that tester.
type statesTester int

const (
	statesNoTester statesTester = iota
	statesPaneTester
	statesPlayedTester
	// statesLatePaneTester is a real pane started only when its row starts (startPane) and stopped
	// when it ends (stopPane): until then its claim runs a placeholder, so a group of several rows
	// keeps no more than two panes alive at once.
	statesLatePaneTester
)

// statesTesterRun is what an issue's driven tester did: the session it registered, the task seed
// left pending on its claim (the test's own input, which readyTester finds its first turn by),
// whether the issue's pull request was opened at Dispatch, each result it recorded as
// statesRecordedAs spells it, and the id of the test record it wrote last ("" before one).
type statesTesterRun struct {
	session    string
	seededTask string
	opened     bool
	recorded   []string
	testRecord string
	// played is the driver's own registration as the tester, nil for a pane's.
	played *statesPlayed
}

// statesPanes is the rig of a run that drives a tester: the checkout the CLI runs from, the home,
// configuration and session state of every CLI run, the daemon's proxy to Dispatch, the testers'
// model stand-in, the Oh My Pi home and profile, the overlays every pane is told, and the pid of
// the broker completion-before-event stopped (0 while none is).
type statesPanes struct {
	root, cliHome string
	proxy         *statesDaemonProxy
	tester        *completionStandin
	home, profile string
	overlays      []string
	stopped       int
	// running is each tester whose pane the rig started or stopped itself (startPane, stopPane):
	// true runs a real pane at its next launch, false a placeholder.
	mu      sync.Mutex
	running map[claim.Token]bool
}

// drivesTesters is whether a chosen case files an issue whose tester the run drives.
func (r *statesProof) drivesTesters() bool {
	for _, c := range r.cases {
		if slices.ContainsFunc(c.issues, func(spec statesIssueSpec) bool { return spec.tester != statesNoTester }) {
			return true
		}
	}
	return false
}

// statesDocumentNamed is how a case's note names a Verification document.
func statesDocumentNamed(document string) string {
	switch document {
	case statesCIVerification:
		return "the Verification document of k3, whose ci_check names " + statesCIJob
	case statesVerification:
		return "a Verification document of two before_merge checks, k1 and k2"
	case statesVerificationCI:
		return "a Verification document of k1, k2 and k3, whose ci_check names " + statesCIJob
	case statesNoBeforeMerge:
		return "a Verification document whose one check, k3, is after_merge: no before_merge check"
	}
	return "a Verification document of its own"
}

// startPanes readies what a driven tester needs before the daemon boots, and answers the daemon's
// overrides over the local runtime: the Oh My Pi LEGION_OMP_PATH names, the `legion` binary
// (CHECK_STATES_LEGION_BIN's, or built from this checkout) and the two plugins packed from this
// checkout, an Oh My Pi profile routed to the testers' stand-in, and the runtime, which starts a
// real pane for the tester of an issue whose tester is a pane and a placeholder for every other
// claim, each in the working directory Provision makes for its issue (canonicalWorkspaces).
func (r *statesProof) startPanes() overrides {
	t := r.t
	t.Helper()
	p := r.panes
	omp := os.Getenv(liveOmpPathEnv)
	if omp == "" {
		t.Fatalf("%s is unset: a case of the testing move drives a real Oh My Pi pane of the tester, and scripts/e2e/check-states.sh requires it", liveOmpPathEnv)
	}
	for _, tool := range []string{"bun", "jj", "git"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Fatalf("%s is not on PATH: %v", tool, err)
		}
	}
	version, err := exec.Command(omp, "--version").Output()
	if err != nil {
		t.Fatalf("read the Oh My Pi version of %s: %v", omp, err)
	}
	r.omp = omp
	work := t.TempDir()
	if r.legion = os.Getenv(statesLegionBinEnv); r.legion == "" {
		r.legion = buildProofLegion(t, p.root, work)
	}
	p.home = filepath.Join(work, "omp-home")
	p.profile = "legion-check-states-" + strings.ToLower(r.cfg.Project)
	installProofPlugins(t, p.root, work, p.home, p.profile, omp)
	p.tester = newCompletionStandin(t, statesTesterProvider, runtime.BackendOmp)
	r.writeOmpProfile()
	r.writeOverlays(work)
	r.rt = newLocalRuntime(t, r.cfg.StateDir, r.legion, omp, p.home, p.profile)
	r.rt.canonicalWorkspaces(liveRepo)
	r.rt.daemonURL, r.rt.envoyURL, r.rt.natsURLs = r.cfg.DaemonURL, newPaneListener(t), r.cfg.NatsURLs
	r.rt.dispatchURL, r.rt.dispatchTokenFile = r.dispatch.base, r.cfg.DispatchTokenFile
	r.rt.overlays = func(claim.Token) []string { return p.overlays }
	r.rt.standsIn = func(token claim.Token) bool { return !r.paneTester(token) }
	r.reapOrphans()
	r.note("Oh My Pi %s at %s, legion %s; each pane told Dispatch itself (%s), the daemon its proxy %s, which it dials from %s",
		strings.TrimSpace(string(version)), omp, r.legion, r.dispatch.base, p.proxy.url, statesProxyPeer)
	return r.rt.daemonOverrides(r.rt)
}

// statesReaper is the watchdog reapOrphans starts: it waits for the driver's process ($DRIVER) to
// end, then kills every process left whose environment names a directory under the run's state
// directory ($STATE) as its TMPDIR, which the runtime gives every process it starts
// (localRuntime.paneEnvironment) and each process's children inherit.
const statesReaper = `while kill -0 "$DRIVER" 2>/dev/null; do sleep 2; done
for env in /proc/[0-9]*/environ; do
  if { tr '\0' '\n' <"$env" | grep -q "^TMPDIR=$STATE/"; } 2>/dev/null; then
    pid=${env#/proc/}
    kill -KILL "${pid%/environ}" 2>/dev/null
  fi
done`

// reapOrphans starts the watchdog that stops every pane, shim, Oh My Pi and placeholder process the
// run's runtime started once the driver has ended (statesReaper). The runtime's own cleanup
// (localRuntime.killEverything) stops each process group it started when the test ends, whether it
// passes or fails; a driver that is killed runs no cleanup, and its processes, each in a process
// group of its own, outlive it, about a gigabyte for each pane. So the watchdog runs in a session of
// its own, which a kill of the run's process group does not reach, and it ends with its sweep.
func (r *statesProof) reapOrphans() {
	r.t.Helper()
	watchdog := exec.Command("sh", "-c", statesReaper)
	watchdog.Env = []string{"PATH=" + os.Getenv("PATH"), "DRIVER=" + strconv.Itoa(os.Getpid()), "STATE=" + r.cfg.StateDir}
	watchdog.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := watchdog.Start(); err != nil {
		r.t.Fatalf("start the watchdog that stops the run's processes once the driver ends: %v", err)
	}
	go func() { _ = watchdog.Wait() }()
	r.note("a watchdog (pid %d) stops every process of the run's state directory %s once the driver (pid %d) ends", watchdog.Process.Pid, r.cfg.StateDir, os.Getpid())
}

// paneTester is whether token's next launch runs a real pane: the tester of an issue whose tester is
// a real pane, unless the rig stopped it (stopPane), and a late pane's once the rig started it
// (startPane).
func (r *statesProof) paneTester(token claim.Token) bool {
	r.panes.mu.Lock()
	running, set := r.panes.running[token]
	r.panes.mu.Unlock()
	if set {
		return running
	}
	for _, issues := range r.issues {
		for _, issue := range issues {
			if issue.tester == statesPaneTester && token == r.token(issue.key, claim.RoleTester) {
				return true
			}
		}
	}
	return false
}

// startPane starts the real pane of issue's late tester (statesLatePaneTester) when its row starts:
// it marks the tester's next launch a real pane and kills the placeholder the claim runs now, whose
// death the daemon answers with that launch.
func (r *statesProof) startPane(issue *statesIssue) {
	r.t.Helper()
	r.switchPane(issue, true)
}

// stopPane stops the real pane of issue's tester when its row ends: it marks the tester's next
// launch a placeholder and kills the pane's process group, its shim and its Oh My Pi, so no more
// than two panes are alive at once.
func (r *statesProof) stopPane(issue *statesIssue) {
	r.t.Helper()
	r.switchPane(issue, false)
}

// switchPane marks the next launch of issue's tester a real pane (real) or a placeholder, and kills
// the process group the claim runs now.
func (r *statesProof) switchPane(issue *statesIssue, real bool) {
	token := r.token(issue.key, claim.RoleTester)
	r.panes.mu.Lock()
	if r.panes.running == nil {
		r.panes.running = map[claim.Token]bool{}
	}
	r.panes.running[token] = real
	r.panes.mu.Unlock()
	killed, what := 0, "a placeholder"
	if real {
		what = "a real pane"
	}
	if pane := r.rt.current(token); pane != nil {
		killed = r.rt.killProcessGroup(pane.locator)
	}
	r.note("%s's next launch runs %s; killed the process group it ran (%d)", token, what, killed)
}

// token is the claim token of role on issue, as the daemon spells it.
func (r *statesProof) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// seedTesters records, for each issue of all whose tester the run drives, the tester's claim
// mid-launch, which the boot relaunches, holding the task its phase's start left pending, written
// as the daemon writes a phase's task line (admission's repair of a slotted worker passes over a
// claim that holds one), and tells the stand-in of GitHub the issue's pull request, open at its
// head, which the daemon reads before any case opens it at Dispatch.
func (r *statesProof) seedTesters(all []*statesIssue) {
	t := r.t
	t.Helper()
	for _, issue := range all {
		if issue.tester == statesNoTester {
			continue
		}
		tester := r.token(issue.key, claim.RoleTester)
		if _, err := r.st.AdmitClaim(t.Context(), supervise.Claim{
			Token: tester, Project: r.project, Tree: issue.key, Issue: issue.key, Role: claim.RoleTester,
			Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("record the tester's unfinished launch on %s: %v", issue.key, err)
		}
		issue.seededTask = fmt.Sprintf("Continue %s. Issue: %s. Phase: testing. Pull request: #%d.", issue.title, issue.key, issue.number)
		if err := r.st.PutDelivery(t.Context(), tester, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: issue.seededTask, Generation: 1, Phase: phase.Testing, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record the task the tester's start left pending on %s: %v", issue.key, err)
		}
		r.github.pull(issue.pullAt(issue.h1(), time.Now()))
	}
}

// h1 is the head the daemon's record of issue's pull request was seeded at, H1 of a case's text.
func (i *statesIssue) h1() string {
	return i.head("opened")
}

// writeOmpProfile writes the profile the panes share: the testers' stand-in provider, its one
// model, and the settings a pane needs to run unattended.
func (r *statesProof) writeOmpProfile() {
	t := r.t
	t.Helper()
	p := r.panes
	agent := filepath.Join(p.home, ".omp", "profiles", p.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	stand := p.tester.modelStandin
	writeProofFile(t, filepath.Join(agent, "models.yml"), fmt.Sprintf(
		"# Written by packages/daemon/internal/daemon/check_states_live_panes_test.go.\nproviders:\n"+
			"  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        contextWindow: 200000\n        maxTokens: 8192\n",
		stand.name, stand.url, stand.name+standinModelID, stand.name))
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/check_states_live_panes_test.go.\n"+
			"enabledModels:\n  - "+standinModel(stand.name)+"\n"+
			// A fresh profile opens Oh My Pi's setup wizard, and a pane waiting on it never starts.
			"startup:\n  setupWizard: false\n")
}

// writeOverlays writes the Oh My Pi overlays every pane is told through PI_CONFIG_FILES: the
// operator's own, which turns `retry.enabled` off so the host walks no fallback chain of its own,
// then one naming the single model of the testers' stand-in.
func (r *statesProof) writeOverlays(work string) {
	t := r.t
	t.Helper()
	dir := filepath.Join(work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	writeProofFile(t, operator, "# The operator's pane overlay (runtime.tmux.pi_config_files).\nretry:\n  enabled: false\n")
	tester := filepath.Join(dir, statesTesterProvider+".yml")
	writeRoleOverlay(t, tester, standinModel(statesTesterProvider))
	r.panes.overlays = []string{operator, tester}
}

// statesProxyPeer is the loopback address the daemon's proxy dials Dispatch from. Every other
// caller of the run's Dispatch, the driver's `dispatch` command, its own requests and each pane,
// dials 127.0.0.1 from an unbound socket, which the kernel gives the source 127.0.0.1, so
// Dispatch's access log names this address as the peer of each request the proxy forwarded and of
// no other (accesslog's peer, the connection's own address).
const statesProxyPeer = "127.0.0.2"

// statesProxied is one request the daemon sent Dispatch, as its proxy logged it before forwarding
// it: when, its method, and its route as the request named it, the escaped path, as Dispatch's
// access log writes it.
type statesProxied struct {
	at           time.Time
	method, path string
}

func (p statesProxied) String() string {
	return p.at.UTC().Format(time.RFC3339Nano) + " " + p.method + " " + p.path
}

// statesDaemonProxy is the one way the run's daemon reaches Dispatch: a reverse proxy the driver
// runs, which the daemon is booted with as its dispatch_url. It logs the method and the route of
// each request the daemon sends, then forwards the request to Dispatch as it came, its token, its
// session and its body untouched, from statesProxyPeer, and the answer back as it came. Its log is
// held in memory for a case to read (requests), and written to dispatch-proxy.log in the evidence
// directory when the script names one.
type statesDaemonProxy struct {
	url    string
	mu     sync.Mutex
	logged []statesProxied
	file   io.Writer
}

// startStatesDaemonProxy starts the daemon's proxy to the Dispatch at base.
func startStatesDaemonProxy(t *testing.T, base, evidence string) *statesDaemonProxy {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil {
		t.Fatalf("read the run's Dispatch address %q: %v", base, err)
	}
	dialer := &net.Dialer{LocalAddr: &net.TCPAddr{IP: net.ParseIP(statesProxyPeer)}, Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}
	transport := &http.Transport{DialContext: dialer.DialContext, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second}
	forward := &httputil.ReverseProxy{
		Rewrite:   func(out *httputil.ProxyRequest) { out.SetURL(target) },
		Transport: transport,
		// A streamed answer reaches the daemon as Dispatch writes it.
		FlushInterval: -1,
	}
	p := &statesDaemonProxy{}
	if evidence != "" {
		p.file = evidenceFile(t, filepath.Join(evidence, "dispatch-proxy.log"))
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		p.record(statesProxied{at: time.Now(), method: req.Method, path: req.URL.EscapedPath()})
		forward.ServeHTTP(w, req)
	}))
	t.Cleanup(transport.CloseIdleConnections)
	t.Cleanup(server.Close)
	p.url = server.URL
	return p
}

// record logs one request, before the proxy forwards it.
func (p *statesDaemonProxy) record(request statesProxied) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.logged = append(p.logged, request)
	if p.file != nil {
		_, _ = io.WriteString(p.file, request.String()+"\n")
	}
}

// requests is every request the proxy has logged, in the order it took them.
func (p *statesDaemonProxy) requests() []statesProxied {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.logged)
}
