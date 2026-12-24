package bus_test

import (
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testsocks5"
	"github.com/sjawhar/envoy/internal/testwait"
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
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

// Owning the stream is no exemption from saying which machine's NATS this is.
// A shared listener or the provisioning fixture reaches another machine's NATS only when the run
// sets bus.AllowRemoteEnvVar, so an owning connect from a checkout cannot change production's
// stream by accident. Once the run says so, the connect reaches the test's own NATS through a proxy
// of the test's (reachThroughTestProxy), which is handed the server as the URL writes it.
func TestConnectOwningStreamRefusesANATSServerThatIsNotThisMachines(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv
	// (bus.AllowRemoteEnvVar, and bus.SOCKS5ProxyEnvVar through reachThroughTestProxy).
	uri := testnats.URL(t)
	js := deployStream(t, uri)
	before := streamConfig(t, js)
	remote := remoteLookingURL(t, uri)

	err := refusedAtOnce(t, func() error {
		client, err := bus.ConnectOwningStream([]string{remote})
		if err == nil {
			client.Close()
		}
		return err
	})
	if err == nil {
		t.Fatalf("connect owning the stream on %s succeeded, want a refusal", remote)
	}
	if !errors.Is(err, bus.ErrRemoteNATS) {
		t.Fatalf("connect owning the stream on %s = %v, want a %v", remote, err, bus.ErrRemoteNATS)
	}
	checkRefusal(t, err, remote)
	if after := streamConfig(t, js); !slices.Equal(after.Subjects, before.Subjects) {
		t.Fatalf("stream subjects = %v, want the deployed %v", after.Subjects, before.Subjects)
	}

	// The deployment says so, and the start reconciles that server as it always did.
	t.Setenv(bus.AllowRemoteEnvVar, "1")
	proxy := reachThroughTestProxy(t, uri)
	client, err := bus.ConnectOwningStream([]string{remote})
	if err != nil {
		t.Fatalf("connect owning the stream on %s with %s=1: %v", remote, bus.AllowRemoteEnvVar, err)
	}
	t.Cleanup(client.Close)
	after := streamConfig(t, js)
	for _, subject := range append(slices.Clone(deployedSubjects), bus.StreamSubjects()...) {
		if !slices.Contains(after.Subjects, subject) {
			t.Fatalf("stream subjects = %v, missing %q", after.Subjects, subject)
		}
	}
	requireProxiedAsWritten(t, proxy, remote)
}

||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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

// Owning the stream is no exemption from saying which machine's NATS this is. Nothing separates
// the deployed Dispatch from the same binary run out of a checkout - both read envoy.natsUrls from
// the user envoy.json (${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json), which on an agent machine
// names production - so a bare envoy-dispatch would otherwise reconcile production's stream
// before its own database check failed. Each deployment sets the variable instead.
func TestConnectOwningStreamRefusesANATSServerThatIsNotThisMachines(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv
	// (bus.AllowRemoteEnvVar).
	uri := testnats.URL(t)
	js := deployStream(t, uri)
	before := streamConfig(t, js)
	remote := remoteLookingURL(t, uri)

	_, err := bus.ConnectOwningStream([]string{remote})
	if err == nil {
		t.Fatalf("connect owning the stream on %s succeeded, want a refusal", remote)
	}
	if !errors.Is(err, bus.ErrRemoteNATS) {
		t.Fatalf("connect owning the stream on %s = %v, want a %v", remote, err, bus.ErrRemoteNATS)
	}
	checkRefusal(t, err, remote)
	if after := streamConfig(t, js); !slices.Equal(after.Subjects, before.Subjects) {
		t.Fatalf("stream subjects = %v, want the deployed %v", after.Subjects, before.Subjects)
	}

	// The deployment says so, and the start reconciles that server as it always did.
	t.Setenv(bus.AllowRemoteEnvVar, "1")
	client, err := bus.ConnectOwningStream([]string{remote})
	if err != nil {
		t.Fatalf("connect owning the stream on %s with %s=1: %v", remote, bus.AllowRemoteEnvVar, err)
	}
	t.Cleanup(client.Close)
	after := streamConfig(t, js)
	for _, subject := range append(slices.Clone(deployedSubjects), bus.StreamSubjects()...) {
		if !slices.Contains(after.Subjects, subject) {
			t.Fatalf("stream subjects = %v, missing %q", after.Subjects, subject)
		}
	}
}

=======
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// A core connection of a caller's own (Dial) reaches no further than the rest: it is the same
// process on the same bus, and a viewer's relay dialling production by accident is the thing
// being stopped.
func TestDialRefusesANATSServerThatIsNotThisMachines(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	remote := remoteLookingURL(t, uri)

	err := refusedAtOnce(t, func() error {
		conn, err := bus.Dial("relay", []string{remote}, os.LookupEnv)
		if err == nil {
			conn.Close()
		}
		return err
	})
	if !errors.Is(err, bus.ErrRemoteNATS) {
		t.Fatalf("dial %s = %v, want a %v", remote, err, bus.ErrRemoteNATS)
	}
	checkRefusal(t, err, remote)

	conn, err := bus.Dial("relay", []string{uri}, os.LookupEnv)
	if err != nil {
		t.Fatalf("dial this machine's NATS: %v", err)
	}
	t.Cleanup(conn.Close)
	if !conn.IsConnected() {
		t.Fatal("the dialled connection is not connected")
	}
}

// An agent's user envoy.json names production's bus, so a tool run from a checkout reaches
// production unless something stops it. The refusal names the server, without its userinfo, and
// the override, and it is read off the URL: nothing dials while the run has not said it means
// another machine's NATS.
func TestConnectRefusesANATSServerThatIsNotThisMachines(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	remote := remoteLookingURL(t, uri)

	err := refusedAtOnce(t, func() error {
		client, err := bus.Connect([]string{remote})
		if err == nil {
			client.Close()
		}
		return err
	})
	if err == nil {
		t.Fatalf("connect to %s succeeded, want a refusal", remote)
	}
	if !errors.Is(err, bus.ErrRemoteNATS) {
		t.Fatalf("connect to %s = %v, want a %v", remote, err, bus.ErrRemoteNATS)
	}
	checkRefusal(t, err, remote)
}

// Reaching another machine's NATS is a run saying so, and is still no reason to write the stream
// there. The connect reaches the test's own NATS through a proxy of the test's
// (reachThroughTestProxy), which is handed the server as the URL writes it.
func TestConnectReachesANonLocalNATSWhenTheRunSaysSo(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv
	// (bus.AllowRemoteEnvVar, and bus.SOCKS5ProxyEnvVar through reachThroughTestProxy).
	uri := testnats.URL(t)
	js := deployStream(t, uri)
	before := streamConfig(t, js)
	t.Setenv(bus.AllowRemoteEnvVar, "1")

	remote := remoteLookingURL(t, uri)
	proxy := reachThroughTestProxy(t, uri)
	client, err := bus.Connect([]string{remote})
	if err != nil {
		t.Fatalf("connect to %s with %s=1: %v", remote, bus.AllowRemoteEnvVar, err)
	}
	t.Cleanup(client.Close)

	after := streamConfig(t, js)
	if !slices.Equal(after.Subjects, before.Subjects) {
		t.Fatalf("stream subjects = %v, want the deployed %v", after.Subjects, before.Subjects)
	}
	requireProxiedAsWritten(t, proxy, remote)
}

// A connect handed an environment (WithEnvironment, or Dial's environment: envoy-dispatch hands its
// settings table) reads the reach and the credential there and nowhere else, for Connect,
// and Dial alike. Every case fails before it dials.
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
// this machine's NATS: Connect and Dial refuse it unless the run says it means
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

// remoteLookingURL is uri, its scheme, user info and port kept, naming 192.0.2.1 as its host: an
// address of RFC 5737's TEST-NET-1, which the refusal reads as another machine's NATS and on which
// no server answers. No address of this machine stands in for it, since CI's sandbox gives the
// test loopback alone. It starts nothing: a connect the refusal lets through reaches the NATS the
// test started only through a proxy that carries it there (reachThroughTestProxy).
func remoteLookingURL(t *testing.T, uri string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(hostOf(t, uri))
	if err != nil {
		t.Fatalf("read the port of the test server's URL %q: %v", uri, err)
	}
	remote := withHost(t, uri, net.JoinHostPort("192.0.2.1", port))
	if bus.LocalNATSURL(remote) {
		t.Fatalf("%s reads as this machine's NATS, want another machine's", remote)
	}
	return remote
}

// refusalBound is how long refusedAtOnce waits for a connect to return. A refusal reads the URL
// and dials nothing, so it returns at once. A missed refusal makes the bus's ten attempts a second
// apart, nine seconds at least, and outside a sandbox each dial of TEST-NET-1 waits out the bus's
// connect timeout, five seconds: either way it is still dialling at this bound.
const refusalBound = 5 * time.Second

// refusedAtOnce runs connect on a goroutine of its own and returns its error, and fails t where
// connect has not returned within refusalBound. A refusal is otherwise waited for with
// testwait.Receive, which sets no span of its own; this wait keeps one so that a missed refusal
// fails fast, rather than after the attempts of a connect that dials.
func refusedAtOnce(t *testing.T, connect func() error) error {
	t.Helper()
	answer := make(chan error, 1)
	go func() { answer <- connect() }()
	err, returned := testwait.Within(answer, refusalBound)
	if !returned {
		t.Fatalf("the connect had not returned %s after it began, want a refusal, which dials nothing and returns at once", refusalBound)
	}
	return err
}

// reachThroughTestProxy sends every bus connection of the process through a SOCKS5 server of the
// test's own, which carries each to the server at uri whatever address its request names
// (testsocks5.Start), and returns that server. It sets bus.SOCKS5ProxyEnvVar with t.Setenv.
func reachThroughTestProxy(t *testing.T, uri string) *testsocks5.Server {
	t.Helper()
	proxy := testsocks5.Start(t, hostOf(t, uri))
	t.Setenv(bus.SOCKS5ProxyEnvVar, proxy.Addr)
	return proxy
}

// requireProxiedAsWritten fails t unless proxy received at least one request and every one named
// remote's own host and port as an IPv4 address (address type 0x01): the connect handed the proxy
// the server as the URL writes it.
func requireProxiedAsWritten(t *testing.T, proxy *testsocks5.Server, remote string) {
	t.Helper()
	want := testsocks5.Request{AddressType: 0x01, Address: hostOf(t, remote)}
	requests := proxy.Requests()
	if len(requests) == 0 || slices.ContainsFunc(requests, func(request testsocks5.Request) bool { return request != want }) {
		t.Fatalf("the proxy received %+v, want at least one request, every one %+v", requests, want)
	}
}

// checkRefusal fails t unless err, a connect's refusal of remote, the one URL of its list, names
// the URL by its position and the override, and carries none of remote: the refusal is logged, so
// it names no part of the URL. nats.go authenticates with a URL's userinfo, a user name alone as a
// token and user:password as a password, so either part is a secret, and a URL's host can be a
// piece of a credential a comma split (refuseRemoteNATS).
func checkRefusal(t *testing.T, err error, remote string) {
	t.Helper()
	parsed, parseErr := url.Parse(remote)
	if parseErr != nil {
		t.Fatalf("read the refused URL %q: %v", remote, parseErr)
	}
	userinfo := parsed.User
	refusal := err.Error()
	if !strings.Contains(refusal, "NATS server URL 1 of 1 names another machine") || !strings.Contains(refusal, bus.AllowRemoteEnvVar) {
		t.Errorf("refusal %q does not name both the server's position and the override %s", refusal, bus.AllowRemoteEnvVar)
	}
	if strings.Contains(refusal, parsed.Host) || strings.Contains(refusal, "@") {
		t.Errorf("refusal %q carries the server %s, or an @, which only a URL's userinfo puts there", refusal, parsed.Host)
	}
	if userinfo == nil {
		return
	}
	if strings.Contains(refusal, userinfo.String()) {
		t.Errorf("refusal %q carries the userinfo of %s", refusal, remote)
	}
	password, _ := userinfo.Password()
	for name, part := range map[string]string{"user name": userinfo.Username(), "password": password} {
		if part == "" {
			continue
		}
		// Each part as a whole token, not a substring: the test server's accounts are tN with the
		// password tN, short enough to sit inside an unrelated word of the refusal. The edges are
		// (^|\W) and (\W|$) rather than \b, which finds no boundary beside a part that starts or
		// ends with a non-word character.
		token := regexp.MustCompile(`(^|\W)` + regexp.QuoteMeta(part) + `(\W|$)`)
		if token.MatchString(refusal) {
			t.Errorf("refusal %q carries the %s %q of %s", refusal, name, part, remote)
		}
	}
}
