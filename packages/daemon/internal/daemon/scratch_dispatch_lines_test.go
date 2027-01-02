package daemon

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchlog"
)

func readScratchDispatchLines(t *testing.T, fixture string) (output, listening, request string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "scratch-dispatch-lines", fixture))
	if err != nil {
		t.Fatal(err)
	}
	output = strings.ReplaceAll(string(raw), "curl/8.14.1", "legion-daemon/(devel)")
	for line := range strings.Lines(output) {
		if strings.Contains(line, "dispatch: listening") {
			listening = line
		} else if request == "" && strings.Contains(line, "dispatch: request") {
			request = line
		}
	}
	return output, listening, request
}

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
			output, listening, request := readScratchDispatchLines(t, form.fixture)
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

func TestTheScratchDispatchAccessLineIsReadInTheCloudFormAlone(t *testing.T) {
	t.Parallel()
	for _, older := range []string{"text.stderr", "slog-json.stderr"} {
		output, _, _ := readScratchDispatchLines(t, older)
		if got, found := accessLogLine(output, http.MethodGet, "/api/v1/whoami"); found {
			t.Errorf("%s: selected an access line in a form this checkout's server does not write:\n%s", older, got.Raw)
		}
	}
	output, _, request := readScratchDispatchLines(t, "json.stderr")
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

func legacyReportPuts(output, issue string) []dispatchlog.Line {
	prefix := "/api/v2/issues/" + issue + "/runs/"
	var puts []dispatchlog.Line
	for _, line := range dispatchlog.ServerLines(output) {
		method, _ := line.Field("method")
		path, _ := line.Field("path")
		if line.Message == "dispatch: request" && method == http.MethodPut &&
			strings.HasPrefix(path, prefix) && strings.HasSuffix(path, "/report") {
			puts = append(puts, line)
		}
	}
	return puts
}

func TestTheV34ProofReadsEveryReportPut(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "scratch-dispatch-lines", "json.stderr"))
	if err != nil {
		t.Fatal(err)
	}
	const report = "/api/v2/issues/LEGION-1/runs/00000000-0000-4000-8000-000000001234/report"
	first := strings.NewReplacer(`"method":"GET"`, `"method":"PUT"`, `"path":"/api/v1/whoami"`, `"path":"`+report+`"`,
		`"route":"/api/v1/whoami"`, `"route":"unmatched"`).Replace(string(raw))
	second := strings.Replace(first, "000000001234/report", "000000005678/report", 1)
	puts := legacyReportPuts(string(raw)+first+second, "LEGION-1")
	if len(puts) != 2 || !strings.Contains(first, puts[0].Raw+"\n") || !strings.Contains(second, puts[1].Raw+"\n") {
		t.Fatalf("read %+v, want the two report PUTs of\n%s%s", puts, first, second)
	}
	if path, _ := puts[0].Field("path"); path != report {
		t.Errorf("the first PUT's path reads %q, want %s", path, report)
	}
	for _, change := range [][2]string{
		{`"message":"dispatch: request"`, `"message":"dispatch: requested"`},
		{`"method":"PUT"`, `"method":"GET"`},
		{`issues/LEGION-1/`, `issues/LEGION-11/`},
		{`000000001234/report"`, `000000001234"`},
		{`"message":"dispatch: request"`, `"msg":"dispatch: request"`},
	} {
		other := strings.Replace(first, change[0], change[1], 1)
		if other == first {
			t.Fatalf("the captured lines hold no %s", change[0])
		}
		if got := legacyReportPuts(other, "LEGION-1"); len(got) != 0 {
			t.Errorf("read %+v from a line that is no report PUT of the issue (%s -> %s)", got, change[0], change[1])
		}
	}
}
