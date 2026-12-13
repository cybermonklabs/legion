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

	client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t)...)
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
	client, err := bus.ConnectOwningStream([]string{remote}, bus.Answered(t)...)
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

// A core connection of a caller's own (Dial) reaches no further than the rest: it is the same
// process on the same bus, and a viewer's relay dialling production by accident is the thing
// being stopped.
func TestDialRefusesANATSServerThatIsNotThisMachines(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	remote := remoteLookingURL(t, uri)

	_, err := bus.Dial("relay", []string{remote}, os.LookupEnv)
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

	_, err := bus.Connect([]string{remote})
	if err == nil {
		t.Fatalf("connect to %s succeeded, want a refusal", remote)
	}
	if !errors.Is(err, bus.ErrRemoteNATS) {
		t.Fatalf("connect to %s = %v, want a %v", remote, err, bus.ErrRemoteNATS)
	}
	checkRefusal(t, err, remote)
}

// Reaching another machine's NATS is a run saying so, and is still no reason to write the stream
// there.
func TestConnectReachesANonLocalNATSWhenTheRunSaysSo(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv
	// (bus.AllowRemoteEnvVar).
	uri := testnats.URL(t)
	js := deployStream(t, uri)
	before := streamConfig(t, js)
	t.Setenv(bus.AllowRemoteEnvVar, "1")

	remote := remoteLookingURL(t, uri)
	client, err := bus.Connect([]string{remote}, bus.Answered(t)...)
	if err != nil {
		t.Fatalf("connect to %s with %s=1: %v", remote, bus.AllowRemoteEnvVar, err)
	}
	t.Cleanup(client.Close)

	after := streamConfig(t, js)
	if !slices.Equal(after.Subjects, before.Subjects) {
		t.Fatalf("stream subjects = %v, want the deployed %v", after.Subjects, before.Subjects)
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
// connect goes through the proxy: while each connection is up the proxy relays exactly one open
// tunnel, of a request it received since that connect began, and none once it is closed; every
// request names the server as its URL spells it; and from a connect's return to its close the
// proxy receives no request. The row counts open tunnels and not requests, since a failed dial or
// handshake can add a request on correct code (waitForTunnels says why it cannot change an open
// tunnel), so a client that hands the proxy a request it does not need, drops it at once and
// connects over the next passes the row, as a correct retry does.
func TestASetProxyIsRemoteReach(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	if !bus.LocalNATSURL(uri) {
		t.Fatalf("the test server's URL %s is not a loopback URL", uri)
	}
	fake := testsocks5.Start(t, hostOf(t, uri))
	// Each connect calls up once it has connected, then closes the connection, also when up ends
	// the row.
	connects := map[string]func(environment func(string) (string, bool), up func()) error{
		"Connect": func(environment func(string) (string, bool), up func()) error {
			client, err := bus.Connect([]string{uri}, bus.Answered(t, bus.WithEnvironment(environment), bus.WithConnectTimeout(bus.UntilGiveUp(t)))...)
			if err == nil {
				defer client.Close()
				up()
			}
			return err
		},
		"ConnectOwningStream": func(environment func(string) (string, bool), up func()) error {
			client, err := bus.ConnectOwningStream([]string{uri}, bus.Answered(t, bus.WithEnvironment(environment), bus.WithConnectTimeout(bus.UntilGiveUp(t)))...)
			if err == nil {
				defer client.Close()
				up()
			}
			return err
		},
		"Dial": func(environment func(string) (string, bool), up func()) error {
			conn, err := bus.Dial("proxied", []string{uri}, environment, bus.WithConnectTimeout(bus.UntilGiveUp(t)))
			if err == nil {
				defer conn.Close()
				up()
			}
			return err
		},
	}
	for name, connect := range connects {
		err := connect(lookupOf(map[string]string{bus.SOCKS5ProxyEnvVar: fake.Addr}), func() {})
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

	want := requestFor(hostOf(t, uri))
	for name, connect := range connects {
		from, connected := len(fake.Requests()), 0
		if err := connect(proxied(fake.Addr), func() {
			connected = len(fake.Requests())
			waitForTunnels(t, fake, want, 1, from, nil)
		}); err != nil {
			t.Fatalf("%s to %s through a proxy with %s=1: %v", name, uri, bus.AllowRemoteEnvVar, err)
		}
		waitForTunnels(t, fake, want, 0, from, nil)
		requireNoRequestSince(t, fake, connected, name+" returned")
	}
	// The count the refusals above read as zero counts these connects, so a refusal that dialled the
	// proxy first would have shown there.
	if accepted := fake.Accepted(); accepted < int64(len(connects)) {
		t.Fatalf("the proxy accepted %d connections after %d connects through it, want at least %d", accepted, len(connects), len(connects))
	}
}

// remoteLookingURL reaches the test's own NATS, as the same user, by an address of this machine
// that is not loopback, which is what a NATS on another machine looks like to the refusal. The
// test rig's servers listen on loopback alone, so the address is one a relay of this test's own
// holds on that interface, which carries the connection to the server at uri: a connect that the
// refusal lets through still reaches the NATS the test started, and no test reaches a NATS it did
// not start.
func remoteLookingURL(t *testing.T, uri string) string {
	t.Helper()
	addresses, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatalf("list this machine's addresses: %v", err)
	}
	for _, address := range addresses {
		network, ok := address.(*net.IPNet)
		if !ok || network.IP.IsLoopback() || network.IP.To4() == nil {
			continue
		}
		return startRelayProxyFrom(t, network.IP.String(), uri).url()
	}
	t.Skip("no non-loopback IPv4 address on this machine to reach the test server by")
	return ""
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
