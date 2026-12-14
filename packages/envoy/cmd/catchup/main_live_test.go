//go:build natslive

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// TestMain runs the package's tests through cmdtest.Main, which makes the directory the tests
// build envoy-catchup into (cmdtest.Build) and removes it once they end.
func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

// The drain limits and bounds of the signal rows (TestTheFirstSignalDrainsWithinTheLimitAndASecondEndsAtOnce).
const (
	// drainedLimit is the drain limit of the row whose drain nothing holds: room for it to end on
	// a loaded machine, and far under the 30-second wait of the stored read in flight, which a
	// drain that waited the read out would pass.
	drainedLimit = 10 * time.Second
	// heldLimit is the drain limit of the row whose drain the test holds past it: the least the
	// table takes.
	heldLimit = time.Second
	// secondLimit is the drain limit of the second-signal row: longer than the drain the test holds
	// there, so only the second signal ends the process before that drain does.
	secondLimit = 30 * time.Second
	// exitMargin is how long after its drain limit a program whose drain outlasts the limit may take
	// to exit. A held drain lasts at least five seconds past the stop, since each run waits that long
	// for its reader's delete (catchup's closeReader) before it hands its request back, so an exit at
	// the limit and one at the held drain's end fall on either side of it.
	exitMargin = 2 * time.Second
	// atOnce bounds the end of a process after its second signal, which ends it by that signal while
	// the drain the test holds still has seconds to run.
	atOnce = 2 * time.Second
	// heldRuns is how many requests each signal row has the program hold readers for.
	heldRuns = 3
)

// drainSession is the session of the signal rows' contexts.
const drainSession = "ses_catchup_drain"

// drainReplies is the operator's reply prefix of the requests a signal row writes into the queue,
// under its _INBOX_envoy. prefix, which the answering identity publishes on.
const drainReplies = "_INBOX_envoy.operator.catchup-drain"

// readerPull is what the body of a reader's pull holds and no other request of the program's does:
// a reader pulls with no wait (catchup's sendFrames), and the queue's durable is pulled with an
// expiry. A proxy that holds these back keeps each run of the program in its reads once it has made
// its reader, as a slow mailbox read would, until the stop ends the run.
const readerPull = `"no_wait":true`

// healthClient is the tests' client of a program's health port, on a transport of its own that
// keeps no connection between requests: no other server's close of http.DefaultTransport's idle
// connections reaches its requests, and no drain of a program waits on a connection it left.
var healthClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// Each malformed setting of the program's table, and a response threshold R at the queue bounds' sum,
// stops the start of the built program before it listens or dials, exiting 2 with an error line
// that names the setting; a page bound below one source at the deployed source limit, which only a
// read of ENVOY_NOTIFICATIONS shows, stops it at its start, exiting 1 with an error line that names
// that setting. Every other setting of each row is valid, and its health port and NATS servers are
// ports the test holds bound, so a start that took a malformed value for its default would go on to
// its health listen, which fails, exiting 1 and naming the health port.
func TestStartupRefusesEachMalformedSettingByName(t *testing.T) {
	binary := cmdtest.Build(t, name)
	set := func(setting, value string) func(map[string]string) {
		return func(environ map[string]string) { environ[setting] = value }
	}
	type row struct {
		name   string
		change func(environ map[string]string)
		// names are the settings the refusal names.
		names []string
	}
	var rows []row
	for _, setting := range []string{catchup.ClockSkewSetting, catchup.ReadBoundSetting, catchup.MaxQueueAgeSetting, catchup.ResponseThresholdSetting, catchup.DrainLimitSetting} {
		for _, value := range []string{"30", "never"} {
			rows = append(rows, row{setting + "=" + value, set(setting, value), []string{setting}})
		}
	}
	for _, port := range []string{"0", "65536", "99999"} {
		rows = append(rows,
			row{catchup.HealthPortSetting + "=" + port, set(catchup.HealthPortSetting, port), []string{catchup.HealthPortSetting}},
			row{catchup.NATSURLsSetting + " port " + port, set(catchup.NATSURLsSetting, "nats://127.0.0.1:"+port), []string{catchup.NATSURLsSetting}},
		)
	}
	rows = append(rows,
		row{catchup.ContextCapSetting + " unset", func(environ map[string]string) { delete(environ, catchup.ContextCapSetting) }, []string{catchup.ContextCapSetting}},
		row{catchup.ContextCapSetting + "=0", set(catchup.ContextCapSetting, "0"), []string{catchup.ContextCapSetting}},
		row{catchup.ContextCapSetting + "=1", set(catchup.ContextCapSetting, "1"), []string{catchup.ContextCapSetting}},
		row{bus.SenderMessagesPerMinuteEnvVar + "=60001", set(bus.SenderMessagesPerMinuteEnvVar, strconv.Itoa(bus.MaxSenderMessagesPerMinute+1)), []string{bus.SenderMessagesPerMinuteEnvVar}},
		// Q + 2S + D + 1 minute is 2m + 6m + 4m + 1m, 13m: R there is refused, naming all four.
		row{"R at Q + 2S + D + 1 minute", func(environ map[string]string) {
			environ[catchup.MaxQueueAgeSetting] = "2m"
			environ[catchup.ClockSkewSetting] = "3m"
			environ[catchup.ReadBoundSetting] = "4m"
			environ[catchup.ResponseThresholdSetting] = "13m"
		}, []string{catchup.MaxQueueAgeSetting, catchup.ClockSkewSetting, catchup.ReadBoundSetting, catchup.ResponseThresholdSetting}},
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			environ := validSettings(t)
			row.change(environ)
			code, logged := runProgram(t, binary, environList(environ))
			if code != 2 {
				t.Errorf("envoy-catchup exited %d, logging:\n%s\nwant 2, its settings refused before it listens or dials", code, logged)
			}
			for _, setting := range row.names {
				if !errorNames(t, logged, setting) {
					t.Errorf("envoy-catchup logged no error line naming %s:\n%s", setting, logged)
				}
			}
		})
	}

	t.Run(catchup.PageBytesSetting+" below one source at the deployed source limit", func(t *testing.T) {
		const sourceLimit = 64 << 10
		budget, err := native.StoredReadPageBudgetBytes(sourceLimit)
		if err != nil {
			t.Fatalf("the page budget of the source limit %d: %v", sourceLimit, err)
		}
		cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
		for _, store := range catchuptest.Stores() {
			if store.Name() == bus.Stream {
				store.Stream.MaxMsgSize = sourceLimit
			}
			catchuptest.Create(t, cluster, store)
		}
		p := startProgram(t, binary, catchuptest.Environ(t, cluster, catchup.PageBytesSetting+"="+strconv.FormatInt(budget-1, 10)))
		_, status := p.exited(t, "its start")
		logged := p.Output.String()
		if !status.Exited() || status.ExitStatus() != 1 {
			t.Errorf("envoy-catchup ended %v, logging:\n%s\nwant exit 1, its start refused", status, logged)
		}
		if !errorNames(t, logged, catchup.PageBytesSetting) {
			t.Errorf("envoy-catchup logged no error line naming %s:\n%s", catchup.PageBytesSetting, logged)
		}
	})
}

// The built program with valid settings boots. While a store it reads does not exist yet it is
// starting: /healthz answers 200 and /readyz 503. Once every store exists it is healthy, and both
// answer 200. Every answer's body decodes as listenerwire.Health, the one health body of Envoy's
// services, and as no other type. A SIGTERM then stops it with exit 0.
func TestValidSettingsBootAndBothHealthBodiesDecode(t *testing.T) {
	binary := cmdtest.Build(t, name)
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold})
	p := startProgram(t, binary, catchuptest.Environ(t, cluster))

	starting := testwait.Until(t, "envoy-catchup to report it starts", func() (listenerwire.Health, bool) {
		_, health := p.health(t, "/healthz")
		return health, health.Status == listenerwire.HealthStarting
	})
	p.requireHealth(t, starting.Status, http.StatusOK, http.StatusServiceUnavailable)

	catchuptest.CreateStores(t, cluster)
	testwait.Until(t, "envoy-catchup to report it is healthy once its stores exist", func() (listenerwire.Health, bool) {
		_, health := p.health(t, "/readyz")
		return health, health.Status == listenerwire.HealthHealthy
	})
	p.requireHealth(t, listenerwire.HealthHealthy, http.StatusOK, http.StatusOK)

	p.signal(t, syscall.SIGTERM)
	if _, status := p.exited(t, "its SIGTERM"); !status.Exited() || status.ExitStatus() != 0 {
		t.Errorf("envoy-catchup ended %v after its SIGTERM, logging:\n%s\nwant exit 0", status, p.Output.String())
	}
}

// With active readers, the first SIGTERM or SIGINT drains the built program within the table's
// drain limit, ENVOY_CATCHUP_DRAIN_LIMIT, and a second ends it at once. Each row's program reaches
// NATS through a proxy that holds back every pull of a reader (readerPull), so each request it
// runs stays in its reads, its reader made, until the stop.
//
//   - The first drains within the limit: the drain hands each request a reader holds back to the
//     queue at once, so the replica beside it, which pulls nothing until then, answers each with its
//     frames' result before the queue's own redelivery could (redeliveryFloor); it ends the stored
//     read in flight, whose wait of 30 seconds has barely begun, with a page that says its bound
//     ended and keeps its cursor; and the program exits 0 before the limit.
//   - A drain held past the limit ends at the limit: the proxy also holds back the delete of each
//     run's reader, which the run waits five seconds for before it hands its request back, and the
//     program exits 1 within exitMargin of the limit, naming the setting.
//   - A second ends the process at once: with the same drain held and a limit past it, the second
//     signal, sent once the program reports its drain, ends the process by that signal within
//     atOnce.
func TestTheFirstSignalDrainsWithinTheLimitAndASecondEndsAtOnce(t *testing.T) {
	r := &drainRig{
		binary:  cmdtest.Build(t, name),
		cluster: testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{ResponseThreshold: responseThreshold, SessionIDs: []string{drainSession}}),
	}
	catchuptest.CreateStores(t, r.cluster)
	for _, store := range catchuptest.Stores() {
		if store.Name() == topology.CatchupRequestsStream {
			r.ackWait = store.Consumers[0].Config.AckWait
		}
	}
	for _, signal := range []struct {
		name string
		sig  syscall.Signal
	}{{"SIGTERM", syscall.SIGTERM}, {"SIGINT", syscall.SIGINT}} {
		t.Run(signal.name, func(t *testing.T) {
			t.Run("the first drains within the limit", func(t *testing.T) {
				row := r.row(t)
				p := row.start(drainedLimit)
				held := row.hold(heldRuns)
				read := row.storedReadInFlight()
				catchuptest.Start(t, r.cluster)

				signalled := p.signal(t, signal.sig)
				exitedAt, status := p.exited(t, "its "+signal.name)
				if !status.Exited() || status.ExitStatus() != 0 || exitedAt.Sub(signalled) >= drainedLimit {
					t.Errorf("envoy-catchup ended %v %s after its %s, logging:\n%s\nwant exit 0 within the drain limit %s",
						status, exitedAt.Sub(signalled), signal.name, p.Output.String(), drainedLimit)
				}
				for range held.contexts {
					got := testwait.Receive(t, "the answer of a request the stopped replica held", held.answers)
					answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupAnswer](got.data)
					requestID := strings.TrimPrefix(got.subject, held.replies+".")
					switch want, ok := held.last[requestID]; {
					case !ok:
						t.Errorf("an answer came on %s, the reply subject of no request of the row", got.subject)
					case err != nil || answer.Result == nil || answer.Result.LastFrameSeq != want:
						t.Errorf("the request %s was answered %q (%v), want its frames' result through the copy %d", requestID, got.data, err, want)
					case got.at.Sub(signalled) >= r.redeliveryFloor():
						t.Errorf("the request %s was answered %s after the %s, want an answer before %s, the earliest the queue offers a request it was not handed back",
							requestID, got.at.Sub(signalled), signal.name, r.redeliveryFloor())
					}
				}
				got := testwait.Receive(t, "the answer of the stored read in flight", read.answer)
				switch {
				case got.err != nil:
					t.Errorf("the stored read in flight failed: %v", got.err)
				case got.answer.Result == nil || !got.answer.Result.BoundEnded || len(got.answer.Result.Messages) != 0 ||
					got.answer.Result.NextSeq != read.afterSeq || got.answer.Result.StreamID != read.streamID:
					t.Errorf("the stored read in flight was answered %s, want a page with no message whose bound ended, next_seq %d under %s; envoy-catchup logged:\n%s",
						encoded(got.answer), read.afterSeq, read.streamID, p.Output.String())
				case got.at.Sub(signalled) >= drainedLimit:
					t.Errorf("the stored read in flight was answered %s after the %s, want within the drain limit %s", got.at.Sub(signalled), signal.name, drainedLimit)
				}
			})

			t.Run("a drain held past the limit ends at the limit", func(t *testing.T) {
				row := r.row(t)
				p := row.start(heldLimit)
				row.holdDeletes(row.hold(heldRuns))

				signalled := p.signal(t, signal.sig)
				exitedAt, status := p.exited(t, "its "+signal.name)
				logged := p.Output.String()
				if !status.Exited() || status.ExitStatus() != 1 || exitedAt.Sub(signalled) >= heldLimit+exitMargin {
					t.Errorf("envoy-catchup ended %v %s after its %s, logging:\n%s\nwant exit 1 within %s of its drain limit %s",
						status, exitedAt.Sub(signalled), signal.name, logged, exitMargin, heldLimit)
				}
				if !errorNames(t, logged, catchup.DrainLimitSetting) {
					t.Errorf("envoy-catchup logged no error line naming %s:\n%s", catchup.DrainLimitSetting, logged)
				}
			})

			t.Run("a second ends the process at once", func(t *testing.T) {
				row := r.row(t)
				p := row.start(secondLimit)
				row.holdDeletes(row.hold(heldRuns))

				p.signal(t, signal.sig)
				testwait.Until(t, "envoy-catchup to report its drain", func() (listenerwire.Health, bool) {
					_, health := p.health(t, "/healthz")
					return health, health.Status != listenerwire.HealthHealthy
				})
				second := p.signal(t, signal.sig)
				exitedAt, status := p.exited(t, "its second "+signal.name)
				if !status.Signaled() || status.Signal() != signal.sig || exitedAt.Sub(second) >= atOnce {
					t.Errorf("envoy-catchup ended %v %s after its second %s, logging:\n%s\nwant it ended by that signal within %s",
						status, exitedAt.Sub(second), signal.name, p.Output.String(), atOnce)
				}
			})
		})
	}
}

// responseThreshold is the response threshold of each catch-up cluster's session exports: the
// export list's default, which the program's R takes when its setting is unset.
const responseThreshold = time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond

// runProgram runs binary with environ and nothing else as its environment until it exits, and
// returns its exit code and what it logged.
func runProgram(t *testing.T, binary string, environ []string) (int, string) {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = environ
	p := cmdtest.Start(t, name, cmd)
	p.WaitExit(t, "its start")
	return p.Cmd.ProcessState.ExitCode(), p.Output.String()
}

// errorNames reports whether logged, the program's log, holds an error line that names setting.
func errorNames(t *testing.T, logged, setting string) bool {
	t.Helper()
	_, ok := logtest.LineWhere(logtest.JSONLines(t, logged), func(line map[string]any) bool {
		encoded, err := json.Marshal(line)
		return err == nil && line["level"] == "ERROR" && strings.Contains(string(encoded), setting)
	})
	return ok
}

// encoded is v as the catch-up codec writes it (listenerwire.EncodeCatchup), for a failure's text,
// or v as Go prints it where the codec refuses it.
func encoded[T listenerwire.CatchupWireType](v T) string {
	raw, err := listenerwire.EncodeCatchup(v)
	if err != nil {
		return fmt.Sprintf("%+v (which the catch-up codec refuses: %v)", v, err)
	}
	return string(raw)
}

// program is a process of the built program that a test started (startProgram), and the port it
// serves /healthz and /readyz on.
type program struct {
	*cmdtest.Process
	port int
}

// startProgram starts binary with environ and nothing else as its environment, and a health port
// of its own, and returns once it listens there. The port is one the kernel gave a probe on every
// address and the probe let go, so another program can take it before this one binds it: a start
// whose health listen is refused for that is made again on a fresh port
// (testport.RetryAddressInUse).
func startProgram(t *testing.T, binary string, environ []string) *program {
	t.Helper()
	var started *program
	err := testport.RetryAddressInUse(func() error {
		port := freePort(t)
		cmd := exec.Command(binary)
		cmd.Env = append(slices.Clip(environ), catchup.HealthPortSetting+"="+strconv.Itoa(port))
		p := cmdtest.Start(t, name, cmd)
		listening := testwait.Until(t, name+" to listen on its health port or end", func() (bool, bool) {
			if strings.Contains(p.Output.String(), `"msg":"catch-up started"`) {
				return true, true
			}
			select {
			case <-p.Exited:
				return false, true
			default:
				return false, false
			}
		})
		if !listening {
			return fmt.Errorf("%s ended before it listened on its health port %d, logging:\n%s", name, port, p.Output.String())
		}
		started = &program{Process: p, port: port}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return started
}

// freePort is a TCP port the kernel gave a probe listening on every address, which the probe has
// let go again.
func freePort(t *testing.T) int {
	t.Helper()
	probe, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatalf("probe for a free health port: %v", err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	if err := probe.Close(); err != nil {
		t.Fatalf("let the probed health port %d go: %v", port, err)
	}
	return port
}

// health is the program's answer to GET path on its health port: the status code, and the body,
// which must decode as listenerwire.Health and as no other type (decodeHealth).
func (p *program) health(t *testing.T, path string) (int, listenerwire.Health) {
	t.Helper()
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(p.port)) + path
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("make the request GET %s: %v", url, err)
	}
	response, err := healthClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v; %s logged:\n%s", url, err, name, p.Output.String())
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer of GET %s: %v", url, err)
	}
	return response.StatusCode, decodeHealth(t, path, body)
}

// decodeHealth is body, the answer of path, as listenerwire.Health, failing t unless it decodes as
// that type and as no other: one JSON object, each of its fields one the health body declares, and
// a status the body declares.
func decodeHealth(t *testing.T, path string, body []byte) listenerwire.Health {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	var health listenerwire.Health
	if err := decoder.Decode(&health); err != nil {
		t.Fatalf("%s answered %q, which does not decode as listenerwire.Health: %v", path, body, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		t.Fatalf("%s answered %q, which holds more than one health body", path, body)
	}
	switch health.Status {
	case listenerwire.HealthStarting, listenerwire.HealthNotReady, listenerwire.HealthHealthy, listenerwire.HealthDegraded, listenerwire.HealthUnhealthy:
	default:
		t.Fatalf("%s answered %q, whose status is none the health body declares", path, body)
	}
	return health
}

// requireHealth fails t unless /healthz answers healthz and /readyz answers readyz, each with a body
// of status.
func (p *program) requireHealth(t *testing.T, status string, healthz, readyz int) {
	t.Helper()
	for _, route := range []struct {
		path string
		code int
	}{{"/healthz", healthz}, {"/readyz", readyz}} {
		if code, health := p.health(t, route.path); code != route.code || health.Status != status {
			t.Errorf("%s answered %d %+v, want %d with status %s", route.path, code, health, route.code, status)
		}
	}
}

// signal sends the program sig and returns when it was sent.
func (p *program) signal(t *testing.T, sig syscall.Signal) time.Time {
	t.Helper()
	sent := time.Now()
	if err := p.Cmd.Process.Signal(sig); err != nil {
		t.Fatalf("send %s %v: %v", name, sig, err)
	}
	return sent
}

// exited waits for the program to end after what after names, and returns when the test saw it end
// and how it ended.
func (p *program) exited(t *testing.T, after string) (time.Time, syscall.WaitStatus) {
	t.Helper()
	p.WaitExit(t, after)
	return time.Now(), p.Cmd.ProcessState.Sys().(syscall.WaitStatus)
}

// drainRig is the catch-up cluster of the signal rows, with every store the program reads, and the
// built program.
type drainRig struct {
	binary  string
	cluster *testnats.CatchupCluster
	// ackWait is the queue durable's AckWait, as the stores declare it.
	ackWait time.Duration
}

// redeliveryFloor is the earliest, after a stop, that the queue's durable offers again a request
// the stopped replica did not hand back: the replica keeps each request it runs in progress every
// third of the AckWait until its run ends, after the stop, and the durable offers the request again
// only an AckWait after the last of them.
func (r *drainRig) redeliveryFloor() time.Duration { return r.ackWait - r.ackWait/3 }

// drainRow is one signal row on the rig: its own writer and operator connection, and the proxy its
// program reaches NATS through, which holds back every pull of a reader (readerPull) and hands each
// operation to recordWait.
type drainRow struct {
	t        *testing.T
	rig      *drainRig
	writer   *catchuptest.Writer
	operator *natsgo.Conn
	js       jetstream.JetStream
	proxy    *testnats.Proxy
	// mu guards waits: by subject, the channel a stored read in flight waits on until the program
	// subscribes to that subject (recordWait).
	mu    sync.Mutex
	waits map[string]chan struct{}
}

// row is a fresh row of r for t, its proxy holding back every pull of a reader from the start.
func (r *drainRig) row(t *testing.T) *drainRow {
	t.Helper()
	operator := r.cluster.Connect(t, 0, r.cluster.Operator)
	js, err := jetstream.New(operator, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}
	row := &drainRow{t: t, rig: r, writer: catchuptest.NewWriter(t, r.cluster), operator: operator, js: js, waits: map[string]chan struct{}{}}
	row.proxy = testnats.StartProxy(t, r.cluster.Servers[0].URL(), testnats.WithOperationRecorder(row.recordWait))
	row.proxy.Withhold("", readerPull)
	return row
}

// recordWait closes the channel of waits that op's subject names when op is the program's
// subscription of that subject.
func (row *drainRow) recordWait(op testnats.ProxyOperation) {
	if op.Direction != testnats.FromClient || op.Verb != "SUB" {
		return
	}
	row.mu.Lock()
	defer row.mu.Unlock()
	if waiting, ok := row.waits[op.Subject]; ok {
		close(waiting)
		delete(row.waits, op.Subject)
	}
}

// start starts the program on the row's proxy with the drain limit limit, and returns once it is
// healthy.
func (row *drainRow) start(limit time.Duration) *program {
	row.t.Helper()
	p := startProgram(row.t, row.rig.binary, catchuptest.Environ(row.t, row.rig.cluster,
		catchup.NATSURLsSetting+"="+row.proxy.URL(), catchup.DrainLimitSetting+"="+limit.String()))
	testwait.Until(row.t, name+" to report it is healthy", func() (listenerwire.Health, bool) {
		_, health := p.health(row.t, "/readyz")
		return health, health.Status == listenerwire.HealthHealthy
	})
	return p
}

// heldRequests is what hold wrote: the contexts, the reader of each one's mailbox, the reply prefix
// of their requests and the channel each answer comes on, and the last copy of each request's
// mailbox by its request id.
type heldRequests struct {
	contexts []string
	readers  []string
	replies  string
	answers  <-chan queuedAnswer
	last     map[string]uint64
}

// queuedAnswer is a message the operator took on a request's reply subject, and when it came.
type queuedAnswer struct {
	subject string
	data    []byte
	at      time.Time
}

// hold writes n fresh contexts of drainSession, each with two copies in its own mailbox, and an
// own-mailbox request of each from mailbox_seq 0 into the queue as the endpoint stores one, and
// returns once ENVOY_MAILBOXES holds a reader of each mailbox: the program runs each, and, its
// reader's pulls held back while copies remain, stays in its reads.
func (row *drainRow) hold(n int) heldRequests {
	row.t.Helper()
	held := heldRequests{replies: drainReplies + "." + id.New(), last: map[string]uint64{}}
	answers := make(chan queuedAnswer, 2*n)
	subscription, err := row.operator.Subscribe(held.replies+".>", func(msg *natsgo.Msg) {
		select {
		case answers <- queuedAnswer{subject: msg.Subject, data: msg.Data, at: time.Now()}:
		default:
		}
	})
	if err != nil {
		row.t.Fatalf("subscribe to the replies %s.>: %v", held.replies, err)
	}
	row.t.Cleanup(func() { _ = subscription.Unsubscribe() })
	row.rig.cluster.AwaitAccountInterest(row.t, testnats.CatchupStoreAccount, held.replies+".interest")
	held.answers = answers

	mailboxes := map[string]bool{}
	for range n {
		ctx := id.New() + id.New()
		mailbox, err := native.SessionMailboxSubject(drainSession, ctx)
		if err != nil {
			row.t.Fatalf("the mailbox of context %s: %v", ctx, err)
		}
		mailboxes[mailbox] = true
		var last uint64
		for range 2 {
			last = row.writer.SessionCopy(catchuptest.SessionCopy{SessionID: drainSession, ContextID: ctx})
		}
		requestID := id.New()
		from := uint64(0)
		row.writer.QueuedRequest(listenerwire.CatchupQueuedRequest{
			SessionID:    drainSession,
			ContextID:    ctx,
			Request:      &listenerwire.CatchupCatchupRequest{RequestID: requestID, MailboxSeq: &from},
			ReplySubject: held.replies + "." + requestID,
			ReceivedAt:   time.Now(),
		})
		held.contexts = append(held.contexts, ctx)
		held.last[requestID] = last
	}
	held.readers = testwait.Until(row.t, "a reader of each held request's mailbox", func() ([]string, bool) {
		stream, err := row.js.Stream(testwait.Context(row.t), native.MailboxStream)
		if err != nil {
			return []string{err.Error()}, false
		}
		var readers []string
		consumers := stream.ListConsumers(testwait.Context(row.t))
		for info := range consumers.Info() {
			if mailboxes[info.Config.FilterSubject] {
				readers = append(readers, info.Name)
			}
		}
		if err := consumers.Err(); err != nil {
			return []string{err.Error()}, false
		}
		return readers, len(readers) == n
	})
	return held
}

// holdDeletes has the row's proxy hold back the delete of each of held's readers, which each run
// makes, and waits up to five seconds for, as its read ends at the stop and before it hands its
// request back: the drain lasts that long.
func (row *drainRow) holdDeletes(held heldRequests) {
	for _, reader := range held.readers {
		row.proxy.Withhold("$JS.API.CONSUMER.DELETE."+native.MailboxStream+"."+reader, "")
	}
}

// inFlightRead is a stored read storedReadInFlight sent: the channel its answer comes on, and the
// cursor and stream identity it reads after.
type inFlightRead struct {
	answer   <-chan storedReadAnswer
	afterSeq uint64
	streamID string
}

// storedReadAnswer is a stored read's answer, or why it failed, and when it came.
type storedReadAnswer struct {
	answer listenerwire.CatchupStoredReadAnswer
	err    error
	at     time.Time
}

// storedReadInFlight registers drainSession's context, whose id its authority hashes, and sends, as
// that context, a stored read of a team subject that holds nothing with the longest wait, and
// returns once the program waits on it: once the program subscribes to the subject, which only the
// read's wait for a publication does, after the read's checks and its first read of the store.
// Interest in the subject in the store account would not show it: ENVOY_NOTIFICATIONS' own
// subscription of notifications.team.> gives every team subject that interest on every member.
func (row *drainRow) storedReadInFlight() inFlightRead {
	row.t.Helper()
	ctx, err := native.ContextID(drainSession, native.ProjectScopePerson, false, []string{catchuptest.CopyProject})
	if err != nil {
		row.t.Fatalf("the context id of %s: %v", drainSession, err)
	}
	row.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID:       drainSession,
		ContextID:       ctx,
		Kind:            listenerwire.CatchupContextRegistration,
		Change:          id.New(),
		Scope:           native.ProjectScopePerson,
		Projects:        []string{catchuptest.CopyProject},
		Topics:          []string{},
		MailboxStreamID: row.writer.MailboxIdentity(),
		TailSeq:         row.writer.MailboxTail(),
		TailAt:          time.Now(),
	})
	read := inFlightRead{streamID: row.writer.NotificationsIdentity()}
	topic := "notifications.team.drain-" + id.New()
	waiting := make(chan struct{})
	row.mu.Lock()
	row.waits[topic] = waiting
	row.mu.Unlock()
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupStoredReadRequest{
		RequestID: id.New(), Subject: topic, StreamID: read.streamID, AfterSeq: &read.afterSeq,
		WaitMs: native.StoredReadMaxWaitMs, Max: 10,
	})
	if err != nil {
		row.t.Fatalf("encode the stored read: %v", err)
	}
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRead), drainSession, ctx)
	if err != nil {
		row.t.Fatalf("the read subject: %v", err)
	}
	conn := row.rig.cluster.Connect(row.t, 1, row.rig.cluster.Session(row.t, drainSession, ctx))
	answers := make(chan storedReadAnswer, 1)
	requestCtx := testwait.Context(row.t)
	go func() {
		msg, err := conn.RequestWithContext(requestCtx, subject, body)
		if err != nil {
			answers <- storedReadAnswer{err: err, at: time.Now()}
			return
		}
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](msg.Data)
		answers <- storedReadAnswer{answer: answer, err: err, at: time.Now()}
	}()
	testwait.Receive(row.t, name+" to subscribe to "+topic+" for the stored read's wait", waiting)
	read.answer = answers
	return read
}
