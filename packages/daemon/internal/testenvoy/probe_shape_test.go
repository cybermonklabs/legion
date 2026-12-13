package testenvoy_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A listener that drops a registration's time or state would make the daemon judge every
// claim's reach without the observation it needs.
func TestTheSessionListCarriesTheSessionItsStateAndItsLastRegistration(t *testing.T) {
	t.Parallel()
	listener := startCheckoutListener(t, testenvoy.Options{LiveWindow: 5 * time.Minute})

	const session = "ses_probe"
	body := []byte(`{"session_id":"` + session + `","topics":["notifications.role.legion-legion-legion-1-implementer"],` +
		`"dir":"/work","plugin":"@sjawhar/pi-envoy","plugin_version":"1.0.0",` +
		`"self_subscribed":true,"delivery":{"consumer":true,"epoch":"e"}}`)
	before := time.Now().Add(-time.Second).UnixMilli()
	subscribe(t, listener, body)

	raw := getRaw(t, listener, "/v1/sessions?include=unresponsive", listener.Token())
	var list []struct {
		SessionID string   `json:"session_id"`
		State     string   `json:"state"`
		LastSeen  int64    `json:"last_seen"`
		Roles     []string `json:"roles"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("the session list is not an array of rows: %v\n%s", err, raw)
	}
	if len(list) != 1 || list[0].SessionID != session {
		t.Fatalf("the list holds %d rows, want the one registered session %s: %s", len(list), session, raw)
	}
	if list[0].State != "live" {
		t.Errorf("state = %q, want live for a session that registered a moment ago: %s", list[0].State, raw)
	}
	if list[0].LastSeen < before {
		t.Errorf("last_seen = %d, want the registration's own moment, at or after %d: %s", list[0].LastSeen, before, raw)
	}
	if list[0].Roles == nil {
		t.Errorf("roles is absent; a row carries the roles whose claims name the session, empty for none: %s", raw)
	}
}

func subscribe(t *testing.T, listener *testenvoy.Listener, body []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, listener.BaseURL()+"/v1/interests/subscribe", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+listener.Token())
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("subscribe: %v\n%s", err, listener.Output())
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		answer, err := io.ReadAll(io.LimitReader(response.Body, 4096))
		if err != nil {
			t.Fatalf("read subscribe refusal: %v", err)
		}
		t.Fatalf("subscribe = %d: %s", response.StatusCode, answer)
	}
}

// Captures are opt-in because they rewrite evidence files and must use the production pin,
// not the checkout listener the helper's ordinary tests exercise.
func TestCapturePinnedListenerSessionShapes(t *testing.T) {
	// Not parallel: the live capture must finish inside its five-second registration window.
	directory := os.Getenv("LEGION_TEST_ENVOY_CAPTURE_DIR")
	if directory == "" {
		t.Skip("LEGION_TEST_ENVOY_CAPTURE_DIR is unset; no listener fixtures requested")
	}
	if !filepath.IsAbs(directory) {
		t.Fatal("LEGION_TEST_ENVOY_CAPTURE_DIR must be an absolute path")
	}
	binary := os.Getenv(testenvoy.PinnedListenerEnv)
	if err := testenvoy.CheckPinned(binary); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	url := testnats.URL(t)
	testbuild.ProvisionFixtureBuckets(t, url)
	// The session bucket's two-minute duplicate window is the floor of any age the listener can
	// set on it; three minutes still outlasts the twenty-second gone horizon.
	listener := testenvoy.Start(t, binary, url, testenvoy.Options{
		LiveWindow: 5 * time.Second, GoneHorizon: 20 * time.Second, SessionAge: 3 * time.Minute,
	})
	header := filepath.Join(t.TempDir(), "listener-auth-header")
	if err := os.WriteFile(header, []byte("Authorization: Bearer "+listener.Token()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(header); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("the capture header must have mode 0600: info=%v, error=%v", info, err)
	}
	environment := []string{
		"RIG_LISTENER_URL=" + listener.BaseURL(),
		"RIG_AUTH_HEADER_FILE=" + header,
	}
	capture := func(refusal bool) []byte {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
		defer cancel()
		args := []string{"--disable", "--noproxy", "*", "--connect-timeout", "2", "--max-time", "5"}
		if refusal {
			args = append(args, "-sS", "-i", "-X", "POST")
		} else {
			args = append(args, "-fsS")
		}
		args = append(args, "-H", "@"+header, listener.BaseURL()+"/v1/sessions?include=unresponsive")
		command := exec.CommandContext(ctx, "curl", args...)
		command.Env = environment
		body, err := command.Output()
		if err != nil {
			t.Fatalf("capture the listener's session list: %v", err)
		}
		if bytes.Contains(body, []byte(listener.Token())) {
			t.Fatal("the listener response contains its bearer; refusing to save it")
		}
		return body
	}
	save := func(name string, body []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(directory, name), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	read := func(body []byte) []listenerwire.SessionInfo {
		t.Helper()
		var sessions []listenerwire.SessionInfo
		if err := json.Unmarshal(body, &sessions); err != nil {
			t.Fatalf("decode the captured list: %v", err)
		}
		if sessions == nil {
			t.Fatal("the captured list is null, not an array")
		}
		return sessions
	}

	empty := capture(false)
	if sessions := read(empty); len(sessions) != 0 {
		t.Fatalf("the empty listener lists %d sessions", len(sessions))
	}
	save("empty.json", empty)
	const session, role = "ses_capture", "legion-legion-legion-1-implementer"
	subscribe(t, listener, []byte(`{"session_id":"`+session+`","topics":[],"dir":"/work","host":"example-host","title":"Captured session","plugin":"@sjawhar/pi-envoy","plugin_version":"1.0.0","self_subscribed":true,"delivery":{"consumer":true,"epoch":"capture"}}`))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, listener.BaseURL()+"/v1/roles/set",
		bytes.NewBufferString(`{"session_id":"`+session+`","role":"`+role+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+listener.Token())
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("claim the captured session's role: status %d", response.StatusCode)
	}
	live := capture(false)
	sessions := read(live)
	if len(sessions) != 1 || sessions[0].SessionID != session || sessions[0].State != "live" ||
		sessions[0].LastSeen == 0 || len(sessions[0].Roles) != 1 || sessions[0].Roles[0] != role {
		t.Fatalf("the live capture does not name its session, registration and role: %s", live)
	}
	save("live.json", live)
	lastSeen := sessions[0].LastSeen
	var unresponsive []byte
	testwait.WithinPolling(t, 30*time.Second, 100*time.Millisecond, "the captured session reads unresponsive", func() bool {
		unresponsive = capture(false)
		sessions = read(unresponsive)
		return len(sessions) == 1 && sessions[0].SessionID == session && sessions[0].State == "unresponsive"
	})
	if sessions[0].LastSeen != lastSeen || len(sessions[0].Roles) != 1 || sessions[0].Roles[0] != role {
		t.Fatalf("the unresponsive capture lost its registration or role: %s", unresponsive)
	}
	save("unresponsive.json", unresponsive)
	var gone []byte
	testwait.WithinPolling(t, 30*time.Second, 100*time.Millisecond, "the captured session passes its gone horizon", func() bool {
		gone = capture(false)
		return len(read(gone)) == 0
	})
	if time.Since(time.UnixMilli(lastSeen)) <= 20*time.Second {
		t.Fatal("the session disappeared before its configured gone horizon")
	}
	save("gone.json", gone)

	refusal := capture(true)
	answer, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(refusal)), &http.Request{Method: http.MethodPost})
	if err != nil {
		t.Fatalf("read the method refusal with its status and headers: %v", err)
	}
	defer answer.Body.Close()
	var refused listenerwire.APIError
	if err := json.NewDecoder(answer.Body).Decode(&refused); err != nil {
		t.Fatalf("decode the method refusal: %v", err)
	}
	if answer.StatusCode != http.StatusMethodNotAllowed || refused.Error != "method not allowed" {
		t.Fatalf("POST /v1/sessions = %d, error %q", answer.StatusCode, refused.Error)
	}
	save("method-refusal.http", refusal)
	trimmed := bytes.TrimSpace(live)
	save("constructed-truncated.json", trimmed[:len(trimmed)-1])
	save("constructed-malformed.json", append([]byte("!"), live...))
	var rows []json.RawMessage
	if err := json.Unmarshal(live, &rows); err != nil {
		t.Fatal(err)
	}
	save("constructed-non-array.json", append(rows[0], '\n'))
	manifest := fmt.Sprintf(`{
  "listener_revision": %q,
  "listener_release": %q,
  "listener_image": %q,
  "grants_revision": %q,
  "grants_release": %q,
  "captured_at": %q,
  "configuration": {
    "ENVOY_SESSION_LIVE_WINDOW": "5s",
    "ENVOY_SESSION_GONE_HORIZON": "20s",
    "ENVOY_SESSION_MAX_AGE": "3m"
  },
  "get_command": "curl --disable --noproxy '*' --connect-timeout 2 --max-time 5 -fsS -H @\"$RIG_AUTH_HEADER_FILE\" \"$RIG_LISTENER_URL/v1/sessions?include=unresponsive\"",
  "refusal_command": "curl --disable --noproxy '*' --connect-timeout 2 --max-time 5 -sS -i -X POST -H @\"$RIG_AUTH_HEADER_FILE\" \"$RIG_LISTENER_URL/v1/sessions?include=unresponsive\""
}
`, testenvoy.PinnedRevision, testenvoy.PinnedRelease, testenvoy.PinnedImage,
		testenvoy.PinnedGrantsRevision, testenvoy.PinnedGrantsRelease, time.Now().UTC().Format(time.RFC3339Nano))
	save("capture.json", []byte(manifest))
	t.Logf("saved pinned listener bodies and capture.json in %s", directory)
}
