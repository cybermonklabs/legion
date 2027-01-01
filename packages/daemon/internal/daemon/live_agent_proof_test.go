//go:build e2e

package daemon

import (
	"archive/tar"
	"compress/gzip"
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

const providerErroredMessage = "supervise: the turn this task's prompt ran ended in a provider error; the task is kept and sent again"

const paneReady = 3 * time.Minute

var ladderDelays = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}

type liveAgentProof struct {
	liveProof
	rt     *localRuntime
	daemon *recordingLog
	legion string
	omp    string
}

func (r *liveAgentProof) listedClaim(token claim.Token) (api.OperatorClaim, int, bool) {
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
			return held, len(list.Claims), true
		}
	}
	return api.OperatorClaim{}, len(list.Claims), false
}

func (r *liveAgentProof) claim(token claim.Token) api.OperatorClaim {
	r.t.Helper()
	held, shown, found := r.listedClaim(token)
	if !found {
		r.t.Fatalf("the operator's inventory does not list claim %s (%d shown)", token, shown)
	}
	return held
}

func (r *liveAgentProof) awaitReady(token claim.Token) {
	r.t.Helper()
	var held api.OperatorClaim
	var shown, unlisted int
	var listed bool
	var appeared time.Duration
	started := time.Now()
	ready := testwait.Holds(paneReady, 50*time.Millisecond, func() bool {
		observed, count, found := r.listedClaim(token)
		shown = count
		if !found {
			if listed {
				r.t.Fatalf("claim %s left the operator's inventory (%d shown) before its pane reported ready; it was %s",
					token, shown, held.State)
			}
			unlisted++
			return false
		}
		held = observed
		if !listed {
			listed, appeared = true, time.Since(started)
		}
		if claimHeldIn(held, supervise.StateFailed, nil) {
			r.t.Fatalf("%s failed before its pane reported ready; its workers' output is under %s",
				token, r.rt.paneLogs)
		}
		return claimHeldIn(held, supervise.StateReady, nil) || claimHeldIn(held, supervise.StateIdle, nil)
	})
	if !ready && !listed {
		r.t.Fatalf("timed out after %s: the operator's inventory never listed claim %s (%d shown at the last read)",
			paneReady, token, shown)
	}
	if !ready {
		r.t.Fatalf("timed out after %s waiting for %s's pane to register and report ready; it is %s", paneReady, token, held.State)
	}
	if unlisted > 0 {
		r.note("%s was not in the operator's inventory for its first %d reads, and was listed %s after the wait began",
			token, unlisted, appeared.Round(time.Millisecond))
	}
	r.note("%s is %s in session %s, plugin contract %d, process %s",
		token, held.State, held.Session, held.PluginContract, held.Locator.Label())
}

func (r *liveAgentProof) await(what string, within time.Duration, want func() bool) {
	r.t.Helper()
	if !testwait.Holds(within, 50*time.Millisecond, want) {
		r.t.Fatalf("timed out after %s waiting for %s", within, what)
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

func checkoutPacksDispatch(t testing.TB, root string) bool {
	t.Helper()
	packScript := filepath.Join(root, "scripts", "e2e", "lib", "pack-plugin.sh")
	body, err := os.ReadFile(packScript)
	if os.IsNotExist(err) {
		return false
	}
	if err != nil {
		t.Fatalf("read %s: %v", packScript, err)
	}
	return strings.Contains(string(body), "pi-dispatch")
}

func TestCheckoutPacksDispatchRecognizesHistoricalAndModernLayouts(t *testing.T) {
	t.Parallel()
	scriptDir := filepath.Join("scripts", "e2e", "lib")
	for _, tc := range []struct {
		name    string
		content string
		want    bool
	}{
		{
			name: "modern checkout with pi-dispatch in pack-plugin.sh",
			content: "#!/usr/bin/env bash\ncase \"$package\" in\n" +
				"pi-envoy | pi-legion) parent=packages ;;\n" +
				"pi-dispatch) parent=plugins ;;\n" +
				"esac\n",
			want: true,
		},
		{
			name: "historical pair without pi-dispatch in pack-plugin.sh",
			content: "#!/usr/bin/env bash\ncase \"$package\" in\n" +
				"pi-envoy | pi-legion) parent=packages ;;\n" +
				"esac\n",
			want: false,
		},
		{
			name: "checkout predating pack-plugin.sh entirely",
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			if tc.content != "" {
				dir := filepath.Join(root, scriptDir)
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "pack-plugin.sh"), []byte(tc.content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			got := checkoutPacksDispatch(t, root)
			if got != tc.want {
				t.Fatalf("checkoutPacksDispatch = %v, want %v", got, tc.want)
			}
		})
	}
}

//nolint:paralleltest // Proof root selection uses the process environment and working directory.
func TestProofCheckoutRootLayouts(t *testing.T) {
	for _, layout := range []struct {
		name     string
		metadata map[string]string
	}{
		{
			name: "workspace",
			metadata: map[string]string{
				"go.work":                "go 1.27.3\n\nuse (\n\t./packages/daemon\n\t./packages/envoy\n)\n",
				"packages/daemon/go.mod": "module github.com/sjawhar/legion/daemon\n\ngo 1.27.3\n",
				"packages/envoy/go.mod":  "module github.com/sjawhar/envoy\n\ngo 1.27.3\n",
			},
		},
		{
			name: "root module",
			metadata: map[string]string{
				"go.mod": "module github.com/cybermonklabs/legion\n\ngo 1.27.3\n",
			},
		},
	} {
		t.Run(layout.name, func(t *testing.T) {
			root := t.TempDir()
			files := map[string]string{
				"packages/daemon/cmd/legion/main.go":  "package main\n\nfunc main() {}\n",
				"packages/envoy/cmd/dispatch/main.go": "package main\n\nfunc main() {}\n",
			}
			for path, body := range layout.metadata {
				files[path] = body
			}
			for relative, body := range files {
				path := filepath.Join(root, filepath.FromSlash(relative))
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				writeProofFile(t, path, body)
			}
			working := t.TempDir()
			t.Chdir(working)
			t.Setenv(proofCheckoutEnv, root)

			got := proofCheckoutRoot(t)
			if got != root {
				t.Fatalf("proof checkout source root = %s, want %s", got, root)
			}
			body, err := os.ReadFile(filepath.Join(got, "packages", "daemon", "cmd", "legion", "main.go"))
			if err != nil || string(body) != "package main\n\nfunc main() {}\n" {
				t.Errorf("proof command source = %q, %v", body, err)
			}
			if cwd, err := os.Getwd(); err != nil || cwd != working {
				t.Errorf("working directory = %s, %v; want %s", cwd, err, working)
			}
		})
	}
}

//nolint:paralleltest // The refusal child selects its checkout through the process environment.
func TestProofCheckoutRootRejectsUnrelatedModule(t *testing.T) {
	const childEnv = "LEGION_TEST_PROOF_ROOT_REFUSAL"
	if root := os.Getenv(childEnv); root != "" {
		t.Setenv(proofCheckoutEnv, root)
		proofCheckoutRoot(t)
		return
	}
	root := t.TempDir()
	writeProofFile(t, filepath.Join(root, "go.mod"), "module example.com/unrelated\n\ngo 1.27.3\n")
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), self, "-test.run=^TestProofCheckoutRootRejectsUnrelatedModule$", "-test.count=1")
	child.Env = append(os.Environ(), childEnv+"="+root, "LEGION_TEST_PG_DSN=")
	out, err := child.CombinedOutput()
	if err == nil {
		t.Fatalf("unrelated module was accepted:\n%s", out)
	}
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 {
		t.Fatalf("root refusal process failed without a test refusal: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "--- FAIL: TestProofCheckoutRootRejectsUnrelatedModule") {
		t.Fatalf("root refusal did not reach the selected test:\n%s", out)
	}
}

//nolint:paralleltest // The child that waits selects its claim listings through the process environment.
func TestAwaitReadyNamesTheLastListedStateOfAClaimThatLeaves(t *testing.T) {
	const childEnv = "LEGION_TEST_AWAIT_READY_LEAVES"
	const token = claim.Token("claim-that-leaves")
	if os.Getenv(childEnv) == "1" {
		other := api.OperatorClaim{Token: "claim-that-stays", State: string(api.ClaimRunning)}
		listings := [][]api.OperatorClaim{
			{{Token: token, State: string(api.ClaimQueued)}},
			{{Token: token, State: string(api.ClaimStarting)}, other},
			{other},
		}
		var mu sync.Mutex
		reads := 0
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet || req.URL.Path != "/legion/v1/operator/claims" {
				http.Error(w, "not the operator's claim listing", http.StatusNotFound)
				return
			}
			mu.Lock()
			listing := listings[min(reads, len(listings)-1)]
			reads++
			mu.Unlock()
			if err := json.NewEncoder(w).Encode(api.OperatorClaims{Claims: listing}); err != nil {
				t.Errorf("write the claim listing: %v", err)
			}
		}))
		t.Cleanup(server.Close)
		r := &liveAgentProof{liveProof: liveProof{t: t, d: &daemon{t: t, client: server.Client(), base: server.URL}}}
		r.awaitReady(token)
		return
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), self, "-test.run=^TestAwaitReadyNamesTheLastListedStateOfAClaimThatLeaves$", "-test.count=1")
	child.Env = append(os.Environ(), childEnv+"=1", "LEGION_TEST_PG_DSN=")
	out, err := child.CombinedOutput()
	if err == nil {
		t.Fatalf("the wait accepted a claim that left the inventory:\n%s", out)
	}
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 {
		t.Fatalf("the waiting process failed without a test failure: %v\n%s", err, out)
	}
	want := fmt.Sprintf("claim %s left the operator's inventory (1 shown) before its pane reported ready; it was %s", token, api.ClaimStarting)
	if !strings.Contains(string(out), want) {
		t.Fatalf("the wait's failure does not name the claim's last listed state; want %q in:\n%s", want, out)
	}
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
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
			t.Fatalf("%s holds neither go.work nor a root go.mod: %v", root, err)
		}
		if info, err := os.Stat(filepath.Join(root, "packages", "daemon", "cmd", "legion")); err != nil || !info.IsDir() {
			t.Fatalf("%s is not the checkout root: its go.mod has no packages/daemon/cmd/legion directory beside it", root)
		}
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
		for name, from := range map[string]string{"legion": prebuilt, "legiond": filepath.Join(filepath.Dir(prebuilt), "legiond")} {
			body, err := os.ReadFile(from)
			if err != nil {
				t.Fatalf("%s names %s, whose %s cannot be read: %v", proofLegionEnv, prebuilt, from, err)
			}
			if err := testexec.WriteFile(filepath.Join(work, name), body, 0o755); err != nil {
				t.Fatalf("copy %s to %s: %v", from, filepath.Join(work, name), err)
			}
		}
		return binary
	}
	for _, build := range []*exec.Cmd{
		exec.Command("go", "build", "-o", binary, "./cmd/legion"),
		exec.Command("go", "build", "-o", filepath.Join(work, "legiond"), "./cmd/legiond"),
	} {
		build.Dir = filepath.Join(root, "packages", "daemon")
		build.Env = append(os.Environ(), "GOFLAGS=")
		if _, err := testgo.Output(build); err != nil {
			t.Fatalf("%v from %s: %v", build.Args, build.Dir, err)
		}
	}
	return binary
}

func installProofPlugins(t *testing.T, root, work, home, profile, omp string) {
	t.Helper()
	installProofPluginsFrom(t, root, proofPluginsDir(), work, home, profile, omp)
}

func installProofPluginsFrom(t *testing.T, root, plugins, work, home, profile, omp string) {
	t.Helper()
	t.Cleanup(func() { takeDownOmpHome(t, home) })
	packProofPluginsFrom(t, root, plugins, work, home, profile, omp)
}

func packProofPlugins(t *testing.T, root, work, home, profile, omp string) {
	t.Helper()
	packProofPluginsFrom(t, root, proofPluginsDir(), work, home, profile, omp)
}

func packProofPluginsFrom(t *testing.T, root, plugins, work, home, profile, omp string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(home, ".omp"), 0o700); err != nil {
		t.Fatalf("make the run's Oh My Pi home %s: %v", home, err)
	}
	testbin.OMPHome(t, omp, home)
	required := []string{"pi-envoy", "pi-legion"}
	if plugins != "" {
		required = append(required, "pi-dispatch")
	} else if checkoutPacksDispatch(t, root) {
		required = append(required, "pi-dispatch")
	}
	for _, pkg := range required {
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
	enabled := map[string]string{}
	var installed []string
	for _, plugin := range listing.NPM {
		if plugin.Enabled {
			installed = append(installed, plugin.Name+"@"+plugin.Version)
			enabled[plugin.Name] = plugin.Version
		}
	}
	for _, pkg := range required {
		name := "@sjawhar/" + pkg
		if _, ok := enabled[name]; !ok {
			t.Fatalf("the profile %s is missing required plugin %s; enabled: %v", profile, name, installed)
		}
	}
	if len(installed) != len(required) {
		t.Fatalf("the profile %s has %v enabled, want exactly %v", profile, installed, required)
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

func newPaneListener(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var sent struct {
			SessionID string `json:"session_id"`
			Dir       string `json:"dir"`
		}
		if body, err := io.ReadAll(req.Body); err == nil {
			_ = json.Unmarshal(body, &sent)
		}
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
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func paneListenerDelivery(sessionID string) map[string]any {
	return map[string]any{
		"mode":      idleRigDeliveryConsumer,
		"subject":   idleRigDeliverSubjectPrefix + sessionID,
		"stream_id": "standin-stream",
		"gap":       false,
	}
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

func (s *modelStandin) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.requests)
}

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
