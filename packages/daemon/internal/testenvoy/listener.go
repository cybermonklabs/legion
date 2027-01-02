package testenvoy

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const readyTimeout = 60 * time.Second

const stopTimeout = 10 * time.Second

const runMarkEnv = "LEGION_E2E_RUN"

type Options struct {
	MachineID    string
	NATSSeedFile string
	SessionAge   time.Duration
	Env          []string
}

type Listener struct {
	baseURL string
	output  *testlog.Buffer
	cmd     *exec.Cmd
	exited  chan struct{}

	tokenFileOnce sync.Once
	tokenFile     string
}

const bearer = "testenvoy-listener-token"

func (l *Listener) BaseURL() string { return l.baseURL }

func (l *Listener) Token() string { return bearer }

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

func (l *Listener) Output() string { return l.output.String() }

func Start(t testing.TB, binary, natsURL string, options Options) *Listener {
	t.Helper()

	held, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("hold a loopback port for the listener: %v", err)
	}
	address := held.Addr().(*net.TCPAddr)
	host, port := address.IP.String(), strconv.Itoa(address.Port)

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

	listener := &Listener{
		baseURL: "http://" + net.JoinHostPort(host, port),
		output:  &testlog.Buffer{},
	}
	if err := listener.spawn(binary, environment, held.(*net.TCPListener)); err != nil {
		t.Fatalf("start the listener: %v", err)
	}
	t.Cleanup(func() { listener.Stop(t) })

	if err := listener.waitHealthy(); err != nil {
		t.Fatalf("%v\nlistener output:\n%s", err, listener.output.String())
	}
	return listener
}

func (l *Listener) spawn(binary string, environment []string, held *net.TCPListener) error {
	socket, err := held.File()
	_ = held.Close()
	if err != nil {
		return fmt.Errorf("take the held socket's descriptor: %w", err)
	}
	cmd := exec.Command(binary)
	cmd.Env = environment
	cmd.ExtraFiles = []*os.File{socket}
	cmd.Stdout, cmd.Stderr = l.output, l.output
	err = cmd.Start()
	_ = socket.Close()
	if err != nil {
		return err
	}
	l.cmd, l.exited = cmd, make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(l.exited)
	}()
	return nil
}

func (l *Listener) Stop(t testing.TB) {
	t.Helper()
	select {
	case <-l.exited:
		return
	default:
	}
	_ = l.cmd.Process.Signal(os.Interrupt)
	select {
	case <-l.exited:
	case <-time.After(stopTimeout):
		_ = l.cmd.Process.Kill()
		<-l.exited
		t.Errorf("the listener did not stop within %s of SIGINT:\n%s", stopTimeout, l.output.String())
	}
}

func (l *Listener) waitHealthy() error {
	client := &http.Client{Timeout: 5 * time.Second}
	var last string
	exited := false
	healthy := testwait.Holds(readyTimeout, 100*time.Millisecond, func() bool {
		select {
		case <-l.exited:
			exited = true
			return true
		default:
		}
		response, err := client.Get(l.baseURL + "/healthz")
		if err != nil {
			last = err.Error()
			return false
		}
		defer response.Body.Close()
		var health struct {
			Status string `json:"status"`
		}
		if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
			last = err.Error()
			return false
		}
		last = health.Status
		return health.Status == "healthy"
	})
	switch {
	case exited:
		return fmt.Errorf("the listener exited before it was healthy")
	case !healthy:
		return fmt.Errorf("the listener was not healthy within %s; last read %q", readyTimeout, last)
	}
	return nil
}
