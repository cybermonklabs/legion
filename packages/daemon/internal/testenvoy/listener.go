// Package testenvoy starts a real Envoy listener for a daemon test, as its own process, in place of
// the listener stand-in the daemon's other live proofs read their own publishes back from.
//
// The daemon's live-proof rig (packages/daemon/internal/daemon/RIG.md) runs it: the rig's sessions
// register with it, and what the rig's checks read of a session, a role or a stored message is
// that listener's own answer, which no stand-in's shape can stand for. Start runs the binary its
// caller names against a NATS server the caller names, as internal/intake's redelivery proof runs
// one. The rig names the listener production pins (PinnedBinary, pinned.go), built from the commit
// its image carries; this package's own tests, which hold the helper rather than any release, name
// this checkout's (`testbuild.EnvoyBinary(t, "./cmd/listener")`).
//
// It is an ordinary package rather than a _test.go file so every test package can import it; Go
// cannot share test-only code across packages. A package that builds the checkout's listener
// runs `testbuild.Main` and, where it takes the shared NATS server, `testnats.Main` from its own
// TestMain, since the binary it builds is removed by the first and the server emptied by the
// second.
package testenvoy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

// readyTimeout bounds the wait for a started listener to report healthy: NATS connected, its
// stream reconciled and its durable bound. A listener that is not healthy by then has not been
// made ready by anything the test can wait longer for.
const readyTimeout = 60 * time.Second

// stopTimeout is how long a stopping listener has to answer SIGINT before it is killed.
const stopTimeout = 10 * time.Second

// runMarkEnv marks a process as one of a live proof's run, naming the run's scratch directory
// (scripts/e2e/lib/process-tree.sh's run_marks). The listener's environment is built here from
// nothing, so it carries the mark only when Start passes on the test process's own: with it, the
// run's teardown names the listener among the run's processes (marked_processes) and ends it.
const runMarkEnv = "LEGION_E2E_RUN"

// Options are what a test asks of the listener it starts. Every zero value leaves the helper's or
// the listener's own default.
type Options struct {
	// MachineID is ENVOY_MACHINE_ID, the machine this listener says it serves; "testenvoy" by
	// default.
	MachineID string
	// NATSSeedFile is NATS_NKEY_SEED_FILE: the file holding the nkey seed of the NATS user the
	// listener connects as, which a server with production's grants requires (the listener's own
	// user, holding core.ListenerHostPermissions). Empty connects with no credential.
	NATSSeedFile string
	// SessionAge is ENVOY_SESSION_MAX_AGE: how long the session bucket keeps a registration
	// record at all. Zero leaves the bucket's own maximum age.
	SessionAge time.Duration
	// Env holds the listener settings needed by a proof.
	Env []string
}

// Listener is a running Envoy listener of one test: one process, started by Start and stopped by
// Stop or at the test's end.
type Listener struct {
	baseURL string
	output  *testlog.Buffer
	binary  string
	env     []string
	address string
	ctx     context.Context
	cancel  context.CancelFunc

	mu          sync.Mutex
	cmd         *exec.Cmd
	exited      chan struct{}
	stopped     bool
	restarts    []Restart
	restartOnce sync.Once
	watching    chan struct{}

	tokenFileOnce sync.Once
	tokenFile     string
}

type Restart struct {
	Exited, Started, Healthy time.Time
	State                    string
	Err                      error
}

// bearer is the token every call to a listener of this package carries (ENVOY_API_TOKEN), so no
// test reaches a listener that admits anyone.
const bearer = "testenvoy-listener-token"

// BaseURL is where the listener serves, with no trailing slash: what a daemon's `envoy_url` is
// set to.
func (l *Listener) BaseURL() string { return l.baseURL }

// Token is the bearer every call to it carries (`envoy_token_file`'s content).
func (l *Listener) Token() string { return bearer }

// TokenFile is a file holding the bearer, written once and named again for every later caller:
// the daemon reads the listener's token from a file (`envoy_token_file`), so a live proof names
// this path in its configuration rather than carrying the token through it.
func (l *Listener) TokenFile(t testing.TB) string {
	t.Helper()
	l.tokenFileOnce.Do(func() {
		path := filepath.Join(t.TempDir(), "envoy-token")
		if err := os.WriteFile(path, []byte(bearer), 0o600); err != nil {
			t.Fatalf("write the listener's token file: %v", err)
		}
		l.tokenFile = path
	})
	return l.tokenFile
}

// Output is everything the listener has written to its stdout and stderr so far, for a check that
// reads its own lines — a registration it accepted, a role it refused — and for the failure
// message of one that does not get what it waited for.
func (l *Listener) Output() string { return l.output.String() }

// Start runs the listener binary against the NATS at natsURL and returns once it reports healthy.
// It is stopped when t ends.
//
// ReservePort keeps this address unavailable to unrelated allocations between exits and
// restarts. Each process also receives its listening descriptor, so exec leaves no bind gap.
func Start(t testing.TB, binary, natsURL string, options Options) *Listener {
	t.Helper()

	host, port := testport.LoopbackIP().String(), strconv.Itoa(ReservePort(t))
	address := net.JoinHostPort(host, port)
	held, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatalf("hold the listener's reserved address %s: %v", address, err)
	}

	machine := options.MachineID
	if machine == "" {
		machine = "testenvoy"
	}
	environment := []string{
		"PORT=" + port,
		"ENVOY_LISTEN_HOST=" + host,
		"ENVOY_LISTEN_FD=3",
		"ENVOY_MACHINE_ID=" + machine,
		"NATS_URLS=" + natsURL,
		"ENVOY_API_TOKEN=" + bearer,
	}
	if options.NATSSeedFile != "" {
		environment = append(environment, "NATS_NKEY_SEED_FILE="+options.NATSSeedFile)
	}
	if options.SessionAge > 0 {
		environment = append(environment, "ENVOY_SESSION_MAX_AGE="+options.SessionAge.String())
	}
	environment = append(environment, options.Env...)
	if run := os.Getenv(runMarkEnv); run != "" {
		environment = append(environment, runMarkEnv+"="+run)
	}

	ctx, cancel := context.WithCancel(context.Background())
	listener := &Listener{
		baseURL: "http://" + address,
		output:  &testlog.Buffer{},
		binary:  binary, env: environment, address: address, ctx: ctx, cancel: cancel,
	}
	if err := listener.spawn(held.(*net.TCPListener)); err != nil {
		cancel()
		t.Fatalf("start the listener: %v", err)
	}
	t.Cleanup(func() { listener.Stop(t) })

	if err := listener.waitHealthy(); err != nil {
		t.Fatalf("%v\nlistener output:\n%s", err, listener.output.String())
	}
	return listener
}

// File duplicates the socket; closing both parent descriptors leaves the listener's copy alone.
func (l *Listener) spawn(held *net.TCPListener) error {
	socket, err := held.File()
	_ = held.Close()
	if err != nil {
		return fmt.Errorf("take the held socket's descriptor: %w", err)
	}
	defer socket.Close()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return errors.New("the test stopped the listener")
	}
	cmd := exec.Command(l.binary)
	cmd.Env = l.env
	cmd.ExtraFiles = []*os.File{socket}
	cmd.Stdout, cmd.Stderr = l.output, l.output
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	l.cmd, l.exited = cmd, exited
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	return nil
}

func (l *Listener) current() (*exec.Cmd, chan struct{}) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cmd, l.exited
}

// Production's listener exits after 20 disconnected self-health probes. Its Deployment
// replaces it; a proof that stops NATS needs the same replacement without changing the binary.
func (l *Listener) RestartOnExit(delay time.Duration) {
	l.restartOnce.Do(func() {
		l.mu.Lock()
		if l.stopped {
			l.mu.Unlock()
			return
		}
		done := make(chan struct{})
		l.watching = done
		l.mu.Unlock()
		go func() {
			defer close(done)
			for {
				cmd, exited := l.current()
				select {
				case <-exited:
				case <-l.ctx.Done():
					return
				}
				l.mu.Lock()
				if l.stopped {
					l.mu.Unlock()
					return
				}
				l.restarts = append(l.restarts, Restart{Exited: time.Now(), State: cmd.ProcessState.String()})
				index := len(l.restarts) - 1
				l.mu.Unlock()
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-l.ctx.Done():
					timer.Stop()
					return
				}
				err := l.respawn()
				started := err == nil
				if started {
					l.mu.Lock()
					l.restarts[index].Started = time.Now()
					l.mu.Unlock()
					err = l.waitHealthy()
				}
				l.mu.Lock()
				l.restarts[index].Err = err
				if err == nil {
					l.restarts[index].Healthy = time.Now()
				}
				l.mu.Unlock()
				if !started {
					return
				}
			}
		}()
	})
}

func (l *Listener) respawn() error {
	held, err := net.Listen("tcp", l.address)
	if err != nil {
		return fmt.Errorf("listen again on the reserved %s: %w", l.address, err)
	}
	return l.spawn(held.(*net.TCPListener))
}

func (l *Listener) Restarts() []Restart {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.restarts)
}

// Stop ends the listener before t does, for a check that drives what a daemon does while Envoy is
// not there at all, and is t's own cleanup. Stopping one that has already stopped changes nothing.
func (l *Listener) Stop(t testing.TB) {
	t.Helper()
	l.mu.Lock()
	l.stopped = true
	l.cancel()
	cmd, exited, watching := l.cmd, l.exited, l.watching
	l.mu.Unlock()
	select {
	case <-exited:
	default:
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(stopTimeout):
			_ = cmd.Process.Kill()
			<-exited
			t.Errorf("the listener did not stop within %s of SIGINT:\n%s", stopTimeout, l.output.String())
		}
	}
	if watching != nil {
		<-watching
	}
}

// waitHealthy returns once /healthz says healthy, and fails naming what it last read. A listener
// that exits while it is waited for is named as that, since nothing will make it healthy.
func (l *Listener) waitHealthy() error {
	ctx, cancel := context.WithTimeout(l.ctx, readyTimeout)
	defer cancel()
	client := &http.Client{Timeout: 5 * time.Second}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, l.baseURL+"/healthz", nil)
	if err != nil {
		return err
	}
	_, exited := l.current()
	var last string
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-exited:
			return errors.New("the listener exited before it was healthy")
		default:
		}
		response, err := client.Do(request)
		if err == nil {
			var health struct {
				Status string `json:"status"`
			}
			err = json.NewDecoder(response.Body).Decode(&health)
			_ = response.Body.Close()
			if err == nil && response.StatusCode == http.StatusOK && health.Status == "healthy" {
				return nil
			}
			last = health.Status
		}
		if err != nil {
			last = err.Error()
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the listener did not become healthy: %w; last read %q", ctx.Err(), last)
		case <-exited:
			return errors.New("the listener exited before it was healthy")
		case <-ticker.C:
		}
	}
}
