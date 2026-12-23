//go:build linux

package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/helper"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
)

const registerEnv = "AGENT_SECRETS_HELPER_TEST_REGISTER"

// TestMain runs a copy as a silent systemctl sleeper by its first argument, or as a session
// root at registerEnv's socket, and runs the tests otherwise. Both roles run no test. A build
// without this TestMain must start no further copy: copyRefusal guards both roles, the sleeper's
// flag-shaped argument stops testing's flag parse, and TestACopyStartedAsASessionRootRegisters
// checks the session-root dispatch.
func TestMain(m *testing.M) {
	if startedAsSystemctlSleeper() {
		if err := sleepAsSystemctlChild(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if sock := os.Getenv(registerEnv); sock != "" {
		registerAndWait(sock)
		return
	}
	os.Exit(cmdtest.Main(m))
}

func registerCopy(t *testing.T) string {
	t.Helper()
	if err := copyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

func copyRefusal() error {
	if sock := os.Getenv(registerEnv); sock != "" {
		return fmt.Errorf("this process has %s=%s, so a test started it as a session root, but it runs the tests: this build of the tests has no TestMain that runs a session root, and a copy started here would run the tests again", registerEnv, sock)
	}
	if startedAsSystemctlSleeper() {
		return fmt.Errorf("this process has first argument %s, so a test started it as a systemctl sleeper, but it runs the tests: this build of the tests has no TestMain that runs a sleeper, and a copy started here could run the tests again", systemctlChildArg)
	}
	return nil
}

func registerAndWait(sock string) {
	if resp, err := helper.Call(sock, helper.Request{Op: "register"}, 5*time.Second); err != nil || !resp.OK {
		fmt.Fprintf(os.Stderr, "register: %+v %v\n", resp, err)
		os.Exit(1)
	}
	fmt.Println("registered")
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func shortTempDir(t *testing.T) string {
	t.Helper()
	return testtmp.Dir(t, filepath.Join("run", "helper.sock"))
}

func TestConfigPlacesItsFilesByItsSettings(t *testing.T) {
	const home, runtime = "/home/u", "/run/user/7"
	own := filepath.Join(home, ".config", "agent-secrets")
	socket := filepath.Join(runtime, "agent-secrets", "helper.sock")
	operator, machine := filepath.Join(own, "operator"), filepath.Join(own, "machine.json")
	type files struct{ Socket, OperatorFile, MachineFile, StatePath, LegacyStatePath string }
	for _, c := range []struct {
		name string
		env  map[string]string
		want files
	}{
		{"no settings", nil, files{socket, operator, machine, filepath.Join(own, "sessions.json"), filepath.Join(runtime, "agent-secrets", "sessions.json")}},
		{"a socket of its own", map[string]string{"AGENT_SECRETS_HELPER_SOCK": filepath.Join(runtime, "mine", "h.sock")},
			files{filepath.Join(runtime, "mine", "h.sock"), operator, machine, filepath.Join(own, "sessions.json"), filepath.Join(runtime, "mine", "sessions.json")}},
		{"a machine login of its own", map[string]string{"AGENT_SECRETS_HELPER_SOCK": "/tmp/x/h.sock", "AGENT_SECRETS_MACHINE_FILE": "/tmp/box-two/m.json"},
			files{"/tmp/x/h.sock", operator, "/tmp/box-two/m.json", "/tmp/box-two/sessions.json", "/tmp/x/sessions.json"}},
		{"records named outright", map[string]string{"AGENT_SECRETS_STATE_FILE": "/tmp/x/sessions.json"},
			files{socket, operator, machine, "/tmp/x/sessions.json", ""}},
	} {
		t.Run(c.name, func(t *testing.T) {
			settings := map[string]string{"HOME": home, "XDG_RUNTIME_DIR": runtime}
			maps.Copy(settings, c.env)
			cfg, err := loadConfig(env(settings))
			if err != nil {
				t.Fatalf("loadConfig without AGENT_SECRETS_URL, which sessions and install read: %v", err)
			}
			if got := (files{cfg.Socket, cfg.OperatorFile, cfg.MachineFile, cfg.StatePath, cfg.LegacyStatePath}); got != c.want {
				t.Errorf("loadConfig placed the helper's files at\n%+v\nwant\n%+v", got, c.want)
			}
		})
	}
}

func TestServeRefusesWithoutTheBrokerURL(t *testing.T) {
	dir := shortTempDir(t)
	cfg, err := loadConfig(env(map[string]string{"HOME": dir, "XDG_RUNTIME_DIR": dir}))
	if err != nil {
		t.Fatal(err)
	}
	var served error
	testwait.Returns(t, "serve without AGENT_SECRETS_URL to refuse", func() { served = serve(cfg) })
	if served == nil || !strings.Contains(served.Error(), "AGENT_SECRETS_URL") {
		t.Fatalf("serve without a broker URL: %v; want a refusal naming AGENT_SECRETS_URL", served)
	}
	if _, err := os.Lstat(cfg.Socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("serve without a broker URL left %s: %v", cfg.Socket, err)
	}
}

// TestHelperConfigWithNoMachineSettingAsksNoMetadataServer: the helper's machine identity is the
// one AGENT_SECRETS_MACHINE_IDENTITY names and nothing else. `agent-secrets` finds a machine's
// identity with no setting (cipherclient.DetectMachineIdentity), but the helper does not: with no
// setting it proves no identity, and a metadata server standing by is never asked.
func TestHelperConfigWithNoMachineSettingAsksNoMetadataServer(t *testing.T) {
	var requests atomic.Int64
	metadata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Metadata-Flavor", "Google")
		_, _ = w.Write([]byte("machine@example.iam.gserviceaccount.com"))
	}))
	defer metadata.Close()
	host := strings.TrimPrefix(metadata.URL, "http://")
	t.Setenv("GCE_METADATA_HOST", host)
	cfg, err := loadConfig(env(map[string]string{
		"HOME": t.TempDir(), "XDG_RUNTIME_DIR": t.TempDir(), "AGENT_SECRETS_URL": "https://secrets.internal.example",
		"GCE_METADATA_HOST": host,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Identity != nil {
		t.Fatalf("the helper's config proves %s with no AGENT_SECRETS_MACHINE_IDENTITY; want none", cfg.Identity.Describe())
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("the metadata server saw %d requests; the helper's config asks it nothing", n)
	}
}

// TestServeRefusesAMachineFileThatDoesNotParse: a machine file that is there but is not a machine
// login stops serve before it listens, naming the file, rather than serving with no login.
func TestServeRefusesAMachineFileThatDoesNotParse(t *testing.T) {
	dir := t.TempDir()
	machineFile := filepath.Join(dir, "machine.json")
	if err := os.WriteFile(machineFile, []byte("not a login"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config{URL: cipheraddr.New("https://s"), Socket: dir + "/h.sock", OperatorFile: dir + "/none", MachineFile: machineFile, StatePath: dir + "/s.json"}
	if err := serve(cfg); err == nil || !strings.Contains(err.Error(), "AGENT_SECRETS_MACHINE_FILE") || strings.Contains(err.Error(), machineFile) {
		t.Fatalf("serve on an unreadable machine file: %v; want an error naming AGENT_SECRETS_MACHINE_FILE, not %s", err, machineFile)
	}
	if _, err := os.Stat(cfg.Socket); err == nil {
		t.Fatal("serve listened despite the unreadable machine file")
	}
}

// TestServeStartsWithoutCredentialAndAnswersSessions: the unit always serves, with no machine
// login and no operator file, answers `sessions`, and removes its socket when it stops.
func TestServeStartsWithoutCredentialAndAnswersSessions(t *testing.T) {
	binary := cmdtest.Build(t, "agent-secrets-helper")
	dir := shortTempDir(t)
	sock := filepath.Join(dir, "run", "helper.sock")
	h, _ := startServe(t, binary, "PATH=/usr/bin:/bin", "HOME="+dir, "AGENT_SECRETS_URL=https://s",
		"AGENT_SECRETS_HELPER_SOCK="+sock, "AGENT_SECRETS_OPERATOR_FILE="+filepath.Join(dir, "none"),
		"AGENT_SECRETS_MACHINE_FILE="+filepath.Join(dir, "machine.json"))
	resp, err := helper.Call(sock, helper.Request{Op: "sessions"}, 2*time.Second)
	if err != nil || !resp.OK {
		t.Fatalf("sessions with no machine credential: %+v %v; want it answered", resp, err)
	}
	h.Terminate(t)
	testwait.Receive(t, "serve to stop on SIGTERM", h.Exited)
	if code := h.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("serve after SIGTERM: exit %d, want 0\n%s", code, h.Output.String())
	}
	if _, err := os.Lstat(sock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the socket after serve stopped: %v; want it removed", err)
	}
}

func fakeBroker(t *testing.T) *httptest.Server {
	t.Helper()
	reply := func(w http.ResponseWriter, status int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	var enrollments atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/oauth/device_authorization", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]any{"device_code": "device-1", "user_code": "KQ7M-X4PZ", "verification_uri": "https://s", "expires_in": 900, "interval": 1})
	})
	mux.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]any{"access_token": "access" + "-1", "token_type": "DPoP", "expires_in": 900, "refresh_token": "refresh" + "-1",
			"credential_id": "lcred-1", "credential_expires_at": time.Now().Add(7 * 24 * time.Hour).UTC().Format(time.RFC3339)})
	})
	mux.HandleFunc("POST /v1/enrollments", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusCreated, map[string]string{"enrollment_id": fmt.Sprintf("enr-%d", enrollments.Add(1)), "lease_expires_at": time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339Nano)})
	})
	mux.HandleFunc("DELETE /v1/enrollments/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

type servedHelper struct {
	*cmdtest.Process
}

func startServe(t *testing.T, binary string, environment ...string) (*servedHelper, map[string]string) {
	t.Helper()
	cmd := exec.Command(binary, "serve")
	cmd.Env = environment
	h := &servedHelper{Process: cmdtest.Start(t, "agent-secrets-helper serve", cmd)}
	return h, h.next(t, "agent-secrets-helper listening")
}

func (h *servedHelper) next(t *testing.T, msg string) map[string]string {
	t.Helper()
	var record map[string]string
	testwait.Next(t, "the helper to log "+strconv.Quote(msg), h.Output.Stream(), func(line string) bool {
		fields, ok := logRecord(line)
		if !ok {
			t.Fatalf("the helper wrote %q, which is no log record:\n%s", line, h.Output.String())
		}
		record = fields
		return fields["msg"] == msg
	})
	return record
}

func (h *servedHelper) logged(msg string) (map[string]string, bool) {
	for line := range strings.Lines(h.Output.String()) {
		if fields, ok := logRecord(line); ok && fields["msg"] == msg {
			return fields, true
		}
	}
	return nil, false
}

func logRecord(line string) (map[string]string, bool) {
	fields := map[string]string{}
	for rest := strings.TrimSuffix(line, "\n"); rest != ""; {
		key, after, found := strings.Cut(rest, "=")
		if !found || key == "" || strings.ContainsAny(key, " \"") {
			return nil, false
		}
		var value string
		if strings.HasPrefix(after, `"`) {
			quoted, err := strconv.QuotedPrefix(after)
			if err != nil {
				return nil, false
			}
			value, _ = strconv.Unquote(quoted)
			rest = after[len(quoted):]
			if rest != "" && !strings.HasPrefix(rest, " ") {
				return nil, false
			}
			rest = strings.TrimPrefix(rest, " ")
		} else {
			value, rest, _ = strings.Cut(after, " ")
		}
		fields[key] = value
	}
	return fields, len(fields) > 0
}

type holdingBroker struct {
	*httptest.Server
	arrived chan struct{}
	release func()
}

func newHoldingBroker(t *testing.T) *holdingBroker {
	t.Helper()
	released := make(chan struct{})
	b := &holdingBroker{arrived: make(chan struct{}, 1), release: sync.OnceFunc(func() { close(released) })}
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case b.arrived <- struct{}{}:
		default:
		}
		<-released
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(func() {
		b.release()
		b.Close()
	})
	return b
}

func registerChild(t *testing.T, sock string) {
	t.Helper()
	cmd := exec.Command(registerCopy(t))
	cmd.Env = append(os.Environ(), registerEnv+"="+sock)
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "registered\n" {
		t.Fatalf("the registering child printed %q (%v); want registered", line, err)
	}
}

// TestServeNamesTheSignalItStopsOn: a SIGTERM or SIGINT from anything but systemd (a test rig's
// `pkill -f "agent-secrets-helper serve"` matches the unit's helper too) stops the helper as
// systemd's own stop does, with exit 0, since a non-zero exit would leave every stop failed. The
// unit's journal then says only that it ended, so the helper's last line names the signal, how
// many sessions it had and that it held a launcher credential.
func TestServeNamesTheSignalItStopsOn(t *testing.T) {
	binary := cmdtest.Build(t, "agent-secrets-helper")
	for _, tc := range []struct {
		sig  syscall.Signal
		name string
	}{
		{syscall.SIGTERM, "terminated"},
		{syscall.SIGINT, "interrupt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := shortTempDir(t)
			operator := filepath.Join(dir, "operator")
			if err := os.WriteFile(operator, []byte("alice@example.com\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			sock := filepath.Join(dir, "run", "helper.sock")
			h, _ := startServe(t, binary, "PATH=/usr/bin:/bin", "HOME="+dir, "AGENT_SECRETS_URL="+fakeBroker(t).URL,
				"AGENT_SECRETS_HELPER_SOCK="+sock, "AGENT_SECRETS_OPERATOR_FILE="+operator)
			registerChild(t, sock)
			registerChild(t, sock)
			if resp, err := helper.Call(sock, helper.Request{Op: "login"}, 5*time.Second); err != nil || !resp.OK {
				t.Fatalf("login: %+v %v", resp, err)
			}
			h.next(t, "machine login issued; the helper holds a launcher credential")

			if err := h.Cmd.Process.Signal(tc.sig); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, fmt.Sprintf("serve to stop on %s", tc.sig), h.Exited)
			if code := h.Cmd.ProcessState.ExitCode(); code != 0 {
				t.Fatalf("serve after %s: exit %d; want 0, as a requested stop. output:\n%s", tc.sig, code, h.Output.String())
			}
			stop, ok := h.logged("agent-secrets-helper stopping on a signal")
			if !ok {
				t.Fatalf("serve logged no stop on %s:\n%s", tc.sig, h.Output.String())
			}
			for key, want := range map[string]string{"level": "WARN", "signal": tc.name, "sessions": "2", "launcher_credential": "true"} {
				if stop[key] != want {
					t.Errorf("the stop line's %s is %q, want %q: %v", key, stop[key], want, stop)
				}
			}
		})
	}
}

// TestServeLogsTheBrokerWithoutACredential: a user name and password AGENT_SECRETS_URL carries
// never reach the helper's journal; its listening line names the broker with both masked.
func TestServeLogsTheBrokerWithoutACredential(t *testing.T) {
	binary := cmdtest.Build(t, "agent-secrets-helper")
	dir := shortTempDir(t)
	host := strings.TrimPrefix(fakeBroker(t).URL, "http://")
	h, listening := startServe(t, binary, "PATH=/usr/bin:/bin", "HOME="+dir,
		"AGENT_SECRETS_URL="+userinfoURL("http", "tokuser9f3", "hunter2pw", host),
		"AGENT_SECRETS_HELPER_SOCK="+filepath.Join(dir, "run", "helper.sock"))
	if listening["broker"] != redact.NotPrinted {
		t.Errorf("the listening line names the broker %q, want %q", listening["broker"], redact.NotPrinted)
	}
	if out := h.Output.String(); strings.Contains(out, "tokuser9f3") || strings.Contains(out, "hunter2pw") {
		t.Fatalf("the helper's log names the URL's user name or password:\n%s", out)
	}
}

// TestALoginTheBrokerNeverAnswersNamesNoCredential: a machine login against a broker that never
// answers fails with an error `agent-secrets machine login` prints. For an AGENT_SECRETS_URL
// redact.URL will not print, it names the URL as redact.NotPrinted and the failure's class
// alone; for a clean one, it reads as net/http wrote it.
func TestALoginTheBrokerNeverAnswersNamesNoCredential(t *testing.T) {
	binary := cmdtest.Build(t, "agent-secrets-helper")
	np := `"` + redact.NotPrinted + `": `
	for _, row := range []struct {
		name    string
		base    func(host string) string
		reaches bool
		want    func(host string) string
	}{
		{"a clean URL", func(host string) string { return "http://" + host }, true,
			func(host string) string { return `"http://` + host + `/v1/oauth/device_authorization": EOF` }},
		{"a user name and password", func(host string) string { return userinfoURL("http", "tokuser9f3", "hunter2pw", host) }, true,
			func(string) string { return np + redact.ClassRequestFailed }},
		{"a token in the query", func(host string) string { return "http://" + host + "/?token=qtok77" }, true,
			func(string) string { return np + redact.ClassRequestFailed }},
		{"a password that does not parse", func(host string) string { return userinfoURL("http", "tokuser9f3", "hunter2pw%zz", host) }, false,
			func(string) string { return np + redact.ClassNotAURL }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			broker := newHoldingBroker(t)
			host := strings.TrimPrefix(broker.URL, "http://")
			dir := shortTempDir(t)
			operator := filepath.Join(dir, "operator")
			if err := os.WriteFile(operator, []byte("alice@example.com\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			sock := filepath.Join(dir, "run", "helper.sock")
			h, _ := startServe(t, binary, "PATH=/usr/bin:/bin", "HOME="+dir, "AGENT_SECRETS_URL="+row.base(host),
				"AGENT_SECRETS_HELPER_SOCK="+sock, "AGENT_SECRETS_OPERATOR_FILE="+operator)
			type answer struct {
				resp helper.Response
				err  error
			}
			answered := make(chan answer, 1)
			go func() {
				resp, err := helper.Call(sock, helper.Request{Op: "login"}, 5*time.Second)
				answered <- answer{resp, err}
			}()
			if row.reaches {
				testwait.Receive(t, "the login to reach the broker", broker.arrived)
				broker.release()
			}
			got := testwait.Receive(t, "the helper to answer the login", answered)
			if got.err != nil || got.resp.OK {
				t.Fatalf("login against a broker that never answers: %+v %v; want a refusal", got.resp, got.err)
			}
			if want := row.want(host); !strings.Contains(got.resp.Error, want) {
				t.Fatalf("login error %q; want it to name %s", got.resp.Error, want)
			}
			for _, secret := range []string{"tokuser9f3", "hunter2pw", "qtok77", "%zz"} {
				if strings.Contains(got.resp.Error, secret) || strings.Contains(h.Output.String(), secret) {
					t.Fatalf("login error %q or the helper's log names %q:\n%s", got.resp.Error, secret, h.Output.String())
				}
			}
		})
	}
}

// TestClaimSocketRefusesALiveHelperAndClearsAStaleSocket: serve never takes over a socket another
// helper answers on (the error names it, and the socket still answers), and removes one nothing
// answers on, as a helper that died leaves.
func TestClaimSocketRefusesALiveHelperAndClearsAStaleSocket(t *testing.T) {
	sock := filepath.Join(shortTempDir(t), "h.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	if lock, err := claimSocket(sock); err == nil || !strings.Contains(err.Error(), sock) {
		lock.Close()
		t.Fatalf("claimSocket on a live socket: %v; want an error naming %s", err, sock)
	}
	if conn, err := net.Dial("unix", sock); err != nil {
		t.Fatalf("the live socket stopped answering: %v", err)
	} else {
		conn.Close()
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	ln.Close()
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("the stale socket is not there to clear: %v", err)
	}
	lock, err := claimSocket(sock)
	if err != nil {
		t.Fatalf("claimSocket on a stale socket: %v", err)
	}
	defer lock.Close()
	if _, err := os.Stat(sock); !os.IsNotExist(err) {
		t.Fatalf("the stale socket is still there: %v", err)
	}
	if info, err := os.Stat(sock + ".lock"); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the socket's lock file: %v %v; want it there, 0600", info, err)
	}
}

// TestClaimSocketRefusesWhatIsNotASocket: a regular file at the socket's path (a misconfigured
// AGENT_SECRETS_HELPER_SOCK) is refused, naming it, and left as it was.
func TestClaimSocketRefusesWhatIsNotASocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "h.sock")
	if err := os.WriteFile(sock, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if lock, err := claimSocket(sock); err == nil || !strings.Contains(err.Error(), sock) {
		lock.Close()
		t.Fatalf("claimSocket on a regular file: %v; want an error naming %s", err, sock)
	}
	if data, err := os.ReadFile(sock); err != nil || string(data) != "mine" {
		t.Fatalf("the regular file now reads %q (%v); want it untouched", data, err)
	}
}

// TestASecondServeNeverSpendsTheRefreshToken: while one helper holds the socket's claim (before
// it has even listened), a second serve on the same socket exits with an error naming the socket,
// and never reaches the broker, so it never spends the refresh token the first one holds.
func TestASecondServeNeverSpendsTheRefreshToken(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	machineFile := filepath.Join(dir, "machine.json")
	kept := &helper.MachineFile{Key: key, CredentialID: "lcred-1", ExpiresAt: time.Now().Add(time.Hour), RefreshToken: "refresh" + "-1"}
	if err := kept.Save(machineFile); err != nil {
		t.Fatal(err)
	}
	cfg := config{URL: cipheraddr.New(srv.URL), Socket: dir + "/h.sock", OperatorFile: dir + "/none", MachineFile: machineFile, StatePath: dir + "/s.json"}
	first, err := claimSocket(cfg.Socket)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if err := serve(cfg); err == nil || !strings.Contains(err.Error(), cfg.Socket) {
		t.Fatalf("a second serve: %v; want an error naming %s", err, cfg.Socket)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("the second serve made %d broker calls; want none", n)
	}
}

// TestASecondServeOnTheSameMachineFileNeverSpendsItsRefreshToken: while one helper holds the
// machine file's claim, a serve on another socket but the same machine file exits with an error
// naming the file by its setting and never reaches the broker, so it never spends the login's
// refresh token.
func TestASecondServeOnTheSameMachineFileNeverSpendsItsRefreshToken(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	machineFile := filepath.Join(dir, "machine.json")
	kept := &helper.MachineFile{Key: key, CredentialID: "lcred-1", ExpiresAt: time.Now().Add(time.Hour), RefreshToken: "refresh" + "-1"}
	if err := kept.Save(machineFile); err != nil {
		t.Fatal(err)
	}
	first, err := claimMachineFile(machineFile)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	cfg := config{URL: cipheraddr.New(srv.URL), Socket: dir + "/other.sock", OperatorFile: dir + "/none", MachineFile: machineFile, StatePath: dir + "/s.json"}
	if err := serve(cfg); err == nil || !strings.Contains(err.Error(), "AGENT_SECRETS_MACHINE_FILE") || strings.Contains(err.Error(), machineFile) {
		t.Fatalf("a serve on a claimed machine file: %v; want an error naming AGENT_SECRETS_MACHINE_FILE, not %s", err, machineFile)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("the second serve made %d broker calls; want none", n)
	}
}

func identityHelperConfig(t *testing.T, home string) config {
	t.Helper()
	tokenFile := filepath.Join(t.TempDir(), "projected-token")
	if err := os.WriteFile(tokenFile, []byte("projected.service.account.token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := loadConfig(env(map[string]string{
		"HOME": home, "XDG_RUNTIME_DIR": t.TempDir(),
		"AGENT_SECRETS_URL":                "https://secrets.internal.example",
		"AGENT_SECRETS_MACHINE_IDENTITY":   "kubernetes",
		"AGENT_SECRETS_MACHINE_TOKEN_FILE": tokenFile,
	}))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// TestAnIdentityHelperKeepsItsKeyAcrossARestart: the broker names a machine's one launcher
// credential by the thumbprint of the key the trade's proof presented
// (google.MachineSubject), so a helper that made a new key at every start would ask for a new
// subject at every restart and leave behind the credential its sessions are enrolled under:
// those sessions could not revoke their old enrollments under the new credential, and a box
// enrolled through `enroll-session-key` would be refused ENROLLMENT_NOT_LIVE once the old
// credential lapsed, with nothing to enrol it again. So the key is kept, 0600 beside the
// machine login, and a restart trades the same subject.
func TestAnIdentityHelperKeepsItsKeyAcrossARestart(t *testing.T) {
	home := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := identityHelperConfig(t, home)
	want := filepath.Join(home, ".config", "agent-secrets", "identity-key.pem")
	if cfg.IdentityKeyFile != want {
		t.Fatalf("identity key file %q, want %q", cfg.IdentityKeyFile, want)
	}

	first, made, err := identityClient(cfg, log)
	if err != nil || first == nil || !made {
		t.Fatalf("the first helper's token client: %+v %v, made %v; want a key made at this first start", first, err, made)
	}
	info, err := os.Stat(cfg.IdentityKeyFile)
	if err != nil {
		t.Fatalf("the key the first helper kept: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Fatalf("identity key mode %04o; want 600, since whoever holds this key holds this machine's credential", mode)
	}

	second, made, err := identityClient(identityHelperConfig(t, home), log)
	if err != nil || second == nil || made {
		t.Fatalf("the restarted helper's token client: %+v %v, made %v; want the key the first kept, not one made", second, err, made)
	}
	before, err := proof.Thumbprint(&first.Key().PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	after, err := proof.Thumbprint(&second.Key().PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatalf("the restarted helper trades with the key %s, the first with %s; one machine holds one key, and the subject carries its thumbprint", after, before)
	}
}

// TestAnIdentityHelperRefusesAKeyOthersCanRead: the key this machine's launcher credential is
// bound to is the whole of its authority over its sessions, so a file others may read stops the
// start naming the file (where it lives under HOME, never its path) and the fix, as the machine
// login's own file does.
func TestAnIdentityHelperRefusesAKeyOthersCanRead(t *testing.T) {
	home := t.TempDir()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := identityHelperConfig(t, home)
	if _, _, err := identityClient(cfg, log); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(cfg.IdentityKeyFile, 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, err := identityClient(cfg, log)
	if err == nil || !strings.Contains(err.Error(), helper.IdentityKeyNamed) || strings.Contains(err.Error(), cfg.IdentityKeyFile) || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("a world-readable identity key: %v; want a refusal naming %s, not %s, and the fix", err, helper.IdentityKeyNamed, cfg.IdentityKeyFile)
	}
}

func userinfoURL(scheme, user, password, rest string) string {
	return scheme + "://" + user + ":" + password + "@" + rest
}
