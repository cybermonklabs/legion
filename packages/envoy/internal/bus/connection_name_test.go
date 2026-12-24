package bus

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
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

// TestTheConnectionNameTheServerSeesNamesTheBuildThenTheSelectionTTLWord holds every connection this
// package opens to the binary's build after its name, then SelectionTTLWord: a client's, under
// WithName and under the default name, and a Dial's. legacy-subjects-gate.sh's fact (a2) reads each
// connection's build from the end of the name the hub's census of connections lists, past that
// word, and the auth service tells a writer of the selection bucket that keeps its records' TTL by
// it. Run with the connectionName that names the build alone, the server lists none of the three.
func TestTheConnectionNameTheServerSeesNamesTheBuildThenTheSelectionTTLWord(t *testing.T) {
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

	marks := " " + build + " " + SelectionTTLWord
	want := []string{"envoy-listener-test" + marks, "envoy" + marks, "dial-test" + marks}
	testwait.UntilPolling(t, 50*time.Millisecond, "the server to list every connection under its name and build", func() (string, bool) {
		names := serverConnectionNames(t, srv)
		missing := slices.DeleteFunc(slices.Clone(want), func(name string) bool { return slices.Contains(names, name) })
		return fmt.Sprintf("the server lists the connections %q, and none named %q", names, missing), len(missing) == 0
	})
}

// TestARequiredModeListenersNameEndsWithTheSuffixAndNamesItsBuild: a client whose name ends with
// PrivacyRequiredSuffix, as a listener in required privacy mode names its connections, keeps the
// suffix last, since the auth service admits a listener on a hub with private projects only when
// its name ends with it, and still names its build and SelectionTTLWord before the suffix, where
// legacy-subjects-gate.sh and the auth service read them.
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

	want := "envoy-listener-test " + build + " " + SelectionTTLWord + PrivacyRequiredSuffix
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd

// TestCutConnectionBuildTakesOffTheOneBuildWordConnectionNameAppends: what connectionName appended
// in a stamped binary, CutConnectionBuild takes off again, whatever the client's name, as the
// writer hold's report reads the auth service's name. Controls: a name with no build, a word after
// the build, a build that is not a whole commit id, and a commit with no `legion@` are each
// returned as they are, so a reader of the end of a name sees no build where there is none.
func TestCutConnectionBuildTakesOffTheOneBuildWordConnectionNameAppends(t *testing.T) {
	// Not parallel: it swaps connectionBuild, the package variable every connection's name is
	// built from.
	const build = "legion@0123456789abcdef0123456789abcdef01234567"
	previous := connectionBuild
	connectionBuild = func() string { return build }
	t.Cleanup(func() { connectionBuild = previous })
	for _, name := range []string{"envoy", "envoy-auth 0123456789ab hold-aware"} {
		if got, cut := CutConnectionBuild(connectionName(name)); !cut || got != name {
			t.Fatalf("CutConnectionBuild(%q) = %q, %v; want %q, true", connectionName(name), got, cut, name)
		}
	}
	for _, name := range []string{
		"envoy-auth 0123456789ab hold-aware",
		"envoy-auth 0123456789ab hold-aware " + build + " extra",
		"envoy-auth 0123456789ab hold-aware " + build[:len(build)-1],
		"envoy-auth 0123456789ab hold-aware " + build[len("legion@"):],
	} {
		if got, cut := CutConnectionBuild(name); cut || got != name {
			t.Fatalf("control: CutConnectionBuild(%q) = %q, %v; want it as it is, false", name, got, cut)
		}
	}
}
=======

// TestCutConnectionBuildTakesOffTheBuildAndTheWordConnectionNameAppends: what connectionName
// appended in a stamped binary, CutConnectionBuild takes off again, whatever the client's name, as
// the writer hold's report reads the auth service's name, keeping a trailing privacy suffix; and it
// takes the build off an older build's name, which names no SelectionTTLWord. Controls: a name with
// no build, a word after the build that is not SelectionTTLWord, a build that is not a whole commit
// id, and a commit with no `legion@` are each returned as they are, so a reader of the end of a
// name sees no build where there is none. Run with the CutConnectionBuild that reads the build as
// the last word, every name this build makes is returned as it is.
func TestCutConnectionBuildTakesOffTheBuildAndTheWordConnectionNameAppends(t *testing.T) {
	// Not parallel: it swaps connectionBuild, the package variable every connection's name is
	// built from.
	const build = "legion@0123456789abcdef0123456789abcdef01234567"
	previous := connectionBuild
	connectionBuild = func() string { return build }
	t.Cleanup(func() { connectionBuild = previous })
	for _, name := range []string{"envoy", "envoy-auth 0123456789ab hold-aware", "envoy-listener-m1" + PrivacyRequiredSuffix} {
		if got, cut := CutConnectionBuild(connectionName(name)); !cut || got != name {
			t.Fatalf("CutConnectionBuild(%q) = %q, %v; want %q, true", connectionName(name), got, cut, name)
		}
	}
	if got, cut := CutConnectionBuild("envoy-auth 0123456789ab hold-aware " + build); !cut || got != "envoy-auth 0123456789ab hold-aware" {
		t.Fatalf("CutConnectionBuild of an older build's name = %q, %v; want the name before its build, true", got, cut)
	}
	for _, name := range []string{
		"envoy-auth 0123456789ab hold-aware",
		"envoy-auth 0123456789ab hold-aware " + build + " extra",
		"envoy-auth 0123456789ab hold-aware " + build + " extra " + SelectionTTLWord,
		"envoy-auth 0123456789ab hold-aware " + build[:len(build)-1] + " " + SelectionTTLWord,
		"envoy-auth 0123456789ab hold-aware " + build[len("legion@"):],
	} {
		if got, cut := CutConnectionBuild(name); cut || got != name {
			t.Fatalf("control: CutConnectionBuild(%q) = %q, %v; want it as it is, false", name, got, cut)
		}
	}
}
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
