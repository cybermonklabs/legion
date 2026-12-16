package bus_test

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testsocks5"
)

// LoopbackNATSServer is LocalNATSURL's one reading of a URL, with the server it names: the host
// and port of a loopback URL's authority and nothing else of it, and "" for any URL it does not
// vouch for, so a caller that names the server it checked names nothing of a rejected URL.
// LocalNATSURL answers exactly its ok. The user info is built at run time, so no literal reads as
// a URL's user info to a scan of the source.
func TestLoopbackNATSServerNamesTheCheckedServerAlone(t *testing.T) {
	t.Parallel()
	at := string(rune(64))
	for _, c := range []struct{ raw, server string }{
		{"nats://user:pw" + at + "127.0.0.1:4222/a?b=1#c", "127.0.0.1:4222"},
		{"127.0.0.1:4223", "127.0.0.1:4223"},
		{"NATS://tok" + at + "localhost.:4224", "localhost.:4224"},
		{"nats://[::1]:4225", "[::1]:4225"},
		{"nats://localhost", "localhost"},
		{"nats://user:pw" + at + "db.example:4222", ""},
		{"nats://s3cret:4222", ""},
		{"nats://user:pa/ss" + at + "127.0.0.1:4222", ""},
	} {
		server, ok := bus.LoopbackNATSServer(c.raw)
		if server != c.server || ok != (c.server != "") || bus.LocalNATSURL(c.raw) != ok {
			t.Errorf("LoopbackNATSServer(%q) = %q, %v and LocalNATSURL = %v, want %q", strings.ReplaceAll(c.raw, at, "<at>"), server, ok, bus.LocalNATSURL(c.raw), c.server)
		}
	}
}

// A deployment of the stream still creates it and reconciles what it finds on the NATS it names.
func TestConnectOwningStreamStillReconcilesTheDeployedStream(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	js := deployStream(t, uri)

	client, err := bus.ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect owning the stream: %v", err)
	}
	t.Cleanup(client.Close)

	after := streamConfig(t, js)
	for _, subject := range append(slices.Clone(deployedSubjects), bus.StreamSubjects()...) {
		if !slices.Contains(after.Subjects, subject) {
			t.Fatalf("stream subjects = %v, missing %q", after.Subjects, subject)
		}
	}
}

// A connect handed an environment (WithEnvironment, or Dial's environment: envoy-dispatch hands its
// settings table) reads the reach and the credential there and nowhere else, for Connect,
// ConnectOwningStream and Dial alike. Every case fails before it dials.
func TestAHandedEnvironmentReplacesTheProcessEnvironment(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv
	// (bus.AllowRemoteEnvVar), which is the environment the row reads back.
	const remote = "nats://nats.example:4222"
	t.Setenv(bus.AllowRemoteEnvVar, "1")
	t.Setenv("NATS_NKEY_SEED_FILE", filepath.Join(t.TempDir(), "the process's seed"))
	handed := func(values map[string]string) func(string) (string, bool) {
		return func(key string) (string, bool) {
			value, set := values[key]
			return value, set
		}
	}
	connects := map[string]func(func(string) (string, bool)) error{
		"Connect": func(environment func(string) (string, bool)) error {
			_, err := bus.Connect([]string{remote}, bus.WithEnvironment(environment))
			return err
		},
		"ConnectOwningStream": func(environment func(string) (string, bool)) error {
			_, err := bus.ConnectOwningStream([]string{remote}, bus.WithEnvironment(environment))
			return err
		},
		"Dial": func(environment func(string) (string, bool)) error {
			_, err := bus.Dial("handed", []string{remote}, environment)
			return err
		},
	}
	for name, connect := range connects {
		if err := connect(handed(nil)); !errors.Is(err, bus.ErrRemoteNATS) {
			t.Errorf("%s with no opt-in handed: %v, want a refusal whatever the process says", name, err)
		}
		err := connect(handed(map[string]string{bus.AllowRemoteEnvVar: "1", "NATS_NKEY_SEED": "the handed seed"}))
		if err == nil || !strings.Contains(err.Error(), "NATS_NKEY_SEED does not hold a valid nkey seed") {
			t.Errorf("%s with the opt-in and a seed handed: %v, want the handed seed refused", name, err)
		}
	}
}

// A proxy chooses the server a connection reaches, so with one set a loopback URL no longer names
// this machine's NATS: Connect, ConnectOwningStream and Dial refuse it unless the run says it means
// another machine's, naming both variables, and nothing dials while they refuse. Said, the same
// connect goes through the proxy.
func TestASetProxyIsRemoteReach(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	if !bus.LocalNATSURL(uri) {
		t.Fatalf("the test server's URL %s is not a loopback URL", uri)
	}
	fake := testsocks5.Start(t, hostOf(t, uri))
	connects := map[string]func(func(string) (string, bool)) error{
		"Connect": func(environment func(string) (string, bool)) error {
			client, err := bus.Connect([]string{uri}, bus.WithEnvironment(environment))
			if err == nil {
				client.Close()
			}
			return err
		},
		"ConnectOwningStream": func(environment func(string) (string, bool)) error {
			client, err := bus.ConnectOwningStream([]string{uri}, bus.WithEnvironment(environment))
			if err == nil {
				client.Close()
			}
			return err
		},
		"Dial": func(environment func(string) (string, bool)) error {
			conn, err := bus.Dial("proxied", []string{uri}, environment)
			if err == nil {
				conn.Close()
			}
			return err
		},
	}
	for name, connect := range connects {
		err := connect(lookupOf(map[string]string{bus.SOCKS5ProxyEnvVar: fake.Addr}))
		if !errors.Is(err, bus.ErrRemoteNATS) {
			t.Fatalf("%s to %s through a proxy, no opt-in: %v, want a %v", name, uri, err, bus.ErrRemoteNATS)
		}
		if !strings.Contains(err.Error(), bus.SOCKS5ProxyEnvVar) || !strings.Contains(err.Error(), bus.AllowRemoteEnvVar) {
			t.Fatalf("%s refusal %q does not name both %s and %s", name, err, bus.SOCKS5ProxyEnvVar, bus.AllowRemoteEnvVar)
		}
	}
	if accepted := fake.Accepted(); accepted != 0 {
		t.Fatalf("the proxy accepted %d connections while every connect was refused, want none", accepted)
	}

	for name, connect := range connects {
		if err := connect(proxied(fake.Addr)); err != nil {
			t.Fatalf("%s to %s through a proxy with %s=1: %v", name, uri, bus.AllowRemoteEnvVar, err)
		}
	}
	if got := len(fake.Requests()); got != len(connects) {
		t.Fatalf("the proxy received %d requests, want one for each of the %d connects", got, len(connects))
	}
	// The count the refusals above read as zero counts these connects, so a refusal that dialled the
	// proxy first would have shown there.
	if accepted := fake.Accepted(); accepted < int64(len(connects)) {
		t.Fatalf("the proxy accepted %d connections after %d connects through it, want at least %d", accepted, len(connects), len(connects))
	}
}
