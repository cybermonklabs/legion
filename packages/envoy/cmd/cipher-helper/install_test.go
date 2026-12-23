//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

type installRig struct {
	t      testing.TB
	dir    string
	env    map[string]string
	unit   string
	state  string
	sock   string
	exe    string
	stdout bytes.Buffer
}

const (
	failRestart           = "fail-restart"
	blockRestart          = "block-restart"
	queueRestart          = "queue-restart"
	sameProcess           = "same-process"
	failReadBeforeRestart = "fail-read-before-restart"
	failReadAfterRestart  = "fail-read-after-restart"
	helperDraining        = "helper-draining"
)

func newInstallRig(t *testing.T) *installRig {
	t.Helper()
	var real string
	dir := testtmp.WithoutAccepting(t, filepath.Join("cfg", "systemd", "user", "agent-secrets-helper.service"), needsEscaping, func(made string) error {
		resolved, err := filepath.EvalSymlinks(made)
		if err != nil {
			return err
		}
		if strings.ContainsAny(resolved, needsEscaping) {
			return fmt.Errorf("it resolves to %q, which holds one of %q", resolved, needsEscaping)
		}
		real = resolved
		return nil
	})
	bin, state := filepath.Join(dir, "bin"), filepath.Join(dir, "systemd")
	for _, d := range []string{bin, state} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := &installRig{t: t, dir: dir, state: state, sock: filepath.Join(dir, "h.sock"), exe: filepath.Join(real, "agent-secrets-helper"),
		unit: filepath.Join(dir, "cfg", "systemd", "user", "agent-secrets-helper.service")}
	r.write("active", "active\n")
	r.write("main-pid", "4100\n")
	script := "#!/bin/sh\n" +
		"s=" + shellword.Word(state) + "\n" +
		"[ \"$1\" = --user ] || exit 64\n" +
		"case \"$2\" in\n" +
		"is-active)\n" +
		"\tread -r state < \"$s/active\"; echo \"$state\"; exit 0 ;;\n" +
		"show)\n" +
		"\tif [ \"$3\" = --property=Job ]; then\n" +
		"\t\tif [ -e \"$s/job\" ]; then read -r job < \"$s/job\"; echo \"$job\"; fi\n" +
		"\t\texit 0\n" +
		"\tfi\n" +
		"\t[ \"$3\" = --property=MainPID ] || exit 64\n" +
		"\tif [ -e \"$s/restarts\" ]; then marker=" + failReadAfterRestart + "; else marker=" + failReadBeforeRestart + "; fi\n" +
		"\t[ -e \"$s/$marker\" ] && exit 1\n" +
		"\tread -r pid < \"$s/main-pid\"; echo \"$pid\"; exit 0 ;;\n" +
		"daemon-reload)\n" +
		"\twhile IFS= read -r line; do printf '%s\\n' \"$line\"; done < " + shellword.Word(r.unit) + " > \"$s/loaded\"; exit 0 ;;\n" +
		"enable)\n" +
		"\t[ \"$3\" = --now ] && [ \"$4\" = " + helper.UnitName + " ] || exit 64\n" +
		"\t: > \"$s/enabled\"; echo active > \"$s/active\"; exit 0 ;;\n" +
		"restart)\n" +
		"\t[ \"$3\" = " + helper.UnitName + " ] || exit 64\n" +
		"\tif [ -e \"$s/" + helperDraining + "\" ]; then echo drained >> \"$s/restarts\"; else echo live >> \"$s/restarts\"; fi\n" +
		"\t[ -e \"$s/" + failRestart + "\" ] && exit 1\n" +
		"\tif [ -e \"$s/" + blockRestart + "\" ]; then\n" +
		"\t\t[ -e \"$s/" + queueRestart + "\" ] && echo 7 > \"$s/job\"\n" +
		"\t\t" + systemctlSleep + "\n" +
		"\tfi\n" +
		"\t[ -e \"$s/" + sameProcess + "\" ] && exit 0\n" +
		"\tread -r pid < \"$s/main-pid\"; echo $((pid + 1)) > \"$s/main-pid\"; exit 0 ;;\n" +
		"esac\n" +
		"exit 64\n"
	if err := testexec.WriteFile(filepath.Join(bin, "systemctl"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(r.exe, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	r.env = map[string]string{"HOME": dir, "XDG_CONFIG_HOME": filepath.Join(dir, "cfg"), "XDG_RUNTIME_DIR": filepath.Join(dir, "run"), "AGENT_SECRETS_HELPER_SOCK": r.sock}
	return r
}

func (r *installRig) write(name, content string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.state, name), []byte(content), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *installRig) set(markers ...string) {
	r.t.Helper()
	for _, marker := range markers {
		r.write(marker, "")
	}
}

func (r *installRig) run(args ...string) error {
	r.t.Helper()
	return r.runAs(r.exe, args...)
}

func (r *installRig) runAs(exe string, args ...string) error {
	r.t.Helper()
	return r.prepare(exe, args...)()
}

func (r *installRig) prepare(exe string, args ...string) func() error {
	r.t.Helper()
	if err := r.foreignSocket(); err != nil {
		r.t.Fatal(err)
	}
	r.stdout.Reset()
	return func() error { return install(args, env(r.env), exe, &r.stdout) }
}

func (r *installRig) foreignSocket() error {
	cfg, err := loadConfig(env(r.env))
	if err != nil {
		return nil
	}
	if !filepath.IsAbs(cfg.Socket) {
		return nil
	}
	if rel, err := filepath.Rel(r.dir, cfg.Socket); err != nil || !filepath.IsLocal(rel) {
		return fmt.Errorf("install would reach %s, a socket this test did not create under %s", cfg.Socket, r.dir)
	}
	return nil
}

type systemdState struct {
	loaded   []byte
	enabled  bool
	active   string
	restarts []string
}

func (r *installRig) systemd() systemdState {
	r.t.Helper()
	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join(r.state, name))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			r.t.Fatal(err)
		}
		return data
	}
	_, err := os.Stat(filepath.Join(r.state, "enabled"))
	return systemdState{
		loaded:   read("loaded"),
		enabled:  err == nil,
		active:   strings.TrimSpace(string(read("active"))),
		restarts: strings.Fields(string(read("restarts"))),
	}
}

func (s systemdState) untouched() bool { return s.loaded == nil && !s.enabled && len(s.restarts) == 0 }

func (s systemdState) String() string {
	return fmt.Sprintf("reloaded %v, enabled %v, %s, restarts of a helper %q", s.loaded != nil, s.enabled, s.active, s.restarts)
}

func (r *installRig) forgetSystemd() {
	r.t.Helper()
	for _, name := range []string{"loaded", "enabled", "restarts"} {
		if err := os.Remove(filepath.Join(r.state, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			r.t.Fatal(err)
		}
	}
}

type fakeHelper struct {
	sessions      []helper.SessionInfo
	arriving      []helper.SessionInfo
	predatesDrain bool
	refuseUndrain bool

	marker   string
	mu       sync.Mutex
	draining bool
	asked    map[string]int
}

func (r *installRig) serve(t *testing.T, h *fakeHelper) *fakeHelper {
	t.Helper()
	h.marker, h.asked = filepath.Join(r.state, helperDraining), map[string]int{}
	ln, err := net.Listen("unix", r.sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			var req helper.Request
			_ = json.Unmarshal(line, &req)
			data, _ := json.Marshal(h.answer(req.Op))
			_, _ = conn.Write(append(data, '\n'))
			_ = conn.Close()
		}
	}()
	return h
}

func (h *fakeHelper) answer(op string) helper.Response {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked[op]++
	switch op {
	case "sessions":
		return helper.Response{OK: true, Sessions: h.sessions}
	case "drain":
		if h.predatesDrain {
			return helper.Response{Code: helper.CodeBadRequest, Error: "unknown op drain"}
		}
		h.sessions, h.arriving = append(h.sessions, h.arriving...), nil
		if len(h.sessions) == 0 {
			h.draining = true
			_ = os.WriteFile(h.marker, nil, 0o644)
		}
		return helper.Response{OK: true, Sessions: h.sessions}
	case "undrain":
		if h.refuseUndrain {
			return helper.Response{Code: helper.CodeBadRequest, Error: "refused"}
		}
		h.draining = false
		_ = os.Remove(h.marker)
		return helper.Response{OK: true}
	}
	return helper.Response{Code: helper.CodeBadRequest, Error: "unknown op " + op}
}

func (h *fakeHelper) Draining() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.draining
}

func (h *fakeHelper) Asked(op string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.asked[op]
}

type unitFile map[string]map[string][]string

func readUnit(t *testing.T, path string) unitFile {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	u := unitFile{}
	var section map[string][]string
	for n, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if name, ok := strings.CutPrefix(line, "["); ok && strings.HasSuffix(name, "]") {
			name = strings.TrimSuffix(name, "]")
			if u[name] == nil {
				u[name] = map[string][]string{}
			}
			section = u[name]
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok || section == nil {
			t.Fatalf("line %d of the unit, %q, is no setting of a section:\n%s", n+1, line, data)
		}
		key = strings.TrimSpace(key)
		section[key] = append(section[key], strings.TrimSpace(value))
	}
	return u
}

func (u unitFile) value(t *testing.T, section, key string) string {
	t.Helper()
	values := u[section][key]
	if len(values) != 1 {
		t.Fatalf("the unit sets [%s] %s %d times, %q; want once", section, key, len(values), values)
	}
	return values[0]
}

func (u unitFile) execStart(t *testing.T) []string {
	t.Helper()
	return strings.Fields(u.value(t, "Service", "ExecStart"))
}

func (u unitFile) environment(t *testing.T) map[string]string {
	t.Helper()
	environment := map[string]string{}
	for _, setting := range u["Service"]["Environment"] {
		if strings.ContainsAny(setting, `"'\%$`) {
			t.Fatalf("Environment=%s quotes, escapes or expands, which systemd would not read as written", setting)
		}
		for _, assignment := range strings.Fields(setting) {
			name, value, ok := strings.Cut(assignment, "=")
			if !ok || name == "" {
				t.Fatalf("Environment=%s holds %q, which assigns no variable", setting, assignment)
			}
			environment[name] = value
		}
	}
	return environment
}

func installedEnvironment(t *testing.T, r *installRig) map[string]string {
	t.Helper()
	return readUnit(t, r.unit).environment(t)
}

func wantEnvironment(t *testing.T, got, want map[string]string) {
	t.Helper()
	if !maps.Equal(got, want) {
		t.Errorf("the unit's service environment is\n%v\nwant\n%v", got, want)
	}
}

func defaultSignIns(home string) string {
	return filepath.Join(home, ".local", "state", "agent-secrets", cipherclient.SignInsDir)
}

func listedSessions(out string) []string {
	var listed []string
	for line := range strings.Lines(out) {
		if fields := strings.Split(strings.TrimSuffix(line, "\n"), "\t"); len(fields) == 4 {
			listed = append(listed, fields[0]+"\t"+fields[1])
		}
	}
	return listed
}

func holdBound(t *testing.T, bound time.Duration) (end func()) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(context.Background())
	previous := boundedContext
	boundedContext = func(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
		if d != bound {
			return previous(parent, d)
		}
		return ctx, func() {}
	}
	end = func() { cancel(context.DeadlineExceeded) }
	t.Cleanup(func() {
		end()
		boundedContext = previous
	})
	return end
}

func TestInstallWritesTheUnitForThisBinary(t *testing.T) {
	r := newInstallRig(t)
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	u := readUnit(t, r.unit)
	if argv, want := u.execStart(t), []string{r.exe, "serve"}; !slices.Equal(argv, want) {
		t.Errorf("ExecStart runs %q, want %q", argv, want)
	}
	if url := u.environment(t)["AGENT_SECRETS_URL"]; url != "https://secrets.example" {
		t.Errorf("the unit's helper reads AGENT_SECRETS_URL=%q, want https://secrets.example", url)
	}
	for _, s := range []struct{ section, key, want string }{
		{"Service", "Restart", "always"},
		{"Service", "RestartSec", "10"},
		{"Install", "WantedBy", "default.target"},
	} {
		if got := u.value(t, s.section, s.key); got != s.want {
			t.Errorf("[%s] %s=%s, want %s", s.section, s.key, got, s.want)
		}
	}
	info, err := os.Stat(r.unit)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("unit mode %v, want 0600: it holds AGENT_SECRETS_URL", perm)
	}
	written, err := os.ReadFile(r.unit)
	if err != nil {
		t.Fatal(err)
	}
	s := r.systemd()
	if !bytes.Equal(s.loaded, written) {
		t.Errorf("the user manager holds the unit %q, want the one install wrote", s.loaded)
	}
	if !s.enabled || s.active != "active" {
		t.Errorf("the user manager: %s; want the unit enabled and active", s)
	}
}

func TestInstallResolvesSymlinksAndTakesTheURLFromTheEnvironment(t *testing.T) {
	r := newInstallRig(t)
	link := filepath.Join(filepath.Dir(r.exe), "link")
	if err := os.Symlink(r.exe, link); err != nil {
		t.Fatal(err)
	}
	r.env["AGENT_SECRETS_URL"] = "https://env.example"
	if err := r.runAs(link); err != nil {
		t.Fatal(err)
	}
	u := readUnit(t, r.unit)
	if argv := u.execStart(t); len(argv) == 0 || argv[0] != r.exe {
		t.Errorf("ExecStart runs %q, want the resolved %s", argv, r.exe)
	}
	if url := u.environment(t)["AGENT_SECRETS_URL"]; url != "https://env.example" {
		t.Errorf("the unit's helper reads AGENT_SECRETS_URL=%q, want https://env.example", url)
	}
}

// TestInstallWritesTheHelpersEnvironmentIntoTheUnit: each helper setting set in install's
// environment (the socket, the operator file, the machine file and the key directory whose
// sign-ins say whose authority a session enrols under, beside the broker URL) becomes an
// Environment= line, so the unit's helper reads the machine file and listens on the socket
// install probed; one that is unset is left out, and a value a unit line would need escaped is
// refused, writing nothing.
func TestInstallWritesTheHelpersEnvironmentIntoTheUnit(t *testing.T) {
	r := newInstallRig(t)
	set := map[string]string{
		"AGENT_SECRETS_OPERATOR_FILE": filepath.Join(r.dir, "operator"),
		"AGENT_SECRETS_MACHINE_FILE":  filepath.Join(r.dir, "machine.json"),
		"AGENT_SECRETS_KEY_DIR":       filepath.Join(r.dir, "keys"),
	}
	maps.Copy(r.env, set)
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	want := maps.Clone(set)
	want["AGENT_SECRETS_URL"] = "https://secrets.example"
	want["AGENT_SECRETS_HELPER_SOCK"] = r.sock
	want[cipherclient.SignInDirVar] = defaultSignIns(r.env["HOME"])
	wantEnvironment(t, installedEnvironment(t, r), want)

	bare := newInstallRig(t)
	delete(bare.env, "AGENT_SECRETS_HELPER_SOCK")
	if err := bare.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	wantEnvironment(t, installedEnvironment(t, bare), map[string]string{
		"AGENT_SECRETS_URL":       "https://secrets.example",
		cipherclient.SignInDirVar: defaultSignIns(bare.env["HOME"]),
	})

	spaced := newInstallRig(t)
	spaced.env["AGENT_SECRETS_MACHINE_FILE"] = filepath.Join(spaced.dir, "my machine.json")
	if err := spaced.run("--url", "https://secrets.example"); err == nil || !strings.Contains(err.Error(), "AGENT_SECRETS_MACHINE_FILE") {
		t.Fatalf("install with a spaced machine file: %v; want a refusal naming AGENT_SECRETS_MACHINE_FILE", err)
	}
	if _, err := os.Stat(spaced.unit); !os.IsNotExist(err) {
		t.Fatalf("a refused install wrote the unit: %v", err)
	}
}

// TestInstallWritesTheResolvedSignInDirectoryIntoTheUnit: the sign-in store falls back to
// $XDG_STATE_HOME/agent-secrets (cipherclient.SignIns), and the unit carries neither this
// shell's AGENT_SECRETS_SIGNIN_DIR nor its XDG_STATE_HOME. So install resolves the directory
// and writes it, set or not: copied only when set, a box with a non-default XDG_STATE_HOME has
// `agent-secrets login` write one directory while the unit's helper reads ~/.local/state, and
// every session on it enrols as the machine rather than as the person signed in.
func TestInstallWritesTheResolvedSignInDirectoryIntoTheUnit(t *testing.T) {
	for _, c := range []struct{ name, stateHome, named string }{
		{name: "a state home of its own", stateHome: "state"},
		{name: "no state home at all"},
		{name: "the directory named outright", stateHome: "state", named: "signins"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newInstallRig(t)
			home := r.env["HOME"]
			want := defaultSignIns(home)
			if c.stateHome != "" {
				r.env["XDG_STATE_HOME"] = filepath.Join(home, c.stateHome)
				want = filepath.Join(home, c.stateHome, "agent-secrets", cipherclient.SignInsDir)
			}
			if c.named != "" {
				r.env[cipherclient.SignInDirVar] = filepath.Join(home, c.named)
				want = filepath.Join(home, c.named)
			}
			if err := r.run("--url", "https://secrets.example"); err != nil {
				t.Fatal(err)
			}
			if got := installedEnvironment(t, r)[cipherclient.SignInDirVar]; got != want {
				t.Errorf("the unit's helper reads %s=%q, want %q, the directory `agent-secrets login` writes", cipherclient.SignInDirVar, got, want)
			}
		})
	}
}

// TestInstallWritesThisMachinesIdentityIntoTheUnit: without these the installed helper proves
// no identity of its own — it falls back to the device-grant machine login, which a broker with
// BROKER_MACHINE_LOGIN_URL unset does not serve — and knows no sign-in client, so it ignores
// every `agent-secrets login` on the box. Each is written when set, with the same escaping and
// absolute-path rules as the helper's own files.
func TestInstallWritesThisMachinesIdentityIntoTheUnit(t *testing.T) {
	const deviceSecret = "example-device-secret"
	r := newInstallRig(t)
	identity := map[string]string{
		cipherclient.IdentityVar:               cipherclient.IdentityPool,
		cipherclient.MachineTokenFileVar:       filepath.Join(r.dir, "token"),
		cipherclient.MachineAudienceVar:        "https://secrets.example",
		cipherclient.PoolAudienceVar:           "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/p/providers/v",
		cipherclient.PoolAccountVar:            "example-fleet@example-project.iam.gserviceaccount.com",
		cipherclient.SignInIssuerVar:           "https://accounts.google.com",
		cipherclient.SignInClientIDVar:         "example-device-client.apps.googleusercontent.com",
		cipherclient.SignInClientSecretFileVar: filepath.Join(r.dir, "device-client-secret"),
		cipherclient.PersonVar:                 "ada@example.com",
		cipherclient.SessionVar:                "this-box",
	}
	maps.Copy(r.env, identity)
	if err := os.WriteFile(identity[cipherclient.SignInClientSecretFileVar], []byte(deviceSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	want := maps.Clone(identity)
	want["AGENT_SECRETS_URL"] = "https://secrets.example"
	want["AGENT_SECRETS_HELPER_SOCK"] = r.sock
	want[cipherclient.SignInDirVar] = defaultSignIns(r.env["HOME"])
	wantEnvironment(t, installedEnvironment(t, r), want)
	if written, err := os.ReadFile(r.unit); err != nil || bytes.Contains(written, []byte(deviceSecret)) {
		t.Errorf("the unit (%v) holds the device client's secret, where it names the secret's file:\n%s", err, written)
	}

	spaced := newInstallRig(t)
	spaced.env[cipherclient.PoolAccountVar] = "an account@example.com"
	if err := spaced.run("--url", "https://secrets.example"); err == nil || !strings.Contains(err.Error(), cipherclient.PoolAccountVar) {
		t.Fatalf("install with a spaced pool account: %v; want a refusal naming %s", err, cipherclient.PoolAccountVar)
	}
	if _, err := os.Stat(spaced.unit); !os.IsNotExist(err) {
		t.Fatalf("a refused install wrote the unit: %v", err)
	}

	relative := newInstallRig(t)
	relative.env[cipherclient.IdentityVar] = cipherclient.IdentityMetadata
	relative.env[cipherclient.MachineAudienceVar] = "https://secrets.example"
	if err := relative.run("--url", "https://secrets.example"); err != nil {
		t.Fatalf("install with a metadata identity: %v; want it written, since neither value is a path", err)
	}
}

// TestInstallRefusesARelativeHelperPath: the unit's helper runs in another working directory than
// install, so a relative path in any variable install writes would name another file; install
// refuses it, naming the variable, and writes nothing.
func TestInstallRefusesARelativeHelperPath(t *testing.T) {
	for _, name := range []string{
		"AGENT_SECRETS_HELPER_SOCK", "AGENT_SECRETS_OPERATOR_FILE", "AGENT_SECRETS_MACHINE_FILE",
		cipherclient.MachineTokenFileVar, cipherclient.SignInClientSecretFileVar,
	} {
		r := newInstallRig(t)
		r.env[name] = "relative/" + strings.ToLower(name)
		err := r.run("--url", "https://secrets.example")
		if err == nil || !strings.Contains(err.Error(), name) || !strings.Contains(err.Error(), "absolute") {
			t.Errorf("install with a relative %s: %v; want a refusal naming it and asking for an absolute path", name, err)
		}
		if _, err := os.Stat(r.unit); !os.IsNotExist(err) {
			t.Errorf("an install refused for a relative %s wrote the unit: %v", name, err)
		}
	}
}

func TestInstallIsANoOpWhenNothingChanged(t *testing.T) {
	r := newInstallRig(t)
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	before, _ := os.Stat(r.unit)
	r.forgetSystemd()
	r.serve(t, &fakeHelper{})
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	after, _ := os.Stat(r.unit)
	if !after.ModTime().Equal(before.ModTime()) || !os.SameFile(before, after) {
		t.Error("the unchanged unit was rewritten")
	}
	if s := r.systemd(); !s.untouched() {
		t.Fatalf("the user manager changed for an unchanged unit: %s", s)
	}
}

// TestInstallNarrowsAnUnchangedUnitAnOlderInstallLeftReadable: a unit an older install wrote
// 0644 holds the same broker URL; a re-run with nothing changed leaves it 0600 and runs nothing.
func TestInstallNarrowsAnUnchangedUnitAnOlderInstallLeftReadable(t *testing.T) {
	r := newInstallRig(t)
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(r.unit, 0o644); err != nil {
		t.Fatal(err)
	}
	r.forgetSystemd()
	r.serve(t, &fakeHelper{})
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(r.unit); fi.Mode().Perm() != 0o600 {
		t.Errorf("unit mode %v, want 0600", fi.Mode().Perm())
	}
	if s := r.systemd(); !s.untouched() {
		t.Fatalf("the user manager changed for an unchanged unit: %s", s)
	}
}

func TestInstallDrainsAndRestartsAHelperWithNoSessions(t *testing.T) {
	r := newInstallRig(t)
	r.serve(t, &fakeHelper{})
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	if s := r.systemd(); !slices.Equal(s.restarts, []string{"drained"}) {
		t.Fatalf("the user manager: %s; want one restart, of a drained helper", s)
	}
}

// TestInstallCannotTellWhetherTheRestartReplacedTheHelperWhenAReadFails: systemctl's restart
// answers success, and a read of the unit's main process, before or after it, fails. The restart
// may well have replaced the helper install drained, so install's error says install could not
// tell whether the restart replaced the helper, never that the helper was not restarted. Install
// undrains, which changes nothing on a new helper and lets an old one take sessions again, except
// while a job for the unit is still queued, which the error then names. An undrain the helper
// refused is an attempt, and the error says so.
func TestInstallCannotTellWhetherTheRestartReplacedTheHelperWhenAReadFails(t *testing.T) {
	for _, tc := range []struct {
		name, marker, read, says string
		queued, refuseUndrain    bool
		draining                 bool
	}{
		{name: "after the restart", marker: failReadAfterRestart, read: "after the restart"},
		{name: "before the restart", marker: failReadBeforeRestart, read: "before the restart"},
		{name: "after the restart with job 7 queued", marker: failReadAfterRestart, read: "after the restart", queued: true, draining: true, says: "job 7"},
		{name: "after the restart with the undrain refused", marker: failReadAfterRestart, read: "after the restart", refuseUndrain: true, draining: true, says: "attempted undrain"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newInstallRig(t)
			r.set(tc.marker)
			if tc.queued {
				r.write("job", "7\n")
			}
			h := r.serve(t, &fakeHelper{refuseUndrain: tc.refuseUndrain})
			err := r.run("--url", "https://secrets.example")
			if err == nil {
				t.Fatalf("install whose read of the main process %s failed returned nil; want an error saying it could not tell whether the restart replaced the helper", tc.read)
			}
			for _, want := range []string{"could not tell whether the restart replaced the helper", tc.read, tc.says} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("install whose read of the main process %s failed: %v; want it to name %q", tc.read, err, want)
				}
			}
			if strings.Contains(err.Error(), "not restarted") {
				t.Errorf("install whose read failed says the helper was not restarted: %v", err)
			}
			if got := h.Draining(); got != tc.draining {
				t.Errorf("the helper is draining %v after install; want %v", got, tc.draining)
			}
			if s := r.systemd(); !slices.Equal(s.restarts, []string{"drained"}) {
				t.Errorf("the user manager: %s; want one restart, of a drained helper", s)
			}
		})
	}
}

// TestUnitPropertyNamesTheBoundOfAReadThatDoesNotAnswer: a read of the unit still running at
// systemctlReadTimeout is killed, and its error names that bound rather than the kill. The fake
// systemctl never answers; the test ends the read's bound once it is running.
func TestUnitPropertyNamesTheBoundOfAReadThatDoesNotAnswer(t *testing.T) {
	bin := t.TempDir()
	if err := testexec.WriteFile(filepath.Join(bin, "systemctl"), []byte("#!/bin/sh\n"+systemctlSleep+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	end := holdBound(t, systemctlReadTimeout)
	child := newSystemctlChild(t)
	done := child.start(t, func() error {
		_, err := unitProperty("MainPID")
		return err
	})
	child.waitRunning(t, done)
	end()
	err := testwait.Receive(t, "unitProperty MainPID to return once its bound ended", done)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "--property=MainPID") || !strings.Contains(err.Error(), systemctlReadTimeout.String()) {
		t.Fatalf("a read that never answers: %v; want a deadline naming the read of MainPID and its bound %s", err, systemctlReadTimeout)
	}
}

// TestInstallNeverRestartsAHelperThatCannotDrain: a helper without the drain op cannot refuse a
// register between install's check and the restart, so install lists its sessions (none here, or
// two) and says to restart at a quiet moment, never restarting it itself.
func TestInstallNeverRestartsAHelperThatCannotDrain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sessions []helper.SessionInfo
		listed   []string
	}{
		{name: "no sessions"},
		{name: "sessions", sessions: []helper.SessionInfo{{PID: 41, RuntimeID: "rt-a"}, {PID: 42, RuntimeID: "rt-b"}}, listed: []string{"41\trt-a", "42\trt-b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newInstallRig(t)
			r.serve(t, &fakeHelper{sessions: tc.sessions, predatesDrain: true})
			if err := r.run("--url", "https://secrets.example"); err != nil {
				t.Fatal(err)
			}
			if s := r.systemd(); len(s.restarts) != 0 {
				t.Fatalf("the user manager: %s; want no restart of a helper that cannot drain", s)
			}
			out := r.stdout.String()
			if got := listedSessions(out); !slices.Equal(got, tc.listed) {
				t.Errorf("install listed the sessions %q, want %q:\n%s", got, tc.listed, out)
			}
			if !strings.Contains(out, "predates drain") || !strings.Contains(out, "--restart-with-sessions") {
				t.Errorf("output:\n%s\nwant it to say the helper predates drain and to name --restart-with-sessions", out)
			}
		})
	}
}

// TestInstallDoesNotRestartAHelperThatWasNotRunning: enable --now starts the new unit, so no
// restart follows.
func TestInstallDoesNotRestartAHelperThatWasNotRunning(t *testing.T) {
	r := newInstallRig(t)
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	if s := r.systemd(); len(s.restarts) != 0 {
		t.Fatalf("the user manager: %s; want no restart of a helper that was not running", s)
	}
}

func TestInstallNeverRestartsAHelperWithSessions(t *testing.T) {
	r := newInstallRig(t)
	r.serve(t, &fakeHelper{sessions: []helper.SessionInfo{{PID: 41, RuntimeID: "rt-a"}, {PID: 42, RuntimeID: "rt-b"}}})
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	if s := r.systemd(); len(s.restarts) != 0 {
		t.Fatalf("the user manager: %s; want no restart of a helper with sessions", s)
	}
	out := r.stdout.String()
	if got, want := listedSessions(out), []string{"41\trt-a", "42\trt-b"}; !slices.Equal(got, want) || !strings.Contains(out, "--restart-with-sessions") {
		t.Fatalf("install listed the sessions %q, want %q, and the output names no --restart-with-sessions:\n%s", got, want, out)
	}
}

func TestInstallRestartsWithSessionsWhenTold(t *testing.T) {
	r := newInstallRig(t)
	r.serve(t, &fakeHelper{sessions: []helper.SessionInfo{{PID: 41, RuntimeID: "rt-a"}}})
	if err := r.run("--url", "https://secrets.example", "--restart-with-sessions"); err != nil {
		t.Fatal(err)
	}
	if s := r.systemd(); len(s.restarts) == 0 {
		t.Fatalf("the user manager: %s; want the helper restarted, as --restart-with-sessions asks", s)
	}
}

func TestInstallRefusesWithoutAURL(t *testing.T) {
	r := newInstallRig(t)
	err := r.run()
	if err == nil || !strings.Contains(err.Error(), "--url") || !strings.Contains(err.Error(), "AGENT_SECRETS_URL") {
		t.Fatalf("install without a URL: %v", err)
	}
	if _, statErr := os.Stat(r.unit); statErr == nil {
		t.Fatal("wrote a unit without a URL")
	}
	if err := r.run("--url", "https://a b"); err == nil {
		t.Fatal("accepted a URL with whitespace")
	}
}

// TestInstallRefusesAnEscapedURLWithoutNamingItsCredential: a password with a character a URL
// must percent-escape trips the unit's escaping check, and the refusal names the URL redacted.
func TestInstallRefusesAnEscapedURLWithoutNamingItsCredential(t *testing.T) {
	r := newInstallRig(t)
	err := r.run("--url", userinfoURL("https", "tokuser9f3", "hunter2pw%40x", "broker.invalid"))
	if err == nil || !strings.Contains(err.Error(), redact.NotPrinted) {
		t.Fatalf("install: %v; want a refusal naming the URL as not printed", err)
	}
	if strings.Contains(err.Error(), "hunter2pw") || strings.Contains(err.Error(), "tokuser9f3") {
		t.Fatalf("install refusal names the URL's credential: %v", err)
	}
}

// TestInstallRefusesAnExecutablePathSystemdWouldSplit: ExecStart splits on whitespace and expands
// specifiers, so install refuses such a path rather than escaping it.
func TestInstallRefusesAnExecutablePathSystemdWouldSplit(t *testing.T) {
	r := newInstallRig(t)
	spaced := filepath.Join(filepath.Dir(r.exe), "my helper")
	if err := testexec.WriteFile(spaced, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := r.runAs(spaced, "--url", "https://s"); err == nil || !strings.Contains(err.Error(), spaced) {
		t.Fatalf("install from %q: %v", spaced, err)
	}
}

// TestInstallRefusesAHelperItsUnitDoesNotRun: a helper answers on the socket while the unit is
// not active, so something else started it; enabling the unit would start a second helper on
// its socket. install lists that helper's sessions, says to stop it, and writes and starts
// nothing.
func TestInstallRefusesAHelperItsUnitDoesNotRun(t *testing.T) {
	r := newInstallRig(t)
	r.write("active", "inactive\n")
	h := r.serve(t, &fakeHelper{sessions: []helper.SessionInfo{{PID: 41, RuntimeID: "rt-a"}}})
	err := r.run("--url", "https://secrets.example")
	if err == nil || !strings.Contains(err.Error(), "not run by agent-secrets-helper.service") || !strings.Contains(err.Error(), r.sock) ||
		!strings.Contains(err.Error(), "stop it, then re-run install") {
		t.Fatalf("install beside an unmanaged helper: %v", err)
	}
	if got := listedSessions(r.stdout.String()); !slices.Equal(got, []string{"41\trt-a"}) {
		t.Fatalf("install listed the sessions %q; want the running helper's", got)
	}
	if _, statErr := os.Stat(r.unit); statErr == nil {
		t.Fatal("wrote the unit beside an unmanaged helper")
	}
	if s := r.systemd(); !s.untouched() {
		t.Fatalf("the user manager changed beside an unmanaged helper: %s", s)
	}
	if n := h.Asked("drain"); n != 0 {
		t.Fatalf("install asked an unmanaged helper to drain %d times", n)
	}
}

// TestInstallUndrainsWhenTheRestartFails: a drain found no sessions, so the helper refuses new
// ones, and then the restart failed: install undrains, so the running helper takes sessions
// again, and returns the restart's error.
func TestInstallUndrainsWhenTheRestartFails(t *testing.T) {
	r := newInstallRig(t)
	r.set(failRestart)
	h := r.serve(t, &fakeHelper{})
	err := r.run("--url", "https://secrets.example")
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("install whose restart exited 1: %v; want the restart's exit", err)
	}
	if h.Draining() {
		t.Fatal("the helper still refuses sessions after a restart that failed; want it undrained")
	}
	if s := r.systemd(); !slices.Equal(s.restarts, []string{"drained"}) {
		t.Errorf("the user manager: %s; want one restart, of a drained helper", s)
	}
}

// TestInstallUndrainsWhenTheRestartLeavesTheSameMainProcess: systemctl's restart answers success
// but the unit's main process is the one it was before, so the restart reached no process of the
// helper install drained: install undrains, so that helper takes sessions again, and returns an
// error.
func TestInstallUndrainsWhenTheRestartLeavesTheSameMainProcess(t *testing.T) {
	r := newInstallRig(t)
	r.set(sameProcess)
	h := r.serve(t, &fakeHelper{})
	if err := r.run("--url", "https://secrets.example"); err == nil {
		t.Fatal("install whose restart left the main process returned nil; want an error, since it did not restart the helper it drained")
	}
	if h.Draining() {
		t.Fatal("the helper the restart left still refuses sessions; want it undrained")
	}
	if s := r.systemd(); !slices.Equal(s.restarts, []string{"drained"}) {
		t.Errorf("the user manager: %s; want one restart, of a drained helper", s)
	}
}

// TestInstallUndrainsWhenTheRestartOutlivesItsTimeout: a restart still running at its timeout
// (helper.InstallRestartTimeout) is one install stops waiting for; with no job left queued for
// the unit and its main process unchanged, install undrains and returns an error naming the
// timeout. The test ends the restart's bound once the restart is running.
func TestInstallUndrainsWhenTheRestartOutlivesItsTimeout(t *testing.T) {
	r := newInstallRig(t)
	r.set(blockRestart)
	end := holdBound(t, restartTimeout)
	h := r.serve(t, &fakeHelper{})
	child := newSystemctlChild(t)
	done := child.start(t, r.prepare(r.exe, "--url", "https://secrets.example"))
	child.waitRunning(t, done)
	end()
	err := testwait.Receive(t, "install to return once its restart's bound ended", done)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "restart") {
		t.Fatalf("install whose restart outlived its bound: %v; want the restart's deadline", err)
	}
	if h.Draining() {
		t.Fatal("the helper still refuses sessions after a restart that outlived its bound with no job queued; want it undrained")
	}
	if s := r.systemd(); !slices.Equal(s.restarts, []string{"drained"}) {
		t.Errorf("the user manager: %s; want one restart, of a drained helper", s)
	}
}

// TestInstallLeavesTheDrainWhileItsTimedOutRestartIsQueued: killing systemctl at the timeout
// leaves systemd's restart job queued for the unit. An undrain then would let a session register
// on the helper that job is about to stop, and lose its grants when it does, which is what the
// drain is for; so install leaves the helper draining while a job for the unit is queued, says
// so, and leaves the drain to end with the restart or at the helper's own bound.
func TestInstallLeavesTheDrainWhileItsTimedOutRestartIsQueued(t *testing.T) {
	r := newInstallRig(t)
	r.set(blockRestart, queueRestart)
	end := holdBound(t, restartTimeout)
	h := r.serve(t, &fakeHelper{})
	child := newSystemctlChild(t)
	done := child.start(t, r.prepare(r.exe, "--url", "https://secrets.example"))
	child.waitRunning(t, done)
	end()
	err := testwait.Receive(t, "install to return once its restart's bound ended with job 7 queued", done)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "job 7") {
		t.Fatalf("install whose timed-out restart is still queued: %v; want the restart's deadline and the queued job 7", err)
	}
	if !h.Draining() {
		t.Fatal("install undrained the helper while its restart is still queued")
	}
}

// TestInstallNeverRestartsWhenASessionArrivesBeforeTheDrain: the running check finds no sessions,
// but one registers before the drain, which finds it: install does not restart, and prints the
// session and why.
func TestInstallNeverRestartsWhenASessionArrivesBeforeTheDrain(t *testing.T) {
	r := newInstallRig(t)
	r.serve(t, &fakeHelper{arriving: []helper.SessionInfo{{PID: 43, RuntimeID: "rt-late"}}})
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	if s := r.systemd(); len(s.restarts) != 0 {
		t.Fatalf("the user manager: %s; want no restart of a helper whose drain found a session", s)
	}
	out := r.stdout.String()
	if got := listedSessions(out); !slices.Equal(got, []string{"43\trt-late"}) || !strings.Contains(out, "--restart-with-sessions") {
		t.Fatalf("install listed the sessions %q, want the one that arrived, and the output names no --restart-with-sessions:\n%s", got, out)
	}
}

// TestInstallRestartsOnTheReRunItAsksFor: an install that changes the unit while sessions are
// registered does not restart and says to re-run with --restart-with-sessions; that re-run, the
// unit now unchanged, restarts the running helper.
func TestInstallRestartsOnTheReRunItAsksFor(t *testing.T) {
	r := newInstallRig(t)
	r.serve(t, &fakeHelper{sessions: []helper.SessionInfo{{PID: 41, RuntimeID: "rt-a"}}})
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.stdout.String(), "--restart-with-sessions") {
		t.Fatalf("output:\n%s\nwant it to name --restart-with-sessions", r.stdout.String())
	}
	if s := r.systemd(); len(s.restarts) != 0 {
		t.Fatalf("the user manager: %s; want no restart of a helper with sessions", s)
	}
	r.forgetSystemd()
	if err := r.run("--url", "https://secrets.example", "--restart-with-sessions"); err != nil {
		t.Fatal(err)
	}
	if s := r.systemd(); len(s.restarts) == 0 || s.loaded != nil || s.enabled {
		t.Fatalf("the user manager on the re-run: %s; want the helper restarted and the unchanged unit neither reloaded nor enabled", s)
	}
}

// TestInstallRefusesAnUnmanagedHelperWhenTheUnitMatches: the unit file already holds the bytes
// install would write, but the unit is not active and a helper answers on the socket: install
// still refuses, naming the socket, and runs nothing.
func TestInstallRefusesAnUnmanagedHelperWhenTheUnitMatches(t *testing.T) {
	r := newInstallRig(t)
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	r.forgetSystemd()
	r.write("active", "inactive\n")
	r.serve(t, &fakeHelper{sessions: []helper.SessionInfo{{PID: 41, RuntimeID: "rt-a"}}})
	err := r.run("--url", "https://secrets.example")
	if err == nil || !strings.Contains(err.Error(), "not run by agent-secrets-helper.service") || !strings.Contains(err.Error(), r.sock) {
		t.Fatalf("install beside an unmanaged helper, the unit unchanged: %v", err)
	}
	if s := r.systemd(); !s.untouched() {
		t.Fatalf("the user manager changed beside an unmanaged helper: %s", s)
	}
}

// TestInstallStartsAnUnchangedUnitThatIsNotActive: the unit file matches but the unit is not
// running and nothing answers on the socket: install enables and starts it.
func TestInstallStartsAnUnchangedUnitThatIsNotActive(t *testing.T) {
	r := newInstallRig(t)
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	r.forgetSystemd()
	r.write("active", "inactive\n")
	if err := r.run("--url", "https://secrets.example"); err != nil {
		t.Fatal(err)
	}
	written, err := os.ReadFile(r.unit)
	if err != nil {
		t.Fatal(err)
	}
	if s := r.systemd(); !bytes.Equal(s.loaded, written) || !s.enabled || s.active != "active" {
		t.Fatalf("the user manager: %s; want the unit reloaded, enabled and active", s)
	}
}
