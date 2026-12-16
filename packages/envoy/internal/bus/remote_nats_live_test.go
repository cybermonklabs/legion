//go:build natslive

// The refusal of a NATS server that is not this machine's, put to a server of the test's own that
// looks like one: a NATS image on a private Docker network, which this process reaches at that
// network's gateway, an address of this machine that is not loopback (remoteNATS). Only a
// container runtime makes that address, so the file sits behind the natslive tag for the reason
// stream_max_consumers_live_test.go gives, and reaches the runtime only through testnats, as that
// file does. bus_natslive_test leaves these tests to bus_remote_reach_test (BUILD.bazel,
// REMOTE_REACH), a requires-docker test whose pass Bazel reuses.

package bus_test

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Owning the stream is no exemption from saying which machine's NATS this is. Nothing separates
// the deployed Dispatch from the same binary run out of a checkout - both read envoy.natsUrls from
// the user envoy.json (${XDG_CONFIG_HOME:-~/.config}/legion/envoy.json), which on an agent machine
// names production - so a bare envoy-dispatch would otherwise reconcile production's stream
// before its own database check failed. Each deployment sets the variable instead.
func TestConnectOwningStreamRefusesANATSServerThatIsNotThisMachines(t *testing.T) {
	// Not parallel: it changes something the whole process shares: it calls t.Setenv
	// (bus.AllowRemoteEnvVar).
	uri, remote := remoteNATS(t)
	js := deployStream(t, uri)
	before := streamConfig(t, js)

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

// A core connection of a caller's own (Dial) reaches no further than the rest: it is the same
// process on the same bus, and a viewer's relay dialling production by accident is the thing
// being stopped.
func TestDialRefusesANATSServerThatIsNotThisMachines(t *testing.T) {
	t.Parallel()
	uri, remote := remoteNATS(t)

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
	_, remote := remoteNATS(t)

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
	uri, remote := remoteNATS(t)
	js := deployStream(t, uri)
	before := streamConfig(t, js)
	t.Setenv(bus.AllowRemoteEnvVar, "1")

	client, err := bus.Connect([]string{remote})
	if err != nil {
		t.Fatalf("connect to %s with %s=1: %v", remote, bus.AllowRemoteEnvVar, err)
	}
	t.Cleanup(client.Close)

	after := streamConfig(t, js)
	if !slices.Equal(after.Subjects, before.Subjects) {
		t.Fatalf("stream subjects = %v, want the deployed %v", after.Subjects, before.Subjects)
	}
}

// remoteUser is the user, and its password, of the server remoteNATS starts: short, as the shared
// test server's accounts tN with the password tN are, so a check that the refusal carries neither
// has to read each as a whole token (checkRefusal).
const remoteUser = "t1"

// remoteNATSImageVar names the NATS image remoteNATS starts: the tag //bazel/images loads into
// the test's Docker, which bus_remote_reach_test sets (BUILD.bazel, images). A loaded image
// carries no registry digest, so a run under Bazel must name that tag: a digest reference would
// make the start a pull, and the Docker a requires-docker test gets cannot pull. A run outside
// Bazel sets nothing and takes testnats.Image, the digest every other natslive test of this
// package starts, which such a run may pull.
const remoteNATSImageVar = "LEGION_TEST_NATS_IMAGE"

// remoteNATS starts a NATS server of the test's own, with JetStream, on the image
// remoteNATSImageVar names, on a private Docker network of its own
// (testnats.StartImageOnPrivateNetwork), and returns two URLs of that server, as one user:
// remote, at a port published on that network's gateway, which is an address of this machine
// that is not loopback and so what a NATS on another machine looks like to the refusal; and uri,
// by a loopback address a relay of this test's own holds (startRelayProxy), which is this
// machine's NATS to it. A connect that the refusal lets through still reaches the NATS the test
// started, and no test reaches a NATS it did not start. Where no Docker daemon answers, a run in
// CI fails (a requires-docker test runs on the Docker its runner gives it) and any other run
// skips, as the build cluster's pods have no Docker.
func remoteNATS(t *testing.T) (uri, remote string) {
	t.Helper()
	if os.Getenv("CI") != "true" && os.Getenv("GITHUB_ACTIONS") != "true" {
		testnats.SkipWithoutDocker(t)
	}
	image := os.Getenv(remoteNATSImageVar)
	if image == "" {
		image = testnats.Image
	}
	config := fmt.Sprintf("authorization {\n  users: [ { user: %q, password: %q } ]\n}\n", remoteUser, remoteUser)
	server, err := url.Parse(testnats.StartImageOnPrivateNetwork(t, image, config, []string{"-js"}, false))
	if err != nil {
		t.Fatalf("read the private network's NATS URL: %v", err)
	}
	server.User = url.UserPassword(remoteUser, remoteUser)
	remote = server.String()
	return startRelayProxy(t, remote).url(), remote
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
		// Each part as a whole token, not a substring: remoteNATS's user is t1 with the password
		// t1, short enough to sit inside an unrelated word of the refusal. The edges are (^|\W)
		// and (\W|$) rather than \b, which finds no boundary beside a part that starts or ends
		// with a non-word character.
		token := regexp.MustCompile(`(^|\W)` + regexp.QuoteMeta(part) + `(\W|$)`)
		if token.MatchString(refusal) {
			t.Errorf("refusal %q carries the %s %q of %s", refusal, name, part, remote)
		}
	}
}
