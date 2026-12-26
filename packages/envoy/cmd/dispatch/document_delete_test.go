package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/metrics"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_DOCUMENT_DELETE_FILE": TestConfigCheckAcceptsAFlagFileThatDoesNotExistYet,
})

func TestConfigCheckAcceptsAFlagFileThatDoesNotExistYet(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-mounted-yet")
	const setting = "DISPATCH_DOCUMENT_DELETE_FILE"
	boot, _, problems := collectConfig(bootEnvironment(map[string]string{setting: " " + path + " "}), []string{setting})
	if len(problems) != 0 {
		t.Fatalf("config check reported %+v for a flag file that does not exist yet", problems)
	}
	if got := appContextOptions(boot, routes.AppContextOptions{}).DocumentDeleteFile; got != path {
		t.Errorf("API flag file = %q, want %q", got, path)
	}
	if got := documentDeps(boot, "", docs.Deps{}).DocumentDeleteFile; got != path {
		t.Errorf("document service flag file = %q, want %q", got, path)
	}
}

func TestHealthzReportsTheFlag(t *testing.T) {
	t.Parallel()
	handlerFor := func(path string) http.Handler {
		return dispatchHandler(http.NewServeMux(), metrics.New(), nil, nil, clock.Deadline{}, natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil, path)
	}
	check := func(handler http.Handler, input, want string) {
		t.Helper()
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var health struct {
			DocumentDelete string `json:"document_delete"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &health); err != nil {
			t.Fatalf("decode health response: %v", err)
		}
		if health.DocumentDelete != want {
			t.Errorf("with flag %q, /healthz document_delete = %q, want %q", input, health.DocumentDelete, want)
		}
	}
	check(handlerFor(""), "unset path", "off")

	path := filepath.Join(t.TempDir(), "flag")
	boot := resolveWith(t, map[string]string{"DISPATCH_DOCUMENT_DELETE_FILE": path})
	handler := handlerFor(boot.DocumentDeleteFile)
	for _, tt := range []struct{ input, want string }{
		{"off", "off"}, {"project:SDCHECK\n", "project:SDCHECK"}, {"on", "on"}, {"maybe", "invalid"},
	} {
		if err := os.WriteFile(path, []byte(tt.input), 0600); err != nil {
			t.Fatal(err)
		}
		check(handler, tt.input, tt.want)
	}

	replacement := path + ".next"
	if err := os.WriteFile(replacement, []byte("project:SDCHECK\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	check(handler, "new file at the same path", "project:SDCHECK")
}
