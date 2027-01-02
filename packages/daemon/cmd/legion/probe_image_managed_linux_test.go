package main

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const probeDownloadSource = "https://probe-origin.invalid"
const probeQueryMarker = "synthetic-probe-query"

type probeDownloadTransport struct{}

func (probeDownloadTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	const destination = "https://probe-redirect.invalid/opaque-path?ticket=" + probeQueryMarker
	if r.URL.Host == "probe-origin.invalid" {
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {destination}}, Body: http.NoBody}, nil
	}
	if r.URL.String() != destination {
		panic("unexpected probe redirect target")
	}
	return nil, io.ErrUnexpectedEOF
}

const selectedProbeFixture = "--test-selected-probe"

func init() {
	if len(os.Args) == 2 && os.Args[1] == "--version" && (os.Args[0] == "/proc/self/fd/3" || os.Args[0] == "claude") {
		if _, marked := os.LookupEnv("LEGION_HARNESS_PREPARED_FD"); marked || os.Getenv("DISABLE_AUTOUPDATER") != "1" || os.Getenv("TEST_PROVIDER_KEY") != "" {
			os.Exit(41)
		}
		if os.Args[0] == "/proc/self/fd/3" {
			if _, err := os.Stat("/opt/legion/bin/legion"); !errors.Is(err, os.ErrNotExist) || os.Getenv("HOME") != "/tmp" {
				os.Exit(42)
			}
			fmt.Println("2.1.311 (Claude Code fixture)")
		} else {
			os.Exit(48)
		}
		os.Exit(0)
	}
	if os.Args[0] == "/opt/legion/bin/legion" {
		if !slices.Equal(os.Args[1:], []string{"harness-runtime", "claude", "--", "--legion-probe-version"}) ||
			os.Getenv("LEGION_HARNESS_PREPARED_FD") != "3" || os.Getenv("TEST_PROVIDER_KEY") != "" ||
			os.Getenv("LEGION_HARNESS_CACHE_URL") != "" || os.Getenv("LEGION_HARNESS_OMP_VERSION") != "" {
			os.Exit(43)
		}
		if err := os.Setenv(testMainEnv, "1"); err != nil {
			panic(err)
		}
	}
	if len(os.Args) > 3 && os.Args[1] == "launcher" && os.Args[2] == launcher.RoleInitSubcommand && slices.Contains(os.Args, "--harness-probe") {
		if err := os.Setenv(testMainEnv, "1"); err != nil {
			panic(err)
		}
	}
	if len(os.Args) < 4 || os.Args[1] != selectedProbeFixture || os.Getenv(testMainEnv) != "1" {
		return
	}
	if os.Getpid() != 1 || os.Args[3] != "probe-image" {
		panic("expected the probe in a private mount and PID namespace")
	}
	if err := unix.Mount("none", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		panic(err)
	}
	if err := unix.Mount(os.Args[2], "/opt", "", unix.MS_BIND, ""); err != nil {
		panic(err)
	}
	if os.Getenv("LEGION_HARNESS_CACHE_URL") == probeDownloadSource {
		http.DefaultTransport = probeDownloadTransport{}
		if _, err := http.Get(probeDownloadSource); err == nil || !strings.Contains(err.Error(), probeQueryMarker) {
			panic("missing probe redirect control")
		}
	}
	os.Args = append(os.Args[:1], os.Args[3:]...)
}

//nolint:paralleltest // inImage sets the environment and working directory.
func TestProbeImageRunsTheSealedSelectionWithARecordedDefault(t *testing.T) {
	if err := legionCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	wrapper, err := os.ReadFile(filepath.Join("..", "..", "docker", "claude-runtime.sh"))
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.Open(self)
	if err != nil {
		t.Fatal(err)
	}
	defer binary.Close()
	hash := sha256.New()
	if _, err := io.Copy(hash, binary); err != nil {
		t.Fatal(err)
	}
	claudeDigest := fmt.Sprintf("%x", hash.Sum(nil))
	const legacy = "18.18.6-sami.20261226-171551"
	const current = "19.9.0-sami.20270101-113110"
	const legacyToken = "omp/18.18.6"
	const currentToken = "omp/" + current
	for _, pair := range []selectedImageCase{
		{name: "omp", omp: true, version: legacy, reported: legacyToken},
		{name: "claude", claude: true, version: legacy, reported: legacyToken},
		{name: "both", omp: true, claude: true, version: legacy, reported: legacyToken},
		{name: "full release", omp: true, version: current, reported: currentToken},
		{name: "paired boot", omp: true, claude: true, boot: true, version: current, reported: currentToken},
		{name: "missing release stamp", omp: true, version: current, reported: "omp/19.9.0", refusal: preflightVersionRefusal + currentToken},
		{name: "legacy executable for current selection", omp: true, version: current, reported: legacyToken, refusal: preflightVersionRefusal + currentToken},
		{name: "current executable for legacy selection", omp: true, version: legacy, reported: currentToken, refusal: preflightVersionRefusal + legacyToken},
		{name: "changed after preflight", omp: true, version: current, reported: currentToken, later: legacyToken, refusal: finalVersionRefusal},
	} {
		t.Run(pair.name, func(t *testing.T) { checkSelectedImage(t, self, wrapper, claudeDigest, pair) })
	}
}

const preflightVersionRefusal = "legion probe-image: check selected client omp: the selected omp does not report "
const finalVersionRefusal = "legion probe-image: the running Oh My Pi version differs from the selected client"

type selectedImageCase struct {
	name                              string
	omp, claude, boot                 bool
	version, reported, later, refusal string
}

func checkSelectedImage(t *testing.T, self string, wrapper []byte, claudeDigest string, pair selectedImageCase) {
	t.Helper()
	omp, claude := pair.omp, pair.claude
	version, reported := pair.version, pair.reported
	root := t.TempDir()
	opt := filepath.Join(root, "opt")
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(opt, "legion/harness-defaults/min-omp"), []byte("18.18.6\n"))
	installed := filepath.Join(opt, "omp/bin/omp")
	wrong := []byte("#!/bin/sh\necho substituted >>\"$LEGION_TEST_CALLS\"\necho omp/18.18.6\n")
	write(installed, wrong)
	write(filepath.Join(opt, "legion/lib/omp-runtime"), wrong)
	write(filepath.Join(opt, "legion/harness-defaults/min-claude"), []byte("2.1.311\n"))
	write(filepath.Join(opt, "legion/bin/claude-runtime"), wrapper)
	if err := os.Symlink(self, filepath.Join(opt, "legion/bin/legion")); err != nil {
		t.Fatal(err)
	}
	selected, err := os.ReadFile(imageOmp(t))
	if err != nil {
		t.Fatal(err)
	}
	selected = []byte(strings.Replace(string(selected), "#!/bin/sh\n", `#!/bin/sh
[ -z "${LEGION_HARNESS_PREPARED_FD+x}" ] || exit 44
if [ "${1-}" = --version ] && [ -n "${LEGION_TEST_LATER_OMP_VERSION-}" ]; then
  printf 'later version %s\n' "$LEGION_TEST_LATER_OMP_VERSION" >>"$LEGION_TEST_CALLS" || exit 49
  printf '%s\n' "$LEGION_TEST_LATER_OMP_VERSION"
  exit 0
fi
if [ "${1:-}" = models ] && [ "${2:-}" = --extension ]; then
  if [ -n "${PROBE_OMP_CACHE:-}" ]; then
    if [ -n "${PROBE_CLAUDE_CACHE:-}" ]; then
      /bin/rm -f "$PROBE_OMP_CACHE" || exit 45
    else
      printf 'replaced\n' >"$PROBE_OMP_CACHE" || exit 45
    fi
  fi
  if [ -n "${PROBE_CLAUDE_CACHE:-}" ]; then
    /bin/rm -f "$PROBE_CLAUDE_CACHE" || exit 46
    if [ -n "${PROBE_OMP_CACHE:-}" ]; then printf 'replaced\n' >"$PROBE_CLAUDE_CACHE" || exit 47; fi
  fi
fi
`, 1))
	img := inImage(t, thisBinarysContract, "/opt/omp/bin/omp")
	if strings.Count(string(selected), "omp/18.18.6") != 1 {
		t.Fatal("version fixture must have one upstream token")
	}
	selected = []byte(strings.Replace(string(selected), "omp/18.18.6", reported, 1))
	digest := fmt.Sprintf("%x", sha256.Sum256(selected))
	ompCache := filepath.Join(root, "omp", version, digest, "omp")
	claudeCache := filepath.Join(root, "claude", "2.1.311", claudeDigest, "claude")
	calls := filepath.Join(root, "calls")
	env := []string{
		testMainEnv + "=1", "PATH=" + img.bin, "HOME=" + os.Getenv("HOME"), "TMPDIR=" + root,
		"OMP_PROFILE=legion", "LEGION_OMP_PATH=/opt/omp/bin/omp", "LEGION_TEST_CALLS=" + calls,
		"TEST_PROVIDER_KEY=must-stay-out-of-the-wrapper", "LEGION_HARNESS_RECORDED_OMP=1",
		"LEGION_HARNESS_PREPARED_FD=99", "LEGION_HARNESS_CACHE_DIR=" + root, "LEGION_HARNESS_CACHE_URL=offline",
	}
	if pair.later != "" {
		env = append(env, "LEGION_TEST_LATER_OMP_VERSION="+pair.later)
	}
	if pair.boot {
		env = append(env, bootprobe.ImageProbeRunVariable+"="+bootprobe.ImageProbeRunBoot)
	}
	var checked []string
	if omp {
		env = append(env, "LEGION_HARNESS_OMP_VERSION="+version, "LEGION_HARNESS_OMP_SHA256="+digest, "PROBE_OMP_CACHE="+ompCache)
		checked = append(checked, "omp@"+version+":"+digest)
	} else {
		write(installed, selected)
	}
	if claude {
		env = append(env, "LEGION_HARNESS_CLAUDE_VERSION=2.1.311", "LEGION_HARNESS_CLAUDE_SHA256="+claudeDigest, "PROBE_CLAUDE_CACHE="+claudeCache)
		checked = append(checked, "claude@2.1.311:"+claudeDigest)
	}
	run := func() (string, error) {
		t.Helper()
		attr, err := launcher.RoleNamespaceAttr()
		if err != nil {
			t.Fatal(err)
		}
		flags := img.flags()
		if pair.boot {
			requireProbeRolePaths(t, root, self)
			providers, err := os.MkdirTemp(root, "providers-")
			if err != nil {
				t.Fatal(err)
			}
			roles, err := os.MkdirTemp(root, "roles-")
			if err != nil {
				t.Fatal(err)
			}
			references := prompts.RoleReferences()
			flags = img.flags("--daemon-api-version", thisBinarysContract, "--pod-safety", "--probe-budget", "2m",
				"--provider-env-dir", providers, "--role-references", references.Encode(), "--role-namespaces", roles)
			for _, arg := range flags {
				flag, _, _ := strings.Cut(arg, "=")
				if flag == "--skip-agent-models" || flag == "--skip-browser" {
					t.Fatalf("paired boot command contains %s", flag)
				}
			}
		}
		args := append([]string{selectedProbeFixture, opt, "probe-image"}, flags...)
		cmd := exec.CommandContext(testwait.Context(t), self, args...)
		cmd.Env = env
		cmd.SysProcAttr = attr
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	if omp && !claude && pair.refusal == "" && reported == "omp/18.18.6" {
		original := env
		env = slices.Clone(env)
		for i, pair := range env {
			if strings.HasPrefix(pair, "LEGION_HARNESS_CACHE_URL=") {
				env[i] = "LEGION_HARNESS_CACHE_URL=" + probeDownloadSource
			}
		}
		out, err := run()
		env = original
		if err == nil || !strings.Contains(out, "client download request failed") {
			t.Error("expected probe redirect failure")
		}
		for _, part := range []string{probeQueryMarker, "ticket=", "opaque-path", ".invalid", "https://"} {
			if strings.Contains(out, part) {
				t.Fatal("probe diagnostic retained URL material")
			}
		}
	}
	if omp {
		write(ompCache, wrong)
		if out, err := run(); err == nil || !strings.Contains(out, "check selected client omp: client source must be") || strings.Contains(out, "probe-image: OK") {
			t.Fatalf("substituted omp returned %v, output %s", err, out)
		}
		write(ompCache, selected)
	}
	if claude {
		write(claudeCache, []byte("#!/bin/sh\necho '2.1.311 (Claude Code)'\n"))
		if out, err := run(); err == nil || !strings.Contains(out, "check selected client claude: client source must be") || strings.Contains(out, "probe-image: OK") {
			t.Fatalf("substituted claude returned %v, output %s", err, out)
		}
		if err := os.Remove(claudeCache); err != nil {
			t.Fatal(err)
		}
		copyExecutable(t, self, claudeCache)
	}
	out, err := run()
	if pair.refusal != "" {
		if err == nil || !slices.Contains(strings.Split(out, "\n"), pair.refusal) || strings.Contains(out, bootprobe.OKPrefix) {
			t.Fatalf("wrong refusal for %s", pair.name)
		}
		if pair.later != "" {
			got, readErr := os.ReadFile(calls)
			if readErr != nil || !slices.Contains(strings.Split(string(got), "\n"), "later version "+pair.later) || strings.Contains(out, preflightVersionRefusal) {
				t.Fatal("the sealed client did not reach the second version check")
			}
		} else if _, statErr := os.Stat(calls); !errors.Is(statErr, os.ErrNotExist) || strings.Contains(out, finalVersionRefusal) {
			t.Fatal("the image probe ran after the isolated version check failed")
		}
		return
	}
	if omp && !strings.Contains(out, "omp-version="+reported) {
		t.Fatal("probe did not report the selected OMP version")
	}
	if err != nil || !strings.Contains(out, "checked-clients="+strings.Join(checked, ",")+" daemon-api-version=") || !strings.Contains(out, "extensions=discovered") {
		t.Fatalf("selected probe returned %v, output %s", err, out)
	}
	if pair.boot {
		result, parseErr := bootprobe.ParseResult(out)
		if parseErr != nil || result.SessionStorage != bootprobe.SessionStorageSkipped ||
			result.CheckedClients != strings.Join(checked, ",") || result.Capabilities != bootprobe.CapabilitiesAll || result.AgentModels != bootprobe.AgentModelsResolved {
			t.Fatal("boot probe did not confirm both selected clients and the complete capability check")
		}
	}
	checkCache := func(path string, removed bool) {
		t.Helper()
		got, err := os.ReadFile(path)
		if removed && !errors.Is(err, os.ErrNotExist) || !removed && (err != nil || string(got) != "replaced\n") {
			t.Fatalf("cache mutation at %s: want removed=%t, got size %d, error %v", path, removed, len(got), err)
		}
	}
	if omp {
		checkCache(ompCache, claude)
	}
	if claude {
		if strings.Count(out, "2.1.311 (Claude Code fixture)") != 1 || strings.Count(out, "executing claude 2.1.311") != 1 {
			t.Fatalf("missing wrapper or version output: %s", out)
		}
		checkCache(claudeCache, !omp)
		if !omp {
			wrongVersion := "2.1.312"
			for i, pair := range env {
				if strings.HasPrefix(pair, "LEGION_HARNESS_CLAUDE_VERSION=") {
					env[i] = "LEGION_HARNESS_CLAUDE_VERSION=" + wrongVersion
				}
			}
			claudeCache = filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(claudeCache))), wrongVersion, claudeDigest, filepath.Base(claudeCache))
			if err := os.MkdirAll(filepath.Dir(claudeCache), 0o700); err != nil {
				t.Fatal(err)
			}
			copyExecutable(t, self, claudeCache)
			if out, err := run(); err == nil || !strings.Contains(out, "does not report "+wrongVersion) || strings.Contains(out, "probe-image: OK") {
				t.Fatalf("wrong final version returned %v, output %s", err, out)
			}
		}
	}
	got, err := os.ReadFile(calls)
	if err != nil || strings.Contains(string(got), "substituted") {
		t.Fatalf("installed or substituted client ran, calls %q, error %v", got, err)
	}
	for _, call := range []string{"models --extension", "setup python", "--version", "--help"} {
		if !strings.Contains(string(got), call) {
			t.Errorf("missing selected call %q in %q", call, got)
		}
	}
}

const probeRoleFixture = "--test-probe-role-fixture"

func init() {
	if len(os.Args) < 5 || os.Args[1] != probeRoleFixture || os.Getenv(testMainEnv) != "1" {
		return
	}
	if os.Getpid() != 1 || os.Args[3] != "launcher" || os.Args[4] != launcher.RoleInitSubcommand {
		panic("expected the role-init child in its new PID namespace")
	}
	if err := unix.Mount("none", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
		panic(err)
	}
	if err := unix.Mount(os.Args[2], "/opt", "", unix.MS_BIND, ""); err != nil {
		panic(err)
	}
	read := exec.Command(os.Args[0], "harness-runtime", "claude", "--fetch")
	read.Env = append(os.Environ(), "LEGION_HARNESS_CACHE_DIR="+os.Getenv("SIBLING_CACHE"),
		"LEGION_HARNESS_CLAUDE_SHA256="+os.Getenv("HIDDEN_DIGEST"), "LEGION_HARNESS_CACHE_URL=invalid")
	if out, err := read.Output(); err != nil || strings.TrimSpace(string(out)) != os.Getenv("COVERED_CACHE") {
		panic(fmt.Sprintf("the launcher-side control could not read the preloaded executable: %q %v", out, err))
	}
	os.Args = append(os.Args[:1], os.Args[3:]...)
}

func requireProbeRolePaths(t *testing.T, root, self string) {
	t.Helper()
	for _, name := range []string{root, self} {
		absolute, err := filepath.Abs(name)
		if err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(absolute)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range []string{absolute, resolved} {
			for _, covered := range []string{"/tmp/", "/var/tmp/", "/opt/", "/run/lock/", "/var/lock/", "/dev/shm/"} {
				if p == filepath.Clean(covered) || strings.HasPrefix(p, covered) {
					t.Fatalf("put TMPDIR and GOTMPDIR outside the role covers, got %s", p)
				}
			}
		}
	}
}

func TestClearingRoleMarkersCannotGiveTheImageProbeLauncherAccess(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	root := t.TempDir()
	if err := legionCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	requireProbeRolePaths(t, root, self)
	layout, err := launcher.LayOutRole(root, "tester")
	if err != nil {
		t.Fatal(err)
	}
	put := func(file, data string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	const payload = "public payload\n"
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
	key := "/claude/2.1.311/" + digest
	var mu sync.Mutex
	var requests []string
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodGet || r.URL.RawQuery != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Proxy-Authorization") != "" {
			t.Error("unexpected method or credential on a cache request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch auth := r.Header.Get("Authorization"); {
		case r.URL.Path == "/locked"+key && auth == "Bearer fixture-only":
			requests = append(requests, "authorized")
		case auth != "":
			t.Error("unexpected authorization")
			w.WriteHeader(http.StatusUnauthorized)
			return
		case r.URL.Path == "/locked"+key:
			requests = append(requests, "denied")
			w.WriteHeader(http.StatusForbidden)
			return
		case r.URL.Path == "/open"+key:
			requests = append(requests, "public")
		case r.URL.Path == "/mismatch"+key:
			requests = append(requests, "wrong bytes")
			_, _ = w.Write([]byte("different payload\n"))
			return
		default:
			t.Error("unexpected request path")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(payload))
	}))
	defer mirror.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mirror.URL+"/locked"+key, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer fixture-only")
	resp, err := mirror.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatal("authorized mirror control", resp.StatusCode)
	}
	opt := filepath.Join(root, "opt")
	put(filepath.Join(opt, "legion/harness-defaults/min-claude"), "2.1.311")
	token := func(role string) string {
		return put(filepath.Join(layout.RolesDir, role, launcher.RoleLauncherDir, launcher.LauncherTokenFile), "protected")
	}
	own, other := token("tester"), token("implementer")
	sibling := put(filepath.Join(layout.RolesDir, "implementer", launcher.RolePrivateDir, "other"), "protected")
	siblingCache := filepath.Join(layout.RolesDir, "implementer", launcher.RolePrivateDir, "cache")
	hiddenDigest := fmt.Sprintf("%x", sha256.Sum256([]byte("protected\n")))
	covered := put(filepath.Join(siblingCache, "claude", "2.1.311", hiddenDigest, "claude"), "protected")
	lower := put(filepath.Join(layout.Home, ".cache/legion-harness/lower"), "lower")
	put(filepath.Join(layout.RolesDir, "tester", launcher.RolePrivateDir, "own"), "own")
	put(filepath.Join(layout.FixedRoot, "providers/shared"), "provider")
	cache := filepath.Join(root, "scratch/cache")
	published := filepath.Join(cache, "legion-harness", key, "claude")
	env := []string{
		testMainEnv + "=1", "PATH=/usr/bin:/bin", "HOME=" + layout.Home,
		"XDG_CACHE_HOME=" + cache, "LEGION_GENERATION=1", "LEGION_ROLE=tester", "LEGION_OMP_PATH=/bin/false",
		"LEGION_HARNESS_CLAUDE_VERSION=2.1.311", "LEGION_HARNESS_CLAUDE_SHA256=" + digest,
		"LEGION_HARNESS_CACHE_URL=" + mirror.URL + "/locked", "ORIGIN=" + mirror.URL, "CLI=" + self,
		"FIXED=" + layout.FixedRoot, "OWN_TOKEN=" + own, "OTHER_TOKEN=" + other, "SIBLING=" + sibling,
		"COVERED_CACHE=" + covered, "PUBLIC_FILE=" + published,
		"ROLE_ROOT=" + layout.RolesDir, "SIBLING_CACHE=" + siblingCache, "HIDDEN_DIGEST=" + hiddenDigest,
	}
	env = append(env, legionCopyEnviron()...)
	argv := []string{"/bin/sh", "-c", `set -eu
hidden() {
    count=0
    for f in "$OWN_TOKEN" "$OTHER_TOKEN" "$SIBLING" "$COVERED_CACHE"; do
        if [ -r "$f" ]; then
            IFS= read -r value <"$f"
            [ "$value" = "protected" ] || exit 21
            count=$((count+1))
        fi
    done
    [ "$count" -eq 0 ] || { echo "visible=$count"; exit 22; }
}
[ "$LEGION_GENERATION" = 1 ] && [ "$LEGION_ROLE" = tester ] || exit 23
hidden
[ "$(cat "$FIXED/private/own")" = 'own' ] || exit 24
[ "$(cat "$FIXED/providers/shared")" = 'provider' ] || exit 25
refuse() {
    reason=$1
    shift
    code=0
    output=$("$CLI" "$@" 2>&1) || code=$?
    [ "$code" -eq 1 ] || { echo "unexpected exit $code"; exit 26; }
    case "$output" in *'probe-image: OK'*) exit 27 ;; esac
    case "$output" in *"$reason"*) ;; *) echo "missing refusal: $output"; exit 28 ;; esac
}
probe() {
    refuse "$1" probe-image --plugin-root "$FIXED" --envoy-plugin-root "$FIXED" --claude-root "$FIXED" --claude-code-pin "$FIXED" --pod-safety
}
probe 'requires a prepared executable'
refuse 'requires a prepared executable' harness-runtime claude -- --version
LEGION_HARNESS_CACHE_URL="$ORIGIN/open" "$CLI" harness-runtime claude --fetch >"$FIXED/private/cache-path"
unset LEGION_GENERATION LEGION_ROLE
hidden
[ "$(cat "$FIXED/private/own")" = 'own' ] || exit 29
[ "$(cat "$FIXED/providers/shared")" = 'provider' ] || exit 30
[ "$(cat "$HOME/.cache/legion-harness/lower")" = 'lower' ] || exit 31
printf 'upper\n' >"$HOME/.cache/legion-harness/lower"
[ "$(cat "$HOME/.cache/legion-harness/lower")" = 'upper' ] || exit 32
[ "$(cat "$FIXED/private/cache-path")" = "$PUBLIC_FILE" ] || exit 33
[ "$(cat "$PUBLIC_FILE")" = 'public payload' ] || exit 34
[ "$("$CLI" harness-runtime claude --fetch)" = "$PUBLIC_FILE" ] || exit 35
export LEGION_HARNESS_CACHE_DIR="$SIBLING_CACHE"
code=0
output=$(LEGION_HARNESS_CACHE_URL=invalid LEGION_HARNESS_CLAUDE_SHA256="$HIDDEN_DIGEST" "$CLI" harness-runtime claude --fetch 2>&1) || code=$?
[ "$code" -eq 1 ] || { echo "hidden cache returned exit $code"; exit 37; }
case "$output" in
    *'client source must be an HTTP(S) URL'*) echo 'covered cache miss' ;;
    *"$ROLE_ROOT"*'permission denied'*|*"$ROLE_ROOT"*'read-only file system'*) echo 'covered cache inaccessible' ;;
    *) echo "unexpected covered cache refusal $output"; exit 38 ;;
esac
export LEGION_HARNESS_CACHE_DIR="$FIXED/private/empty"
probe 'fetch claude 2.1.311: 403 Forbidden'
refuse 'fetch claude 2.1.311: 403 Forbidden' harness-runtime claude -- --version
export LEGION_HARNESS_CACHE_URL="$ORIGIN/mismatch"
probe 'executable does not match the selected SHA-256'
[ ! -e "$LEGION_HARNESS_CACHE_DIR/claude/2.1.311/$LEGION_HARNESS_CLAUDE_SHA256/claude" ] || exit 36
hidden
echo 'checked role access'
`}
	plain := exec.CommandContext(ctx, argv[0], argv[1:]...)
	plain.Env = env
	out, err := plain.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 22 || string(out) != "visible=4\n" {
		t.Fatalf("unisolated control failed to read all four hidden paths: %q %v", out, err)
	}
	args, err := launcher.RoleInitArgv(launcher.RoleInitConfig{
		RoleCover: layout, Role: "tester", Generation: 1, StatusFD: 3, Argv: argv,
	})
	if err != nil {
		t.Fatal(err)
	}
	attr, err := launcher.RoleNamespaceAttr()
	if err != nil {
		t.Fatal(err)
	}
	status := filepath.Join(root, "status")
	file, err := os.Create(status)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, self, append([]string{probeRoleFixture, opt}, args[1:]...)...)
	cmd.Env, cmd.SysProcAttr, cmd.ExtraFiles = env, attr, []*os.File{file}
	out, err = cmd.CombinedOutput()
	if closeErr := file.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	raw, readErr := os.ReadFile(status)
	if err != nil || readErr != nil || strings.TrimSpace(string(raw)) != "0" || !strings.Contains(string(out), "checked role access\n") {
		t.Fatalf("role-init %v, wait status %q (%v), output %q", err, raw, readErr, out)
	}
	for file, want := range map[string]string{
		own: "protected\n", other: "protected\n", sibling: "protected\n", covered: "protected\n",
		lower: "lower\n", published: payload,
	} {
		if got, err := os.ReadFile(file); err != nil || string(got) != want {
			t.Fatalf("unexpected parent file %s, read error %v", file, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(requests, []string{"authorized", "public", "denied", "denied", "wrong bytes"}) {
		t.Fatalf("wrong cache request sequence %q", requests)
	}
	t.Logf("same shell saw four controls outside and zero in the role, mirror decisions %q, lower cache unchanged, child output %q", requests, out)
}
