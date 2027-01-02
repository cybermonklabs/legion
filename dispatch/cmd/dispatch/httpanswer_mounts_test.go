package main

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/accesslog/accesslogtest"
	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
	"github.com/cybermonklabs/legion/dispatch/internal/httpanswer"
	"github.com/cybermonklabs/legion/dispatch/internal/routes"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/logtest"
)

type signedInAnswerIdentity struct{}

func (signedInAnswerIdentity) Login(*http.Request) (string, error) { return "alice@example.com", nil }

func checkMountStall(t *testing.T, handler http.Handler, path string, bound time.Duration) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	mux.Handle("/", handler)
	_, listener := startAnswerServer(t, mux, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: bound}})
	_, _, response, served := openAnswerConnection(t, listener, path, nil)
	if response.StatusCode != 200 {
		t.Fatalf("%s = %d", path, response.StatusCode)
	}
	observation := time.NewTimer(bound + time.Second)
	defer observation.Stop()
	{
		var pending answerWriteStart
		for {
			select {
			case pending = <-served.writes:
				if pending.size < 4096 {
					continue
				}
				select {
				case <-pending.finished:
					continue
				default:
				}
			case <-observation.C:
				t.Fatalf("%s never reached a socket-buffer-filling write", path)
			}
			break
		}
	}
	client := &http.Client{Timeout: time.Second}
	health, err := client.Get("http://" + listener.Addr().String() + "/healthz")
	if err != nil {
		t.Fatalf("health while %s stalls: %v", path, err)
	}
	_ = health.Body.Close()
	client.CloseIdleConnections()
	if health.StatusCode != 200 {
		t.Fatalf("health while %s stalls = %d", path, health.StatusCode)
	}
	select {
	case <-served.closed:
	case <-observation.C:
		t.Fatalf("%s stayed open beyond its whole-answer bound", path)
	}
	if _, err := io.Copy(io.Discard, response.Body); err == nil {
		t.Fatalf("%s supplied its complete oversized answer", path)
	}
}

func requireCutRow(t *testing.T, logged *logtest.Buffer, path string) {
	t.Helper()
	var rows []string
	for _, row := range accesslogtest.Lines(logged.String()) {
		if strings.Contains(row, "path="+path+" ") {
			rows = append(rows, row)
		}
	}
	if len(rows) != 1 || !strings.Contains(rows[0], "cut=write_deadline") || !strings.Contains(rows[0], "aborted=true") || !strings.Contains(rows[0], "status=200") || strings.Contains(rows[0], "status=499") || !strings.Contains(rows[0], "write_ms=") {
		t.Fatalf("%s final row = %v", path, rows)
	}
}

func TestHTTPAnswerCutsRegisteredRoutesAndDashboard(t *testing.T) {
	t.Parallel()
	const bound = 2 * time.Second
	database := storetest.Open(t)
	built, err := appContextFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database})
	if err != nil {
		t.Fatal(err)
	}
	deps := built.APIDeps()
	deps.Identity = signedInAnswerIdentity{}
	deps.WhoamiOrigins = []string{strings.Repeat("x", 512<<10)}
	logged := &logtest.Buffer{}
	deps.Logger = slog.New(slog.NewTextHandler(logged, nil))
	if _, err := database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('WIDE', $1, 'alice@example.com')`,
		strings.Repeat("x", 512<<10)); err != nil {
		t.Fatal(err)
	}
	register := func(deps core.Deps) (http.Handler, api.Background) {
		mux := http.NewServeMux()
		background := api.Register(mux, t.Context(), deps)
		t.Cleanup(background.Wait)
		return mux, background
	}
	stored, _ := register(deps)
	deps.Store = nil
	storeless, background := register(deps)
	if err := background.PrepareOpenAPI(); err != nil {
		t.Fatal(err)
	}
	for path, handler := range map[string]http.Handler{
		"/api/v1/projects": stored, "/api/v2/projects": stored,
		"/api/v1/whoami": storeless, requestkit.OpenAPIV2Path: storeless,
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			checkMountStall(t, handler, path, bound)
			requireCutRow(t, logged, path)
		})
	}
	dist := t.TempDir()
	if err := os.WriteFile(filepath.Join(dist, "large.bin"), bytes.Repeat([]byte("x"), 512<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dist, "index.html"), []byte("<html><head></head><body>dashboard</body></html>"), 0o600); err != nil {
		t.Fatal(err)
	}
	router := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database, WebDistDir: dist})
	t.Run("/large.bin", func(t *testing.T) {
		t.Parallel()
		checkMountStall(t, router, "/large.bin", bound)
	})
}
