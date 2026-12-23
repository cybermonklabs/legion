package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errorLine = regexp.MustCompile(`"level":"ERROR"|level=ERROR|^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} ERROR `)

func TestListenerSIGTERMIsAnOrderedShutdown(t *testing.T) {
	t.Parallel()
	binary := heldWindowsListenerBinary(t)

	for run := 1; run <= 10; run++ {
		t.Run("run "+strconv.Itoa(run), func(t *testing.T) {
			t.Parallel()
			server, uri := testnats.Start(t)
			proxy := testnats.StartProxy(t, uri)
			publisher := testnats.Connect(t, uri)
			t.Cleanup(publisher.Close)
			listener := startListenerProcess(t, binary, proxy.URL(), "sigterm-test-"+strconv.Itoa(run))
			listener.waitHealthy(t)

			holderRole, holderSession := "sigterm-test-"+strconv.Itoa(run), "ses_sigterm_holder_"+strconv.Itoa(run)
			heldRole, heldSession := "sigterm-held-"+strconv.Itoa(run), "ses_sigterm_held_"+strconv.Itoa(run)
			for _, registration := range []struct{ session, role string }{{holderSession, holderRole}, {heldSession, heldRole}} {
				postListener(t, listener.port, "/v1/interests/subscribe", consumerRegistration(registration.session, "epoch-1"))
				postListener(t, listener.port, "/v1/roles/set", `{"session_id":"`+registration.session+`","role":"`+registration.role+`"}`)
			}
			holder := testnats.Connect(t, uri)
			t.Cleanup(holder.Close)
			taken := make(chan *natsgo.Msg, 16)
			if _, err := holder.ChanSubscribe(contracts.LegacyAgentSubject(holderSession), taken); err != nil {
				t.Fatalf("run %d: holder subscribe: %v", run, err)
			}
			ctx := testnats.Context(t)
			if err := holder.FlushWithContext(ctx); err != nil {
				t.Fatalf("run %d: holder flush: %v", run, err)
			}
			var holderTook []string
			runRoleMessage := func(role, name string) contracts.Envelope {
				return contracts.Envelope{
					EventID:        "evt-sigterm-" + strconv.Itoa(run) + "-" + name,
					Source:         "agent",
					SourceEventID:  "source-sigterm",
					Topic:          contracts.RoleTopicPrefix + role,
					DedupeKey:      "sigterm." + strconv.Itoa(run) + "." + name,
					IssuedAt:       contracts.NowMillis(),
					PayloadSummary: "sigterm role traffic",
					TraceID:        "trace-sigterm",
				}
			}
			send := func(item contracts.Envelope) {
				if err := publisher.Publish(item.Topic, marshalListenerEnvelope(t, item)); err != nil {
					t.Fatalf("run %d: publish %s: %v", run, item.EventID, err)
				}
			}
			for index := range 3 {
				send(runRoleMessage(holderRole, "warm-"+strconv.Itoa(index)))
			}
			for range 3 {
				holderTook = append(holderTook, eventIDOf(testwait.Receive(t, "the role holder to take a forward through the listener before the signal", taken).Data))
			}

			claim := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket, `"last_by_subj":"`+testnats.KVSubject(bus.RoleClaimBucket, heldRole)+`"`)
			m2 := runRoleMessage(heldRole, "m2")
			send(m2)
			testwait.Receive(t, "B's session relay to read the claim of M2's role from the role bucket's leader", claim.Held())
			js, err := publisher.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("run %d: open JetStream: %v", run, err)
			}
			stored, err := js.GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(heldSession), natsgo.Context(ctx))
			if err != nil || eventIDOf(stored.Data) != m2.EventID {
				t.Fatalf("run %d: B's agent subject does not hold M2 (%s) while B's relay reads its claim: %v", run, m2.EventID, err)
			}
			m2Seq := stored.Sequence
			m1 := runRoleMessage(holderRole, "m1")
			forward := proxy.Withhold(contracts.LegacyAgentSubject(holderSession), m1.EventID)
			send(m1)
			testwait.Receive(t, "the listener's forward of M1 to its holder to leave the listener", forward.Held())
			var lane uint64
			for _, connection := range server.Connections(t) {
				if connection.Name == roleLaneConnection && connection.Stop == nil {
					lane = connection.Cid
				}
			}
			if lane == 0 {
				t.Fatalf("run %d: the server lists no open %s connection of the listener", run, roleLaneConnection)
			}

			listener.Terminate(t)
			listener.WaitForOutput(t, shutdownSignalLine)
			testwait.Until(t, "the run's server to list the listener's role lane connection closed", func() (string, bool) {
				for _, connection := range server.Connections(t) {
					if connection.Cid == lane {
						return "open", connection.Stop != nil
					}
				}
				return "not listed", false
			})
			forward.Release()
			listener.WaitExit(t, "SIGTERM")
			output := listener.Output.String()
			if !strings.Contains(output, "envoy-listener shutdown complete") {
				t.Fatalf("run %d: the listener did not finish its ordered shutdown:\n%s", run, output)
			}
			signal := strings.Index(output, shutdownSignalLine)
			_, afterSignal, _ := strings.Cut(output, shutdownSignalLine)

			if err := holder.FlushWithContext(ctx); err != nil {
				t.Fatalf("run %d: holder flush after the exit: %v", run, err)
			}
			for len(taken) > 0 {
				holderTook = append(holderTook, eventIDOf((<-taken).Data))
			}
			forwarded := logRecords(afterSignal, "listener role forwarded", func(record map[string]any) bool { return record["event_id"] == m1.EventID })
			if !slices.Contains(holderTook, m1.EventID) || forwarded == 0 {
				t.Fatalf("run %d: M1 (%s), a role forward in flight at the signal, did not reach its holder through the shutdown: the holder took %v, and the listener logged %d forwards of M1 after its signal:\n%s",
					run, m1.EventID, holderTook, forwarded, afterSignal)
			}
			gaveBack := logRecords(output[:signal], "listener session relay gave a role message back to the server: its role's claim could not be read", func(record map[string]any) bool {
				return record["event_id"] == m2.EventID
			})
			if gaveBack > 0 {
				t.Fatalf("run %d: B's session relay gave M2 (%s) back before the signal: its claim read, which the proxy held and whose window outlasts the test binary, ended before the shutdown, so something other than that window gave M2 back, and the run did not hold M2 across the signal:\n%s",
					run, m2.EventID, output)
			}
			consumers := observeConsumers(t, uri)
			info, err := consumers.Info(testwait.Context(t), heldSession)
			if err != nil {
				t.Fatalf("run %d: read B's consumer after the exit: %v", run, err)
			}
			if info.AckFloor.Stream >= m2Seq {
				t.Fatalf("run %d: the shutdown acknowledged M2 (%s, stream sequence %d), which B's session relay held at the signal, with neither a delivery nor a give-back: B's consumer's ack floor is %d:\n%s",
					run, m2.EventID, m2Seq, info.AckFloor.Stream, afterSignal)
			}
			pull, err := consumers.Pull(testwait.Context(t), heldSession, fixedConsumerName(t, heldSession), nil)
			if err != nil {
				t.Fatalf("run %d: pull B's consumer as its next owner: %v", run, err)
			}
			defer pull.Stop()
			next, err := pull.Next(testwait.Context(t))
			if err != nil || eventIDOf(next.Data) != m2.EventID {
				t.Fatalf("run %d: B's consumer handed its next owner %q (stream sequence %d, %v), want M2 (%s, stream sequence %d):\n%s",
					run, eventIDOf(next.Data), next.StreamSeq, err, m2.EventID, m2Seq, afterSignal)
			}

			var counted []string
			start := 0
			for line := range strings.SplitSeq(output, "\n") {
				lineStart := start
				start += len(line) + 1
				if !errorLine.MatchString(line) {
					continue
				}
				side := "before the signal"
				if signal >= 0 && lineStart > signal {
					side = "after the signal"
				}
				if forwardWindowEndedBeforePublish(line) {
					t.Logf("run %d: not counted, %s: %s", run, side, line)
					continue
				}
				counted = append(counted, side+": "+line)
			}
			if len(counted) > 0 {
				t.Fatalf("run %d: a SIGTERM shutdown logged an error:\n%s\nthe listener's output from 2s before its signal on:\n%s",
					run, strings.Join(counted, "\n"), outputAroundSignal(output, signal))
			}
			if strings.Contains(afterSignal, "envoy nats recovery attempt") {
				t.Fatalf("run %d: the listener reconnected to NATS during its shutdown:\n%s", run, afterSignal)
			}
		})
	}
}

const shutdownSignalLine = "received signal, shutting down"

const roleLaneConnection = "envoy-role-lane"

func forwardWindowEndedBeforePublish(line string) bool {
	var record struct {
		Msg                      string `json:"msg"`
		WindowEndedBeforePublish bool   `json:"window_ended_before_publish"`
	}
	return json.Unmarshal([]byte(line), &record) == nil && record.Msg == "listener role forward failed" && record.WindowEndedBeforePublish
}

func outputAroundSignal(output string, signal int) string {
	type timed struct {
		Time time.Time `json:"time"`
	}
	if signal < 0 {
		return output
	}
	lineStart := strings.LastIndexByte(output[:signal], '\n') + 1
	signalLine, _, _ := strings.Cut(output[lineStart:], "\n")
	var signalled timed
	if json.Unmarshal([]byte(signalLine), &signalled) != nil || signalled.Time.IsZero() {
		return output
	}
	from := signalled.Time.Add(-2 * time.Second)
	start := 0
	for line := range strings.SplitSeq(output, "\n") {
		var record timed
		if json.Unmarshal([]byte(line), &record) == nil && !record.Time.IsZero() && !record.Time.Before(from) {
			return output[start:]
		}
		start += len(line) + 1
	}
	return output
}

// A standby serves /v1 while another pod holds the lease, so a SIGTERM there (a circuit-breaker
// rollback, a second deploy) is an ordered shutdown like any other: HTTP drains, NATS drains,
// nothing on the path is an error, and the active pod's lease and subscription are left alone.
func TestASIGTERMOnAStandbyIsAnOrderedShutdown(t *testing.T) {
	t.Parallel()
	const machineID = "sigterm-standby"
	uri := testnats.URL(t)
	binary := cmdtest.Build(t, "envoy-listener")
	active := startListenerProcess(t, binary, uri, machineID, "ENVOY_INSTANCE_ID=pod-active")
	active.waitHealthy(t)

	listener := startListenerProcess(t, binary, uri, machineID, "ENVOY_INSTANCE_ID=pod-standby")
	listener.waitStandby(t, "pod-active")
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")
	output := listener.Output.String()
	if code := listener.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("exit code = %d, want 1 (-1 is a death by the signal, with no ordered shutdown):\n%s", code, output)
	}
	for _, line := range []string{"received signal, shutting down", "envoy-listener shutdown complete"} {
		if !strings.Contains(output, line) {
			t.Fatalf("the listener's output has no %q:\n%s", line, output)
		}
	}
	for line := range strings.SplitSeq(output, "\n") {
		if errorLine.MatchString(line) {
			t.Fatalf("a SIGTERM on a standby logged an error: %s", line)
		}
	}
	if role := active.health(t)["role"]; role != "active" {
		t.Fatalf("the active pod's role after the standby stopped: %v, want active", role)
	}
}

// A SIGTERM that comes while the receive loop's read of the durable waits for an answer the server
// does not give stops the listener at once, not when the read's own wait ends: the receive stop
// cancels the loop, whose every request of the durable runs under its context
// (durableReceiver.prepare), and the listener logs the signal at INFO and nothing of the ended read
// (no ERROR, no "durable consumer read failed; retrying" after the signal, and no receive loop left
// running at the stop).
// The pod waits out a pre-lease build's binding (durableHeldElsewhere), reading the durable every
// poll; the proxy then keeps every read of the durable from the server (testnats.Proxy.Withhold),
// so the next read is sent and never answered, while every other request crosses. The listener's
// request wait is held (heldWindowsListenerBinary, whose route budget scales it), so the read never
// ends by itself, and a stop that waited for it would not exit and fail the row at its give-up.
func TestASIGTERMDuringADurableReadTheServerDoesNotAnswerStopsTheListener(t *testing.T) {
	t.Parallel()
	const machineID = "sigterm-unanswered-read"
	consumer := "listener-" + machineID
	uri := testnats.URL(t)
	proxy := testnats.StartProxy(t, uri)
	_, holder := durableHeldElsewhere(t, uri, consumer)
	listener := startListenerProcess(t, heldWindowsListenerBinary(t), proxy.URL(), machineID)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.WaitForOutput(t, "durable is push-bound by a subscriber without the lease; waiting for its binding to end")
	withheld := proxy.Withhold("$JS.API.CONSUMER.INFO."+bus.Stream+"."+consumer, "")
	testwait.Receive(t, "the receive loop to send a read of the durable the proxy keeps from the server", withheld.Held())

	signalled := len(listener.Output.String())
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM while the receive loop waits for its read of the durable")
	output := listener.Output.String()
	var signals int
	for line := range strings.SplitSeq(output, "\n") {
		var record struct {
			Msg   string `json:"msg"`
			Level string `json:"level"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.Msg != shutdownSignalLine {
			continue
		}
		signals++
		if record.Level != "INFO" {
			t.Fatalf("the signal line has level %q, want INFO: %s", record.Level, line)
		}
	}
	if signals != 1 || !strings.Contains(output, "envoy-listener shutdown complete") {
		t.Fatalf("the listener logged %d signal lines or did not complete shutdown:\n%s", signals, output)
	}
	if line := firstErrorLine(output); line != "" {
		t.Fatalf("a SIGTERM during the receive loop's unanswered read logged ERROR: %s", line)
	}
	for _, line := range []string{"durable consumer read failed; retrying", "durable receive loop still settling at shutdown"} {
		if strings.Contains(output[signalled:], line) {
			t.Fatalf("after the signal the listener logged %q, so the stop did not end the read it cut:\n%s", line, output[signalled:])
		}
	}
	if !holder.IsValid() {
		t.Fatal("the old build's subscription to the durable is gone after the new pod's shutdown")
	}
}

const listenerTestToken = "listener-test-token"

type listenerProcess struct {
	*cmdtest.Process
	port int
}

func startListenerProcess(t *testing.T, binary, uri, machineID string, env ...string) *listenerProcess {
	t.Helper()
	provisionListenerServer(t, uri, env)
	return startListenerProcessAsIs(t, binary, uri, machineID, env...)
}

func startListenerProcessAsIs(t *testing.T, binary, uri, machineID string, env ...string) *listenerProcess {
	t.Helper()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Env = append([]string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machineID,
		"NATS_URLS=" + uri,
		"ENVOY_API_TOKEN=" + listenerTestToken,
	}, env...)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	return &listenerProcess{Process: cmdtest.Start(t, "the listener "+machineID, cmd), port: held.Port}
}

func provisionListenerServer(t *testing.T, uri string, env []string) {
	t.Helper()
	replicas := 1
	var seed string
	for _, setting := range env {
		name, value, _ := strings.Cut(setting, "=")
		switch name {
		case bus.ReplicasEnvVar:
			n, err := bus.ParseNATSReplicas(value)
			if err != nil {
				t.Fatalf("%s: %v", setting, err)
			}
			replicas = n
		case bus.NkeySeedEnvVar:
			seed = value
		}
	}
	if seed == "" {
		bustest.ProvisionURL(t, uri, replicas)
		return
	}
	conn, err := testnats.ConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatalf("connect to %s with the listener's seed: %v", uri, err)
	}
	defer conn.Close()
	if err := bustest.Provision(conn, replicas); err != nil {
		t.Fatalf("provision the listener's NATS server %s with the buckets it copies: %v", uri, err)
	}
}

func TestListenerServesOnTheListenSocketItInheritsWithNoAddressSet(t *testing.T) {
	t.Parallel()
	held := cmdtest.HoldPort(t)
	uri := testnats.URL(t)
	provisionListenerServer(t, uri, nil)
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
	provisionListenerServer(t, uri, nil)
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

// If this test fails because it is brittle, delete it.
func TestTheListenerLogsItsNamingModeBeforeItsFirstNATSConnect(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for _, row := range []struct {
		mode, streams string
		set           bool
		want          string
	}{
		{mode: "fixed", streams: "1", set: true, want: `"streams_operator_made":"1"`},
		{mode: "fresh", want: `"streams_operator_made":null`},
		{mode: "fixed", streams: "no", set: true, want: `"streams_operator_made":"no"`},
	} {
		t.Run(row.mode+" "+row.want, func(t *testing.T) {
			cmd := exec.Command(binary)
			cmd.Env = []string{
				"PORT=0",
				"ENVOY_LISTEN_HOST=127.0.0.1",
				"ENVOY_MACHINE_ID=naming-mode-" + row.mode,
				"NATS_URLS=nats://127.0.0.1:1",
				"ENVOY_API_TOKEN=" + listenerTestToken,
				"ENVOY_CONSUMER_NAMES=" + row.mode,
			}
			if row.set {
				cmd.Env = append(cmd.Env, "ENVOY_STREAMS_OPERATOR_MADE="+row.streams)
			}
			process := cmdtest.Start(t, "the listener", cmd)
			process.WaitForOutput(t, `"msg":"session consumer naming mode"`, `"consumer_names":"`+row.mode+`"`, row.want)
		})
	}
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

func postListener(t *testing.T, port int, path, body string) {
	t.Helper()
	if status, answer := callListener(t, port, http.MethodPost, path, body); status != http.StatusOK {
		t.Fatalf("%s: status %d: %s", path, status, answer)
	}
}

func (p *listenerProcess) health(t *testing.T) map[string]any {
	t.Helper()
	return p.healthUnder(testwait.Context(t), t)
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

func (p *listenerProcess) waitHealth(t *testing.T, what string, want map[string]any) {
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
	testwait.UntilPolling(t, healthPoll, "the listener to become "+what, func() (string, bool) {
		if health := p.healthUnder(ctx, t); health != nil {
			matches := health["status"] == "healthy"
			for field, value := range want {
				matches = matches && health[field] == value
			}
			if matches {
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

func (p *listenerProcess) waitHealthy(t *testing.T) {
	t.Helper()
	p.waitHealth(t, "healthy and active", map[string]any{"role": "active"})
}

func (p *listenerProcess) waitStandby(t *testing.T, activeInstance string) {
	t.Helper()
	p.waitHealth(t, "a healthy standby of "+activeInstance, map[string]any{"role": "standby", "active_instance": activeInstance})
}
