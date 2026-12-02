package bus

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// serverConnectionNames is every connection name the server's own census of its connections
// (/connz) lists.
func serverConnectionNames(t *testing.T, srv *testnats.Server) []string {
	t.Helper()
	response, err := http.Get(srv.MonitorURL() + "/connz?limit=1024")
	if err != nil {
		t.Fatalf("read /connz: %v", err)
	}
	defer response.Body.Close()
	var connz struct {
		Connections []struct {
			Name string `json:"name"`
		} `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&connz); err != nil {
		t.Fatalf("decode /connz: %v", err)
	}
	names := make([]string, 0, len(connz.Connections))
	for _, c := range connz.Connections {
		names = append(names, c.Name)
	}
	return names
}

// TestTheConnectionNameTheServerSeesEndsWithTheBuild holds every connection this package opens to
// the binary's build after its name: a client's, under WithName and under the default name, and a
// Dial's. legacy-subjects-gate.sh's fact (a2) reads each connection's build from the end of the name
// the hub's census of connections lists.
func TestTheConnectionNameTheServerSeesEndsWithTheBuild(t *testing.T) {
	// Not parallel: it swaps connectionBuild, the package variable every connection's name is
	// built from.
	const build = "legion@0123456789abcdef0123456789abcdef01234567"
	previous := connectionBuild
	connectionBuild = func() string { return build }
	t.Cleanup(func() { connectionBuild = previous })

	srv, uri := testnats.Start(t)
	named, err := Connect([]string{uri}, WithName("envoy-listener-test"))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(named.Close)
	unnamed, err := Connect([]string{uri})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(unnamed.Close)
	dialled, err := Dial("dial-test", []string{uri}, func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(dialled.Close)

	want := []string{"envoy-listener-test " + build, "envoy " + build, "dial-test " + build}
	testwait.UntilPolling(t, 50*time.Millisecond, "the server to list every connection under its name and build", func() (string, bool) {
		names := serverConnectionNames(t, srv)
		missing := slices.DeleteFunc(slices.Clone(want), func(name string) bool { return slices.Contains(names, name) })
		return fmt.Sprintf("the server lists the connections %q, and none named %q", names, missing), len(missing) == 0
	})
}

// TestARequiredModeListenersNameEndsWithTheSuffixAndNamesItsBuild: a client whose name ends with
// PrivacyRequiredSuffix, as a listener in required privacy mode names its connections, keeps the
// suffix last, since the auth service admits a listener on a hub with private projects only when
// its name ends with it, and still names its build, in the word before the suffix, where
// legacy-subjects-gate.sh reads it.
func TestARequiredModeListenersNameEndsWithTheSuffixAndNamesItsBuild(t *testing.T) {
	// Not parallel: it swaps connectionBuild, the package variable every connection's name is
	// built from.
	const build = "legion@0123456789abcdef0123456789abcdef01234567"
	previous := connectionBuild
	connectionBuild = func() string { return build }
	t.Cleanup(func() { connectionBuild = previous })

	srv, uri := testnats.Start(t)
	client, err := Connect([]string{uri}, WithName("envoy-listener-test"+PrivacyRequiredSuffix))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)

	want := "envoy-listener-test " + build + PrivacyRequiredSuffix
	testwait.UntilPolling(t, 50*time.Millisecond, "the server to list the connection under its name, build and suffix", func() (string, bool) {
		names := serverConnectionNames(t, srv)
		return fmt.Sprintf("the server lists the connections %q, and none named %q", names, want), slices.Contains(names, want)
	})
}

// TestAConnectionOfABuildThatHoldsNoCommitNamesNoBuild holds a binary with no build to name (a test
// binary, a build from a changed checkout) to its name alone, never a made-up build.
func TestAConnectionOfABuildThatHoldsNoCommitNamesNoBuild(t *testing.T) {
	// Not parallel: it swaps connectionBuild, the package variable every connection's name is
	// built from.
	previous := connectionBuild
	connectionBuild = func() string { return "" }
	t.Cleanup(func() { connectionBuild = previous })
	if got := connectionName("envoy"); got != "envoy" {
		t.Fatalf("connectionName(envoy) with no build = %q, want envoy", got)
	}
}

// TestClientNameReadsBackTheNameConnectionNameWasGiven holds ClientName to connectionName's
// inverse, since the auth service reads the intake a connection asks for from the client's name
// (natsgrant.ParseDispatchConnection): a name presented with a build after it, with the build
// before a trailing PrivacyRequiredSuffix, or with no build, reads back as the name the client gave,
// without the suffix. A name that holds another word, the client's own or one after the build,
// and a build that is not legion@ and a whole commit id, read as no client's name.
func TestClientNameReadsBackTheNameConnectionNameWasGiven(t *testing.T) {
	// Not parallel: it swaps connectionBuild, the package variable every connection's name is
	// built from.
	const build = "legion@0123456789abcdef0123456789abcdef01234567"
	const name = "dispatch-intake/delivery-events/GenNowA1b2C3d4E5f6G7h8"
	previous := connectionBuild
	t.Cleanup(func() { connectionBuild = previous })
	for _, stamped := range []string{build, ""} {
		connectionBuild = func() string { return stamped }
		for _, given := range []string{name, name + PrivacyRequiredSuffix} {
			presented := connectionName(given)
			if got, ok := ClientName(presented); got != name || !ok {
				t.Errorf("ClientName(%q), presented for %q under the build %q, = %q, %t; want %q, true", presented, given, stamped, got, ok, name)
			}
		}
		stray := connectionName(name + " stray")
		if got, ok := ClientName(stray); ok {
			t.Errorf("ClientName(%q), presented under the build %q, = %q, true; want no client's name", stray, stamped, got)
		}
	}
	for _, presented := range []string{
		name + " " + build + " stray",
		name + " " + build + " " + build,
		name + " stray" + PrivacyRequiredSuffix,
		name + " legion@0123",
		name + " legion@" + strings.Repeat("g", 40),
		name + " legion@" + strings.ToUpper(build[len("legion@"):]),
	} {
		if got, ok := ClientName(presented); ok {
			t.Errorf("ClientName(%q) = %q, true; want no client's name", presented, got)
		}
	}
}
