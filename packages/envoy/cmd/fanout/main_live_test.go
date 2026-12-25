//go:build natslive

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/service"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// The drain limits and bounds of the signal rows (TestTheFirstSignalDrainsWithinTheLimitAndASecondEndsAtOnce).
const (
	// drainedLimit is the drain limit of the row whose drain nothing holds: room for it to end on a
	// loaded machine.
	drainedLimit = 10 * time.Second
	// secondLimit is the drain limit of the second-signal row: longer than the drain the test holds
	// there, so only the second signal ends the process before that drain does.
	secondLimit = 30 * time.Second
	// atOnce bounds the end of a process after its second signal, which ends it by that signal while
	// the drain the test holds still has seconds to run.
	atOnce = 2 * time.Second
)

// healthClient is the tests' client of a program's HTTP port, on a transport of its own that keeps
// no connection between requests, so no drain of a program waits on a connection it left.
var healthClient = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// hub is fanouttest's three-server cluster with the account layout of a rig of partitions
// partitions and no placement (nativeaccounts.AccountOf), as the operator reaches it, holding
// fan-out's stores, each partition's durable and envoy_context_records with its source, beside a
// stand-in of Cipher and a file of each credential the program reads.
type hub struct {
	*fanouttest.Hub
	partitions uint32
	ops        fanouttest.Operators
	cipherURL  string
	seedFile   string
	tokenFile  string
}

// startHub starts a hub of partitions partitions.
func startHub(t *testing.T, partitions uint32) *hub {
	t.Helper()
	var durables []string
	for p := range partitions {
		durables = append(durables, scan.Durable(p))
	}
	return prepareHub(t, partitions, fanouttest.Cluster(t, fanouttest.RigConfig{Durables: durables, Partitions: partitions}))
}

func prepareHub(t *testing.T, partitions uint32, cluster *fanouttest.Hub) *hub {
	t.Helper()
	h := &hub{Hub: cluster, partitions: partitions}
	h.ops = h.ConnectOperators(t)
	fanouttest.Stores(t, h.ops, fanouttest.Options{Partitions: partitions})
	for p := range partitions {
		if _, err := h.ops.JetStream(bus.Stream).CreateConsumer(testnats.Context(t), bus.Stream, scan.ConsumerConfig(p)); err != nil {
			t.Fatalf("create partition %d's durable: %v", p, err)
		}
	}
	fanouttest.ContextHeads(t, h.ops)
	cipher := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/project-repositories" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(wire.ProjectRepositoriesResponse{Project: r.URL.Query().Get("project"), Repositories: []string{}})
	}))
	t.Cleanup(cipher.Close)
	h.cipherURL = cipher.URL
	h.seedFile = writeFile(t, "seed", h.Fanout.Seed)
	h.tokenFile = writeFile(t, "token", "a.projected.token")
	return h
}

// environ is the program's environment on h, as holder, reaching NATS at urls: every required
// setting valid and every other at its default. Its HTTP port is the start's (startProgram).
func (h *hub) environ(holder, urls string) map[string]string {
	return map[string]string{
		service.NATSURLsSetting:          urls,
		service.CredentialsFileSetting:   h.seedFile,
		service.HolderSetting:            holder,
		service.PartitionsSetting:        strconv.FormatUint(uint64(h.partitions), 10),
		service.BatchSetting:             "16",
		service.ContextCapSetting:        "8",
		service.ProjectsSetting:          "INFRA",
		service.CipherURLSetting:         h.cipherURL,
		service.CipherTokenFileSetting:   h.tokenFile,
		service.DispatchURLSetting:       h.cipherURL,
		service.DispatchTokenFileSetting: h.tokenFile,
	}
}

// awaitActive waits until holder owns every partition of h, each owner key read at envoy_fanout's
// leader in the phase active.
func (h *hub) awaitActive(t *testing.T, holder string) {
	t.Helper()
	testwait.Until(t, holder+" to own every partition, active", func() (map[uint32]listenerwire.FanoutOwner, bool) {
		owners := map[uint32]listenerwire.FanoutOwner{}
		active := true
		for p := range h.partitions {
			msg, err := h.ops.Leader(fanouttest.StateStream).LastBySubject(testnats.Context(t), fanouttest.StateStream, fanouttest.StateSubject(store.OwnerKey(p)))
			if err != nil {
				return owners, false
			}
			owner, err := listenerwire.DecodeFanout[listenerwire.FanoutOwner](msg.Data)
			if err != nil {
				return owners, false
			}
			owners[p] = owner
			active = active && owner.Holder == holder && owner.Phase == listenerwire.FanoutPhaseActive
		}
		return owners, active
	})
}

// awaitPulling waits until each partition's durable holds a waiting pull, which only the
// partition's running owner sends: the arm runs a partition, and drains it, only once its owner has
// started, which its active owner key alone does not show.
func (h *hub) awaitPulling(t *testing.T) {
	t.Helper()
	js := h.ops.JetStream(bus.Stream)
	testwait.Until(t, "each partition's owner to pull its durable", func() (map[uint32]int, bool) {
		waiting := map[uint32]int{}
		pulling := true
		for p := range h.partitions {
			durable, err := js.Consumer(testnats.Context(t), bus.Stream, scan.Durable(p))
			if err != nil {
				return waiting, false
			}
			info, err := durable.Info(testnats.Context(t))
			if err != nil {
				return waiting, false
			}
			waiting[p] = info.NumWaiting
			pulling = pulling && info.NumWaiting > 0
		}
		return waiting, pulling
	})
}

// Each malformed setting of the table stops the start of the built program before it listens or
// dials, exiting 2 with an error line that names the setting: malformed durations, the HTTP port
// and a NATS server's port at 0, 65536 and 99999, each required setting missing, a Batch of 0, a
// partition count of 0 and one above listenerwire.FanoutMaxPartitions, a malformed agent-input
// cut, ENVOY_FANOUT_MARKS maybe and on, since this release carries no mark work,
// ENVOY_FANOUT_SOURCE_CHECK maybe, one project more than one session's wake key holds, and
// listenerwire.CatchupAuthorityProjectsMax+1 projects, one more than the authority writer takes. Every
// other setting of each row is valid for a hub, and the HTTP port is one the test holds bound, so a
// start that took a malformed value would go on to its HTTP listen, which fails, exiting 1 and
// naming the HTTP port. ENVOY_FANOUT_MARKS unset and off, ENVOY_FANOUT_SOURCE_CHECK unset, off and
// on, and as many projects as a wake key holds each boot, and stop with exit 0 at a SIGTERM; and a
// partition count of listenerwire.FanoutMaxPartitions passes the settings check with no refusal
// logged, and the process goes on to connect: it reads the hub's stores up to partition 1's
// durable, which the hub of one partition does not hold.
func TestStartupRefusesEachMalformedSettingByName(t *testing.T) {
	binary := cmdtest.Build(t, name)
	h := startHub(t, 1)
	type row struct {
		name    string
		setting string
		change  func(environ map[string]string)
	}
	set := func(setting, value string) row {
		return row{setting + "=" + value, setting, func(environ map[string]string) { environ[setting] = value }}
	}
	var rows []row
	for _, value := range []string{"30", "never"} {
		rows = append(rows, set(service.DrainLimitSetting, value))
	}
	for _, port := range []string{"0", "65536", "99999"} {
		rows = append(rows, set(service.HTTPPortSetting, port),
			row{service.NATSURLsSetting + " port " + port, service.NATSURLsSetting, func(environ map[string]string) {
				environ[service.NATSURLsSetting] = "nats://127.0.0.1:" + port
			}})
	}
	for _, setting := range service.Settings() {
		if setting.Required != "" {
			rows = append(rows, row{setting.Name + " unset", setting.Name, func(environ map[string]string) { delete(environ, setting.Name) }})
		}
	}
	rows = append(rows,
		set(service.BatchSetting, "0"),
		set(service.PartitionsSetting, "0"),
		set(service.PartitionsSetting, strconv.Itoa(listenerwire.FanoutMaxPartitions+1)),
		set(service.AgentInputAfterSetting, "no-position"),
		set(service.MarksSetting, "maybe"),
		set(service.MarksSetting, "on"),
		set(service.SourceCheckSetting, "maybe"),
		set(service.ProjectsSetting, projects(listenerwire.FanoutWakeProjectsMax+1)),
		set(service.ProjectsSetting, projects(listenerwire.CatchupAuthorityProjectsMax+1)),
	)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			environ := h.environ("replica-refused", h.URL())
			_, port, err := net.SplitHostPort(testport.Refused(t))
			if err != nil {
				t.Fatalf("read the held HTTP port: %v", err)
			}
			environ[service.HTTPPortSetting] = port
			row.change(environ)
			code, logged := runProgram(t, binary, environ)
			if code != 2 {
				t.Errorf("%s exited %d, logging:\n%s\nwant 2, its settings refused before it listens or dials", name, code, logged)
			}
			if !errorNames(t, logged, row.setting) {
				t.Errorf("%s logged no error line naming %s:\n%s", name, row.setting, logged)
			}
		})
	}

	for _, boot := range []struct {
		name   string
		change func(environ map[string]string)
	}{
		{service.MarksSetting + " unset", func(environ map[string]string) { delete(environ, service.MarksSetting) }},
		{service.MarksSetting + "=off", func(environ map[string]string) { environ[service.MarksSetting] = "off" }},
		{service.SourceCheckSetting + " unset", func(environ map[string]string) { delete(environ, service.SourceCheckSetting) }},
		{service.SourceCheckSetting + "=off", func(environ map[string]string) { environ[service.SourceCheckSetting] = "off" }},
		{service.SourceCheckSetting + "=on", func(environ map[string]string) { environ[service.SourceCheckSetting] = "on" }},
		{"as many projects as a wake key holds", func(environ map[string]string) {
			environ[service.ProjectsSetting] = projects(listenerwire.FanoutWakeProjectsMax)
		}},
	} {
		t.Run(boot.name+" boots", func(t *testing.T) {
			environ := h.environ("replica-boots", h.URL())
			boot.change(environ)
			p := startProgram(t, binary, environ)
			p.signal(t, syscall.SIGTERM)
			if _, status := p.exited(t, "its SIGTERM"); !status.Exited() || status.ExitStatus() != 0 {
				t.Errorf("%s with %s ended %v after its SIGTERM, logging:\n%s\nwant exit 0", name, boot.name, status, p.Output.String())
			}
		})
	}

	t.Run(fmt.Sprintf("%s=%d passes the settings check", service.PartitionsSetting, listenerwire.FanoutMaxPartitions), func(t *testing.T) {
		environ := h.environ("replica-most-partitions", h.URL())
		environ[service.PartitionsSetting] = strconv.Itoa(listenerwire.FanoutMaxPartitions)
		p := startProgram(t, binary, environ)
		_, running := p.waitHealth(t, name+" to read the hub's stores up to partition 1's durable", func(health listenerwire.Health) bool {
			return strings.Contains(health.Error, scan.Durable(1))
		})
		if !running {
			t.Fatalf("%s with %d partitions ended, logging:\n%s\nwant it to go on and connect", name, listenerwire.FanoutMaxPartitions, p.Output.String())
		}
		if errorNames(t, p.Output.String(), service.PartitionsSetting) {
			t.Errorf("%s with %d partitions logged a refusal naming %s:\n%s", name, listenerwire.FanoutMaxPartitions, service.PartitionsSetting, p.Output.String())
		}
	})
}

// The built program with valid settings boots. While its connection to NATS cannot be made it is
// starting, waiting for its first store: /healthz answers 200 and /readyz 503. Once the connection
// is made and it has read every store it is healthy, and both answer 200. Every answer's body
// decodes as listenerwire.Health, the one health body of Envoy's services, and as no other type. A
// SIGTERM then stops it with exit 0.
func TestValidSettingsBootAndBothHealthBodiesDecode(t *testing.T) {
	binary := cmdtest.Build(t, name)
	h := startHub(t, 1)
	proxy := testnats.StartProxy(t, h.URLs()[0])
	proxy.Cut()
	p := startProgram(t, binary, h.environ("replica-boot", proxy.URL()))

	starting, running := p.waitHealth(t, name+" to report it starts, or that it refused to", func(health listenerwire.Health) bool {
		return health.Status == listenerwire.HealthStarting && strings.Contains(health.Error, bus.Stream) || health.Status == listenerwire.HealthUnhealthy
	})
	if !running || starting.Status != listenerwire.HealthStarting {
		t.Fatalf("%s ended or reports %+v while its connection is cut, logging:\n%s\nwant it starting", name, starting, p.Output.String())
	}
	p.requireHealth(t, listenerwire.HealthStarting, http.StatusOK, http.StatusServiceUnavailable)

	proxy.Restore()
	healthy, running := p.waitHealth(t, name+" to report it is healthy once it connects, or that it refused to start", func(health listenerwire.Health) bool {
		return health.Status == listenerwire.HealthHealthy || health.Status == listenerwire.HealthUnhealthy
	})
	if !running || healthy.Status != listenerwire.HealthHealthy {
		t.Fatalf("%s ended or reports %+v once it connects, logging:\n%s\nwant it healthy", name, healthy, p.Output.String())
	}
	p.requireHealth(t, listenerwire.HealthHealthy, http.StatusOK, http.StatusOK)

	p.signal(t, syscall.SIGTERM)
	if _, status := p.exited(t, "its SIGTERM"); !status.Exited() || status.ExitStatus() != 0 {
		t.Errorf("%s ended %v after its SIGTERM, logging:\n%s\nwant exit 0", name, status, p.Output.String())
	}
}

// For SIGTERM and for SIGINT, with every partition active under the program:
//   - The first signal drains within ENVOY_FANOUT_DRAIN_LIMIT: the program exits 0 within it, and
//     each partition's liveness key is taken out, so another replica takes it at once.
//   - A second ends the process at once: with partition 0's first pass copy held back at the
//     program's proxy, its drain waits for that pass under a limit past it, and the second signal,
//     sent once the program reports its drain, ends the process by that signal within atOnce.
func TestTheFirstSignalDrainsWithinTheLimitAndASecondEndsAtOnce(t *testing.T) {
	binary := cmdtest.Build(t, name)
	for _, signal := range []struct {
		name string
		sig  syscall.Signal
	}{{"SIGTERM", syscall.SIGTERM}, {"SIGINT", syscall.SIGINT}} {
		t.Run(signal.name, func(t *testing.T) {
			h := startHub(t, 2)
			t.Run("the first drains within the limit", func(t *testing.T) {
				holder := "replica-drained-" + strings.ToLower(signal.name)
				environ := h.environ(holder, h.URL())
				environ[service.DrainLimitSetting] = drainedLimit.String()
				p := startProgram(t, binary, environ)
				h.awaitActive(t, holder)
				h.awaitPulling(t)

				signalled := p.signal(t, signal.sig)
				exitedAt, status := p.exited(t, "its "+signal.name)
				if !status.Exited() || status.ExitStatus() != 0 || exitedAt.Sub(signalled) >= drainedLimit {
					t.Errorf("%s ended %v %s after its %s, logging:\n%s\nwant exit 0 within the drain limit %s",
						name, status, exitedAt.Sub(signalled), signal.name, p.Output.String(), drainedLimit)
				}
				for partition := range h.partitions {
					key := store.LivenessKey(partition)
					marker := fanouttest.LastOn(t, h.ops.Leader(fanouttest.LivenessStream), fanouttest.LivenessStream, fanouttest.LivenessSubject(key))
					if got := natsgo.Header(marker.Header).Get("KV-Operation"); got != "DEL" {
						t.Errorf("partition %d's liveness key holds operation %q after the drain, want DEL", partition, got)
					}
				}
			})

			t.Run("a second ends the process at once", func(t *testing.T) {
				holder := "replica-second-" + strings.ToLower(signal.name)
				proxy := testnats.StartProxy(t, h.URLs()[0])
				held := proxy.Withhold(store.ControlPassSubject, `"projects"`)
				environ := h.environ(holder, proxy.URL())
				environ[service.DrainLimitSetting] = secondLimit.String()
				p := startProgram(t, binary, environ)
				h.awaitActive(t, holder)
				testwait.Receive(t, "partition 0's first pass copy to be held back", held.Held())

				p.signal(t, signal.sig)
				p.waitHealth(t, name+" to report its drain", func(health listenerwire.Health) bool {
					return health.Status == listenerwire.HealthDegraded
				})
				second := p.signal(t, signal.sig)
				exitedAt, status := p.exited(t, "its second "+signal.name)
				if !status.Signaled() || status.Signal() != signal.sig || exitedAt.Sub(second) >= atOnce {
					t.Errorf("%s ended %v %s after its second %s, logging:\n%s\nwant it ended by that signal within %s",
						name, status, exitedAt.Sub(second), signal.name, p.Output.String(), atOnce)
				}
				held.Release()
			})
		})
	}
}

// runProgram runs binary with environ and nothing else as its environment until it exits, and
// returns its exit code and what it logged.
func runProgram(t *testing.T, binary string, environ map[string]string) (int, string) {
	t.Helper()
	cmd := exec.Command(binary)
	cmd.Env = environList(environ)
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

// program is a process of the built program that a test started (startProgram), the port it serves
// /healthz and /readyz on, and the context of each request to that port: one per process, since a
// context of the test's deadline lives until the test ends, and a wait asks again and again.
type program struct {
	*cmdtest.Process
	port     int
	requests context.Context
}

// startProgram starts binary with environ and nothing else as its environment, and an HTTP port of
// its own, and returns once it has started. The port is one the kernel gave a probe and the probe
// let go, so another program can take it before this one binds it: a start whose HTTP listen is
// refused for that is made again on a fresh port (testport.RetryAddressInUse).
func startProgram(t *testing.T, binary string, environ map[string]string) *program {
	t.Helper()
	var started *program
	err := testport.RetryAddressInUse(func() error {
		port := freePort(t)
		cmd := exec.Command(binary)
		cmd.Env = append(environList(environ), service.HTTPPortSetting+"="+strconv.Itoa(port))
		p := cmdtest.Start(t, name, cmd)
		listening := testwait.Until(t, name+" to start or end", func() (bool, bool) {
			if strings.Contains(p.Output.String(), `"msg":"fan-out started"`) {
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
			return fmt.Errorf("%s ended before it started on its HTTP port %d, logging:\n%s", name, port, p.Output.String())
		}
		started = &program{Process: p, port: port, requests: testwait.Context(t)}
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
		t.Fatalf("probe for a free HTTP port: %v", err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	if err := probe.Close(); err != nil {
		t.Fatalf("let the probed HTTP port %d go: %v", port, err)
	}
	return port
}

// health is the program's answer to GET path on its HTTP port: the status code, and the body,
// which must decode as listenerwire.Health and as no other type (decodeHealth).
func (p *program) health(t *testing.T, path string) (int, listenerwire.Health) {
	t.Helper()
	code, health, err := p.healthNow(t, path)
	if err != nil {
		t.Fatalf("%v; %s logged:\n%s", err, name, p.Output.String())
	}
	return code, health
}

// healthNow is health, or the error of a request that got no answer, as from a program that has
// ended.
func (p *program) healthNow(t *testing.T, path string) (int, listenerwire.Health, error) {
	t.Helper()
	url := "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(p.port)) + path
	request, err := http.NewRequestWithContext(p.requests, http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("make the request GET %s: %v", url, err)
	}
	response, err := healthClient.Do(request)
	if err != nil {
		return 0, listenerwire.Health{}, fmt.Errorf("GET %s: %w", url, err)
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, listenerwire.Health{}, fmt.Errorf("read the answer of GET %s: %w", url, err)
	}
	return response.StatusCode, decodeHealth(t, path, body), nil
}

// waitHealth waits until the program's /healthz body is one settled reports true of, which it
// returns, or until the program ends, and reports whether the program still runs.
func (p *program) waitHealth(t *testing.T, what string, settled func(listenerwire.Health) bool) (listenerwire.Health, bool) {
	t.Helper()
	type reading struct {
		health  listenerwire.Health
		running bool
	}
	read := testwait.Until(t, what, func() (reading, bool) {
		select {
		case <-p.Exited:
			return reading{}, true
		default:
		}
		if _, health, err := p.healthNow(t, "/healthz"); err == nil {
			return reading{health, true}, settled(health)
		}
		return reading{}, false
	})
	return read.health, read.running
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
	case listenerwire.HealthStarting, listenerwire.HealthHealthy, listenerwire.HealthDegraded, listenerwire.HealthUnhealthy:
	default:
		t.Fatalf("%s answered %q, whose status is none fan-out reports", path, body)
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
