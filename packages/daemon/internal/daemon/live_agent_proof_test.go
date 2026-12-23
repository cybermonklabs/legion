//go:build e2e

// What the five live proofs that drive real Oh My Pi panes share below the daemon: the constants
// each reads off the daemon, the run each one is (liveAgentProof) with its reads of a claim, of a
// pane and of the daemon's own log, the `legion` binary and the plugins a run builds before the
// daemon boots, the real Envoy listener its panes take their tasks from (paneEnvoy), the model
// stand-in each pane talks to, the
// provider answers those stand-ins write, the overlay writers that point a pane at one, and the
// log handler those reads of the daemon's own decisions go through. The five are
// provider_error_retry_live_test.go, the driver of scripts/e2e/provider-error-retry.sh,
// claim_compaction_live_test.go, the driver of scripts/e2e/claim-compaction.sh,
// role_prompt_rule_live_test.go, the driver of scripts/e2e/role-prompt-rule.sh,
// late_completion_live_test.go, the driver of scripts/e2e/late-completion.sh, and
// busy_relaunch_live_test.go, the driver of scripts/e2e/busy-relaunch-delivery.sh. What belongs
// to one proof stays in that proof's own file: its issues and their seed, its steps, and the Oh
// My Pi profile and operator overlay its panes run under.
//
// A stand-in's handler belongs to the proof that decides an answer with it. Four have one: the
// retry proof's three stand-ins answer by the provider name each is given in the run's
// models.yml, the compaction proof's four answer by what the step before them set, a turn's
// request apart from a compaction's summary request, the late-completion proof's two answer the
// turn a step armed with a call of the `legion` tool and that tool's result with a line of prose,
// and the busy-relaunch proof's five answer what a step scripted in front of the compaction
// proof's paneStandin (scriptedStandin). The prompt-rule proof decides nothing by an answer and
// writes no handler of its own: its two stand-ins are paneStandin at its default, which answers
// every turn alike. What every proof holds in common is here: the HTTP server, the bodies they
// were sent, and the answers they write — the overloaded status, a refused request, and the
// Messages stream of one block, the text of a turn that ends or a tool call, which the
// late-completion and busy-relaunch proofs make (streamAnthropicToolUse).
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
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testgo"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/modelfake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"

	"github.com/sjawhar/envoy/testcheckout"
)

// ---- the constants every proof reads -------------------------------------------------------------

// liveOmpPathEnv names the Oh My Pi every pane of every such proof runs. It is the pod's own build,
// which is the fleet's pin rather than this branch's fetch, so a proof prints which build it
// ran. Unset, the driver skips rather than guess one, as each proof's script refuses to start
// without it.
const liveOmpPathEnv = "LEGION_OMP_PATH"

// providerErroredMessage is the daemon's own line for a turn that took the claim's task and ended
// in a provider error or with no answer of a model (supervise's taskErrored): the task is kept, and
// the line names its delivery and the attempt it is. It is written once for each such turn.
const providerErroredMessage = "supervise: the turn that took the task ended in a provider error or with no answer of a model; the task is kept and published again after the ladder's wait"

// providerErrorReportMessage is the daemon's line for the turn report of a turn that ended in a
// provider error (supervise's unpromptedTurnEnded), the record a step reads the turn's HTTP status
// and the claim's run of such turns (providerErrorRun) off. The plugin reports every turn as one no
// prompt of the daemon's ran, since the daemon sends no prompt.
const providerErrorReportMessage = "supervise: a turn that ran no prompt of the daemon's ended in a provider error"

// paneReady is how long a real pane is given to start Oh My Pi, load the two plugins, register and
// report ready.
const paneReady = 3 * time.Minute

// ladderDelays are the waits the ladder arms before each re-send, in order (supervise's
// promptRetryDelay from attempt 1). The retry proof reads the daemon's own armed wait back
// against the rung here at every send of its ladder, and the compaction proof measures against
// the first rung, so a ladder that changed and left this list behind fails a proof rather than
// passing on the old numbers.
var ladderDelays = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}

// ---- what a proof that drives real panes holds, and the reads it makes ---------------------------

// liveAgentProof is what a live proof that drives real Oh My Pi panes holds beyond liveProof, and
// the reads such a proof makes: the runtime that started each pane, the daemon's own log as a
// step reads it back, and the `legion` binary this checkout built, which is both the panes' shim
// and the operator's command line. providerErrorLive, claimCompactionLive
// (claim_compaction_live_test.go), rolePromptRuleLive (role_prompt_rule_live_test.go),
// lateCompletionLive (late_completion_live_test.go) and busyRelaunchLive
// (busy_relaunch_live_test.go) are each one, so the five proofs read a claim, wait for a pane and
// run `legion claims` the same way.
type liveAgentProof struct {
	liveProof
	rt     *localRuntime
	daemon *recordingLog
	legion string
	omp    string
	// envoy is the Envoy the panes register with and the daemon publishes its tasks through
	// (usePaneEnvoy).
	envoy *paneEnvoy
}

// claim is token as the operator's claim listing shows it now.
func (r *liveAgentProof) claim(token claim.Token) api.OperatorClaim {
	r.t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/operator/claims", nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("the operator's claim listing = %d %s", status, body)
	}
	var list api.OperatorClaims
	if err := json.Unmarshal(body, &list); err != nil {
		r.t.Fatalf("decode the claim listing %s: %v", body, err)
	}
	for _, held := range list.Claims {
		if held.Token == token {
			return held
		}
	}
	r.t.Fatalf("the operator's inventory does not list claim %s (%d shown)", token, len(list.Claims))
	return api.OperatorClaim{}
}

// awaitReady waits for the claim's real pane to start Oh My Pi, register and report ready. A claim
// that fails meanwhile ends the wait at once, naming the log the worker's own output is in: a pane
// that cannot start is read from there and nowhere else.
func (r *liveAgentProof) awaitReady(token claim.Token) {
	r.t.Helper()
	var held api.OperatorClaim
	r.await(string(token)+"'s pane to register and report ready", paneReady, func() bool {
		held = r.claim(token)
		if held.State == string(supervise.StateFailed) {
			r.t.Fatalf("%s failed before its pane reported ready; its workers' output is under %s",
				token, r.rt.paneLogs)
		}
		return held.State == string(supervise.StateReady) || held.State == string(supervise.StateIdle)
	})
	r.note("%s is %s in session %s, plugin contract %d, process %s",
		token, held.State, held.Session, held.PluginContract, held.Locator.Label())
}

// await polls until want holds, failing with what it waited for once within has passed: the
// ladder's waits each name the span they may take.
func (r *liveAgentProof) await(what string, within time.Duration, want func() bool) {
	r.t.Helper()
	deadline := time.Now().Add(within)
	for {
		if want() {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("timed out after %s waiting for %s", within, what)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// awaitLog waits for the daemon to write a log record matching want, and answers the first one it
// wrote after the wait began.
func (r *liveAgentProof) awaitLog(what string, within time.Duration, want func(loggedRecord) bool) *loggedRecord {
	r.t.Helper()
	return r.awaitLogFrom(what, r.daemon.count(), within, want)
}

// awaitLogFrom is awaitLog from a mark the step took itself, before whatever it drove: the daemon
// errors and decides inside milliseconds of each other, so a step that must read both takes one
// mark ahead of the act rather than a mark per read.
func (r *liveAgentProof) awaitLogFrom(what string, from int, within time.Duration, want func(loggedRecord) bool) *loggedRecord {
	r.t.Helper()
	var found *loggedRecord
	r.await(what, within, func() bool {
		found = r.daemon.firstAfter(from, want)
		return found != nil
	})
	return found
}

// logs is every record the daemon has written that matches want, oldest first.
func (r *liveAgentProof) logs(want func(loggedRecord) bool) []loggedRecord {
	return r.daemon.matching(want)
}

// lastLog is the newest record matching want, and nil when there is none.
func (r *liveAgentProof) lastLog(want func(loggedRecord) bool) *loggedRecord {
	matched := r.daemon.matching(want)
	if len(matched) == 0 {
		return nil
	}
	return &matched[len(matched)-1]
}

// legionClaims runs `legion claims <args>` — the binary this checkout built — against the booted
// daemon, and answers its output. A non-zero exit fails the step with both streams.
func (r *liveAgentProof) legionClaims(args ...string) string {
	r.t.Helper()
	out, err := r.legionClaimsTry(args...)
	if err != nil {
		r.t.Fatalf("legion claims %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// legionClaimsTry is legionClaims for a command a step expects the daemon to refuse: it answers
// both streams and the exit error rather than ending the step, since the refusal is what the
// step reads (claim_compaction_live_test.go).
func (r *liveAgentProof) legionClaimsTry(args ...string) (string, error) {
	r.t.Helper()
	full := append([]string{"claims", args[0], "--port", strconv.Itoa(r.cfg.Port),
		"--operator-token-file", r.cfg.OperatorTokenFile}, args[1:]...)
	cmd := exec.CommandContext(testwait.Context(r.t), r.legion, full...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.t.TempDir()}
	out, err := cmd.CombinedOutput()
	return strings.TrimRight(string(out), "\n"), err
}

// indentOutput puts each line of a command's output under a step's own note.
func indentOutput(text string) string {
	return "   " + strings.ReplaceAll(text, "\n", "\n   ")
}

// ---- what the run builds before the daemon boots -------------------------------------------------

// proofCheckoutEnv and proofLegionEnv are a driver built in one box and run in another (an issue
// pod, whose memory rules send every build of this package to a build Job): the checkout the run
// packs the panes' plugins from, since the path compiled into the driver is the build Job's, and
// the `legion` that Job built from the same commit. Unset, the driver's own checkout and a
// `legion` built here.
const (
	proofCheckoutEnv = "LEGION_E2E_CHECKOUT_ROOT"
	proofLegionEnv   = "LEGION_E2E_LEGION_BINARY"
)

// proofCheckoutRoot is the repository this driver was built from, found from this file's own
// compiled path: the driver runs from a temporary directory, so nothing about its working
// directory names the checkout. A driver run on another machine is told its checkout through
// proofCheckoutEnv. Under Bazel the compiled path is relative to the workspace
// (rules_go trims it), so it names no directory, and the root is four directories above the
// checkout's directory of this package (testcheckout), which the test's runfiles link to.
func proofCheckoutRoot(t *testing.T) string {
	t.Helper()
	root := os.Getenv(proofCheckoutEnv)
	if root == "" {
		_, source, _, ok := goruntime.Caller(0)
		if !ok {
			t.Fatal("locate this driver's source")
		}
		up := filepath.Join("..", "..", "..", "..")
		root = filepath.Join(filepath.Dir(source), up)
		if !filepath.IsAbs(root) {
			root = testcheckout.In(t, up)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "go.work")); err != nil {
		t.Fatalf("%s is not the checkout root: %v", root, err)
	}
	return root
}

// buildProofLegion builds the `legion` every pane's shim and every operator command of a live
// proof is, from this checkout, or takes the one a build Job built from it (proofLegionEnv).
func buildProofLegion(t *testing.T, root, work string) string {
	t.Helper()
	binary := filepath.Join(work, "legion")
	if prebuilt := os.Getenv(proofLegionEnv); prebuilt != "" {
		body, err := os.ReadFile(prebuilt)
		if err != nil {
			t.Fatalf("%s names %s, which cannot be read: %v", proofLegionEnv, prebuilt, err)
		}
		if err := testexec.WriteFile(binary, body, 0o755); err != nil {
			t.Fatalf("copy %s to %s: %v", prebuilt, binary, err)
		}
		return binary
	}
	build := exec.Command("go", "build", "-o", binary, "./cmd/legion")
	build.Dir = filepath.Join(root, "packages", "daemon")
	build.Env = append(os.Environ(), "GOFLAGS=")
	if _, err := testgo.Output(build); err != nil {
		t.Fatalf("build legion from %s: %v", build.Dir, err)
	}
	return binary
}

// installProofPlugins packs this checkout's two Oh My Pi plugins as the release packs them
// (scripts/e2e/lib/pack-plugin.sh) and installs each into the run's own profile under its own
// HOME, as scripts/e2e/lib/install-plugin-profile.sh does for a stage proof — through the Oh My Pi
// the run's panes run rather than a mise pin, since a pod on a worker image from before
// dispatch://INFRA-3257 has no mise, and the mise of an image since then holds no Oh My Pi until it
// downloads one from GitHub. The profile's natives are linked from the shared cache, so no pane
// downloads a native module.
func installProofPlugins(t *testing.T, root, work, home, profile, omp string) {
	t.Helper()
	t.Cleanup(func() { takeDownOmpHome(t, home) })
	packProofPlugins(t, root, work, home, profile, omp)
}

func packProofPlugins(t *testing.T, root, work, home, profile, omp string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".omp"), 0o700); err != nil {
		t.Fatalf("make the run's Oh My Pi home %s: %v", home, err)
	}
	testbin.OMPHome(t, omp, home)
	for _, pkg := range []string{"pi-envoy", "pi-legion"} {
		packed := filepath.Join(work, "pack-"+pkg)
		pack := exec.Command("bash", filepath.Join(root, "scripts", "e2e", "lib", "pack-plugin.sh"), pkg, packed)
		pack.Dir = root
		tarball, err := pack.Output()
		if err != nil {
			// Output keeps the script's stderr in the exit error alone; it holds the cause.
			var exited *exec.ExitError
			if errors.As(err, &exited) {
				t.Fatalf("pack %s: %v\n%s", pkg, err, exited.Stderr)
			}
			t.Fatalf("pack %s: %v", pkg, err)
		}
		dest := filepath.Join(work, pkg)
		if err := os.MkdirAll(dest, 0o700); err != nil {
			t.Fatal(err)
		}
		unpack := exec.Command("tar", "xzf", strings.TrimSpace(string(tarball)), "-C", dest, "--strip-components=1")
		if out, err := unpack.CombinedOutput(); err != nil {
			t.Fatalf("unpack %s: %v\n%s", pkg, err, out)
		}
		install := exec.Command(omp, "plugin", "install", dest)
		install.Dir = dest
		install.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "OMP_PROFILE=" + profile}
		if out, err := install.CombinedOutput(); err != nil {
			t.Fatalf("install %s into the profile %s: %v\n%s", pkg, profile, err, out)
		}
	}
	list := exec.Command(omp, "plugin", "list", "--json")
	list.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "OMP_PROFILE=" + profile}
	out, err := list.Output()
	if err != nil {
		t.Fatalf("read the profile's plugins: %v", err)
	}
	var listing struct {
		NPM []struct {
			Name    string `json:"name"`
			Version string `json:"version"`
			Enabled bool   `json:"enabled"`
		} `json:"npm"`
	}
	if err := json.Unmarshal(out, &listing); err != nil {
		t.Fatalf("decode the plugin listing %s: %v", out, err)
	}
	var installed []string
	for _, plugin := range listing.NPM {
		if plugin.Enabled {
			installed = append(installed, plugin.Name+"@"+plugin.Version)
		}
	}
	if len(installed) != 2 {
		t.Fatalf("the profile %s has %v enabled, want this checkout's pi-envoy and pi-legion", profile, installed)
	}
	fmt.Printf("   plugins %s in Oh My Pi profile %s under %s\n", strings.Join(installed, " and "), profile, home)
}

// ---- the Envoy every pane registers with and takes its tasks from ------------------------------

// paneEnvoy is the Envoy of a proof whose panes are real. The listener is the one
// packages/envoy/cmd/listener builds, on a natsd of the run's own (startSessionsNATS,
// startSessionsListener): every pane is told it as ENVOY_URL and reaches that natsd, as a pane
// reaches its deployment's. A pane's plugin registers its session there, claims its role topic and
// is relayed what the listener stores for it, so a task the daemon publishes to a claim's role
// (supervise's startSend) reaches the pane as an Envoy card, and the pane's Oh My Pi writes the
// card's message_end on the worker stream itself: nothing of the task's way to the agent is stood
// in for.
//
// The daemon is told the front (url) as its envoy_url. The front passes each task the daemon
// publishes (taskOf) to the listener as the daemon sent it, answers the daemon with the listener's
// own answer, and records the two (tasksTo). Every other call of the daemon's, its notices and its
// role lookups, goes to the proof's noticeListener: a step reads what an architect or the
// controller is told there, and no notice becomes a card in a pane, as none did before the daemon
// published its tasks. A task to a role a test made a holder of on that noticeListener
// (noticeListener.takeTasks) goes there too, so a proof that drives a session of its own beside
// the real panes hands that session its tasks as every driver-played session takes them.
//
// A runtime that tells its panes the daemon's own envoy_url, as the tmux runtime of a daemon that
// runs as a process of its own does, needs the front to serve the panes as well
// (sharedPaneEnvoy): there every call but a publish goes on to the listener, the daemon's role
// lookups among them, and a publish that is no task still goes to the noticeListener.
type paneEnvoy struct {
	url      string
	listener string
	natsURL  string
	notices  *noticeListener
	client   *http.Client
	// panes, set for a front the panes are told too (sharedPaneEnvoy), takes every call but a
	// publish on to the listener.
	panes http.Handler

	mu    sync.Mutex
	tasks []paneTask
}

// paneTask is one publish of a task the front passed to the listener: the task as taskOf reads it,
// with the holder the listener's answer names and the event id of the message it stored ("" for a
// repeat of a key the holder holds, and both "" for a publish it refused), the delivery the task
// takes the place of and the launch generation it went to, as its payload names them
// (supervise's Delivery.Replaces, taskPayload), the status the listener answered, whether it
// marked the publish a repeat, and when the front took it.
type paneTask struct {
	rigTask
	Replaces   string
	Generation uint64
	Status     int
	Duplicate  bool
	At         time.Time
}

// startPaneEnvoy starts a natsd and the listener on it, with their logs in logs, and the front in
// front of the listener and notices (paneEnvoyOn). Call it before the daemon boots.
func startPaneEnvoy(t *testing.T, logs string, notices *noticeListener) *paneEnvoy {
	t.Helper()
	natsURL := startSessionsNATS(t, logs)
	return paneEnvoyOn(t, startSessionsListener(t, logs, natsURL), natsURL, notices)
}

// sharedPaneEnvoy is the paneEnvoy of a daemon whose runtime tells every pane the daemon's own
// envoy_url and its own nats_urls: the listener runs on natsURL, the daemon's broker, which every
// pane reaches, and the front serves the panes too.
func sharedPaneEnvoy(t *testing.T, logs, natsURL string, notices *noticeListener) *paneEnvoy {
	t.Helper()
	e := paneEnvoyOn(t, startSessionsListener(t, logs, natsURL), natsURL, notices)
	target, err := url.Parse(e.listener)
	if err != nil {
		t.Fatalf("read the listener's URL %q: %v", e.listener, err)
	}
	e.panes = httputil.NewSingleHostReverseProxy(target)
	return e
}

// paneEnvoyOn is the front of a listener a proof runs already, at listener on natsURL, in front of
// that listener and notices; it serves until the test ends.
func paneEnvoyOn(t *testing.T, listener, natsURL string, notices *noticeListener) *paneEnvoy {
	t.Helper()
	e := &paneEnvoy{listener: listener, natsURL: natsURL, notices: notices, client: &http.Client{Timeout: 30 * time.Second}}
	front := httptest.NewServer(e)
	t.Cleanup(front.Close)
	e.url = front.URL
	return e
}

// usePaneEnvoy gives the proof its paneEnvoy (startPaneEnvoy), its logs beside the panes', and
// points the daemon and the runtime's panes at it. Call it once the runtime is built and before
// the daemon boots.
func (r *liveAgentProof) usePaneEnvoy() {
	r.t.Helper()
	r.envoy = startPaneEnvoy(r.t, filepath.Dir(r.rt.paneLogs), r.notices)
	r.cfg.EnvoyURL = r.envoy.url
	r.rt.envoyURL, r.rt.natsURLs = r.envoy.listener, []string{r.envoy.natsURL}
}

func (e *paneEnvoy) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || req.URL.Path != "/v1/messages/publish" {
		if e.panes != nil {
			e.panes.ServeHTTP(w, req)
			return
		}
		e.notices.ServeHTTP(w, req)
		return
	}
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var published listenerPublish
	if json.Unmarshal(body, &published) == nil {
		task, isTask := taskOf(published.Topic, published.Message, []byte(published.Payload), published.DedupeKey)
		if isTask && !e.drivenByTheProof(task.Claim) {
			e.publish(w, req, body, task, published.Payload)
			return
		}
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	e.notices.ServeHTTP(w, req)
}

// drivenByTheProof is whether a test made token's role a holder on the noticeListener
// (noticeListener.takeTasks): a session the proof plays itself, which takes its tasks there.
func (e *paneEnvoy) drivenByTheProof(token claim.Token) bool {
	e.notices.mu.Lock()
	defer e.notices.mu.Unlock()
	_, taken := e.notices.takers[token]
	return taken
}

// publish passes one task the daemon published to the listener, the body as the daemon sent it
// but with no bearer, since the run's listener takes no credential on its loopback port, and
// answers the daemon with the listener's status and body. A listener that cannot be reached is
// answered 502, which the daemon reads as a publish that failed and makes again.
func (e *paneEnvoy) publish(w http.ResponseWriter, req *http.Request, body []byte, task rigTask, payload string) {
	taken := paneTask{rigTask: task, At: time.Now()}
	var named struct {
		Replaces   string `json:"replaces"`
		Generation uint64 `json:"generation"`
	}
	_ = json.Unmarshal([]byte(payload), &named)
	taken.Replaces, taken.Generation = named.Replaces, named.Generation
	forward, err := http.NewRequestWithContext(req.Context(), http.MethodPost, e.listener+"/v1/messages/publish", bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	forward.Header.Set("Content-Type", "application/json")
	response, err := e.client.Do(forward)
	if err != nil {
		taken.Status = http.StatusBadGateway
		e.record(taken)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		taken.Status = http.StatusBadGateway
		e.record(taken)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	taken.Status = response.StatusCode
	if response.StatusCode == http.StatusOK {
		var stored struct {
			Holder    string `json:"holder"`
			EventID   string `json:"event_id"`
			Duplicate bool   `json:"duplicate"`
		}
		if json.Unmarshal(answer, &stored) == nil {
			taken.Holder, taken.Duplicate = stored.Holder, stored.Duplicate
			if !stored.Duplicate {
				taken.EventID = stored.EventID
			}
		}
	}
	e.record(taken)
	if kind := response.Header.Get("Content-Type"); kind != "" {
		w.Header().Set("Content-Type", kind)
	}
	w.WriteHeader(response.StatusCode)
	_, _ = w.Write(answer)
}

func (e *paneEnvoy) record(task paneTask) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.tasks = append(e.tasks, task)
}

// tasksTo is every task the daemon published to token's role through the listener, answered or
// not, in the order the front took them.
func (e *paneEnvoy) tasksTo(token claim.Token) []paneTask {
	e.mu.Lock()
	defer e.mu.Unlock()
	var sent []paneTask
	for _, task := range e.tasks {
		if task.Claim == token {
			sent = append(sent, task)
		}
	}
	return sent
}

// ---- the model stand-ins -------------------------------------------------------------------------

// standinModelID is the model id every stand-in serves, under its own provider name.
const standinModelID = "-model"

// standinModel is the one model a stand-in serves, as a selector.
func standinModel(provider string) string { return provider + "/" + provider + standinModelID }

// standinProviderEntry is the models.yml entry of the stand-in provider name at baseURL: its one
// model, standinModel(name), with a context window a composed role prompt fits in, and declared to
// take text input alone where inputText says so.
func standinProviderEntry(name, baseURL string, inputText bool) string {
	input := ""
	if inputText {
		input = "        input: [text]\n"
	}
	return fmt.Sprintf("  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
		"    models:\n      - id: %s\n        name: %s\n%s        contextWindow: 200000\n        maxTokens: 8192\n",
		name, baseURL, name+standinModelID, name, input)
}

// modelStandin is what both proofs' provider endpoints hold: the provider name the run's
// models.yml gives this one, the URL a pane reaches it at, and the body of every model request
// it has answered, which a step counts. The handler is the proof's own and reads each request
// through take.
type modelStandin struct {
	name string
	url  string

	mu       sync.Mutex
	requests []string
}

// serve starts handler as this stand-in's endpoint, closed when the test ends, and records the
// URL the run's models.yml gives the provider.
func (s *modelStandin) serve(t *testing.T, handler http.Handler) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	s.url = server.URL
}

// take answers model listings and returns the body of each POST to its handler. The request log
// keeps only model calls, because a token-count request can carry the same prompt as a turn.
func (s *modelStandin) take(w http.ResponseWriter, req *http.Request) (string, bool) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return "", false
	}
	raw, _ := io.ReadAll(req.Body)
	body := string(raw)
	if strings.HasSuffix(req.URL.Path, "/v1/messages") || strings.HasSuffix(req.URL.Path, "/v1/chat/completions") {
		s.mu.Lock()
		s.requests = append(s.requests, body)
		s.mu.Unlock()
	}
	return body, true
}

// count is how many model requests the stand-in has answered.
func (s *modelStandin) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

// requestsHolding counts model turns whose prompt carries marker.
func (s *modelStandin) requestsHolding(marker string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := 0
	for _, body := range s.requests {
		if requestCarriesPrompt(body, marker) {
			held++
		}
	}
	return held
}

// ---- the answers both proofs' stand-ins write ------------------------------------------------------

// writeOverloaded answers one model request 529 with `retry-after: 3600`. The header is over the
// Oh My Pi client's own cap for a retry delay (maxRetryDelayMs, 60 s), which declines the retry
// and surfaces the status untouched (@oh-my-pi/pi-ai src/providers/anthropic-client.ts), so one
// of the daemon's sends is one request here and the turn ends in a provider error rather than
// after a round of the host's own retries.
func writeOverloaded(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", "3600")
	w.WriteHeader(529)
	_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
}

// writeInvalidRequest answers one model request 400 with body, which carries an
// `invalid_request_error`: no word of such a body is one Oh My Pi reads as transient, so the turn
// error is reported `retryable: false` with status 400 and is retried by nobody. A 5xx is retried
// instead, by the summarizer until the daemon's own ten-minute bound runs out, which is why a
// refused summary is a client error here too. Each proof passes the body its own live run has
// measured: the retry proof's malformed provider the bare object, and a pane of the compaction
// proof Anthropic's error envelope (anthropicRefusal).
func writeInvalidRequest(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_, _ = io.WriteString(w, body)
}

// anthropicRefusal is Anthropic's own error envelope around an `invalid_request_error` of
// message, which is the shape a request to an `anthropic-messages` provider is refused in.
func anthropicRefusal(message string) string {
	return fmt.Sprintf(`{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, message)
}

// streamAnthropicText answers one Anthropic Messages request with a single text block, as
// modelfake writes it.
func streamAnthropicText(w http.ResponseWriter, provider, text string) {
	streamAnthropicBlocks(w, provider+standinModelID, "end_turn", anthropicText(text))
}

// anthropicBlock is one content block of a stand-in's answer: what it adds to the turn modelfake
// writes.
type anthropicBlock func(*modelfake.Turn)

// anthropicText is one text block.
func anthropicText(text string) anthropicBlock {
	return func(turn *modelfake.Turn) { turn.Text += text }
}

// anthropicToolUse is one call of the tool name. Its id is id and its input is input.
func anthropicToolUse(id, name string, input map[string]any) anthropicBlock {
	arguments, _ := json.Marshal(input)
	return func(turn *modelfake.Turn) {
		turn.Calls = append(turn.Calls, modelfake.Call{ID: id, Name: name, Input: string(arguments)})
	}
}

// standinResponses is the counter standinResponseID raises, one for the whole process.
var standinResponses atomic.Uint64

// standinResponseID is an id no other call of it answers, for a tool call a stand-in makes.
func standinResponseID() string {
	return "msg_standin_" + strconv.FormatUint(standinResponses.Add(1), 10)
}

// streamAnthropicBlocks answers one Anthropic Messages request with one response of blocks, as
// modelfake writes it: an opening event carrying an id of its own (each response of any stand-in
// its own) and the model served, then the text, then each tool call, and the stop. A text block
// ends the turn (streamAnthropicText). A tool_use block stops for tool_use, which has the host run
// the tool and send its result in the next request (streamAnthropicToolUse). served is the model
// the answer names. It is the model the request asked for in every proof but one. The exception is
// the capture that measures what a transcript holds of a model that never answered.
//
// It answers the id it wrote, which a stand-in that keeps a list of the responses it served
// needs. A reader of a transcript counts one call for each id. So that list and the transcript
// are joined by it. A caller with no such list, streamAnthropicText and streamAnthropicToolUse
// among them, calls this as a statement and drops the id.
func streamAnthropicBlocks(w http.ResponseWriter, served, stop string, blocks ...anthropicBlock) string {
	stream := anthropicHead(w, served)
	anthropicTail(stream, stop, blocks...)
	return stream.ID()
}

// anthropicHead opens a streamed answer of the model served through its opening event
// (modelfake.Open). A stand-in that holds an answer open between its start and its blocks writes
// the two halves itself (anthropicTail).
func anthropicHead(w http.ResponseWriter, served string) *modelfake.Stream {
	return modelfake.Open(w, modelfake.Anthropic, served, modelfake.Usage{Input: 1000})
}

// anthropicTail writes the rest of an answer anthropicHead opened: its blocks, then the stop.
func anthropicTail(stream *modelfake.Stream, stop string, blocks ...anthropicBlock) {
	turn := modelfake.Turn{Stop: stop, Usage: modelfake.Usage{Output: 16}}
	for _, block := range blocks {
		block(&turn)
	}
	stream.Finish(turn)
}

// streamAnthropicToolUse answers one Anthropic Messages request with a single call of the tool
// name (anthropicToolUse), and a message that stops for tool_use.
func streamAnthropicToolUse(w http.ResponseWriter, provider, id, name string, input map[string]any) {
	streamAnthropicBlocks(w, provider+standinModelID, "tool_use", anthropicToolUse(id, name, input))
}

// ---- the overlays a pane is told through PI_CONFIG_FILES -------------------------------------------

func writeProofFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// writeRoleOverlay writes one claim's own pane overlay (`role_config_files`): the single model
// that claim's stand-in serves, for every model role, so no role of the session reaches a model
// the run answers nothing for and the claim's chain has no fallback below it. The operator's own
// overlay, which every pane names before this one, is each proof's own, since the two set
// different keys in it.
func writeRoleOverlay(t *testing.T, path, model string) {
	t.Helper()
	var body strings.Builder
	body.WriteString("# The role's own pane overlay (role_config_files): one model, so its chain has no fallback.\nmodelRoles:\n")
	for _, role := range []string{"default", "smol", "slow", "vision", "plan", "commit", "tiny", "task", "advisor", "review", "oracle", "deep"} {
		fmt.Fprintf(&body, "  %s: %s\n", role, model)
	}
	writeProofFile(t, path, body.String())
}

// ---- the daemon's log as a step reads it back ----------------------------------------------------

// loggedRecord is one record the daemon wrote, as a step reads it back: the message, its
// attributes decoded from JSON, and the moment it was written.
type loggedRecord struct {
	Message string
	Attrs   map[string]any
	at      time.Time
}

// recordingLog is the daemon's own log handler with every record also kept in memory, so a step
// can read what the daemon decided and when. The records still go wherever liveProof.log() sends
// them, which is the script's evidence file. A handler the daemon derives with WithAttrs or
// WithGroup is another recordingLog over the derived inner handler, keeping its records on the
// same keptRecords and carrying the derivation's attributes, so a step reads a claim's `claim`
// attribute whether the daemon set it per record or on the logger.
type recordingLog struct {
	*keptRecords
	inner slog.Handler
	attrs []slog.Attr
}

// keptRecords is the records the root handler and every handler derived from it share.
type keptRecords struct {
	mu      sync.Mutex
	records []loggedRecord
}

func newRecordingLog(logger *slog.Logger) *recordingLog {
	return &recordingLog{keptRecords: &keptRecords{}, inner: logger.Handler()}
}

func (l *recordingLog) Enabled(context.Context, slog.Level) bool { return true }

func (l *recordingLog) Handle(ctx context.Context, record slog.Record) error {
	kept := loggedRecord{Message: record.Message, Attrs: map[string]any{}, at: time.Now()}
	for _, attr := range l.attrs {
		kept.Attrs[attr.Key] = decodeAttr(attr.Value)
	}
	record.Attrs(func(attr slog.Attr) bool {
		kept.Attrs[attr.Key] = decodeAttr(attr.Value)
		return true
	})
	l.mu.Lock()
	l.records = append(l.records, kept)
	l.mu.Unlock()
	if l.inner.Enabled(ctx, record.Level) {
		return l.inner.Handle(ctx, record)
	}
	return nil
}

// decodeAttr is one attribute as a step compares it: a number as float64, whatever its Go type, so
// a step's own literal need not match the daemon's; a duration and every other value as the text
// the log shows.
func decodeAttr(value slog.Value) any {
	switch value.Kind() {
	case slog.KindInt64:
		return float64(value.Int64())
	case slog.KindUint64:
		return float64(value.Uint64())
	case slog.KindFloat64:
		return value.Float64()
	case slog.KindBool:
		return value.Bool()
	case slog.KindString:
		return value.String()
	default:
		return value.String()
	}
}

func (l *recordingLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &recordingLog{keptRecords: l.keptRecords, inner: l.inner.WithAttrs(attrs),
		attrs: append(append([]slog.Attr{}, l.attrs...), attrs...)}
}

func (l *recordingLog) WithGroup(name string) slog.Handler {
	return &recordingLog{keptRecords: l.keptRecords, inner: l.inner.WithGroup(name), attrs: l.attrs}
}

func (l *recordingLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.records)
}

func (l *recordingLog) matching(want func(loggedRecord) bool) []loggedRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	var matched []loggedRecord
	for _, kept := range l.records {
		if want(kept) {
			matched = append(matched, kept)
		}
	}
	return matched
}

// firstAfter is the first record written after the first from, matching want.
func (l *recordingLog) firstAfter(from int, want func(loggedRecord) bool) *loggedRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := from; i < len(l.records); i++ {
		if want(l.records[i]) {
			kept := l.records[i]
			return &kept
		}
	}
	return nil
}
