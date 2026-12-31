package envoytools_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/envoyops"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
)

const secretSettings = `{"envoy":{"enabled":true,"url":"http://listener.test:9020/","token":"!touch ran; echo secret-command-5f2e","natsSeed":"secret-seed-5f2e"}}`

func settingsFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "envoy.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func configRig(t *testing.T) (*envoyopstest.Rig, string) {
	t.Helper()
	r := envoyopstest.New(t).WithSocket(t, "", socketSession(sessionA, ""))
	own := settingsFile(t, `{"envoy":{"enabled":true,"url":"`+r.Listener.URL()+`"}}`)
	delete(r.Env, "ENVOY_URL")
	r.Env["ENVOY_CONFIG_FILE"] = own
	return r, own
}

func untouched(t *testing.T, r *envoyopstest.Rig, ran, what string) {
	t.Helper()
	if got := r.Listener.Requests(); len(got) != 0 {
		t.Errorf("%s made listener requests: %v", what, got)
	}
	if got := r.Socket.Requests(); len(got) != 0 {
		t.Errorf("%s made socket requests: %v", what, got)
	}
	if got := r.Broker.Sessions(); len(got) != 0 {
		t.Errorf("%s traded a credential: %v", what, got)
	}
	if _, err := os.Stat(ran); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s ran envoy.token's command: %s is there (%v)", what, ran, err)
	}
}

func seesEveryContact(t *testing.T, r *envoyopstest.Rig, session *mcp.ClientSession, settings, ran string) {
	t.Helper()
	r.Listener.Script(http.MethodGet, "/v1/sessions", listing(t))
	succeed(t, session, "envoy_sessions", map[string]any{})
	if len(r.Listener.Requests()) == 0 || len(r.Socket.Requests()) == 0 || len(r.Broker.Sessions()) == 0 {
		t.Fatalf("control: a listener call gave listener requests %v, socket requests %v and trades %v; a check that sees none of them shows nothing: UNKNOWN",
			r.Listener.Requests(), r.Socket.Requests(), r.Broker.Sessions())
	}
	none := func(string) (string, bool) { return "", false }
	if err := envoyops.CheckBearer(t.Context(), envoyops.Config{Lookup: none, SettingsPath: settings}); err != nil {
		t.Fatalf("control: resolving the bearer of %s: %v", settings, err)
	}
	if _, err := os.Stat(ran); err != nil {
		t.Fatalf("control: resolving the bearer of %s made no %s (%v), so its absence shows nothing: UNKNOWN", settings, ran, err)
	}
}

type configView struct {
	Path    string          `json:"path"`
	Enabled bool            `json:"enabled"`
	URL     *string         `json:"url"`
	Bearer  json.RawMessage `json:"bearer"`
	Seed    string          `json:"seed"`
	Reason  map[string]any  `json:"reason"`
}

func viewOf(t *testing.T, text string) configView {
	t.Helper()
	var view configView
	if err := json.Unmarshal([]byte(text), &view); err != nil {
		t.Fatalf("envoy_config_get %q: %v", text, err)
	}
	return view
}

func TestConfigGetReadsTheNamedFileAndHoldsNoSecret(t *testing.T) {
	r, own := configRig(t)
	named := settingsFile(t, secretSettings)
	ran := filepath.Join(filepath.Dir(named), "ran")
	session := open(t, r)

	text := succeed(t, session, "envoy_config_get", map[string]any{"config": named})
	for _, secret := range []string{"secret-command-5f2e", "secret-seed-5f2e", "touch ran"} {
		if !strings.Contains(secretSettings, secret) {
			t.Fatalf("the file does not hold %q, so its absence shows nothing: UNKNOWN", secret)
		}
		if strings.Contains(text, secret) {
			t.Errorf("envoy_config_get gave %q of the file: %s", secret, text)
		}
	}
	view := viewOf(t, text)
	if view.Path != named || !view.Enabled || view.URL == nil || *view.URL != "http://listener.test:9020" || view.Seed != "literal" {
		t.Errorf("envoy_config_get of %s = %s; want that file, on, at http://listener.test:9020, with a literal seed", named, text)
	}
	sameJSON(t, "the named file's bearer", string(view.Bearer), `{"source":"envoy.token","kind":"command"}`)
	chosenBy, _ := view.Reason["path"].(string)
	if chosenBy == "" || chosenBy == "ENVOY_CONFIG_FILE" {
		t.Errorf("the named file's reason names %q as what chose it, want the config argument", chosenBy)
	}
	delete(view.Reason, "path")
	reason, err := json.Marshal(view.Reason)
	if err != nil {
		t.Fatal(err)
	}
	sameJSON(t, "the named file's reason", string(reason), `{"file_exists":true,"enabled_by":"envoy.enabled","off":null,"url":"envoy.url"}`)

	served := viewOf(t, succeed(t, session, "envoy_config_get", map[string]any{}))
	if served.Path != own || served.Reason["path"] != "ENVOY_CONFIG_FILE" {
		t.Errorf("envoy_config_get with no config gave %s chosen by %v, want the server's own %s chosen by ENVOY_CONFIG_FILE", served.Path, served.Reason["path"], own)
	}
	untouched(t, r, ran, "envoy_config_get")
	seesEveryContact(t, r, session, named, ran)
}

func TestConfigCheckPassesAValidFileAndListsEachFailedCheck(t *testing.T) {
	r, _ := configRig(t)
	valid := settingsFile(t, secretSettings)
	ran := filepath.Join(filepath.Dir(valid), "ran")
	invalid := settingsFile(t, `{"envoy":{"extra":1,"url":"http://127.0.0.256:9020"}}`)
	session := open(t, r)

	sameJSON(t, "envoy_config_check of a valid file", succeed(t, session, "envoy_config_check", map[string]any{"config": valid}), `{"passed":true,"reasons":[]}`)

	text := fail(t, session, "envoy_config_check", map[string]any{"config": invalid})
	lines := strings.Split(text, "\n")
	if !strings.HasPrefix(lines[0], "CONFIG_INVALID: ") || !strings.Contains(lines[0], invalid) {
		t.Errorf("envoy_config_check of %s: %q, want CONFIG_INVALID naming the file", invalid, text)
	}
	var reasons []string
	for _, line := range lines {
		if reason, ok := strings.CutPrefix(line, "- "); ok {
			reasons = append(reasons, reason)
		}
	}
	if want := []string{"envoy.extra: Unrecognized key", "envoy.url: must be an http or https URL"}; !slices.Equal(reasons, want) {
		t.Errorf("envoy_config_check of %s gave the reasons %q, want %q", invalid, reasons, want)
	}
	if !slices.Contains(lines, "Applied: no") {
		t.Errorf("envoy_config_check of %s: %q, want it to say nothing was applied", invalid, text)
	}
	untouched(t, r, ran, "envoy_config_check")
	seesEveryContact(t, r, session, valid, ran)
}
