//go:build e2e

package daemon

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const engineTapBinEnv = "LEGION_E2E_ENGINE_TAP"

var engineContractCases = map[string]func(*testing.T){}

func registerEngineContractCase(name string, run func(*testing.T)) {
	if _, exists := engineContractCases[name]; exists {
		panic("duplicate Dispatch engine contract case: " + name)
	}
	engineContractCases[name] = run
}

func TestEngineContract(t *testing.T) {
	// Not parallel: fixtureenv.Live replaces the test process's environment.
	if os.Getenv(rigGrantsEnv) == "" || os.Getenv(testenvoy.PinnedListenerEnv) == "" {
		t.Skip("run scripts/e2e/engine-cases.sh --tier dispatch CASE to build the pinned Envoy listener and grants")
	}
	fixtureenv.Live(t)
	for _, name := range slices.Sorted(maps.Keys(engineContractCases)) {
		t.Run(name, engineContractCases[name])
	}
}

type engineContractRig struct {
	t               *testing.T
	root, evidence  string
	grants          rigGrants
	nats            *rigNATS
	listener        *testenvoy.Listener
	dispatch        *scratchDispatch
	dispatchBaseEnv []string
}

func startEngineContract(t *testing.T) *engineContractRig {
	t.Helper()
	log := os.Getenv(liveDaemonLogEnv)
	if log == "" {
		t.Fatalf("%s is unset; run scripts/e2e/engine-cases.sh --tier dispatch CASE", liveDaemonLogEnv)
	}
	evidence := filepath.Dir(log)
	grants := readRigGrants(t, os.Getenv(rigGrantsEnv))
	if len(grants.EngineMonitor.Subscribe.Allow) == 0 || len(grants.EngineMonitor.Publish.Deny) == 0 {
		t.Fatal("the grants file has no read-only engine monitor; render it with this checkout's live-rig-grants.go")
	}
	nats := startRigNATSWithDaemonGrant(t, os.Getenv(rigNATSBinEnv), grants, evidence, natsgrant.EngineDaemon("LEGION"))
	nats.provisionCopiedBuckets()
	listener := testenvoy.Start(t, testenvoy.PinnedBinary(t), nats.url, testenvoy.Options{
		MachineID: grants.Machine, NATSSeedFile: nats.listenerSeedFile, SessionAge: rigSessionAge,
	})
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		root = proofCheckoutRoot(t)
	}
	return &engineContractRig{t: t, root: root, evidence: evidence, grants: grants, nats: nats, listener: listener}
}

func (r *engineContractRig) startDispatch(settings ...string) *scratchDispatch {
	return r.startDispatchWithGitHub("", settings...)
}

func (r *engineContractRig) startDispatchWithGitHub(github string, settings ...string) *scratchDispatch {
	r.t.Helper()
	log, err := os.OpenFile(filepath.Join(r.evidence, "dispatch.log"), os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = log.Close() })
	r.dispatch = startScratchDispatchOn(r.t, scratchDispatchOptions{
		root: r.root, natsURL: r.nats.dispatchURL, log: log, github: github,
		env: append([]string{"ENVOY_URL=" + r.listener.BaseURL()}, settings...),
	})
	r.dispatchBaseEnv = slices.DeleteFunc(slices.Clone(r.dispatch.env), func(entry string) bool {
		return slices.Contains(settings, entry)
	})
	return r.dispatch
}

func (r *engineContractRig) restartDispatch(settings ...string) {
	r.t.Helper()
	if !r.dispatch.stop() {
		r.t.FailNow()
	}
	r.dispatch.env = append(slices.Clone(r.dispatchBaseEnv), settings...)
	r.dispatch.start()
}

type engineTapRow struct {
	Subject      string          `json:"subject"`
	EventID      string          `json:"event_id"`
	EventSeq     int64           `json:"event_seq"`
	Type         string          `json:"type"`
	PayloadKeys  []string        `json:"payload_keys"`
	EnvelopeKeys []string        `json:"envelope_keys,omitempty"`
	Payload      json.RawMessage `json:"payload"`
}

type engineTapProcess struct {
	t       *testing.T
	cmd     *exec.Cmd
	done    chan struct{}
	log     syncBuffer
	err     error // Read after done closes.
	reader  *bufio.Reader
	partial []byte
	rows    []engineTapRow
	checked bool
}

func (r *engineContractRig) startTap(check bool) *engineTapProcess {
	r.t.Helper()
	return r.startTapAt(check, "tap.jsonl")
}

func (r *engineContractRig) startTapAt(check bool, name string) *engineTapProcess {
	t := r.t
	t.Helper()
	binary := os.Getenv(engineTapBinEnv)
	if binary == "" {
		t.Fatalf("%s is unset; run scripts/e2e/engine-cases.sh dispatch/CASE to prepare the tap", engineTapBinEnv)
	}
	path := filepath.Join(r.evidence, name)
	args := []string{"-url", r.nats.url, "-seed-file", r.nats.engineMonitorSeedFile, "-output", path}
	if check {
		args = append(args, "-check", "-schema", filepath.Join(r.root, "packages/contracts/schemas/engine-events.schema.json"))
	}
	tap := &engineTapProcess{t: t, cmd: exec.Command(binary, args...), done: make(chan struct{})}
	tap.cmd.Stdout, tap.cmd.Stderr = &tap.log, &tap.log
	if err := tap.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		tap.err = tap.cmd.Wait()
		close(tap.done)
	}()
	t.Cleanup(tap.stop)
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "engine tap subscription", func() bool {
		tap.requireRunning()
		return strings.Contains(tap.log.String(), "ready\n")
	})
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	tap.reader = bufio.NewReader(file)
	return tap
}

func (p *engineTapProcess) requireRunning() {
	p.t.Helper()
	select {
	case <-p.done:
		p.checked = true
		p.t.Fatalf("engine tap stopped: %v\n%s", p.err, p.log.String())
	default:
	}
}

func (p *engineTapProcess) waitForExit() {
	p.t.Helper()
	select {
	case <-p.done:
		p.checked = true
	case <-time.After(10 * time.Second):
		p.t.Fatalf("engine tap did not exit: %s", p.log.String())
	}
}

func (p *engineTapProcess) stop() {
	select {
	case <-p.done:
	default:
		_ = p.cmd.Process.Signal(os.Interrupt)
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			_ = p.cmd.Process.Kill()
			<-p.done
			p.t.Errorf("engine tap did not exit after SIGINT: %s", p.log.String())
			return
		}
	}
	if !p.checked && p.err != nil {
		p.t.Errorf("engine tap exited: %v\n%s", p.err, p.log.String())
	}
}

func (p *engineTapProcess) readRows() []engineTapRow {
	p.t.Helper()
	for {
		line, err := p.reader.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			p.partial = append(p.partial, line...)
			return p.rows
		}
		if err != nil {
			p.t.Fatalf("read tap.jsonl: %v", err)
		}
		if len(p.partial) > 0 {
			line = append(p.partial, line...)
		}
		var row engineTapRow
		if err := json.Unmarshal(line, &row); err != nil {
			p.t.Fatalf("decode tap.jsonl: %v", err)
		}
		p.partial = p.partial[:0]
		p.rows = append(p.rows, row)
	}
}

func (p *engineTapProcess) count(subject, id string) int {
	p.t.Helper()
	count := 0
	for _, row := range p.readRows() {
		if row.Subject == subject && (id == "" || row.EventID == id) {
			count++
		}
	}
	return count
}

func (p *engineTapProcess) await(subject, id string) engineTapRow {
	p.t.Helper()
	var match engineTapRow
	testwait.WithinPolling(p.t, 20*time.Second, testwait.Poll, fmt.Sprintf("tap.jsonl to record %s on %s", id, subject), func() bool {
		p.requireRunning()
		for _, row := range p.readRows() {
			if row.Subject == subject && (id == "" || row.EventID == id) {
				match = row
				return true
			}
		}
		return false
	})
	return match
}
