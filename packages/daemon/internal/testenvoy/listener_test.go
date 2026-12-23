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

func startCheckoutListener(t *testing.T) *testenvoy.Listener {
	t.Helper()
	url := testnats.InProcessURL(t)
	testbuild.ProvisionFixtureBuckets(t, url)
	return testenvoy.Start(t, testbuild.EnvoyBinary(t, "./cmd/listener"), url, testenvoy.Options{})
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
	if _, named := health["session_max_age"]; !named {
		t.Errorf("/healthz carries no session_max_age: %v", health)
	}

	sessions := getRaw(t, listener, "/v1/sessions?include=unresponsive")
	var list []map[string]any
	if err := json.Unmarshal(sessions, &list); err != nil {
		t.Fatalf("the session list is no JSON array: %v (%s)", err, sessions)
	}
	if len(list) != 0 {
		t.Errorf("a listener nobody has registered with lists %d sessions, want none: %s", len(list), sessions)
	}
}

func get(t *testing.T, listener *testenvoy.Listener, path string) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(getRaw(t, listener, path), &body); err != nil {
		t.Fatalf("GET %s is not a JSON object: %v", path, err)
	}
	return body
}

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
