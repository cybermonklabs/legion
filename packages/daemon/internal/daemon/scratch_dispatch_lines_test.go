package daemon

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheScratchDispatchLinesAreReadInBothForms(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name, fixture, addr string
	}{
		{"text", "text.stderr", "127.0.0.1:17431"},
		{"slog-json", "slog-json.stderr", "127.0.0.1:17431"},
		{"cloud-json", "json.stderr", "127.0.0.1:17491"},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile(filepath.Join("testdata", "scratch-dispatch-lines", form.fixture))
			if err != nil {
				t.Fatal(err)
			}
			output := string(raw)
			output = strings.ReplaceAll(output, "curl/8.14.1", "legion-daemon/(devel)")
			var listening, request string
			for line := range strings.Lines(output) {
				if strings.Contains(line, "dispatch: listening") {
					listening = line
				} else if request == "" && strings.Contains(line, "dispatch: request") {
					request = line
				}
			}
			if !scratchDispatchListening(output, form.addr) {
				t.Fatalf("the captured listening address %s was not selected:\n%s", form.addr, output)
			}
			for _, refused := range []struct {
				name, output, addr string
			}{
				{"another bound port", output, "127.0.0.1:1749"},
				{"message suffix", strings.ReplaceAll(listening, "dispatch: listening", "dispatch: listening elsewhere"), form.addr},
				{"message prefix", strings.ReplaceAll(listening, "dispatch: listening", "not dispatch: listening"), form.addr},
				{"partial line", strings.TrimSuffix(listening, "\n"), form.addr},
				{"request only", request, form.addr},
			} {
				t.Run(refused.name, func(t *testing.T) {
					if scratchDispatchListening(refused.output, refused.addr) {
						t.Fatalf("selected an unrelated or incomplete listening line:\n%s", refused.output)
					}
				})
			}
			if form.name == "cloud-json" {
				checkScratchDispatchAccessLine(t, output, request)
			} else if got, found := accessLogLine(output, http.MethodGet, "/api/v1/whoami"); found {
				t.Fatalf("selected an access line in a form this checkout's server does not write:\n%s", got.Raw)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v2" {
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			if response, err := pollClient.Get(server.URL + scratchDispatchIndex); err != nil {
				t.Fatal(err)
			} else {
				response.Body.Close()
				if response.StatusCode != http.StatusOK {
					t.Fatalf("the HTTP control answered %d", response.StatusCode)
				}
			}
			for _, unready := range []string{request, strings.ReplaceAll(listening, "dispatch: listening", "dispatch: listening elsewhere")} {
				if scratchDispatchReady(unready, form.addr, server.URL+scratchDispatchIndex) {
					t.Fatalf("HTTP readiness bypassed the listening gate:\n%s", unready)
				}
			}
			if !scratchDispatchReady(output, form.addr, server.URL+scratchDispatchIndex) {
				t.Fatal("matching listening line and ready HTTP endpoint did not make startup ready")
			}
		})
	}
}

func checkScratchDispatchAccessLine(t *testing.T, output, request string) {
	t.Helper()
	line, found := accessLogLine(output, http.MethodGet, "/api/v1/whoami")
	if !found {
		t.Fatalf("no exact request selected:\n%s", output)
	}
	if err := checkScratchDispatchUserAgent(line); err != nil {
		t.Fatal(err)
	}
	roleSet, found := accessLogLine(output, http.MethodPut, "/api/v2/issues/ACME-1/role-holder-session-set")
	if !found {
		t.Fatalf("the request whose user agent quotes a path was not selected by its own:\n%s", output)
	}
	for name, want := range map[string]string{
		"route":      "/api/v2/issues/{key}/role-holder-session-set",
		"caller":     "legion-daemon:ACME",
		"status":     "200",
		"user_agent": "probe status=500 path=/x",
	} {
		if got, _ := roleSet.Field(name); got != want {
			t.Errorf("the request's %s = %q, want %q:\n%s", name, got, want, roleSet.Raw)
		}
	}
	for _, refused := range []struct {
		name, output, method, path string
	}{
		{"path quoted in a user agent", output, http.MethodPut, "/x"},
		{"another message whose user agent quotes the request's", output, http.MethodPut, "/api/v2/issues/ACME-2/role-holder-session-set"},
		{"request suffix", strings.ReplaceAll(request, "dispatch: request", "dispatch: request closed by its client"), http.MethodGet, "/api/v1/whoami"},
		{"request prefix", strings.ReplaceAll(request, "dispatch: request", "not dispatch: request"), http.MethodGet, "/api/v1/whoami"},
		{"other method", output, http.MethodPost, "/api/v1/whoami"},
		{"method prefix", output, "GE", "/api/v1/whoami"},
		{"other path", output, http.MethodGet, "/api/v1/projects"},
		{"path prefix", output, http.MethodGet, "/api/v1/who"},
		{"partial request", strings.TrimSuffix(request, "\n"), http.MethodGet, "/api/v1/whoami"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			if got, found := accessLogLine(refused.output, refused.method, refused.path); found {
				t.Fatalf("selected an unrelated or incomplete access line:\n%s", got.Raw)
			}
		})
	}
	wrongAgent := strings.ReplaceAll(request, "legion-daemon/(devel)", "another-client/(devel)")
	line, found = accessLogLine(wrongAgent, http.MethodGet, "/api/v1/whoami")
	if !found {
		t.Fatalf("the request must select before its user agent is checked:\n%s", wrongAgent)
	}
	if err := checkScratchDispatchUserAgent(line); err == nil {
		t.Fatalf("accepted the wrong user agent:\n%s", line.Raw)
	}
}
