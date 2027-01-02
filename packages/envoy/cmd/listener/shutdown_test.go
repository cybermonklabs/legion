package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listener/health"
	"github.com/sjawhar/envoy/internal/listener/healthtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const shutdownSignalLine = "received signal, shutting down"

var errorLine = regexp.MustCompile(`"level":"ERROR"|level=ERROR|^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} ERROR `)

// A listener that receives SIGTERM drains its HTTP server and its NATS connection, and nothing on
// that path is an error.
func TestListenerSIGTERMIsAnOrderedShutdown(t *testing.T) {
	t.Parallel()
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), testnats.URL(t), "sigterm", githubWebhookEnv...)
	listener.waitHealthy(t)
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")
	output := listener.Output.String()
	if code := listener.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("exit code = %d, want 1 (-1 is a death by the signal, with no ordered shutdown):\n%s", code, output)
	}
	_, afterSignal, signalled := strings.Cut(output, shutdownSignalLine)
	if !signalled || !strings.Contains(afterSignal, "envoy-listener shutdown complete") {
		t.Fatalf("the listener did not log %q and then its finished shutdown:\n%s", shutdownSignalLine, output)
	}
	if line := firstErrorLine(output); line != "" {
		t.Fatalf("a SIGTERM logged an error: %s\n%s", line, output)
	}
	if strings.Contains(afterSignal, "envoy nats recovery attempt") {
		t.Fatalf("the listener reconnected to NATS during its shutdown:\n%s", afterSignal)
	}
}

func TestTheListenerShutdownEndsItsBucketWatcherOnTheServer(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	listener := startListenerProcess(t, promptListenerBinary(t), uri, "watcher-end", githubWebhookEnv...)
	listener.waitHealthy(t)
	js, err := testnats.Connect(t, uri).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	watchers := func() int {
		info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
		if err != nil {
			t.Fatalf("read the CI bucket's stream: %v", err)
		}
		return info.State.Consumers
	}
	if watchers() == 0 {
		t.Fatal("a healthy listener holds no consumer on the CI bucket, so its stop has no watcher to end")
	}
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")
	if left := watchers(); left != 0 {
		t.Fatalf("the stop left %d consumers on the CI bucket, want none:\n%s", left, listener.Output.String())
	}
}

// The connection's own drain deletes a watcher's consumer too, but waits for no answer to the delete. So
// this test looks at the server from a drain hook, which holds that drain back.
func TestTheStopEndsItsBucketWatcherBeforeTheConnectionDrains(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	caches := health.Caches(healthtest.OpenReadyCIStore(t, client), nil)
	health.FollowConnection(client, caches)
	js, err := testnats.Connect(t, client.Conn.ConnectedUrl()).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	watchers := func() (int, error) {
		info, err := js.StreamInfo("KV_" + bus.CIStateBucket)
		if err != nil {
			return 0, err
		}
		return info.State.Consumers, nil
	}
	if held, err := watchers(); err != nil || held == 0 {
		t.Fatalf("consumers on the CI bucket before the stop = %d (%v), want the watcher's", held, err)
	}
	ended := false
	client.AddDrainHook(func(context.Context) {
		ended = testwait.Holds(stopClientDrain/2, 10*time.Millisecond, func() bool {
			left, err := watchers()
			return err == nil && left == 0
		})
	})
	stopListener(logging.NewWithWriter("test", io.Discard), listenerParts{server: &http.Server{}, client: client, caches: caches})
	if !ended {
		t.Fatal("the connection began its own drain with the watcher's consumer still on the CI bucket")
	}
}

const listenerTestToken = "listener-test-token"

type listenerProcess struct {
	*cmdtest.Process
	port int
}

func startListenerProcess(t *testing.T, binary, uri, machineID string, env ...string) *listenerProcess {
	t.Helper()
	listener := listenertest.Start(t, listenertest.Options{Binary: binary, NATSURL: uri, MachineID: machineID, Token: listenerTestToken, Env: env})
	return &listenerProcess{Process: listener.Process, port: listener.Port}
}

func startListenerProcessAsIs(t *testing.T, binary, uri, machineID string, env ...string) *listenerProcess {
	t.Helper()
	listener := listenertest.Start(t, listenertest.Options{Binary: binary, NATSURL: uri, MachineID: machineID, Token: listenerTestToken, Env: env, Unprovisioned: true})
	return &listenerProcess{Process: listener.Process, port: listener.Port}
}

func TestListenerServesOnTheListenSocketItInheritsWithNoAddressSet(t *testing.T) {
	t.Parallel()
	held := cmdtest.HoldPort(t)
	uri := testnats.URL(t)
	listenertest.Provision(t, uri, nil)
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = []string{
		"ENVOY_MACHINE_ID=listen-fd-unset-address",
		"NATS_URLS=" + uri,
		"ENVOY_API_TOKEN=" + listenerTestToken,
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener := &listenerProcess{Process: cmdtest.Start(t, "the listener", cmd), port: held.Port}
	listener.waitHealthy(t)
}

func TestListenerOnPortZeroLogsThePortTheKernelChose(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listenertest.Provision(t, uri, nil)
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = []string{
		"PORT=0",
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=listen-port-zero",
		"NATS_URLS=" + uri,
		"ENVOY_API_TOKEN=" + listenerTestToken,
	}
	process := cmdtest.Start(t, "the listener", cmd)
	addr := listeningAddr(t, process)
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("the listener logged that it listens on %q, which is no address: %v", addr, err)
	}
	port, err := strconv.Atoi(portText)
	if host != "127.0.0.1" || err != nil || port == 0 {
		t.Fatalf("the listener logged that it listens on %q, want 127.0.0.1 and the port the kernel chose:\n%s", addr, process.Output.String())
	}
	(&listenerProcess{Process: process, port: port}).waitHealthy(t)
}

func TestListenerRefusesAnInheritedSocketOnEveryInterfaceWithoutCredentials(t *testing.T) {
	t.Parallel()
	wildcard, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen on every interface: %v", err)
	}
	socket, err := wildcard.(*net.TCPListener).File()
	_ = wildcard.Close()
	if err != nil {
		t.Fatalf("take the listening socket's descriptor: %v", err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = []string{
		"ENVOY_MACHINE_ID=listen-fd-wildcard",
		"NATS_URLS=nats://" + testport.Refused(t),
		"ENVOY_LISTEN_FD=3",
	}
	cmd.ExtraFiles = []*os.File{socket}
	process := refusedStart(t, cmd)
	refusal := "ENVOY_LISTEN_FD=3, a socket listening on " + wildcard.Addr().String() + ", is not on loopback"
	if output := process.Output.String(); !strings.Contains(output, refusal) || !strings.Contains(output, "ENVOY_API_TOKEN") {
		t.Errorf("the listener did not refuse its start with %q, naming the credentials it needs:\n%s", refusal, output)
	}
}

func TestListenerRefusesAPortThatIsNotItsInheritedSocketsPort(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for name, port := range map[string]func(held *cmdtest.HeldPort) string{
		"another port": func(held *cmdtest.HeldPort) string { return strconv.Itoa(held.Port%65535 + 1) },
		"port zero":    func(*cmdtest.HeldPort) string { return "0" },
	} {
		t.Run(name, func(t *testing.T) {
			held := cmdtest.HoldPort(t)
			cmd := exec.Command(binary)
			cmd.Env = []string{
				"PORT=" + port(held),
				"ENVOY_LISTEN_HOST=127.0.0.1",
				"ENVOY_MACHINE_ID=listen-fd-port-mismatch",
				"NATS_URLS=nats://" + testport.Refused(t),
				"ENVOY_API_TOKEN=" + listenerTestToken,
			}
			held.Pass(cmd, "ENVOY_LISTEN_FD")
			process := refusedStart(t, cmd)
			setting, socket := "PORT="+port(held)+" ", "ENVOY_LISTEN_FD=3, a socket listening on "+held.Addr
			if output := process.Output.String(); !strings.Contains(output, setting) || !strings.Contains(output, socket) {
				t.Errorf("the listener did not refuse its start naming %q and %q:\n%s", setting, socket, output)
			}
		})
	}
}

func TestListenerRefusesAListenFDThatIsNotASocketAndBindsNothing(t *testing.T) {
	t.Parallel()
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold the port PORT names: %v", err)
	}
	t.Cleanup(func() { _ = occupied.Close() })
	notASocket, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(occupied.Addr().(*net.TCPAddr).Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=listen-fd-not-a-socket",
		"NATS_URLS=nats://" + testport.Refused(t),
		"ENVOY_API_TOKEN=" + listenerTestToken,
		"ENVOY_LISTEN_FD=3",
	}
	cmd.ExtraFiles = []*os.File{notASocket}
	process := refusedStart(t, cmd)
	output := process.Output.String()
	if !strings.Contains(output, "ENVOY_LISTEN_FD=3 is not a socket") {
		t.Errorf("the listener did not refuse its start naming ENVOY_LISTEN_FD=3 and what is wrong with it:\n%s", output)
	}
	if strings.Contains(output, "address already in use") {
		t.Errorf("the listener bound PORT in the descriptor's place:\n%s", output)
	}
}

func refusedStart(t *testing.T, cmd *exec.Cmd) *cmdtest.Process {
	t.Helper()
	process := cmdtest.Start(t, "the listener", cmd)
	process.WaitExit(t, "its start")
	output := process.Output.String()
	if code := cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("the listener exited %d, want 1:\n%s", code, output)
	}
	if strings.Contains(output, "envoy-listener listening") {
		t.Errorf("the listener served despite refusing its start:\n%s", output)
	}
	return process
}

func listeningAddr(t *testing.T, process *cmdtest.Process) string {
	t.Helper()
	process.WaitForOutput(t, `"msg":"envoy-listener listening"`)
	for line := range strings.SplitSeq(process.Output.String(), "\n") {
		var record struct {
			Msg  string `json:"msg"`
			Addr string `json:"addr"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == "envoy-listener listening" {
			return record.Addr
		}
	}
	t.Fatalf("the listener's output has no JSON listening line:\n%s", process.Output.String())
	return ""
}

func (p *listenerProcess) healthUnder(ctx context.Context, t *testing.T) map[string]any {
	t.Helper()
	url := "http://127.0.0.1:" + strconv.Itoa(p.port) + "/healthz"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("build the /healthz request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	var health map[string]any
	if json.NewDecoder(response.Body).Decode(&health) != nil {
		return nil
	}
	return health
}

func (p *listenerProcess) waitHealthy(t *testing.T) {
	t.Helper()
	if addr, own := listeningAddr(t, p.Process), "127.0.0.1:"+strconv.Itoa(p.port); addr != own {
		_ = p.Cmd.Process.Kill()
		t.Fatalf("the listener logged that it listens on %s, not on its own %s:\n%s", addr, own, p.Output.String())
	}
	ctx := testwait.Context(t)
	answer := "none: no request to /healthz was answered with a health report"
	failIfExited := func() {
		t.Helper()
		select {
		case <-p.Exited:
			output := p.Output.String()
			t.Fatalf("the listener exited during its start-up with %s; its last line was %q, and the last /healthz answer was %s:\n%s",
				p.Cmd.ProcessState, lastOutputLine(output), answer, output)
		default:
		}
	}
	testwait.UntilPolling(t, healthPoll, "the listener to become healthy", func() (string, bool) {
		if health := p.healthUnder(ctx, t); health != nil {
			if health["status"] == "healthy" {
				return answer, true
			}
			answer = fmt.Sprintf("%v", health)
		}
		failIfExited()
		return fmt.Sprintf("%s; the listener's last line was %q", answer, lastOutputLine(p.Output.String())), false
	})
}

const healthPoll = 200 * time.Millisecond

func lastOutputLine(output string) string {
	trimmed := strings.TrimRight(output, "\n")
	return trimmed[strings.LastIndexByte(trimmed, '\n')+1:]
}

func callListenerWithinTest(t *testing.T, ctx context.Context, port int, method, path, body string) (int, string) {
	t.Helper()
	return do(t, listenerRequest(t, ctx, port, method, path, body))
}

func firstErrorLine(output string) string {
	for line := range strings.SplitSeq(output, "\n") {
		if errorLine.MatchString(line) {
			return line
		}
	}
	return ""
}
