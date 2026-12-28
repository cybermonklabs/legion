package routes_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/routes"
)

func canaryURL(scheme, user, password, rest string) string {
	return scheme + "://" + url.UserPassword(user, password).String() + "@" + rest
}

const (
	exampleCA = "-----BEGIN CERTIFICATE-----\nZXhhbXBsZSBjbHVzdGVyIENBLCBERVIgc3RhbmQtaW4=\n-----END CERTIFICATE-----\n"
	otherCA   = "-----BEGIN CERTIFICATE-----\nb3RoZXIgY2x1c3RlciBDQSwgREVSIHN0YW5kLWlu\n-----END CERTIFICATE-----\n"
)

func caDigests(bundle string) []string {
	var digests []string
	for rest := []byte(bundle); ; {
		var block *pem.Block
		if block, rest = pem.Decode(rest); block == nil {
			break
		}
		sum := sha256.Sum256(block.Bytes)
		digests = append(digests, hex.EncodeToString(sum[:]))
	}
	slices.Sort(digests)
	return digests
}

const fakeKubectl = `#!/bin/sh
dir="$FAKE_KUBECTL_DIR"
args="$*"
printf '%s\n' "$args" >> "$dir/calls"
printf '%s\n' "${KUBERC-unset}" >> "$dir/kuberc-env"
case "$args" in
*" config view --minify --output json") [ -f "$dir/config.json" ] || { echo "error: current-context must exist in order to minify" >&2; exit 1; }
  exec cat "$dir/config.json" ;;
*" config view --minify --flatten "*"--output jsonpath={.clusters[0].cluster.certificate-authority-data}") [ -f "$dir/config.json" ] || { echo "error: current-context must exist in order to minify" >&2; exit 1; }
  [ -f "$dir/flatten-fails" ] && { echo "error: $(cat "$dir/flatten-fails")" >&2; exit 1; }
  [ -f "$dir/ca.b64" ] && exec cat "$dir/ca.b64"
  case "$args" in *" --allow-missing-template-keys=true "*) exit 0 ;; esac
  [ -f "$dir/kuberc-strict" ] && [ "$KUBERC" != off ] && { echo "error: error executing jsonpath: certificate-authority-data is not found. object given to jsonpath engine was: $(cat "$dir/kuberc-strict")" >&2; exit 1; }
  exit 0 ;;
*" get statefulset envoy-nats --output json") [ -f "$dir/get-stderr" ] && { cat "$dir/get-stderr" >&2; exit 1; }
  exec cat "$dir/statefulset.json" ;;
*" get pod "*" --output json") pod=${args#* get pod }; pod=${pod%% *}; exec cat "$dir/pod-$pod.json" ;;
*" port-forward pod/"*) [ -f "$dir/forward-stderr" ] && { cat "$dir/forward-stderr" >&2; exit 1; }
  pod=${args#* port-forward pod/}; pod=${pod%% *}; remote=${args##*:}
  port=$(cat "$dir/port-$pod-$remote") || exit 1
  echo $$ > "$dir/pid-$pod-$remote"
  [ -z "$FAKE_KUBECTL_FORWARD_DELAY" ] || sleep "$FAKE_KUBECTL_FORWARD_DELAY"
  echo "Forwarding from 127.0.0.1:$port -> $remote"
  echo "Forwarding from [::1]:$port -> $remote"
  exec sleep 300 ;;
*" logs pod/"*" --container nats --timestamps") pod=${args#* logs pod/}; pod=${pod%% *}; exec cat "$dir/log-$pod" ;;
esac
echo "unexpected: $args" >&2
exit 3
`

func kubePod(name, uid, ip string, ready bool, restarts int, startedAt time.Time) map[string]any {
	status := "False"
	if ready {
		status = "True"
	}
	return map[string]any{
		"kind":     "Pod",
		"metadata": map[string]any{"name": name, "namespace": "envoy", "uid": uid, "labels": map[string]any{"controller-revision-hash": "envoy-nats-new"}},
		"spec": map[string]any{"containers": []any{
			map[string]any{"name": "reloader"},
			map[string]any{"name": "nats", "env": []any{
				map[string]any{"name": "GOMEMLIMIT", "value": "1638MiB"},
				map[string]any{"name": "NATS_ROUTE_PASSWORD", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "envoy-nats-route", "key": "route"}}},
				map[string]any{"name": "NATS_ROUTE_URLS", "value": "[nats://route:$(NATS_ROUTE_PASSWORD)@envoy-nats-0.envoy-nats-headless.envoy.svc.cluster.local.:6222]"},
			}},
		}},
		"status": map[string]any{
			"podIP":      ip,
			"conditions": []any{map[string]any{"type": "PodScheduled", "status": "True"}, map[string]any{"type": "Ready", "status": status}},
			"containerStatuses": []any{
				map[string]any{"name": "reloader", "restartCount": 9, "state": map[string]any{"running": map[string]any{"startedAt": "2026-11-01T00:00:00Z"}}},
				map[string]any{"name": "nats", "restartCount": restarts, "state": map[string]any{"running": map[string]any{"startedAt": startedAt.Format(time.RFC3339)}}},
			},
		},
	}
}

const fixtureServiceAccountCA = "service-account-ca.crt"

func fakeKubectlEnv(dir string, env ...string) []string {
	return append([]string{
		"FAKE_KUBECTL_DIR=" + dir,
		"FAKE_KUBECTL_FORWARD_DELAY=",
		"KUBERNETES_SERVICE_HOST=",
		"KUBERNETES_SERVICE_PORT=",
	}, env...)
}

func fakeKubectlOpener(dir string, env ...string) routes.Opener {
	return func(target routes.Target) (routes.Source, error) {
		return routes.OpenKubectlWithEnv(target, fakeKubectlEnv(dir, env...), filepath.Join(dir, fixtureServiceAccountCA))
	}
}

func fakeKubectlJSON(dir string, target routes.Target) (routes.JSONReader, error) {
	return routes.OpenKubectlJSONWithEnv(target, fakeKubectlEnv(dir), filepath.Join(dir, fixtureServiceAccountCA))
}

func inPodKubectlOpener(dir, host string) routes.Opener {
	return fakeKubectlOpener(dir, "KUBERNETES_SERVICE_HOST="+host, "KUBERNETES_SERVICE_PORT=443")
}

func fakeKubeHub(t *testing.T, h *fakeHub, env ...string) (routes.Source, string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, body []byte) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), body, 0o600))
	}
	write("kubectl", []byte(fakeKubectl))
	require.NoError(t, os.Chmod(filepath.Join(dir, "kubectl"), 0o700))
	sts, err := json.Marshal(map[string]any{"kind": "StatefulSet", "spec": map[string]any{"replicas": len(h.pods)},
		"status": map[string]any{"replicas": len(h.pods), "updatedReplicas": len(h.pods), "currentRevision": "envoy-nats-new", "updateRevision": "envoy-nats-new"}})
	require.NoError(t, err)
	write("statefulset.json", sts)
	write("config.json", []byte(`{"current-context":"example-context","clusters":[{"name":"example","cluster":{"server":"https://example-context.example.invalid"}}]}`))
	write("ca.b64", []byte(base64.StdEncoding.EncodeToString([]byte(exampleCA))))
	for _, p := range h.pods {
		pod, err := json.Marshal(kubePod(p.Name, p.UID, p.IP, p.Ready, int(p.RestartCount), p.StartedAt))
		require.NoError(t, err)
		write("pod-"+p.Name+".json", pod)
		write("log-"+p.Name, []byte(stamp(h.logs[p.Name])))
		name := p.Name
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := h.Monitor(r.Context(), name, r.URL.Path)
			if err != nil {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			_, _ = w.Write(body)
		}))
		t.Cleanup(server.Close)
		u, err := url.Parse(server.URL)
		require.NoError(t, err)
		write("port-"+p.Name+"-8222", []byte(u.Port()))
		write("port-"+p.Name+"-6222", []byte(strconv.Itoa(routePort(t, h, name))))
	}
	src, err := fakeKubectlOpener(dir, env...)(routes.Target{
		Namespace: "envoy", StatefulSet: "envoy-nats", Kubectl: filepath.Join(dir, "kubectl"), Context: "example-context", MonitorPort: 8222, RoutePort: 6222,
	})
	require.NoError(t, err)
	_, err = src.Cluster(context.Background())
	require.NoError(t, err)
	return src, dir
}

func routePort(t *testing.T, h *fakeHub, pod string) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	ctx := t.Context()
	testDeadline, hasTestDeadline := t.Deadline()
	done := make(chan struct{})
	t.Cleanup(func() {
		_ = listener.Close()
		<-done
	})
	go func() {
		defer close(done)
		var clients sync.WaitGroup
		defer clients.Wait()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			deadline := time.Now().Add(5 * time.Second)
			if hasTestDeadline && testDeadline.Before(deadline) {
				deadline = testDeadline
			}
			if err := conn.SetDeadline(deadline); err != nil {
				_ = conn.Close()
				t.Errorf("set fake route port deadline: %v", err)
				return
			}
			clients.Go(func() {
				defer func() { _ = conn.Close() }()
				stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
				defer stop()
				info, _, err := h.RouteExchange(ctx, pod, nil)
				if err != nil {
					return
				}
				if _, err := conn.Write(info); err != nil {
					return
				}
				reader := bufio.NewReader(conn)
				connect, err := reader.ReadString('\n')
				if err != nil || !strings.HasPrefix(connect, "CONNECT ") {
					return
				}
				if _, err := reader.ReadString('\n'); err != nil {
					return
				}
				if _, answer, err := h.RouteExchange(ctx, pod, []byte(connect)); err == nil {
					_, _ = conn.Write(answer)
				}
			})
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func TestKubectlReadsTheHubThroughKubectl(t *testing.T) {
	h := cleanHub()
	src, dir := fakeKubeHub(t, h)
	back := h.atEnv()
	rec, err := routes.Take(context.Background(), src, "envoy", "envoy-nats", started.Add(time.Minute))
	back()
	require.NoError(t, err)
	require.Equal(t, recordOf(t, h), rec)
	report := routes.Check(context.Background(), src, rec)
	require.Equal(t, routes.Clean, report.Verdict(), "findings: %v", report.Findings)
	cluster, err := src.Cluster(context.Background())
	require.NoError(t, err)
	require.Equal(t, routes.Cluster{Context: "example-context", Server: "https://example-context.example.invalid", CA: caDigests(exampleCA)}, cluster)

	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	require.NoError(t, err)
	forwards := 0
	for _, line := range strings.Split(strings.TrimSpace(string(calls)), "\n") {
		require.True(t, strings.HasPrefix(line, "--context example-context --namespace envoy "), "a call outside the context and namespace: %q", line)
		if strings.Contains(line, " port-forward ") {
			forwards++
		}
	}
	require.Equal(t, 6, forwards, "one port-forward per pod and port for the pass, its /varz and /routez both through the monitoring one:\n%s", calls)
	require.Contains(t, string(calls), "--context example-context --namespace envoy config view --minify --output json\n")
	require.Contains(t, string(calls), "--context example-context --namespace envoy config view --minify --flatten --allow-missing-template-keys=true --output jsonpath={.clusters[0].cluster.certificate-authority-data}\n")
	for _, p := range h.pods {
		require.Contains(t, string(calls), "--context example-context --namespace envoy get pod "+p.Name+" --output json\n")
		require.Contains(t, string(calls), "--context example-context --namespace envoy port-forward pod/"+p.Name+" --address 127.0.0.1 :8222\n")
		require.Contains(t, string(calls), "--context example-context --namespace envoy port-forward pod/"+p.Name+" --address 127.0.0.1 :6222\n")
		require.Contains(t, string(calls), "--context example-context --namespace envoy logs pod/"+p.Name+" --container nats --timestamps\n")
	}

	var pids []int
	for _, p := range h.pods {
		for _, port := range []string{"8222", "6222"} {
			pid, err := os.ReadFile(filepath.Join(dir, "pid-"+p.Name+"-"+port))
			require.NoError(t, err)
			n, err := strconv.Atoi(strings.TrimSpace(string(pid)))
			require.NoError(t, err)
			require.NoError(t, syscall.Kill(n, 0), "the forward to %s:%s runs during the pass", p.Name, port)
			pids = append(pids, n)
		}
	}
	require.NoError(t, src.Close())
	for _, pid := range pids {
		require.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "Close stopped the forward %d", pid)
	}

	t.Run("control: a nats container not running", func(t *testing.T) {
		h := cleanHub()
		src, dir := fakeKubeHub(t, h)
		t.Cleanup(func() { require.NoError(t, src.Close()) })
		pod := kubePod("envoy-nats-1", "uid-envoy-nats-1", "10.0.0.11", true, 0, started)
		statuses := pod["status"].(map[string]any)["containerStatuses"].([]any)
		statuses[1].(map[string]any)["state"] = map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}}
		body, err := json.Marshal(pod)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "pod-envoy-nats-1.json"), body, 0o600))
		_, err = routes.Take(context.Background(), src, "envoy", "envoy-nats", started)
		require.ErrorContains(t, err, "envoy-nats-1 not Ready with a running nats container")
	})
	t.Run("control: a port-forward that exits before it listens", func(t *testing.T) {
		h := cleanHub()
		src, dir := fakeKubeHub(t, h)
		t.Cleanup(func() { require.NoError(t, src.Close()) })
		rec := recordOf(t, h)
		require.NoError(t, os.Remove(filepath.Join(dir, "port-envoy-nats-2-8222")))
		report := routes.Check(context.Background(), src, rec)
		require.Equal(t, routes.Unknown, report.Verdict(), "findings: %v", report.Findings)
		require.Contains(t, fmt.Sprint(report.Findings), "envoy-nats-2: unknown: its /varz could not be read: kubectl port-forward pod/envoy-nats-2 exited before it listened")
	})
	t.Run("control: a route port whose INFO lacks auth_required", func(t *testing.T) {
		h := cleanHub()
		src, _ := fakeKubeHub(t, h)
		t.Cleanup(func() { require.NoError(t, src.Close()) })
		rec := recordOf(t, h)
		h.setInfo("envoy-nats-1", authInfo("NSERVER1", false))
		report := routes.Check(context.Background(), src, rec)
		require.Equal(t, routes.Unknown, report.Verdict(), "findings: %v", report.Findings)
		require.Contains(t, fmt.Sprint(report.Findings), "envoy-nats-1: unknown: authorization is not in force: its route port's INFO has no auth_required")
	})
	t.Run("control: a route port that takes the route user with no password", func(t *testing.T) {
		h := cleanHub()
		src, _ := fakeKubeHub(t, h)
		t.Cleanup(func() { require.NoError(t, src.Close()) })
		rec := recordOf(t, h)
		h.setAnswer("envoy-nats-2 empty password", `-ERR 'Rejecting connection from gateway "envoy-infra-routes-probe" on the Route port'`)
		report := routes.Check(context.Background(), src, rec)
		require.Equal(t, routes.Unknown, report.Verdict(), "findings: %v", report.Findings)
		require.Contains(t, fmt.Sprint(report.Findings), "envoy-nats-2: unknown: authorization is not in force: its route port took a route login with the user route and no password")
	})
	t.Run("control: a log rotated past the start", func(t *testing.T) {
		h := cleanHub()
		src, dir := fakeKubeHub(t, h)
		t.Cleanup(func() { require.NoError(t, src.Close()) })
		rec := recordOf(t, h)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "log-envoy-nats-0"), []byte(stamp(strings.SplitN(h.logs["envoy-nats-0"], "\n", 2)[1])), 0o600))
		report := routes.Check(context.Background(), src, rec)
		require.Equal(t, routes.PasswordRead, report.Verdict(), "findings: %v", report.Findings)
		require.Contains(t, fmt.Sprint(report.Findings), "envoy-nats-0: password read: its log does not begin with the server's start line")
	})
}

func TestKubectlForwardWritesItsPIDBeforeItListens(t *testing.T) {
	h := cleanHub()
	src, dir := fakeKubeHub(t, h, "FAKE_KUBECTL_FORWARD_DELAY=0.2")
	t.Cleanup(func() { require.NoError(t, src.Close()) })
	_, err := src.Monitor(context.Background(), "envoy-nats-1", "/varz")
	require.NoError(t, err)
	_, _, err = src.RouteExchange(context.Background(), "envoy-nats-1", nil)
	require.NoError(t, err)
	for _, port := range []string{"8222", "6222"} {
		pid, err := os.ReadFile(filepath.Join(dir, "pid-envoy-nats-1-"+port))
		require.NoError(t, err, "the forward to :%s wrote its PID before it printed its port", port)
		_, err = strconv.Atoi(strings.TrimSpace(string(pid)))
		require.NoError(t, err)
	}
}

func TestKubectlRefusesAReadBeforeItsCluster(t *testing.T) {
	ctx := context.Background()
	h := cleanHub()
	first, dir := fakeKubeHub(t, h)
	require.NoError(t, first.Close())
	src, err := fakeKubectlOpener(dir)(routes.Target{
		Namespace: "envoy", StatefulSet: "envoy-nats", Kubectl: filepath.Join(dir, "kubectl"), Context: "example-context", MonitorPort: 8222, RoutePort: 6222,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, src.Close()) })
	require.NoError(t, os.Remove(filepath.Join(dir, "calls")))
	reads := map[string]func() error{
		"Pods":          func() error { _, err := src.Pods(ctx); return err },
		"Log":           func() error { _, err := src.Log(ctx, "envoy-nats-0"); return err },
		"Monitor":       func() error { _, err := src.Monitor(ctx, "envoy-nats-0", "/varz"); return err },
		"RouteExchange": func() error { _, _, err := src.RouteExchange(ctx, "envoy-nats-0", nil); return err },
	}
	for name, read := range reads {
		require.ErrorIs(t, read(), routes.ErrClusterNotRead, "%s before Cluster", name)
	}
	require.NoFileExists(t, filepath.Join(dir, "calls"), "no kubectl ran before Cluster")

	_, err = src.Cluster(ctx)
	require.NoError(t, err)
	for name, read := range reads {
		require.NoError(t, read(), "control: %s after Cluster", name)
	}
}

// The JSON reader that barrier-read and step-read run on is the same kubectl Source: GetJSON is a
// read, `get <args> --output json`, and refuses, ErrClusterNotRead, running no kubectl until Cluster
// has read the context, whose kubeconfig text its errors must not show. It takes each call's
// namespace, since the auth service runs in a namespace of its own, in place of the target's,
// never beside it. Control: after Cluster the same read runs in the namespace it was given.
func TestKubectlJSONRefusesBeforeTheClusterIsRead(t *testing.T) {
	ctx := context.Background()
	first, dir := fakeKubeHub(t, cleanHub())
	require.NoError(t, first.Close())
	reader, err := fakeKubectlJSON(dir, routes.Target{Namespace: "envoy", StatefulSet: "envoy-nats", Kubectl: filepath.Join(dir, "kubectl"), Context: "example-context"})
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, "calls")))

	_, err = reader.GetJSON(ctx, "example-auth", "statefulset", "envoy-nats")
	require.ErrorIs(t, err, routes.ErrClusterNotRead)
	require.NoFileExists(t, filepath.Join(dir, "calls"), "no kubectl ran before Cluster")

	_, err = reader.Cluster(ctx)
	require.NoError(t, err)
	body, err := reader.GetJSON(ctx, "example-auth", "statefulset", "envoy-nats")
	require.NoError(t, err, "control: the read after Cluster")
	want, err := os.ReadFile(filepath.Join(dir, "statefulset.json"))
	require.NoError(t, err)
	require.Equal(t, string(want), string(body))
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
	require.Equal(t, "--context example-context --namespace example-auth get statefulset envoy-nats --output json", lines[len(lines)-1])
}

// GetJSON shows kubectl's error output as the Source's other reads do: with the context's proxy-url,
// when it carries user information, replaced whole, as printed and as quoted (redact), so the
// planted password is in no error of the reader's, and the rest of kubectl's message is.
func TestKubectlJSONRedactsTheProxyURL(t *testing.T) {
	const canary = "CANARY-PROXY-PASSWORD"
	ctx := context.Background()
	src, dir := fakeKubeHub(t, cleanHub())
	defer src.Close()
	proxy := canaryURL("socks6", "u", canary, "proxy.example.invalid:1080")
	config, err := json.Marshal(map[string]any{"current-context": "example-context", "clusters": []any{map[string]any{"name": "example",
		"cluster": map[string]any{"server": "https://example-context.example.invalid", "proxy-url": proxy}}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), config, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "get-stderr"), []byte(fmt.Sprintf(
		"error: invalid configuration: invalid 'proxy-url' %q for cluster \"example\": unsupported scheme \"socks6\", must be http, https, or socks5\n", proxy)), 0o600))
	reader, err := fakeKubectlJSON(dir, routes.Target{Namespace: "envoy", StatefulSet: "envoy-nats", Kubectl: filepath.Join(dir, "kubectl"), Context: "example-context"})
	require.NoError(t, err)
	_, err = reader.Cluster(ctx)
	require.NoError(t, err)

	_, err = reader.GetJSON(ctx, "envoy", "statefulset", "envoy-nats")
	require.Error(t, err)
	require.NotContains(t, err.Error(), canary)
	require.Contains(t, err.Error(), `invalid 'proxy-url' "[redacted]" for cluster "example": unsupported scheme "socks6"`)
}

func TestKubectlClusterInAPodWithNoKubeconfig(t *testing.T) {
	ctx := context.Background()
	h := cleanHub()
	src, dir := fakeKubeHub(t, h)
	t.Cleanup(func() { require.NoError(t, src.Close()) })
	kubectl := filepath.Join(dir, "kubectl")
	opener := inPodKubectlOpener(dir, "10.96.0.1")
	open := func(context string) routes.Source {
		t.Helper()
		s, err := opener(routes.Target{Namespace: "envoy", StatefulSet: "envoy-nats", Kubectl: kubectl, Context: context, MonitorPort: 8222, RoutePort: 6222})
		require.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	cluster, err := open("").Cluster(ctx)
	require.NoError(t, err)
	require.Equal(t, routes.Cluster{Context: "example-context", Server: "https://example-context.example.invalid", CA: caDigests(exampleCA)}, cluster,
		"control: a kubeconfig is read as before, though the in-cluster variables are set")

	require.NoError(t, os.Remove(filepath.Join(dir, "config.json")))
	cluster, err = open("").Cluster(ctx)
	require.NoError(t, err)
	require.Equal(t, routes.Cluster{Context: "in-cluster", Server: "https://10.96.0.1:443"}, cluster)
	_, err = open("example-context").Cluster(ctx)
	require.ErrorContains(t, err, "current-context must exist in order to minify", "control: a context given is read from a kubeconfig or not at all")

	run := func(args ...string) (int, string, string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		code := routes.Command(ctx, append(args, "--namespace", "envoy", "--statefulset", "envoy-nats", "--kubectl", kubectl), &stdout, &stderr, opener)
		return code, stdout.String(), stderr.String()
	}
	out := filepath.Join(t.TempDir(), "routes.json")
	back := h.atEnv()
	code, stdout, stderr := run("record", "--out", out)
	back()
	require.Equal(t, 0, code, "stderr %q", stderr)
	require.Contains(t, stdout, `through context "in-cluster" of the cluster at "https://10.96.0.1:443"`)
	code, stdout, stderr = run("check", "--record", out)
	require.Equal(t, 0, code, "the check in the pod: stdout %q stderr %q", stdout, stderr)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"),
		[]byte(`{"current-context":"example-context","clusters":[{"name":"example","cluster":{"server":"https://example-context.example.invalid"}}]}`), 0o600))
	code, _, stderr = run("check", "--record", out, "--context", "example-context")
	require.Equal(t, 2, code, "a record taken in the pod, checked through a kubeconfig context: stderr %q", stderr)
	require.Contains(t, stderr, `is the record taken through context "in-cluster" of the cluster at "https://10.96.0.1:443", not through context "example-context"`)
}

func TestCheckKnowsTheClusterByItsCA(t *testing.T) {
	type side struct {
		inPod bool
		ca    string
	}
	otherCluster := []string{
		"is the record of a cluster whose CA certificates have the SHA-256 " + strings.Join(caDigests(exampleCA), ", ") + "; the cluster read now",
		"has " + strings.Join(caDigests(otherCA), ", ") + ", and they share none, so it is another cluster",
	}
	for _, row := range []struct {
		name          string
		record, check side
		want          int
		messages      []string
	}{
		{"control: one CA through one context", side{false, exampleCA}, side{false, exampleCA}, 0, nil},
		{"control: one CA in a pod", side{true, exampleCA}, side{true, exampleCA}, 0, nil},
		{"a person's context, then the Job in the cluster, one CA", side{false, exampleCA}, side{true, exampleCA}, 0, nil},
		{"a bundle holding the old and the new CA, against a record of the old", side{false, exampleCA}, side{false, exampleCA + otherCA}, 0, nil},
		{"a record of the new CA, against a bundle holding both", side{true, otherCA}, side{true, exampleCA + otherCA}, 0, nil},
		{"another cluster through one context and server", side{false, exampleCA}, side{false, otherCA}, 2, otherCluster},
		{"another cluster at one Service address, in a pod", side{true, exampleCA}, side{true, otherCA}, 2, otherCluster},
		{"control: no CA on the record's side, another context", side{true, ""}, side{false, exampleCA}, 2,
			[]string{`is the record taken through context "in-cluster" of the cluster at "https://34.118.224.1:443", not through context "example-context"`}},
		{"control: no CA on either side, one context", side{true, ""}, side{true, ""}, 0, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := cleanHub()
			src, dir := fakeKubeHub(t, h)
			require.NoError(t, src.Close())
			config, err := os.ReadFile(filepath.Join(dir, "config.json"))
			require.NoError(t, err)
			caFile := filepath.Join(dir, fixtureServiceAccountCA)
			use := func(s side) routes.Opener {
				t.Helper()
				for _, name := range []string{"config.json", "ca.b64"} {
					require.NoError(t, os.RemoveAll(filepath.Join(dir, name)))
				}
				require.NoError(t, os.RemoveAll(caFile))
				if s.inPod {
					if s.ca != "" {
						require.NoError(t, os.WriteFile(caFile, []byte(s.ca), 0o600))
					}
					return inPodKubectlOpener(dir, "34.118.224.1")
				}
				require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), config, 0o600))
				if s.ca != "" {
					require.NoError(t, os.WriteFile(filepath.Join(dir, "ca.b64"), []byte(base64.StdEncoding.EncodeToString([]byte(s.ca))), 0o600))
				}
				return fakeKubectlOpener(dir)
			}
			run := func(opener routes.Opener, args ...string) (int, string) {
				t.Helper()
				var stdout, stderr bytes.Buffer
				code := routes.Command(context.Background(), append(args, "--namespace", "envoy", "--statefulset", "envoy-nats", "--kubectl",
					filepath.Join(dir, "kubectl")), &stdout, &stderr, opener)
				return code, stdout.String() + stderr.String()
			}
			out := filepath.Join(t.TempDir(), "routes.json")
			opener := use(row.record)
			back := h.atEnv()
			code, output := run(opener, "record", "--out", out)
			back()
			require.Equal(t, 0, code, output)
			var rec routes.Record
			body, err := os.ReadFile(out)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(body, &rec))
			require.Equal(t, caDigests(row.record.ca), rec.Cluster.CA, "the record holds the digest of each CA certificate the client held")
			code, output = run(use(row.check), "check", "--record", out)
			require.Equal(t, row.want, code, output)
			for _, message := range row.messages {
				require.Contains(t, output, message)
			}
		})
	}
}

var kubectlCanary = `map[string]interface {}{"users":[{"name":"u","user":{"token":"CANARY-TOKEN-INLINE",` +
	`"client-key-data":"CANARY-KEY-DATA"}}],"clusters":[{"name":"c","cluster":{"proxy-url":"` + canaryURL("http", "u", "CANARY-PROXY-PASSWORD", "proxy") + `"}}]}`

func TestKubectlKeepsTheKubeconfigsCredentialsOutOfItsOutput(t *testing.T) {
	setup := func(t *testing.T) (*fakeHub, string, func(args ...string) (int, string)) {
		t.Helper()
		h := cleanHub()
		src, dir := fakeKubeHub(t, h)
		require.NoError(t, src.Close())
		opener := fakeKubectlOpener(dir)
		run := func(args ...string) (int, string) {
			t.Helper()
			var stdout, stderr bytes.Buffer
			code := routes.Command(context.Background(), append(args, "--namespace", "envoy", "--statefulset", "envoy-nats", "--kubectl",
				filepath.Join(dir, "kubectl")), &stdout, &stderr, opener)
			return code, stdout.String() + stderr.String()
		}
		return h, dir, run
	}
	record := func(t *testing.T, h *fakeHub, run func(args ...string) (int, string)) (string, int, string) {
		t.Helper()
		out := filepath.Join(t.TempDir(), "routes.json")
		back := h.atEnv()
		code, output := run("record", "--out", out)
		back()
		return out, code, output
	}
	noCanary := func(t *testing.T, output string) {
		t.Helper()
		for _, canary := range []string{"CANARY-TOKEN-INLINE", "CANARY-KEY-DATA", "CANARY-PROXY-PASSWORD"} {
			require.NotContains(t, output, canary)
		}
	}

	t.Run("every kubectl runs with KUBERC=off, the port-forwards too", func(t *testing.T) {
		h, dir, run := setup(t)
		out, code, output := record(t, h, run)
		require.Equal(t, 0, code, output)
		code, output = run("check", "--record", out)
		require.Equal(t, 0, code, output)
		calls, err := os.ReadFile(filepath.Join(dir, "calls"))
		require.NoError(t, err)
		env, err := os.ReadFile(filepath.Join(dir, "kuberc-env"))
		require.NoError(t, err)
		require.Contains(t, string(calls), " port-forward pod/", "the check's forwards are among the calls")
		lines := strings.Split(strings.TrimSpace(string(env)), "\n")
		require.Len(t, lines, strings.Count(string(calls), "\n"), "one KUBERC per call")
		for i, line := range lines {
			require.Equal(t, "off", line, "call %d: %s", i, strings.Split(string(calls), "\n")[i])
		}
	})
	t.Run("the CA call allows a missing key itself", func(t *testing.T) {
		h, dir, run := setup(t)
		_, code, output := record(t, h, run)
		require.Equal(t, 0, code, output)
		calls, err := os.ReadFile(filepath.Join(dir, "calls"))
		require.NoError(t, err)
		require.Contains(t, string(calls), " config view --minify --flatten --allow-missing-template-keys=true --output jsonpath=")
	})
	t.Run("a kuberc that forbids a missing key, and a context with no CA", func(t *testing.T) {
		h, dir, run := setup(t)
		require.NoError(t, os.Remove(filepath.Join(dir, "ca.b64")))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "kuberc-strict"), []byte(kubectlCanary), 0o600))
		out, code, output := record(t, h, run)
		noCanary(t, output)
		require.Equal(t, 0, code, output)
		body, err := os.ReadFile(out)
		require.NoError(t, err)
		require.Contains(t, string(body), `"caCertificates": null`, "a context with no CA records none")
		code, output = run("check", "--record", out)
		noCanary(t, output)
		require.Equal(t, 0, code, output)
	})
	t.Run("the CA call fails with the credentials on its stderr", func(t *testing.T) {
		h, dir, run := setup(t)
		out, code, output := record(t, h, run)
		require.Equal(t, 0, code, output)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "flatten-fails"), []byte(kubectlCanary), 0o600))
		for _, args := range [][]string{{"record", "--out", filepath.Join(t.TempDir(), "again.json")}, {"check", "--record", out}} {
			var code int
			var output string
			if args[0] == "record" {
				_, code, output = record(t, h, run)
			} else {
				code, output = run(args...)
			}
			noCanary(t, output)
			require.Equal(t, 2, code, output)
			require.Contains(t, output, "kubectl config view --minify --flatten --allow-missing-template-keys=true --output "+
				"jsonpath={.clusters[0].cluster.certificate-authority-data}: exit status 1", "%s names the command and its exit status", args[0])
		}
	})
}

func TestKubectlRefusesAServerWithACredential(t *testing.T) {
	const userInfo = `the server of context "example-context" carries user information`
	const notURL = `the server of context "example-context" is no URL or host:port`
	for _, row := range []struct {
		name, server string
		want         string
		getFails     bool
	}{
		{"a user and a password", canaryURL("https", "admin", "CANARY-SERVER-SECRET", "example-context.example.invalid"), userInfo, false},
		{"a user and a password, no scheme", "admin:CANARY-SERVER-SECRET@example-context.example.invalid:443", userInfo, false},
		{"a token as the user, and a failing read that prints the URL", "http://CANARY-SERVER-SECRET@example-context.example.invalid", userInfo, true},
		{"a user and a password, no scheme, and a path", "admin:CANARY-SERVER-SECRET@example-context.example.invalid/path", notURL, false},
		{"a value that is no URL", canaryURL("https", "admin", "CANARY-SERVER-SECRET", "[example"), notURL, false},
		{"control: a bare host:port", "example-context.example.invalid:443", `of the cluster at "https://example-context.example.invalid:443"`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			h := cleanHub()
			src, dir := fakeKubeHub(t, h)
			require.NoError(t, src.Close())
			config, err := json.Marshal(map[string]any{"current-context": "example-context",
				"clusters": []any{map[string]any{"name": "example", "cluster": map[string]any{"server": row.server}}}})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), config, 0o600))
			getFails := fmt.Sprintf("error: Get \"%s/apis/apps/v1/namespaces/envoy/statefulsets/envoy-nats\": dial tcp: connection refused\n", row.server)
			if row.getFails {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "get-stderr"), []byte(getFails), 0o600))
			}
			opener := fakeKubectlOpener(dir)
			run := func(args ...string) (int, string) {
				t.Helper()
				var stdout, stderr bytes.Buffer
				code := routes.Command(context.Background(), append(args, "--namespace", "envoy", "--statefulset", "envoy-nats", "--kubectl",
					filepath.Join(dir, "kubectl")), &stdout, &stderr, opener)
				return code, stdout.String() + stderr.String()
			}
			out := filepath.Join(t.TempDir(), "routes.json")
			back := h.atEnv()
			code, output := run("record", "--out", out)
			back()
			require.NotContains(t, output, "CANARY-SERVER-SECRET")
			require.Contains(t, output, row.want)
			if row.want != userInfo && row.want != notURL {
				require.Equal(t, 0, code, output)
				body, err := os.ReadFile(out)
				require.NoError(t, err)
				require.Contains(t, string(body), `"server": "https://example-context.example.invalid:443"`)
				code, output = run("check", "--record", out)
				require.Equal(t, 0, code, "the same cluster: %s", output)
				return
			}
			require.Equal(t, 2, code, output)
			require.NoFileExists(t, out)
			calls, err := os.ReadFile(filepath.Join(dir, "calls"))
			require.NoError(t, err)
			require.NotContains(t, string(calls), " get ", "record reads no object of the cluster through such a server")

			clean, err := json.Marshal(map[string]any{"current-context": "example-context",
				"clusters": []any{map[string]any{"name": "example", "cluster": map[string]any{"server": "https://example-context.example.invalid"}}}})
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), clean, 0o600))
			require.NoError(t, os.Remove(filepath.Join(dir, "calls")))
			_ = os.Remove(filepath.Join(dir, "get-stderr"))
			back = h.atEnv()
			code, output = run("record", "--out", out)
			back()
			require.Equal(t, 0, code, output)
			require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), config, 0o600))
			if row.getFails {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "get-stderr"), []byte(getFails), 0o600))
			}
			require.NoError(t, os.Remove(filepath.Join(dir, "calls")))
			code, output = run("check", "--record", out)
			require.NotContains(t, output, "CANARY-SERVER-SECRET")
			require.Equal(t, 2, code, output)
			require.Contains(t, output, row.want)
			calls, err = os.ReadFile(filepath.Join(dir, "calls"))
			require.NoError(t, err)
			require.NotContains(t, string(calls), " get ", "check reads no object of the cluster through such a server")
		})
	}
}

func TestKubectlKeepsAProxysPasswordOutOfItsErrors(t *testing.T) {
	const canary = "CANARY-PROXY-PASSWORD"
	const unsupported = `unsupported scheme "socks6", must be http, https, or socks5`
	socks6 := canaryURL("socks6", "u", canary, "proxy.example.invalid:1080")
	unparsed := "http://u:" + canary + ` "x@proxy.example.invalid`
	envProxy := canaryURL("http", "u", canary, "proxy.example.invalid:port")
	refused := func(proxy, why string) string {
		return fmt.Sprintf("error: invalid configuration: invalid 'proxy-url' %q for cluster \"example\": %s\n", proxy, why)
	}
	for _, row := range []struct {
		name, proxy, stderr string
		forward             bool
		want                string
	}{
		{"an unsupported scheme, as client-go refuses it", socks6, refused(socks6, unsupported), false,
			`invalid 'proxy-url' "[redacted]" for cluster "example": ` + unsupported},
		{"a value that does not parse, printed raw and quoted", unparsed, refused(unparsed, "could not parse: "+unparsed), false,
			`invalid 'proxy-url' "[redacted]" for cluster "example": could not parse: [redacted]`},
		{"a port-forward that prints it", socks6, refused(socks6, unsupported), true,
			`invalid 'proxy-url' "[redacted]" for cluster "example": ` + unsupported},
		{"another URL's user information, as Go prints an HTTPS_PROXY it cannot parse", "",
			fmt.Sprintf("error: Get \"https://example-context.example.invalid/apis/apps/v1/namespaces/envoy/statefulsets/envoy-nats\": "+
				"invalid proxy address %q: parse %q: invalid port \":port\" after host\n", envProxy, envProxy), false,
			`invalid proxy address "http://[redacted]@proxy.example.invalid:port": parse "http://[redacted]@proxy.example.invalid:port"`},
		{"control: a proxy-url with no user information", "socks6://proxy.example.invalid:1080",
			refused("socks6://proxy.example.invalid:1080", unsupported), false,
			`invalid 'proxy-url' "socks6://proxy.example.invalid:1080" for cluster "example": ` + unsupported},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := context.Background()
			h := cleanHub()
			src, dir := fakeKubeHub(t, h)
			t.Cleanup(func() { require.NoError(t, src.Close()) })
			opener := fakeKubectlOpener(dir)
			run := func(args ...string) (int, string) {
				t.Helper()
				var stdout, stderr bytes.Buffer
				code := routes.Command(ctx, append(args, "--namespace", "envoy", "--statefulset", "envoy-nats", "--kubectl",
					filepath.Join(dir, "kubectl")), &stdout, &stderr, opener)
				return code, stdout.String() + stderr.String()
			}
			out := filepath.Join(t.TempDir(), "routes.json")
			hook := "get-stderr"
			if row.forward {
				hook = "forward-stderr"
				back := h.atEnv()
				code, output := run("record", "--out", out)
				back()
				require.Equal(t, 0, code, output)
			}
			if row.proxy != "" {
				config, err := json.Marshal(map[string]any{"current-context": "example-context", "clusters": []any{map[string]any{"name": "example",
					"cluster": map[string]any{"server": "https://example-context.example.invalid", "proxy-url": row.proxy}}}})
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "config.json"), config, 0o600))
			}
			require.NoError(t, os.WriteFile(filepath.Join(dir, hook), []byte(row.stderr), 0o600))

			_, err := src.Cluster(ctx)
			require.NoError(t, err)
			if row.forward {
				_, err = src.Monitor(ctx, "envoy-nats-0", "/varz")
			} else {
				_, err = src.Pods(ctx)
			}
			require.Error(t, err)
			require.NotContains(t, err.Error(), canary)
			require.Contains(t, err.Error(), row.want)

			var code int
			var output string
			if row.forward {
				code, output = run("check", "--record", out)
			} else {
				back := h.atEnv()
				code, output = run("record", "--out", out)
				back()
			}
			require.Equal(t, 2, code, output)
			require.NotContains(t, output, canary)
			require.Contains(t, output, row.want)
		})
	}
}

func TestOpenKubectlNeedsKubectl(t *testing.T) {
	target := routes.Target{Kubectl: filepath.Join(t.TempDir(), "no-kubectl")}
	notFound := func(t *testing.T, err error) {
		t.Helper()
		require.Error(t, err)
		require.True(t, errors.Is(err, os.ErrNotExist) || strings.Contains(err.Error(), "no-kubectl"), "%v", err)
	}
	t.Run("source", func(t *testing.T) {
		source, err := routes.OpenKubectl(target)
		notFound(t, err)
		require.True(t, source == nil, "the Source beside the error is not nil")
	})
	t.Run("json", func(t *testing.T) {
		reader, err := routes.OpenKubectlJSON(target)
		notFound(t, err)
		require.True(t, reader == nil, "the JSONReader beside the error is not nil")
	})
}
