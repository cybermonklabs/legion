package testnats

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// Each release a daemon test starts runs as itself, and its /varz agrees: a start that trusted the
// helper's image table would hand a test a server of one release under the name of another.
func TestEachReleaseRunsAsItself(t *testing.T) {
	t.Parallel()
	for _, release := range []string{SkippingRelease, VMHubRelease, Release} {
		t.Run(release, func(t *testing.T) {
			t.Parallel()
			_, address := StartContainer(t, release)
			conn, err := nats.Connect(address, nats.Name(t.Name()), nats.Timeout(5*time.Second), nats.NoReconnect())
			if err != nil {
				t.Fatalf("connect to nats-server %s at %s: %v", release, address, err)
			}
			defer conn.Close()
			if got := conn.ConnectedServerVersion(); got != release {
				t.Errorf("the server started as nats-server %s reports %s", release, got)
			}
		})
	}
}

// A release no image is declared for is refused, naming the three that are: the helper's table is
// what a test may ask for.
func TestAnUndeclaredReleaseIsRefused(t *testing.T) {
	t.Parallel()
	server, err := startContainer("2.99.0", "", t.TempDir()+"/nats-server.log")
	if err == nil {
		t.Errorf("remove the server the start did not refuse: %v", server.stop())
		t.Fatal("a start of nats-server 2.99.0 was not refused")
	}
	if want := "the releases are 2.10.29, 2.15.1 and 2.15.3"; !strings.Contains(err.Error(), want) {
		t.Fatalf("the start refused with %q, want it to say %q", err, want)
	}
}

// A server StartContainer starts with nkey users refuses a client with no credential with its
// authorization violation and admits its user, and its log, which a test reads through Logs, holds
// the line the server logs when it is ready.
func TestAnNkeyServerAdmitsItsUserAlone(t *testing.T) {
	t.Parallel()
	user, err := nkeys.CreateUser()
	if err != nil {
		t.Fatalf("create an nkey user: %v", err)
	}
	public, err := user.PublicKey()
	if err != nil {
		t.Fatalf("read the nkey user's public key: %v", err)
	}
	server, address := StartContainer(t, Release, NkeyUser{Public: public})
	if conn, err := nats.Connect(address, nats.Timeout(5*time.Second), nats.NoReconnect()); err == nil {
		conn.Close()
		t.Fatalf("the server at %s admitted a client with no credential", address)
	} else if !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("the server at %s refused a client with no credential with %v, not its authorization violation", address, err)
	}
	conn, err := nats.Connect(address, nats.Nkey(public, user.Sign), nats.Name(t.Name()), nats.Timeout(5*time.Second), nats.NoReconnect())
	if err != nil {
		t.Fatalf("the server at %s refused its own nkey user: %v", address, err)
	}
	conn.Close()
	logs, err := server.Logs()
	if err != nil {
		t.Fatal(err)
	}
	if want := "Server is ready"; !strings.Contains(logs, want) {
		t.Errorf("the server's log holds no line containing %q:\n%s", want, logs)
	}
}

// A target whose tests start a container declares the image helper; one that names no helper is
// refused, naming what to declare, rather than reaching for a Docker client of its own.
func TestATargetThatDeclaresNoImageHelperIsRefused(t *testing.T) {
	// Not parallel: it unsets a variable of the whole process (t.Setenv), and the refusal it
	// checks is the start's, which every other test here takes the declared helper from.
	t.Setenv(imageHelperEnv, "")
	_, _, err := startImageHelper()
	if err == nil || !strings.Contains(err.Error(), "natsimage") {
		t.Fatalf("a start with %s unset: %v, want a refusal naming the helper to declare", imageHelperEnv, err)
	}
	if path := os.Getenv(imageHelperEnv); path != "" {
		t.Fatalf("%s is %q after t.Setenv emptied it", imageHelperEnv, path)
	}
}
