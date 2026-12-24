package testenvoy_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

func TestMain(m *testing.M) {
	os.Exit(testbuild.Main(func() int { return testnats.Main(m) }))
}

// startCheckoutListener runs this checkout's listener rather than the pinned release. The
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// listener does not create copied buckets, so the test provisions its server before startup.
// The server is the in-process pool's, which runs in the test's own process.
func startCheckoutListener(t *testing.T) *testenvoy.Listener {
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// listener does not create copied buckets, so the test provisions its server before startup.
func startCheckoutListener(t *testing.T, options testenvoy.Options) *testenvoy.Listener {
=======
// listener creates no bucket it copies, so the test applies the table to its server before startup
// (testbuild.ProvisionFixtureBuckets, with provision's flags).
func startCheckoutListener(t *testing.T, options testenvoy.Options, provision ...testbuild.FixtureOption) *testenvoy.Listener {
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	t.Helper()
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	url := testnats.InProcessURL(t)
	testbuild.ProvisionFixtureBuckets(t, url)
	return testenvoy.Start(t, testbuild.EnvoyBinary(t, "./cmd/listener"), url, testenvoy.Options{})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	url := testnats.URL(t)
	testbuild.ProvisionFixtureBuckets(t, url)
	return testenvoy.Start(t, testbuild.EnvoyBinary(t, "./cmd/listener"), url, options)
=======
	url := testnats.URL(t)
	testbuild.ProvisionFixtureBuckets(t, url, provision...)
	return testenvoy.Start(t, testbuild.EnvoyBinary(t, "./cmd/listener"), url, options)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
}

// The rig runs a real Envoy listener, not the stand-in the daemon's other live proofs read their
// own publishes back from, since what its checks read of a session or a role is the listener's own
// answer.
//
// This is the seam itself: a started listener that answers its health and its session list, the
// two reads the rig makes of it before any session has registered.
func TestAStartedListenerAnswersItsHealthAndItsSessionList(t *testing.T) {
	t.Parallel()
	listener := startCheckoutListener(t)

	health := get(t, listener, "/healthz")
	if health["status"] != "healthy" {
		t.Fatalf("the listener's /healthz says %v, want healthy: %v", health["status"], health)
	}
	// The field the rig reads production's session age from.
	if _, named := health["session_max_age"]; !named {
		t.Errorf("/healthz carries no session_max_age: %v", health)
	}

	// A listener no session has registered with answers an empty list, not a refusal: the rig reads
	// each session's registration row out of this list, which is a JSON array
	// ([]listenerwire.SessionInfo), so any other answer fails here.
	sessions := getRaw(t, listener, "/v1/sessions?include=unresponsive")
	var list []map[string]any
	if err := json.Unmarshal(sessions, &list); err != nil {
		t.Fatalf("the session list is no JSON array: %v (%s)", err, sessions)
	}
	if len(list) != 0 {
		t.Errorf("a listener nobody has registered with lists %d sessions, want none: %s", len(list), sessions)
	}
}

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// The session age the caller names reaches the listener, so the rig runs the age production sets
// rather than whatever the listener's own default is.
func TestTheSessionAgeTheCallerNamesReachesTheListener(t *testing.T) {
	t.Parallel()
	listener := startCheckoutListener(t, testenvoy.Options{
		SessionAge: 10 * time.Minute,
	})

	health := get(t, listener, "/healthz")
	if got := health["session_max_age"]; got != "10m0s" {
		t.Errorf("session_max_age = %v, want the 10m0s the caller asked for", got)
	}
}

// The daemon reads the listener's bearer from a file (`envoy_token_file`), so the helper writes
// one: a live proof names it in the daemon's configuration rather than carrying the token about,
// and the listener answers a call that carries what the file holds.
func TestTheTokenFileHoldsTheBearerTheListenerTakes(t *testing.T) {
	t.Parallel()
	listener := startCheckoutListener(t, testenvoy.Options{})

	path := listener.TokenFile(t)
	held, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the token file: %v", err)
	}
	if string(held) != listener.Token() {
		t.Errorf("the token file holds %d bytes that are not the listener's bearer", len(held))
	}
	getRaw(t, listener, "/v1/sessions?include=unresponsive", string(held))
	if second := listener.TokenFile(t); second != path {
		t.Errorf("TokenFile wrote a second file %s; one listener has one token file", second)
	}
}

=======
// The session age the caller names reaches the listener, so the rig runs the age production sets
// rather than whatever the table's own default is: the caller names it to the table's apply, which
// sets the bucket's age before the listener starts, as a deployment's provisioning step does.
func TestTheSessionAgeTheCallerNamesReachesTheListener(t *testing.T) {
	t.Parallel()
	listener := startCheckoutListener(t, testenvoy.Options{}, testbuild.FixtureSessionMaxAge(10*time.Minute))

	health := get(t, listener, "/healthz")
	if got := health["session_max_age"]; got != "10m0s" {
		t.Errorf("session_max_age = %v, want the 10m0s the caller asked for", got)
	}
}

// The daemon reads the listener's bearer from a file (`envoy_token_file`), so the helper writes
// one: a live proof names it in the daemon's configuration rather than carrying the token about,
// and the listener answers a call that carries what the file holds.
func TestTheTokenFileHoldsTheBearerTheListenerTakes(t *testing.T) {
	t.Parallel()
	listener := startCheckoutListener(t, testenvoy.Options{})

	path := listener.TokenFile(t)
	held, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the token file: %v", err)
	}
	if string(held) != listener.Token() {
		t.Errorf("the token file holds %d bytes that are not the listener's bearer", len(held))
	}
	getRaw(t, listener, "/v1/sessions?include=unresponsive", string(held))
	if second := listener.TokenFile(t); second != path {
		t.Errorf("TokenFile wrote a second file %s; one listener has one token file", second)
	}
}

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func get(t *testing.T, listener *testenvoy.Listener, path string) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(getRaw(t, listener, path), &body); err != nil {
		t.Fatalf("GET %s is not a JSON object: %v", path, err)
	}
	return body
}

// getRaw is the body of GET path, made with the listener's token, and fails the test on any answer
// but 200.
func getRaw(t *testing.T, listener *testenvoy.Listener, path string) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, listener.BaseURL()+path, nil)
	if err != nil {
		t.Fatalf("build the request for %s: %v", path, err)
	}
	request.Header.Set("Authorization", "Bearer "+listener.Token())
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to GET %s: %v", path, err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d: %s\nlistener output:\n%s", path, response.StatusCode, body, listener.Output())
	}
	return body
}
