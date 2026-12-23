//go:build e2e

// pane and of the daemon's own log, the `legion` binary and the plugins a run builds before the
// daemon boots, the real Envoy listener its panes take their tasks from (paneEnvoy), the model
// stand-in each pane talks to, the
package daemon

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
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

const paneReady = 3 * time.Minute

var ladderDelays = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}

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

func (r *liveAgentProof) awaitLog(what string, within time.Duration, want func(loggedRecord) bool) *loggedRecord {
	r.t.Helper()
	return r.awaitLogFrom(what, r.daemon.count(), within, want)
}

func (r *liveAgentProof) awaitLogFrom(what string, from int, within time.Duration, want func(loggedRecord) bool) *loggedRecord {
	r.t.Helper()
	var found *loggedRecord
	r.await(what, within, func() bool {
		found = r.daemon.firstAfter(from, want)
		return found != nil
	})
	return found
}

func (r *liveAgentProof) logs(want func(loggedRecord) bool) []loggedRecord {
	return r.daemon.matching(want)
}

func (r *liveAgentProof) lastLog(want func(loggedRecord) bool) *loggedRecord {
	matched := r.daemon.matching(want)
	if len(matched) == 0 {
		return nil
	}
	return &matched[len(matched)-1]
}

func (r *liveAgentProof) legionClaims(args ...string) string {
	r.t.Helper()
	out, err := r.legionClaimsTry(args...)
	if err != nil {
		r.t.Fatalf("legion claims %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func (r *liveAgentProof) legionClaimsTry(args ...string) (string, error) {
	r.t.Helper()
	full := append([]string{"claims", args[0], "--port", strconv.Itoa(r.cfg.Port),
		"--operator-token-file", r.cfg.OperatorTokenFile}, args[1:]...)
	cmd := exec.CommandContext(testwait.Context(r.t), r.legion, full...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + r.t.TempDir()}
	out, err := cmd.CombinedOutput()
	return strings.TrimRight(string(out), "\n"), err
}

func indentOutput(text string) string {
	return "   " + strings.ReplaceAll(text, "\n", "\n   ")
}

const (
	proofCheckoutEnv = "LEGION_E2E_CHECKOUT_ROOT"
	proofLegionEnv   = "LEGION_E2E_LEGION_BINARY"
)

func proofPluginsDir() string {
	if runfile := os.Getenv("LEGION_TEST_CHAIN_PLUGINS"); runfile != "" {
		return filepath.Join(os.Getenv("TEST_SRCDIR"), runfile)
	}
	return ""
}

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

func buildProofLegion(t *testing.T, root, work string) string {
	t.Helper()
	binary := filepath.Join(work, "legion")
	if prebuilt := os.Getenv(proofLegionEnv); prebuilt != "" {
		if proofPluginsDir() != "" {
			return prebuilt
		}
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
	plugins := proofPluginsDir()
	for _, pkg := range []string{"pi-envoy", "pi-legion"} {
		tarball := filepath.Join(plugins, pkg+".tgz")
		if plugins == "" {
			packed := filepath.Join(work, "pack-"+pkg)
			pack := exec.Command("bash", filepath.Join(root, "scripts", "e2e", "lib", "pack-plugin.sh"), pkg, packed)
			pack.Dir = root
			out, err := pack.Output()
			if err != nil {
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
		if err := untarStripped(tarball, dest); err != nil {
			t.Fatalf("unpack %s: %v", pkg, err)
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

func untarStripped(tarball, dest string) error {
	f, err := os.Open(tarball)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	defer gz.Close()
	r := tar.NewReader(gz)
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		_, rest, ok := strings.Cut(h.Name, "/")
		if !ok || rest == "" {
			continue
		}
		target := filepath.Join(dest, filepath.FromSlash(rest))
		if !strings.HasPrefix(target, filepath.Clean(dest)+string(os.PathSeparator)) {
			return fmt.Errorf("%s names a path outside %s", h.Name, dest)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, os.FileMode(h.Mode)&0o777|0o600)
			if err != nil {
				return err
			}
			if _, err := io.Copy(out, r); err != nil {
				out.Close()
				return err
			}
			if err := out.Close(); err != nil {
				return err
			}
		case tar.TypeSymlink:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := os.Symlink(h.Linkname, target); err != nil {
				return err
			}
		}
	}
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

const standinModelID = "-model"

func standinModel(provider string) string { return provider + "/" + provider + standinModelID }

func standinProviderEntry(name, baseURL string, inputText bool) string {
	input := ""
	if inputText {
		input = "        input: [text]\n"
	}
	return fmt.Sprintf("  %s:\n    baseUrl: %s\n    api: anthropic-messages\n    apiKey: a-literal-key-no-endpoint-checks\n"+
		"    models:\n      - id: %s\n        name: %s\n%s        contextWindow: 200000\n        maxTokens: 8192\n",
		name, baseURL, name+standinModelID, name, input)
}

type modelStandin struct {
	name string
	url  string

	mu       sync.Mutex
	requests []string
}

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

func writeOverloaded(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Retry-After", "3600")
	w.WriteHeader(529)
	_, _ = io.WriteString(w, `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`)
}

func writeInvalidRequest(w http.ResponseWriter, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusBadRequest)
	_, _ = io.WriteString(w, body)
}

func anthropicRefusal(message string) string {
	return fmt.Sprintf(`{"type":"error","error":{"type":"invalid_request_error","message":%q}}`, message)
}

func streamAnthropicText(w http.ResponseWriter, provider, text string) {
	streamAnthropicBlocks(w, provider+standinModelID, "end_turn", anthropicText(text))
}

type anthropicBlock func(*modelfake.Turn)

func anthropicText(text string) anthropicBlock {
	return func(turn *modelfake.Turn) { turn.Text += text }
}

func anthropicToolUse(id, name string, input map[string]any) anthropicBlock {
	arguments, _ := json.Marshal(input)
	return func(turn *modelfake.Turn) {
		turn.Calls = append(turn.Calls, modelfake.Call{ID: id, Name: name, Input: string(arguments)})
	}
}

func streamAnthropicBlocks(w http.ResponseWriter, served, stop string, blocks ...anthropicBlock) string {
	stream := anthropicHead(w, served)
	anthropicTail(stream, stop, blocks...)
	return stream.ID()
}

func anthropicHead(w http.ResponseWriter, served string) *modelfake.Stream {
	return modelfake.Open(w, modelfake.Anthropic, served, modelfake.Usage{Input: 1000})
}

func anthropicTail(stream *modelfake.Stream, stop string, blocks ...anthropicBlock) {
	turn := modelfake.Turn{Stop: stop, Usage: modelfake.Usage{Output: 16}}
	for _, block := range blocks {
		block(&turn)
	}
	stream.Finish(turn)
}

func streamAnthropicToolUse(w http.ResponseWriter, provider, id, name string, input map[string]any) {
	streamAnthropicBlocks(w, provider+standinModelID, "tool_use", anthropicToolUse(id, name, input))
}

func writeProofFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func writeRoleOverlay(t *testing.T, path, model string) {
	t.Helper()
	var body strings.Builder
	body.WriteString("# The role's own pane overlay (role_config_files): one model, so its chain has no fallback.\nmodelRoles:\n")
	for _, role := range []string{"default", "smol", "slow", "vision", "plan", "commit", "tiny", "task", "advisor", "review", "oracle", "deep"} {
		fmt.Fprintf(&body, "  %s: %s\n", role, model)
	}
	writeProofFile(t, path, body.String())
}

type loggedRecord struct {
	Message string
	Attrs   map[string]any
	at      time.Time
}

type recordingLog struct {
	*keptRecords
	inner slog.Handler
	attrs []slog.Attr
}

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
