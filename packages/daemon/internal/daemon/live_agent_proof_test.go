//go:build e2e

// What the eight live proofs that drive real Oh My Pi panes share below the daemon: the constants
// each reads off the daemon, the run each one is (liveAgentProof) with its reads of a claim, of a
// pane and of the daemon's own log, the `legion` binary, the plugins and the pane listener a run
// builds before the daemon boots, the model stand-in each pane talks to, the
// provider answers those stand-ins write, the overlay writers that point a pane at one, and the
// log handler those reads of the daemon's own decisions go through. The eight are
// provider_error_retry_live_test.go, the driver of scripts/e2e/provider-error-retry.sh,
// claim_compaction_live_test.go, the driver of scripts/e2e/claim-compaction.sh,
// role_prompt_rule_live_test.go, the driver of scripts/e2e/role-prompt-rule.sh,
// late_completion_live_test.go, the driver of scripts/e2e/late-completion.sh,
// busy_relaunch_live_test.go, the driver of scripts/e2e/busy-relaunch-delivery.sh,
// adoption_delivery_live_test.go, the driver of scripts/e2e/adoption-delivery.sh,
// turn_hold_delivery_live_test.go, the driver of scripts/e2e/turn-hold-delivery.sh, and
// long_hold_told_live_test.go, the driver of scripts/e2e/long-hold-told.sh. What belongs to one
// proof stays in that proof's own file: its issues and their seed, its steps, and the Oh My Pi
// profile and operator overlay its panes run under. The last three share more, since in each the
// roles of an issue work that issue's one jj workspace, whose phase tasks the pane's own shim
// adopts (adoptionProof): the seeding, the clones and the workspaces, the profile and the
// overlays, the stand-in, the steps their checks run as, and, for the turn-hold and long-hold
// proofs, the reads of a tester's phase task held behind the implementer's turn.
//
// A stand-in's handler belongs to the proof that decides an answer with it. Seven proofs decide
// answers, through five handlers: the retry proof's three stand-ins answer by the provider name
// each is given in the run's models.yml, the compaction proof's four answer by what the step
// before them set, a turn's request apart from a compaction's summary request, the
// late-completion proof's two answer the turn a step armed with a call of the `legion` tool and
// that tool's result with a WAITING line, the busy-relaunch proof's five answer what a step
// scripted in front of the compaction proof's paneStandin (scriptedStandin), and the adoption,
// turn-hold and long-hold proofs' stand-ins answer a turn with text until a step holds the turns
// that carry a word, answering them 529 or keeping their stream open until the step ends it
// (adoptionStandin). The prompt-rule proof decides nothing by an answer and writes no handler of
// its own: its two stand-ins are paneStandin at its default, which answers every turn alike. What
// every proof holds in common is here: the HTTP server, the bodies they were sent, and the
// answers they write — the overloaded status, a refused request, the Messages stream of one
// block, the text of a turn that ends or a tool call, which the late-completion and busy-relaunch
// proofs make (streamAnthropicToolUse), and a Messages stream kept open with pings
// (keepAnthropicStream).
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

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"

	"github.com/sjawhar/envoy/testcheckout"
)

// ---- the constants every proof reads -------------------------------------------------------------

// liveOmpPathEnv names the Oh My Pi every pane of every such proof runs. It is the pod's own build,
// which is the fleet's pin rather than this branch's fetch, so a proof prints which build it
// ran. Unset, the driver skips rather than guess one, as each proof's script refuses to start
// without it.
const liveOmpPathEnv = "LEGION_OMP_PATH"

// providerErroredMessage is the daemon's own line for a turn that ended in a provider error
// (supervise's providerErrored), the record a step reads the reported fields off.
const providerErroredMessage = "supervise: the turn this task's prompt ran ended in a provider error; the task is kept and sent again"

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
// lateCompletionLive (late_completion_live_test.go), busyRelaunchLive
// (busy_relaunch_live_test.go), staleBackgroundLive (stale_plugin_background_live_test.go), and
// adoptionDeliveryLive (adoption_delivery_live_test.go), turnHoldDeliveryLive
// (turn_hold_delivery_live_test.go) and longHoldToldLive (long_hold_told_live_test.go) through
// adoptionProof, are each one, so the nine proofs read a claim, deliver a task, wait for a pane
// and run `legion claims` the same way.
type liveAgentProof struct {
	liveProof
	rt     *localRuntime
	daemon *recordingLog
	legion string
	omp    string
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
	r.t.Fatalf("the daemon holds no claim %s; it holds %d", token, len(list.Claims))
	return api.OperatorClaim{}
}

// deliver gives the claim one task of the operator's own, which carries no phase, through the
// route `legion claims deliver` posts to.
func (r *liveAgentProof) deliver(token claim.Token, task string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: task}, true)
	if status != http.StatusOK {
		r.t.Fatalf("deliver %q to %s = %d %s, want 200", task, token, status, body)
	}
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
	cmd := exec.Command(r.legion, full...)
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
// `legion` built here. proofDeclaredLegionEnv is a Bazel test's: the runfile of the
// //packages/daemon/cmd/legion its target declares (testbin.Runfile).
const (
	proofCheckoutEnv       = "LEGION_E2E_CHECKOUT_ROOT"
	proofLegionEnv         = "LEGION_E2E_LEGION_BINARY"
	proofDeclaredLegionEnv = "LEGION_TEST_BUILD_LEGION"
)

// proofCheckoutRoot is the repository this driver was built from, found from this file's own
// compiled path: the driver runs from a temporary directory, so nothing about its working
// directory names the checkout. A driver run on another machine is told its checkout through
// proofCheckoutEnv. Under Bazel the compiled path is relative to the workspace
// (rules_go trims it), so it names no directory, and the root is four directories above the
// checkout's directory of this package (testcheckout): the tree of the target's declared files
// where it names source_tree. The root holds .bazelversion, which every checkout holds and every
// Bazel test declares (//:bazel_pins).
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
	if _, err := os.Stat(filepath.Join(root, ".bazelversion")); err != nil {
		t.Fatalf("%s is not the checkout root: %v", root, err)
	}
	return root
}

// buildProofLegion builds the `legion` every pane's shim and every operator command of a live
// proof is, from this checkout, or takes the one a Bazel test declares (proofDeclaredLegionEnv)
// or a build Job built from it (proofLegionEnv).
func buildProofLegion(t *testing.T, root, work string) string {
	t.Helper()
	binary := filepath.Join(work, "legion")
	prebuilt, _, err := testbin.Runfile(proofDeclaredLegionEnv)
	if err != nil {
		t.Fatal(err)
	}
	if prebuilt == "" {
		prebuilt = os.Getenv(proofLegionEnv)
	}
	if prebuilt != "" {
		body, err := os.ReadFile(prebuilt)
		if err != nil {
			t.Fatalf("the prebuilt legion %s cannot be read: %v", prebuilt, err)
		}
		if err := testexec.WriteFile(binary, body, 0o755); err != nil {
			t.Fatalf("copy %s to %s: %v", prebuilt, binary, err)
		}
		return binary
	}
	build := exec.Command("go", "build", "-o", binary, "./cmd/legion")
	build.Dir = filepath.Join(root, "packages", "daemon")
	build.Env = append(os.Environ(), "GOFLAGS=")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build legion from %s: %v\n%s", build.Dir, err, out)
	}
	return binary
}

// installProofPlugins packs this checkout's two Oh My Pi plugins as the release packs them
// (scripts/e2e/lib/pack-plugin.sh) and installs each into the run's own profile under its own
// HOME, as scripts/e2e/lib/install-plugin-profile.sh does for a stage proof — through the Oh My Pi
// the run's panes run rather than a mise pin, since a pod on a worker image from before
// dispatch://INFRA-3257 has no mise, and the mise of an image since then holds no Oh My Pi until it
// downloads one from GitHub. A Bazel test takes each tarball its target built with that script
// (declaredPack) rather than pack one. The profile's natives are linked from the shared cache, so
// no pane downloads a native module.
func installProofPlugins(t *testing.T, root, work, home, profile, omp string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".omp"), 0o700); err != nil {
		t.Fatalf("make the run's Oh My Pi home %s: %v", home, err)
	}
	t.Cleanup(func() { takeDownOmpHome(t, home) })
	testbin.OMPHome(t, omp, home)
	for _, pkg := range []string{"pi-envoy", "pi-legion"} {
		tarball := declaredPack(t, pkg)
		if tarball == "" {
			packed := filepath.Join(work, "pack-"+pkg)
			pack := exec.Command("bash", filepath.Join(root, "scripts", "e2e", "lib", "pack-plugin.sh"), pkg, packed)
			pack.Dir = root
			out, err := pack.Output()
			if err != nil {
				// Output keeps the script's stderr in the exit error alone; it holds the cause.
				var exited *exec.ExitError
				if errors.As(err, &exited) {
					t.Fatalf("pack %s: %v\n%s", pkg, err, exited.Stderr)
				}
				t.Fatalf("pack %s: %v", pkg, err)
			}
			tarball = strings.TrimSpace(string(out))
		}
		dest := filepath.Join(work, pkg)
		if err := os.MkdirAll(dest, 0o700); err != nil {
			t.Fatal(err)
		}
		unpack := exec.Command("tar", "xzf", tarball, "-C", dest, "--strip-components=1")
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

// newPaneListener is the Envoy listener a pane is told through ENVOY_URL, and answers the URL of
// it. A pane's plugin registers its session with the listener and claims its role topic
// (pi-shared's legion-claim-core, between claims/register and claims/ready), and a claim boot
// whose role claim is refused stops the agent, so the pane needs a listener that answers those
// calls — the fixture's noticeListener, which the daemon itself publishes its notices to, serves
// the publish route alone and 404s the rest. It answers as the plugins' own pane harness does
// (packages/pi-shared/test/omp-harness.ts, runLegionPane's stand-in): the session, a machine and
// no topics, for every path, and on `/v1/interests/subscribe` the consumer delivery too
// (paneListenerDelivery), which the plugin refuses a registration without.
//
// Nothing the proof reads comes from here, and no frame is relayed on that subject. What an
// architect or the controller is told is read from the daemon's own listener, which is the
// fixture's and another server.
func newPaneListener(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(paneListenerHandler())
	t.Cleanup(server.Close)
	return server.URL
}

// paneListenerHandler is newPaneListener's answer to every call, and envoyFront's to every call of
// a session.
func paneListenerHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var sent struct {
			SessionID string `json:"session_id"`
			Dir       string `json:"dir"`
		}
		if body, err := io.ReadAll(req.Body); err == nil {
			_ = json.Unmarshal(body, &sent)
		}
		// The plugin reads an answer whose dir is no string as a refusal, so every answer carries
		// one: the directory the caller named, and the root for a call that named none.
		dir := sent.Dir
		if dir == "" {
			dir = "/"
		}
		answer := map[string]any{
			"session_id": sent.SessionID,
			"machine_id": "live-agent-proof",
			"dir":        dir,
			"topics":     []string{},
		}
		if req.URL.Path == "/v1/interests/subscribe" {
			answer["delivery"] = paneListenerDelivery(sent.SessionID)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})
}

// envoyFront is Envoy's listener at the one envoy_url a deployment tells its daemon and its
// sessions alike, as the tmux runtime tells every pane and the Sandbox runtime every pod the
// daemon's own: the daemon's publishes (POST /v1/messages/publish) and every read of a role's
// holder (GET /v1/roles/<role>) are answered as the noticeListener answers them, and every other
// call, a session's, as paneListenerHandler answers a pane, after the role a session sets (POST
// /v1/roles/set) is recorded on the noticeListener, so a read of that role names its holder. It
// routes by path, the listener's own contract, so a client that names itself differently is
// routed alike. stale_plugin_background_live_test.go and stale_plugin_no_install_kind_live_test.go
// each serve one.
type envoyFront struct {
	notices *noticeListener
}

func (e envoyFront) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if (req.Method == http.MethodPost && req.URL.Path == "/v1/messages/publish") ||
		(req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/roles/")) {
		e.notices.ServeHTTP(w, req)
		return
	}
	body, _ := io.ReadAll(req.Body)
	if req.Method == http.MethodPost && req.URL.Path == "/v1/roles/set" {
		var set struct {
			SessionID string `json:"session_id"`
			Role      string `json:"role"`
		}
		if json.Unmarshal(body, &set) == nil && set.Role != "" && set.SessionID != "" {
			e.notices.holds(set.Role, set.SessionID)
		}
	}
	req.Body = io.NopCloser(bytes.NewReader(body))
	paneListenerHandler().ServeHTTP(w, req)
}

// paneListenerDelivery is the `delivery` the pane listener answers a registration with: the
// session's own relay subject, as every stand-in listener of the plugins builds it
// (packages/envoy-client/test/subscribe-answer.ts, consumerDelivery, with omp-harness.ts's
// stream id). Since the core receive path was removed (#2603), the plugin refuses a registration
// answered without one (packages/envoy-client/src/transport.ts, parseSubscribeAnswer), and the
// claim boot that registration belongs to exits the pane before its claim is ready. The mode and
// the subject's prefix are the idle rig's constants (idle_rig_agent_test.go), which say whose
// they are. Nothing is published to the subject: what the proof reads comes from the daemon's own
// listener.
func paneListenerDelivery(sessionID string) map[string]any {
	return map[string]any{
		"mode":      idleRigDeliveryConsumer,
		"subject":   idleRigDeliverSubjectPrefix + sessionID,
		"stream_id": "standin-stream",
		"gap":       false,
	}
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

// take is what a stand-in's handler does with a request before it answers it: a request that is
// no model call at all — Oh My Pi lists a provider's models with a GET — is answered an empty
// listing here and take says there is nothing to answer; every other request has its body read
// and recorded, and the handler answers that body.
func (s *modelStandin) take(w http.ResponseWriter, req *http.Request) (string, bool) {
	if req.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[]}`)
		return "", false
	}
	body, _ := io.ReadAll(req.Body)
	s.mu.Lock()
	s.requests = append(s.requests, string(body))
	s.mu.Unlock()
	return string(body), true
}

// count is how many model requests the stand-in has answered.
func (s *modelStandin) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

// requestsHolding is how many of them carried marker, which is how many of them are a turn of the
// task rather than one of Oh My Pi's own side requests.
func (s *modelStandin) requestsHolding(marker string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	held := 0
	for _, body := range s.requests {
		if strings.Contains(body, marker) {
			held++
		}
	}
	return held
}

// bodiesHolding is every recorded request body that carries marker, oldest first.
func (s *modelStandin) bodiesHolding(marker string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var bodies []string
	for _, body := range s.requests {
		if strings.Contains(body, marker) {
			bodies = append(bodies, body)
		}
	}
	return bodies
}

// ---- the answers both proofs' stand-ins write ------------------------------------------------------

// writeOverloaded answers one model request 529 with `retry-after: 3600`. The header is over the
// Oh My Pi client's own cap for a retry delay (maxRetryDelayMs, 60 s), which declines the retry
// and surfaces the status untouched (@oh-my-pi/pi-ai src/providers/anthropic-client.ts), so one
// of the daemon's sends is one request here and the turn ends in a provider error rather than
// after a round of the host's own retries.
func writeOverloaded(w http.ResponseWriter) { writeOverloadedAfter(w, "3600") }

// writeOverloadedAfter is writeOverloaded with retryAfter, a count of seconds, as the
// `retry-after` header. One under the Oh My Pi client's cap is a delay the client waits out before
// it sends the same request again, within the same run and whatever `retry.enabled` says, so the
// agent's turn goes on (turn_hold_delivery_live_test.go's refused-loop-holds).
func writeOverloadedAfter(w http.ResponseWriter, retryAfter string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", retryAfter)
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

// streamAnthropicText answers one Anthropic Messages request with a single text block, in the
// events the plugins' own pane harness scripts (packages/pi-shared/test/omp-harness.ts:383-448,
// `messageStream`).
func streamAnthropicText(w http.ResponseWriter, provider, text string) {
	streamAnthropicBlocks(w, provider+standinModelID, "end_turn", anthropicText(text))
}

// anthropicBlock is one content block of a stand-in's answer, as that harness's `messageStream`
// writes either kind of block. It holds the JSON the block opens as, and the one delta that
// writes it whole.
type anthropicBlock struct {
	open, delta string
}

// anthropicText is one text block.
func anthropicText(text string) anthropicBlock {
	return anthropicBlock{open: `{"type":"text","text":""}`, delta: fmt.Sprintf(`{"type":"text_delta","text":%q}`, text)}
}

// anthropicToolUse is one call of the tool name, as the plugins' own pane harness scripts one
// (packages/pi-shared/test/omp-harness.ts, messageStream's tool_use arm). Its id is id and its
// input is input. The block opens with an empty input, and one input_json_delta carries the whole
// input.
func anthropicToolUse(id, name string, input map[string]any) anthropicBlock {
	arguments, _ := json.Marshal(input)
	open, _ := json.Marshal(map[string]any{"type": "tool_use", "id": id, "name": name, "input": map[string]any{}})
	delta, _ := json.Marshal(map[string]string{"type": "input_json_delta", "partial_json": string(arguments)})
	return anthropicBlock{open: string(open), delta: string(delta)}
}

// standinResponses is the counter standinResponseID raises, one for the whole process. The live
// proofs run their stand-ins in parallel, and an id is read back across them.
var standinResponses atomic.Uint64

// standinResponseID is the id of the next response any stand-in of this package writes, each one
// its own. A reader of a transcript tells one response from the next by this id and counts a call
// for each. So two responses under one id would be counted as one call.
func standinResponseID() string {
	return "msg_standin_" + strconv.FormatUint(standinResponses.Add(1), 10)
}

// streamAnthropicBlocks answers one Anthropic Messages request with one response of blocks. First
// comes a message_start carrying an id of its own and the model served. Then each block is opened
// and written whole at its own index, and the message stops for stop. A text block ends the turn
// (streamAnthropicText). A tool_use block stops for tool_use, which has the host run the tool and
// send its result in the next request (streamAnthropicToolUse). served is the model the answer
// names. It is the model the request asked for in every proof but one. The exception is the
// capture that measures what a transcript holds of a model that never answered.
//
// It answers the id it wrote, which a stand-in that keeps a list of the responses it served
// needs. A reader of a transcript counts one call for each id. So that list and the transcript
// are joined by it. A caller with no such list, streamAnthropicText and streamAnthropicToolUse
// among them, calls this as a statement and drops the id.
func streamAnthropicBlocks(w http.ResponseWriter, served, stop string, blocks ...anthropicBlock) string {
	event, id := anthropicHead(w, served)
	anthropicTail(event, stop, blocks...)
	return id
}

// anthropicHead opens a streamed answer of the model served through its message_start, under an
// id of its own (standinResponseID), and answers the writer of its later events and that id. A
// stand-in that holds an answer open between its start and its blocks writes the two halves
// itself (anthropicTail).
func anthropicHead(w http.ResponseWriter, served string) (func(name, data string), string) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	event := func(name, data string) {
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
		if flusher != nil {
			flusher.Flush()
		}
	}
	id := standinResponseID()
	event("message_start", fmt.Sprintf(`{"type":"message_start","message":{"id":%q,"type":"message","role":"assistant",`+
		`"model":%q,"content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":1000,"output_tokens":1}}}`,
		id, served))
	return event, id
}

// anthropicTail writes the rest of an answer anthropicHead opened: each block opened and written
// whole at its own index, then the stop.
func anthropicTail(event func(name, data string), stop string, blocks ...anthropicBlock) {
	for index, block := range blocks {
		event("content_block_start", fmt.Sprintf(`{"type":"content_block_start","index":%d,"content_block":%s}`, index, block.open))
		event("content_block_delta", fmt.Sprintf(`{"type":"content_block_delta","index":%d,"delta":%s}`, index, block.delta))
		event("content_block_stop", fmt.Sprintf(`{"type":"content_block_stop","index":%d}`, index))
	}
	event("message_delta", fmt.Sprintf(`{"type":"message_delta","delta":{"stop_reason":%q,"stop_sequence":null},"usage":{"output_tokens":16}}`, stop))
	event("message_stop", `{"type":"message_stop"}`)
}

// standinPingInterval is how often a stream a stand-in keeps open writes a ping
// (keepAnthropicStream): far inside the 300 s or so that the Oh My Pi build measured in
// scripts/e2e/docs/turn-hold-delivery.md waited for a stream's next event before it gave the
// request up. The build under test can differ, so a proof that relies on the stream reads that
// it is still open (streamOpen).
const standinPingInterval = 15 * time.Second

// keepAnthropicStream answers one Anthropic Messages request with a stream it keeps open: a
// message_start, then a ping every standinPingInterval, until end is closed, when it writes the
// rest of a message of one text block of text, stopped for end_turn, as streamAnthropicText
// writes it. served is the model the answer names. A request its client gives up first ends the
// stream with nothing more written.
func keepAnthropicStream(w http.ResponseWriter, req *http.Request, served, text string, end <-chan struct{}) {
	event, _ := anthropicHead(w, served)
	ping := time.NewTicker(standinPingInterval)
	defer ping.Stop()
	for {
		select {
		case <-ping.C:
			event("ping", `{"type":"ping"}`)
		case <-end:
			anthropicTail(event, "end_turn", anthropicText(text))
			return
		case <-req.Context().Done():
			return
		}
	}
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
	return l.matchingFrom(0, want)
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

// matchingFrom is every record written from the mark from on that matches want, oldest first: a
// count of what the daemon wrote after a step's own act.
func (l *recordingLog) matchingFrom(from int, want func(loggedRecord) bool) []loggedRecord {
	l.mu.Lock()
	defer l.mu.Unlock()
	var matched []loggedRecord
	for i := from; i < len(l.records); i++ {
		if want(l.records[i]) {
			matched = append(matched, l.records[i])
		}
	}
	return matched
}

// countFrom is how many records written from the mark from on match want, counted where they
// stand rather than copied out.
func (l *recordingLog) countFrom(from int, want func(loggedRecord) bool) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for i := from; i < len(l.records); i++ {
		if want(l.records[i]) {
			n++
		}
	}
	return n
}

// keep appends one record its caller decoded itself: a line of a daemon that runs as a process of
// its own, whose log reaches the proof as text rather than through this handler
// (stale_plugin_background_live_test.go's daemonLogTap).
func (l *recordingLog) keep(record loggedRecord) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.records = append(l.records, record)
}

// ---- the proofs whose issues' roles share a jj workspace -----------------------------------------

// adoptionNextSweep is how soon after its cause is gone a task must reach its send: a few of the
// local runtime's two-second sweeps (localObserveInterval), an adoption already running when the
// cause went, and the adoption's own jj commands, on a loaded runner.
const adoptionNextSweep = 20 * time.Second

// The daemon's own lines the proofs below read (internal/supervise), and the clause of its notice
// of a long hold (internal/daemon), beside idleRigAdoptedLine, an adoption the shim answered ok.
const (
	// adoptionHeldMessage is a phase task held behind another claim of its issue in a turn
	// (supervise's sendPending), written at each decision that holds it, with `claim` the held
	// claim's and `inTurn` the claim in the turn (supervise's adoptionHeldByTurn).
	adoptionHeldMessage = "supervise: a claim of this issue is in a turn; the phase task waits rather than adopt or start the working copy they share"
	// adoptionTurnEndedMessage is the end of a claim's turn (supervise's turnEndedLine), the pair
	// of turnStartedLine's. A producer's report of how a turn ended is written under the same
	// message, with the report's `sequence` and `refused` (supervise's turnOutcome).
	adoptionTurnEndedMessage = "supervise: a turn ended"
	// longHoldToldMessage is the Warn line of a hold that has lasted more than ten minutes
	// (supervise's heldBehindIssue, issueHoldTold), written once for the hold, with `claim` the
	// held claim's, `delivery` its task's, `issue`, `holder` the claim in the turn and `heldBy`
	// what holds it.
	longHoldToldMessage = "supervise: a phase task has waited more than 10 minutes behind another claim of its issue in a turn; the issue's architect is told"
	// longHoldReason is the clause of the notice of such a hold (the daemon's issueHoldReason) that
	// tells it from every other `worker-stalled` notice an architect is told.
	longHoldReason = "behind another claim of its issue in a turn"
)

// adoptionProof is a liveAgentProof whose issues' roles each share one jj workspace, as a pod's
// roles do, and whose phase tasks the pane's own shim adopts over its worker stream
// (localRuntime.adoptWithin): the claims it seeds and each one's stand-in, the Oh My Pi home and
// profile every pane runs under, each issue's clone and workspace and the driver's own git and jj
// that make them, the API port held for every boot, the steps its checks run as, and the reads
// of a phase task held behind another claim's turn. adoptionDeliveryLive
// (adoption_delivery_live_test.go), turnHoldDeliveryLive (turn_hold_delivery_live_test.go) and
// longHoldToldLive (long_hold_told_live_test.go) are each one.
type adoptionProof struct {
	liveAgentProof
	// home and profile are the Oh My Pi home and profile every pane runs under. The driver's own
	// jj and git run under that home too, so they read the repository configuration the panes'
	// jj reads.
	home, profile string
	claims        []adoptionClaim
	stands        map[claim.Token]*adoptionStandin
	// fixture runs the driver's own git and jj (fixturegit.Isolated of home); jj and git are the
	// compiled ones of PATH, which it runs in place of a wrapper of the same name.
	fixture fixturegit.Runner
	jj, git string
	// workspaces is each issue's clone and the pane's workspace in it.
	workspaces map[string]adoptionWorkspace
	// root is the top-level test, whose life each daemon's is: a daemon a check boots must outlive
	// that check, which r.t is while it runs (step).
	root *testing.T
	// apiSocket is the daemon's API port, held from before the first boot until the test ends and
	// handed to each boot (heldSocketListen), so a daemon booted again serves where every pane was
	// told, and no other process takes the port between two boots.
	apiSocket *os.File
	// failedAt is the named assertion the running check failed at (fails), "" for none.
	failedAt string
}

// newAdoptionProof is the run over proof whose panes run omp, before it has seeded a claim, made
// a workspace or booted the daemon. t is the top-level test (root).
func newAdoptionProof(t *testing.T, proof liveProof, omp string) adoptionProof {
	return adoptionProof{
		liveAgentProof: liveAgentProof{liveProof: proof, omp: omp}, root: t,
		stands: map[claim.Token]*adoptionStandin{}, workspaces: map[string]adoptionWorkspace{},
	}
}

// adoptionClaim is one claim the proof seeds: its issue and role, the phase of the task its seed
// leaves pending on it ("" for a warm-up task of no phase), the stand-in its pane talks to, that
// task, and the word the task asks for, which tells the task's requests from every other.
type adoptionClaim struct {
	issue    string
	role     claim.Role
	phase    phase.Phase
	provider string
	task     string
	marker   string
}

// adoptionWorkspace is one issue's clone, a colocated jj repository whose own workspace the
// driver works in, and the pane's workspace in it, a git worktree of the clone at the runtime's
// working directory for the issue, with its jj name.
type adoptionWorkspace struct {
	clone, dir, name string
}

// overrides is the daemon the proof boots: the local runtime's own wiring (daemonOverrides), the
// API listener on the socket the driver holds for the whole run (apiSocket), and the workflow's
// App tokens stood in for by leases whose identity carries an email, which the adoption's frame
// needs (idleRigAppTokens). The clock is the real one.
func (r *adoptionProof) overrides() overrides {
	o := r.rt.daemonOverrides(r.rt)
	o.listen = heldSocketListen(r.apiSocket, r.cfg.Port)
	o.workflowTokens = idleRigAppTokens{workflowTokenRecorder: &workflowTokenRecorder{}}
	return o
}

// token is the claim token of role on issue, as the daemon spells it.
func (r *adoptionProof) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

// seededFor is the seeded claim of role on issue, and fails the run when the proof seeds none.
func (r *adoptionProof) seededFor(issue string, role claim.Role) adoptionClaim {
	r.t.Helper()
	for _, seeded := range r.claims {
		if seeded.issue == issue && seeded.role == role {
			return seeded
		}
	}
	r.t.Fatalf("this proof seeds no %s on %s", role, issue)
	return adoptionClaim{}
}

// adoptionsOf is how many times the daemon has adopted the working copy for token (an adoption the
// shim answered ok, idleRigAdoptedLine), across every boot of the run.
func (r *adoptionProof) adoptionsOf(token claim.Token) int {
	return len(r.logs(func(record loggedRecord) bool {
		return record.Message == idleRigAdoptedLine && record.Attrs["claim"] == string(token)
	}))
}

// step runs one check as a subtest of its own, between its `== name` and `ok name (<s>s)` lines, as
// the live-proof rig's steps run (rig_live_test.go), so a check that fails ends that subtest alone
// and the next check runs: each check drives an issue of its own, and a negative control of one
// check reads that check's own failure where its mutation fails an earlier check too. A failed
// subtest fails the test, so the run still ends non-zero and prints no PASS line of the test. The
// subtest's test is every handle a check reads through (the driver's own, its git and jj runner's,
// the runtime's and the daemon's), since a FailNow of the top-level test from inside a subtest
// ends the whole run. A check that fails prints `FAIL name at <assertion> (<s>s)`, naming the
// assertion it failed at where it names one (fails).
func (r *adoptionProof) step(name string, body func()) {
	parent := r.t
	parent.Run(name, func(t *testing.T) {
		r.lend(t)
		r.failedAt = ""
		started := time.Now()
		defer func() {
			r.lend(parent)
			if t.Failed() {
				at := r.failedAt
				if at == "" {
					at = "none of its named assertions (a wait or a read of its own)"
				}
				fmt.Printf("FAIL %s at %s (%ds)\n", name, at, int(time.Since(started).Seconds()))
			}
		}()
		fmt.Printf("== %s\n", name)
		body()
		fmt.Printf("ok %s (%ds)\n", name, int(time.Since(started).Seconds()))
	})
}

// lend makes t the test of every handle a check reads through (step).
func (r *adoptionProof) lend(t *testing.T) {
	r.t, r.fixture.TB, r.rt.t, r.d.t = t, t, t, t
}

// fails ends the running check at its named assertion.
func (r *adoptionProof) fails(assertion, format string, args ...any) {
	r.t.Helper()
	r.failedAt = assertion
	r.t.Fatalf(assertion+": "+format, args...)
}

// tool is argv with a leading git or jj replaced by the compiled one of PATH: under
// fixtureenv.Live a Legion pod's PATH leads with the image's git and jj wrappers.
func (r *adoptionProof) tool(argv []string) []string {
	switch argv[0] {
	case "git":
		return append([]string{r.git}, argv[1:]...)
	case "jj":
		return append([]string{r.jj}, argv[1:]...)
	}
	return argv
}

// run runs one of the driver's git or jj commands in dir and answers its standard output, trimmed,
// failing the run when it fails.
func (r *adoptionProof) run(dir string, argv ...string) string {
	r.t.Helper()
	return strings.TrimSpace(r.fixture.Out(dir, r.tool(argv)...))
}

// try runs one of them for a caller that reads its failure: its combined output and its error.
func (r *adoptionProof) try(dir string, argv ...string) (string, error) {
	r.t.Helper()
	return r.fixture.Try(dir, r.tool(argv)...)
}

// makeWorkspaces makes the run's origin, a bare repository holding one commit on main, and for
// each of issues a clone of it, made a colocated jj repository, with the pane's workspace added at
// the runtime's working directory for the issue, as `jj workspace add` adds a pod's: a git
// worktree of the clone, on main.
func (r *adoptionProof) makeWorkspaces(work string, issues ...string) {
	t := r.t
	t.Helper()
	r.jj, r.git = fixturegit.CompiledJJ(t), fixturegit.CompiledGit(t)
	r.fixture = fixturegit.Isolated(t, r.home)
	origin, seed := filepath.Join(work, "origin.git"), filepath.Join(work, "seed")
	r.run(work, fixturegit.InitBare(origin, "main")...)
	r.run(work, fixturegit.InitWorkTree(seed, "main")...)
	writeProofFile(t, filepath.Join(seed, "README.md"), "smoke\n")
	writeProofFile(t, filepath.Join(seed, ".gitignore"), "/tmp/\n")
	r.run(seed, "git", "add", "README.md", ".gitignore")
	r.run(seed, "git", "commit", "--quiet", "-m", "the default branch")
	r.run(seed, "git", "push", "--quiet", origin, "main")
	made := make([]string, 0, len(issues))
	for _, issue := range issues {
		w := adoptionWorkspace{clone: filepath.Join(work, "clones", issue), dir: r.rt.workDir(liveRepo, issue), name: strings.ToLower(issue)}
		r.run(work, "git", "clone", "--quiet", origin, w.clone)
		r.run(w.clone, fixturegit.JJInit("", true)...)
		if err := os.MkdirAll(filepath.Dir(w.dir), 0o700); err != nil {
			t.Fatalf("make the parent of %s: %v", w.dir, err)
		}
		r.run(w.clone, "jj", "workspace", "add", w.dir, "--name", w.name, "-r", "main")
		r.workspaces[issue] = w
		made = append(made, w.dir+" for "+issue)
	}
	r.note("made a clone of the run's origin per issue, each a colocated jj repository, with the pane's workspace added to it as a git worktree "+
		"(%s); jj %s", strings.Join(made, ", "), r.run(work, "jj", "--version"))
}

// seedIssues records issues as the daemon would hold them at the moment their workers began: each
// a root handed to Legion, in the phase it stands in, holding its tree's admission slot with its
// lifecycle open, each claim the proof seeds (claims) mid-launch, which the boot relaunches, and
// the task each claim's start left pending on it. The phase task of a phase worker is of the
// issue's own generation and phase, which is what admission's repair of a slotted worker passes
// over (workflow.StartFor, the delivery's StillWorked); a warm-up task names no phase and no run,
// as an operator's task does. No pull request is recorded for any issue.
func (r *adoptionProof) seedIssues(issues []record.Issue) {
	t := r.t
	t.Helper()
	ctx := context.Background()
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		r.board.show(issue.Key, "in_progress")
		keys = append(keys, issue.Key)
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range issues {
			issue.Repo, issue.DefaultBranch, issue.GitHubRepo, issue.Tree, issue.Project = liveRepo, "main", liveRepo, issue.Key, r.cfg.Project
			issue.Generation, issue.Status, issue.DispatchStatus, issue.Rank, issue.LastDispatchSeq, issue.HandedOver = 1, "in_progress", "in_progress", "U", 1, true
			if _, err := seedIssueAt(ctx, tx, r.records, issue, issue.Phase); err != nil {
				return err
			}
		}
		return r.admit(ctx, tx, keys...)
	}); err != nil {
		t.Fatalf("seed the issues: %v", err)
	}
	for _, key := range keys {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", key, err)
		}
	}
	for _, seeded := range r.claims {
		token := r.token(seeded.issue, seeded.role)
		if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
			Token: token, Project: r.project, Tree: seeded.issue, Issue: seeded.issue, Role: seeded.role,
			Generation: 1, State: supervise.StateLaunching,
			BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1,
		}); err != nil {
			t.Fatalf("record the unfinished launch of %s: %v", token, err)
		}
		// Unconfirmed and unread: the launch this seed interrupts never put the task in front of
		// an agent, so the relaunched pane is sent it once it reports ready.
		run := uint64(0)
		if seeded.phase != "" {
			run = 1
		}
		if err := r.st.PutDelivery(ctx, token, supervise.Delivery{
			ID: "seeded-start-" + randomSuffix(t), Task: seeded.task, Generation: run,
			Phase: seeded.phase, QueuedAt: time.Now(),
		}); err != nil {
			t.Fatalf("record the task %s's start left pending: %v", token, err)
		}
		writePrompt(t, r.cfg, token)
	}
}

// writeOmpProfile writes the profile every pane shares: one stand-in provider for each seeded
// claim, one model each, and the settings a pane needs to run unattended.
func (r *adoptionProof) writeOmpProfile() {
	t := r.t
	t.Helper()
	agent := filepath.Join(r.home, ".omp", "profiles", r.profile, "agent")
	if err := os.MkdirAll(agent, 0o700); err != nil {
		t.Fatalf("make the profile's agent directory %s: %v", agent, err)
	}
	var models, enabled strings.Builder
	models.WriteString("# Written by packages/daemon/internal/daemon/live_agent_proof_test.go.\nproviders:\n")
	for _, seeded := range r.claims {
		stand := r.stands[r.token(seeded.issue, seeded.role)]
		fmt.Fprintf(&models, "  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
			"    models:\n      - id: %s\n        name: %s\n        contextWindow: 200000\n        maxTokens: 8192\n",
			seeded.provider, stand.url, seeded.provider+standinModelID, seeded.provider)
		fmt.Fprintf(&enabled, "  - %s\n", standinModel(seeded.provider))
	}
	writeProofFile(t, filepath.Join(agent, "models.yml"), models.String())
	writeProofFile(t, filepath.Join(agent, "config.yml"),
		"# Written by packages/daemon/internal/daemon/live_agent_proof_test.go.\n"+
			"enabledModels:\n"+enabled.String()+
			// A fresh profile opens Oh My Pi's setup wizard, and a pane waiting on it never starts.
			"startup:\n  setupWizard: false\n")
}

// writeOverlays writes the Oh My Pi overlays each pane is told through PI_CONFIG_FILES: the
// operator's own, which every pane names first and which turns `retry.enabled` off so the host
// walks no fallback chain of its own and a failed turn reaches the daemon, and one per claim naming
// the single model that claim's stand-in serves (writeRoleOverlay).
func (r *adoptionProof) writeOverlays(work string) map[claim.Token][]string {
	t := r.t
	t.Helper()
	dir := filepath.Join(work, "overlays")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	operator := filepath.Join(dir, "operator.yml")
	writeProofFile(t, operator, "# The operator's pane overlay (runtime.tmux.pi_config_files).\nretry:\n  enabled: false\n")
	overlays := map[claim.Token][]string{}
	for _, seeded := range r.claims {
		path := filepath.Join(dir, seeded.issue+"-"+string(seeded.role)+".yml")
		writeRoleOverlay(t, path, standinModel(seeded.provider))
		overlays[r.token(seeded.issue, seeded.role)] = []string{operator, path}
	}
	return overlays
}

// ---- the reads of a phase task held behind another claim's turn ----------------------------------

// logOf matches the daemon's records of message about token's claim.
func logOf(message string, token claim.Token) func(loggedRecord) bool {
	return func(record loggedRecord) bool {
		return record.Message == message && record.Attrs["claim"] == string(token)
	}
}

// holdOf matches the hold record of tester's phase task held behind implementer's turn.
func holdOf(tester, implementer claim.Token) func(loggedRecord) bool {
	return func(record loggedRecord) bool {
		return logOf(adoptionHeldMessage, tester)(record) && record.Attrs["inTurn"] == string(implementer)
	}
}

// warmUp waits for the implementer of issue to report ready and answer the warm-up task its seed
// left pending, and reads that the tester's launch is still held at its start.
func (r *adoptionProof) warmUp(issue string) {
	t := r.t
	t.Helper()
	implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
	warm := r.seededFor(issue, claim.RoleImplementer)
	r.awaitReady(implementer)
	r.await(string(implementer)+" to answer its warm-up task", paneReady, func() bool {
		held := r.claim(implementer)
		return held.Pending == nil && held.State != string(supervise.StateWorking)
	})
	if got := r.stands[implementer].requestsHolding(warm.marker); got == 0 {
		t.Fatalf("the %s stand-in answered no request carrying %s's warm-up task", warm.provider, implementer)
	}
	if state := r.claim(tester).State; state != string(supervise.StateQueued) && state != string(supervise.StateLaunching) {
		t.Fatalf("%s is %s while its launch is held at its start, want it %s or %s", tester, state, supervise.StateQueued, supervise.StateLaunching)
	}
	r.note("%s answered its warm-up task and holds nothing; %s's launch is held at its start", implementer, tester)
}

// deliver gives token the operator's task that asks for marker, whose request its stand-in then
// answers as the check set it to.
func (r *adoptionProof) deliver(token claim.Token, marker string) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/deliver",
		api.DeliverRequest{Task: "Say the word " + marker + " and nothing else."}, true)
	if status != http.StatusOK {
		r.t.Fatalf("deliver %s's task = %d %s, want 200", token, status, body)
	}
}

// storedTurn is token's last turn as the store holds it: its start, and whether it is open, with
// no end recorded after that start (supervise.Claim.OpenTurn).
func (r *adoptionProof) storedTurn(token claim.Token) (time.Time, bool) {
	r.t.Helper()
	c, found, err := r.st.ReadClaim(context.Background(), token)
	if err != nil || !found {
		r.t.Fatalf("read %s from the store: found %t, %v", token, found, err)
	}
	return c.OpenTurn()
}

// heldBehind lets the launch of issue's tester go (the file the runtime's gate names for it) and
// waits for the tester's phase task to be held behind the implementer's turn: the hold record. A
// send of the task first fails the check at assertion, since the implementer's turn still runs.
// It answers the tester's pending task as the hold leaves it.
func (r *adoptionProof) heldBehind(assertion, issue string) api.DeliveryView {
	t := r.t
	t.Helper()
	implementer, tester := r.token(issue, claim.RoleImplementer), r.token(issue, claim.RoleTester)
	waiting := r.seededFor(issue, claim.RoleTester)
	from := r.daemon.count()
	writeProofFile(t, r.rt.gate(tester), "")
	var hold *loggedRecord
	var state string
	r.await(string(tester)+"'s phase task held behind "+string(implementer)+"'s turn, or sent", paneReady, func() bool {
		hold = r.daemon.firstAfter(from, holdOf(tester, implementer))
		state = r.claim(tester).State
		return hold != nil || r.sentTo(issue, from) != "" || state == string(supervise.StateFailed)
	})
	if sent := r.sentTo(issue, from); sent != "" {
		r.fails(assertion, "%s's phase task was sent while %s's turn ran: %s", tester, implementer, sent)
	}
	if hold == nil {
		t.Fatalf("%s is %s before its phase task was held; its workers' output is under %s", tester, state, r.rt.paneLogs)
	}
	held := r.claim(tester)
	if held.Pending == nil || !strings.Contains(held.Pending.Task, waiting.marker) || held.Pending.DeliveredAt != nil {
		t.Fatalf("%s holds pending %+v once held, want the phase task its seed left, undelivered", tester, held.Pending)
	}
	r.note("%s reported ready (%s, session %s, plugin contract %d), and its phase task %s waits behind %s's turn: %q, %v",
		tester, held.State, held.Session, held.PluginContract, held.Pending.ID, implementer, hold.Message, hold.Attrs)
	return *held.Pending
}

// sentTo names what shows the phase task of issue's tester sent since the mark from: an adoption
// of the working copy for it, or a request carrying it at its stand-in. It is "" while neither
// does.
func (r *adoptionProof) sentTo(issue string, from int) string {
	tester, waiting := r.token(issue, claim.RoleTester), r.seededFor(issue, claim.RoleTester)
	var sent []string
	if adopted := r.daemon.firstAfter(from, logOf(idleRigAdoptedLine, tester)); adopted != nil {
		sent = append(sent, fmt.Sprintf("the daemon adopted the working copy for it (%v)", adopted.Attrs))
	}
	if got := r.stands[tester].requestsHolding(waiting.marker); got > 0 {
		sent = append(sent, fmt.Sprintf("its stand-in received %d requests carrying it", got))
	}
	return strings.Join(sent, ", and ")
}

// stillPending fails the check at assertion unless issue's tester still holds pending, the task its
// hold left, undelivered, with no request carrying it at its stand-in and no adoption for it since
// the mark from.
func (r *adoptionProof) stillPending(assertion, issue string, pending api.DeliveryView, from int) {
	r.t.Helper()
	tester := r.token(issue, claim.RoleTester)
	if sent := r.sentTo(issue, from); sent != "" {
		r.fails(assertion, "%s's phase task was sent while the implementer's turn runs: %s", tester, sent)
	}
	if held := r.claim(tester).Pending; held == nil || held.ID != pending.ID || held.DeliveredAt != nil {
		r.fails(assertion, "%s holds pending %+v while the implementer's turn runs, want %s still undelivered", tester, held, pending.ID)
	}
}

// streamOpen fails the check at stream-open unless the implementer of issue is still working and
// the one request of its turn its stand-in keeps open is still open, with no other request of the
// turn kept or held at the stand-in but the refused ones the check refused before it: what a check
// reads at each read that relies on the kept stream (at). A request Oh My Pi sent again after the
// first stalled would be a second one kept.
func (r *adoptionProof) streamOpen(issue string, refused int, at string) {
	r.t.Helper()
	implementer := r.token(issue, claim.RoleImplementer)
	stand := r.stands[implementer]
	state := r.claim(implementer).State
	if open, kept, held := stand.openStreams(), stand.streamedTurns(), stand.heldTurns(); open != 1 || kept != 1 || held != refused || state != string(supervise.StateWorking) {
		r.fails("stream-open", "at %s, %s's stand-in has %d streams open of the %d it kept and held %d requests, and the claim is %s; "+
			"want its one kept request still open, %d held, and the claim %s", at, implementer, open, kept, held, state, refused, supervise.StateWorking)
	}
	r.note("at %s, %s's stand-in still holds open the one request of its turn it kept (after %d refused), and the claim is %s", at, implementer, refused, state)
}

// adoptedAfter waits for the working copy to be adopted for the phase task of issue's tester once
// the implementer's turn has ended: the mark from was taken, and the moment completed read, just
// before the stand-in completed the turn's request. With no adoption within adoptionNextSweep of
// completed it fails the check at assertion, saying why the task stayed. It answers the adoption.
func (r *adoptionProof) adoptedAfter(assertion, issue string, from int, completed time.Time, why string) *loggedRecord {
	r.t.Helper()
	tester := r.token(issue, claim.RoleTester)
	var adopted *loggedRecord
	deadline := completed.Add(adoptionNextSweep)
	for adopted == nil && time.Now().Before(deadline) {
		if adopted = r.daemon.firstAfter(from, logOf(idleRigAdoptedLine, tester)); adopted == nil {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if adopted == nil || adopted.at.Sub(completed) > adoptionNextSweep {
		r.fails(assertion, "the working copy was not adopted for %s's phase task within %s of the implementer's turn's end, at the next sweep: %s", tester, adoptionNextSweep, why)
	}
	return adopted
}

// prompted waits for the phase task of issue's tester to reach its stand-in within
// adoptionNextSweep of completed, the moment the implementer's turn was completed, and answers how
// long after it the task arrived. Too late, it fails the check at assertion, saying why (why).
func (r *adoptionProof) prompted(assertion, issue string, completed time.Time, why string) time.Duration {
	r.t.Helper()
	tester, waiting := r.token(issue, claim.RoleTester), r.seededFor(issue, claim.RoleTester)
	if !within(time.Until(completed.Add(adoptionNextSweep)), func() bool { return r.stands[tester].requestsHolding(waiting.marker) > 0 }) {
		r.fails(assertion, "%s's phase task did not reach its stand-in within %s of the implementer's turn's end: %s", tester, adoptionNextSweep, why)
	}
	return time.Since(completed)
}

// sentAfter is adoptedAfter and then prompted: the tester's phase task adopted and at its
// stand-in, each within adoptionNextSweep of completed. It answers how long after completed each
// came.
func (r *adoptionProof) sentAfter(assertion, issue string, from int, completed time.Time, why string) (time.Duration, time.Duration) {
	r.t.Helper()
	adopted := r.adoptedAfter(assertion, issue, from, completed, why)
	return adopted.at.Sub(completed), r.prompted(assertion, issue, completed, why)
}

// toldLines is every Warn line of a hold past ten minutes (longHoldToldMessage) the daemon has
// written for issue, oldest first.
func (r *adoptionProof) toldLines(issue string) []loggedRecord {
	return r.logs(func(record loggedRecord) bool {
		return record.Message == longHoldToldMessage && record.Attrs["issue"] == issue
	})
}

// holdNotices is every `worker-stalled` notice issue's architect has been told whose reason is a
// hold's (longHoldReason), each payload replaced by its reason (architectNotices).
func (r *adoptionProof) holdNotices(issue string) []listenerPublish {
	var held []listenerPublish
	for _, told := range r.architectNotices(issue, "worker-stalled") {
		if strings.Contains(told.Payload, longHoldReason) {
			held = append(held, told)
		}
	}
	return held
}

// adoptionStandin is one pane's provider endpoint, over the stand-in every agent proof shares,
// which records each request: it answers every turn with text, and the plugin's own side question
// as the plugins' pane harness answers it (isSideQuestion), until a step holds the turns that
// carry a word. It holds them one of two ways. A held turn (holdTurn, holdTurnAfter) waits,
// unanswered, until the step releases it (releaseTurn), and is answered 529 with the retry-after
// the hold named: holdTurn's is over Oh My Pi's own cap (writeOverloaded), so the turn ends in a
// provider error and no retry of the host's hides it. A streamed turn (streamTurn) is answered with
// a stream the stand-in keeps open with pings (keepAnthropicStream), so the turn runs past Oh My
// Pi's wait for a stream's next event, until the step ends it (endStream) with the rest of a
// message of one text block. A held turn is decided first, so a step that streams a word it also
// holds has the request released from the hold, and every later one carrying it, streamed.
type adoptionStandin struct {
	*modelStandin

	mu sync.Mutex
	// hold is the word whose requests wait until release is closed, and retryAfter the retry-after
	// of the 529 they are then answered with.
	hold, retryAfter string
	release          chan struct{}
	held             int
	// stream is the word whose requests are answered with a stream kept open until end is closed;
	// streamed is how many requests have been so answered, and open how many of those streams are
	// open now. Both count turns alone: a token count or a side question carrying the word is
	// neither held nor streamed.
	stream         string
	end            chan struct{}
	streamed, open int
}

// newAdoptionStandin starts the stand-in named name, and releases whatever it still holds or
// streams when the test ends, before its server closes: a server's Close waits for every request
// it is serving.
func newAdoptionStandin(t *testing.T, name string) *adoptionStandin {
	t.Helper()
	s := &adoptionStandin{modelStandin: &modelStandin{name: name}}
	s.serve(t, s)
	t.Cleanup(s.releaseTurn)
	t.Cleanup(s.endStream)
	return s
}

func (s *adoptionStandin) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	body, ok := s.take(w, req)
	if !ok {
		return
	}
	// Only a Messages request is a turn. Oh My Pi asks the same base for a token count of its
	// own, which is answered a count.
	if !strings.HasSuffix(req.URL.Path, "/v1/messages") {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":1000}`)
		return
	}
	if isSideQuestion(body) {
		streamAnthropicText(w, s.name, "PROCEEDING")
		return
	}
	if release, retryAfter := s.holding(body); release != nil {
		select {
		case <-release:
			writeOverloadedAfter(w, retryAfter)
		case <-req.Context().Done():
		}
		return
	}
	if end := s.streaming(body); end != nil {
		defer s.streamClosed()
		keepAnthropicStream(w, req, s.name+standinModelID, "ANSWERED", end)
		return
	}
	streamAnthropicText(w, s.name, "ANSWERED")
}

// holdTurn holds every later request carrying marker until releaseTurn, which answers it 529
// with a retry-after over Oh My Pi's own cap.
func (s *adoptionStandin) holdTurn(marker string) { s.holdTurnAfter(marker, "3600") }

// holdTurnAfter is holdTurn whose release answers 529 with retryAfter, a count of seconds, as the
// retry-after (writeOverloadedAfter).
func (s *adoptionStandin) holdTurnAfter(marker, retryAfter string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hold, s.retryAfter, s.release = marker, retryAfter, make(chan struct{})
}

// holding is the channel a request's answer waits on when the request carries the held word, with
// the retry-after it is then answered with, and nil when it does not.
func (s *adoptionStandin) holding(body string) (chan struct{}, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.release == nil || !strings.Contains(body, s.hold) {
		return nil, ""
	}
	s.held++
	return s.release, s.retryAfter
}

// releaseTurn answers every held request 529, and answers every request after it as though no
// hold had been.
func (s *adoptionStandin) releaseTurn() {
	s.mu.Lock()
	release := s.release
	s.hold, s.release = "", nil
	s.mu.Unlock()
	if release != nil {
		close(release)
	}
}

// heldTurns is how many requests the stand-in has held so far.
func (s *adoptionStandin) heldTurns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held
}

// streamTurn answers every later request carrying marker with a stream kept open until
// endStream.
func (s *adoptionStandin) streamTurn(marker string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stream, s.end = marker, make(chan struct{})
}

// streaming is the channel whose close ends a request's kept stream when the request carries the
// streamed word, counting the stream open, and nil when it does not.
func (s *adoptionStandin) streaming(body string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.end == nil || !strings.Contains(body, s.stream) {
		return nil
	}
	s.streamed++
	s.open++
	return s.end
}

// streamClosed counts one kept stream closed: completed, or given up by its client.
func (s *adoptionStandin) streamClosed() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open--
}

// endStream completes every kept stream with the rest of a message, and answers every request
// after it with text.
func (s *adoptionStandin) endStream() {
	s.mu.Lock()
	end := s.end
	s.stream, s.end = "", nil
	s.mu.Unlock()
	if end != nil {
		close(end)
	}
}

// openStreams is how many kept streams are open now: a request the stand-in still answers, whose
// turn has had neither its end nor its client's give-up.
func (s *adoptionStandin) openStreams() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open
}

// streamedTurns is how many requests the stand-in has answered with a kept stream so far.
func (s *adoptionStandin) streamedTurns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streamed
}
