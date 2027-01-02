//go:build actorjobs

package actorjobs

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
)

func TestTheHarnessStartsEveryProcessAndAControllerRoleRegisters(t *testing.T) {
	w := newWorld(t, worldOptions{})
	w.requireReachable(t)

	a := w.waitActor(controllerTemplate, 5*time.Minute)
	pid := a.launcherPID()
	if !strings.Contains(a.pid1Log(), pidOneLine) {
		t.Fatalf("the launcher of %s (host PID %d) started as no PID 1 of its own PID namespace; PID 1 log:\n%s", a.key, pid, a.pid1Log())
	}
	if ns, ours := pidNamespace(pid), pidNamespace(os.Getpid()); ns == ours {
		t.Fatalf("the launcher of %s (host PID %d) is in the test's own PID namespace %s", a.key, pid, ours)
	} else {
		t.Logf("actor %s: the launcher is host PID %d, PID 1 of PID namespace %s (the test's is %s)", a.key, pid, ns, ours)
	}
	report := a.waitStandin(t, 5*time.Minute)
	t.Logf("actor %s: the controller role's agent registered and is ready: PID %d in its namespace, session %s, report %s", a.key, report.Pid, report.SessionID, report.path)
	if hits := a.routes[routeLauncher].hits.Load(); hits == 0 {
		t.Fatalf("the launcher of %s signed in with no token from its launcher route", a.key)
	}
	if hits := a.routes[routeCipher].hits.Load(); hits == 0 {
		t.Fatalf("the launcher of %s took no token from its Cipher route at adoption", a.key)
	}
	if conns, _, _ := a.stream.capture.snapshot(); conns == 0 {
		t.Fatalf("the launcher of %s reached the daemon through no connection of its stream route", a.key)
	}
	if w.substrate.idTokens.Load() == 0 {
		t.Fatal("the daemon called Agent Substrate with no Google ID token from the fake token endpoint")
	}

	d := w.daemon
	if err := d.signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	stopped := procStatus(t, d.pid(), "State")
	healthyWhileStopped := d.healthy()
	if err := d.signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	t.Logf("SIGSTOP to legiond (PID %d): state %q, /healthz answered %t", d.pid(), stopped, healthyWhileStopped)
	if !strings.HasPrefix(stopped, "T") || healthyWhileStopped {
		t.Fatalf("SIGSTOP to legiond (PID %d) left it running: state %q, /healthz answered %t", d.pid(), stopped, healthyWhileStopped)
	}
	deadline := time.Now().Add(30 * time.Second)
	for !d.healthy() {
		if time.Now().After(deadline) {
			t.Fatalf("legiond (PID %d) did not serve /healthz again within 30s of SIGCONT", d.pid())
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("SIGCONT to legiond (PID %d): /healthz answers again", d.pid())
}

func TestAnActorImageRunsItsCommandAsPIDOneOfItsOwnNamespaces(t *testing.T) {
	dir := t.TempDir()
	volume := filepath.Join(dir, "volume")
	if err := os.MkdirAll(volume, 0o755); err != nil {
		t.Fatal(err)
	}
	hosts := "127.0.0.1 localhost\n127.0.0.9 probe.actorjobs.test"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	plan, err := json.Marshal(imagePlan{
		Root:  filepath.Join(dir, "root"),
		Dirs:  []string{imageRolesDir},
		Files: []imageFile{{Target: "/opt/actorjobs/probe", Body: "laid\n"}},
		Binds: []imageBind{{Source: volume, Target: "/legion"}, {Source: writeFile(t, filepath.Join(dir, "hosts"), hosts+"\n"), Target: "/etc/hosts"}},
		Argv:  []string{exe},
		Env:   []string{imageProbeEnv + "=pid1"},
		Dir:   "/legion",
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := imageCommand(writeFile(t, filepath.Join(dir, "plan.json"), string(plan))).CombinedOutput()
	t.Logf("the probe image's PID 1 said:\n%s", out)
	if err != nil {
		t.Fatalf("the probe image's PID 1: %v", err)
	}
	said := map[string]string{}
	for _, line := range strings.Split(string(out), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			said[key] = value
		}
	}
	for _, row := range []struct {
		key, want, what string
	}{
		{"pid1-pid", "1", "PID 1 of its own PID namespace"},
		{"pid1-uid", "0 0 0 0", "uid 0 of its own user namespace"},
		{"pid1-file", "laid", "the image's file at /opt/actorjobs/probe"},
		{"pid1-hosts", strings.ReplaceAll(hosts, "\n", `\n`), "the actor's own /etc/hosts"},
		{"pid1-volume-write", "ok", "a write to the volume at /legion"},
		{"pid1-oldroot", "absent", "no way back to the host's root"},
		{"role-pid", "1", "a role one user and PID namespace deeper is its PID 1"},
		{"role-uid", "0 0 0 0", "the role is uid 0 of its own user namespace"},
		{"role-proc", "ok", "the role mounts its own /proc, as role-init does"},
		{"role-overlay", "ok", "the role mounts a userxattr overlay on a tmpfs layer, as role-init does for its home"},
		{"role-run", "ok", "the role exits 0"},
	} {
		if value, ok := said[row.key]; !ok || value != row.want {
			t.Errorf("%s=%q (reported %t), want %q: %s", row.key, value, ok, row.want, row.what)
		}
	}
	if raw, err := os.ReadFile(filepath.Join(volume, "written")); err != nil || string(raw) != "pid1\n" {
		t.Errorf("the host's copy of the volume holds %q (%v), want PID 1's write", raw, err)
	}
}

const pidOneLine = "actorjobs actor image: PID 1 of its own PID namespace"

func pidNamespace(pid int) string {
	link, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/ns/pid")
	if err != nil {
		return "unreadable (" + err.Error() + ")"
	}
	return link
}

func (w *world) requireReachable(t *testing.T) {
	t.Helper()
	if err := w.nats.ping(5 * time.Second); err != nil {
		t.Fatalf("nats-server (PID %d) at %s: %v", w.nats.pid(), w.nats.url, err)
	}
	t.Logf("nats-server (PID %d) answers at %s", w.nats.pid(), w.nats.url)
	requireGet(t, http.DefaultClient, w.dispatch.base+"/api/v1", "Dispatch")
	requireGet(t, http.DefaultClient, w.listener.BaseURL()+"/healthz", "the Envoy listener")
	proxy, err := url.Parse(w.github.proxyURL)
	if err != nil {
		t.Fatal(err)
	}
	requireGet(t, &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: w.ca.clientConfig()}},
		"https://api.github.com/rate_limit", "the GitHub fake")
	requireGet(t, &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: w.ca.clientConfig()}},
		w.issuer.url+"/.well-known/openid-configuration", "the actor-token issuer")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := ateapi.NewControlClient(w.substrate.conn).ListActors(ctx, &ateapi.ListActorsRequest{Atespace: w.atespace}); err != nil {
		t.Fatalf("the Agent Substrate fake at %s: %v", w.substrate.origin, err)
	}
	t.Logf("the Agent Substrate fake answers over TLS at %s", w.substrate.origin)
	for host, endpoint := range w.egress {
		if err := dialTLS(w.ca, endpoint.addr, host, 5*time.Second); err != nil {
			t.Fatalf("the egress endpoint %s at %s: %v", host, endpoint.addr, err)
		}
	}
	conn, err := net.DialTimeout("tcp", w.pooler.listen, 5*time.Second)
	if err != nil {
		t.Fatalf("the session pooler route at %s: %v", w.pooler.listen, err)
	}
	_ = conn.Close()
	if w.daemon != nil && !w.daemon.healthy() {
		t.Fatalf("legiond (PID %d) does not serve %s/healthz", w.daemon.pid(), w.daemon.url)
	}
}

func requireGet(t *testing.T, client *http.Client, target, what string) {
	t.Helper()
	resp, err := client.Get(target)
	if err != nil {
		t.Fatalf("%s at %s: %v", what, target, err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s at %s answered %s", what, target, resp.Status)
	}
	t.Logf("%s answers %s", what, target)
}

func procStatus(t *testing.T, pid int, field string) string {
	t.Helper()
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/status")
	if err != nil {
		t.Fatalf("read the status of PID %d: %v", pid, err)
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, field+":"); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}
