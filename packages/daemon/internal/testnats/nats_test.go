package testnats

import (
	"errors"
	"fmt"
	"net"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// A start Docker refuses because something took a probed port before the publish is tried again
// on a fresh address and ports (start), and the server the retry runs is the one its caller
// configured: an nkey server refuses a client with no credential and admits its user there, as at
// a first start. Each attempt copies the caller's configuration into the container it created
// (Container.run), so a retry carries the same configuration as the first; a retry that reused a
// configuration an earlier attempt had used up started a server that admits anyone, as one did
// under testcontainers-go, which read a configuration file's reader to its end as it created the
// container. The row takes the first probe's client port at its address once the probe lets it go,
// as another program can, and requires the start to have been tried again: a first start Docker
// did not refuse checks no retry. Docker refuses only where this process can hold the port it
// publishes: on a daemon on this machine. On a daemon on another machine the row fails as UNKNOWN,
// naming the daemon, rather than fail on a probe count that says nothing of the configuration.
func TestAStartRetriedAfterARefusedPublishEnforcesItsUsers(t *testing.T) {
	if server, _, err := external(); err == nil && server != "" {
		t.Skipf("%s names a running NATS server, so the package starts no container", externalURLEnv)
	}
	if daemon, err := reachedDaemon(); err != nil {
		t.Fatalf("find where the Docker daemon publishes a container's ports: %v", err)
	} else if !daemon.local() {
		t.Fatalf("UNKNOWN: the Docker daemon is at %s, not this machine, so this process cannot hold the port Docker publishes there and cannot make Docker refuse a start; run the row against a daemon on this machine", daemon.dial)
	}
	probe := loopbackPorts
	t.Cleanup(func() { loopbackPorts = probe })
	probes := 0
	loopbackPorts = func(n int) (string, []int, error) {
		host, ports, err := probe(n)
		probes++
		if err != nil || probes > 1 {
			return host, ports, err
		}
		taken, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(ports[0])))
		if err != nil {
			return "", nil, fmt.Errorf("take the probed client port %s:%d: %w", host, ports[0], err)
		}
		t.Cleanup(func() { _ = taken.Close() })
		t.Logf("took %s, the first probe's client port, once the probe let it go", taken.Addr())
		return host, ports, nil
	}
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatalf("create an nkey user: %v", err)
	}
	public, err := user.PublicKey()
	if err != nil {
		t.Fatalf("read the nkey user's public key: %v", err)
	}
	_, url := StartNkeyAuthorizedUsers(t, Image, NkeyUser{Public: public})
	if probes < 2 {
		t.Fatalf("start chose ports %d time(s): Docker did not refuse the publish on the taken port, so no retry was checked", probes)
	}
	if conn, err := nats.Connect(url, nats.Timeout(time.Second), nats.NoReconnect()); err == nil {
		conn.Close()
		t.Fatalf("the server the retry started at %s admitted a client with no credential", url)
	} else if !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("the server the retry started at %s refused a client with no credential with %v, not its authorization violation", url, err)
	}
	conn, err := nats.Connect(url, nats.Nkey(public, user.Sign), nats.Timeout(time.Second), nats.NoReconnect())
	if err != nil {
		t.Fatalf("the server the retry started at %s refused its own nkey user: %v", url, err)
	}
	conn.Close()
	t.Logf("the server the retry started at %s refuses a client with no credential and admits its user", url)
}

func TestMain(m *testing.M) { os.Exit(Main(m)) }

// fatalRecorder is t with Fatalf recorded and the goroutine ended, as t.Fatalf does.
type fatalRecorder struct {
	testing.TB
	message string
}

func (f *fatalRecorder) Fatalf(format string, args ...any) {
	f.message = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// StartNkeyAuthorized's readiness wait refuses a server that admits a client with no credential:
// such a server enforces no nkey users, and every refusal a test expects of it would pass for the
// wrong reason. The shared server, which asks for no credential, stands in for one.
func TestTheNkeyReadinessWaitRefusesAServerThatAdmitsAnyone(t *testing.T) {
	url := URL(t)
	wait := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		answering(wait, url)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the readiness wait is still waiting on a server that admits anyone")
	}
	if want := "admitted a client with no credential"; !strings.Contains(wait.message, want) {
		t.Errorf("the readiness wait ended with %q, want it to say %q", wait.message, want)
	}
}
