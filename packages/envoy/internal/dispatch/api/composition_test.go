package api_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	frozenRoute = "GET /api/v1"
	frozenKey   = api.HandlerKey("scratch.index")
)

// frozenBy is a module that handles the frozen route by answering its own server's
// Deps.NewIssueLabel.
func frozenBy(name string) app.Module {
	return app.Module{Name: name, Build: func(deps api.Deps) app.Built {
		return app.Built{Frozen: map[api.HandlerKey]http.HandlerFunc{
			frozenKey: func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, deps.NewIssueLabel) },
		}}
	}}
}

// TestEachServerServesItsOwnFrozenHandler: a frozen /api/v1 row is served by the handler that the
// module bound to its key when it was built for that server, so two servers of one process each
// answer from their own dependencies.
func TestEachServerServesItsOwnFrozenHandler(t *testing.T) {
	t.Parallel()
	modules := append(app.Modules(), frozenBy("scratch"))
	names := []string{"the first server", "the second server"}
	var servers []app.Composition
	// Both are built before either mounts, so a handler that one server shares with the other
	// answers for the wrong one.
	for _, name := range names {
		servers = append(servers, app.Build(modules, api.WithFrozenHandlerKey(t, api.Deps{NewIssueLabel: name}, frozenRoute, frozenKey)))
	}
	for index, server := range servers {
		mux := http.NewServeMux()
		testcleanup.Add(t, server.Mount(mux, t.Context()).Wait)
		method, path, _ := strings.Cut(frozenRoute, " ")
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), method, path, nil))
		if response.Code != http.StatusOK || response.Body.String() != names[index] {
			t.Errorf("%s of %s answered %d %q, want 200 and its own handler's %q", frozenRoute, names[index], response.Code, response.Body.String(), names[index])
		}
	}
}

// TestTheServerRefusesAHandlerKeyThatDoesNotBindOneModuleToOneRow: a server does not start with a
// frozen row that no module handles, a key that two modules bind, or a key that no frozen row
// names, and its refusal names the key.
func TestTheServerRefusesAHandlerKeyThatDoesNotBindOneModuleToOneRow(t *testing.T) {
	t.Parallel()
	frozen := api.WithFrozenHandlerKey(t, api.Deps{}, frozenRoute, frozenKey)
	unhandled := app.Module{Name: "scratch", Build: func(api.Deps) app.Built {
		return app.Built{Frozen: map[api.HandlerKey]http.HandlerFunc{frozenKey: nil}}
	}}
	for _, refused := range []struct {
		why     string
		modules []app.Module
		deps    api.Deps
		want    string
	}{
		{"a frozen row whose key no module binds", app.Modules(), frozen,
			"v1legacy: GET /api/v1 names the handler key scratch.index, which no module binds"},
		{"a key two modules bind", append(app.Modules(), frozenBy("scratch"), frozenBy("other")), frozen,
			"the handler key scratch.index is bound by scratch and by other"},
		{"a key no frozen row names", append(app.Modules(), frozenBy("scratch")), api.Deps{},
			"scratch binds the handler key scratch.index, which no frozen row names"},
		{"a key bound to a nil handler", append(app.Modules(), unhandled), frozen,
			"v1legacy: GET /api/v1 has no handler"},
	} {
		t.Run(refused.why, func(t *testing.T) {
			if refusal := startRefusalOf(t, refused.modules, refused.deps); !strings.Contains(refusal, refused.want) {
				t.Errorf("the server's start refused %q, want it to hold %q", refusal, refused.want)
			}
		})
	}
}

// startRefusalOf is what the server composed over modules refuses to start with, and "" where it
// starts.
func startRefusalOf(t *testing.T, modules []app.Module, deps api.Deps) (refusal string) {
	t.Helper()
	defer func() {
		if recovered := recover(); recovered != nil {
			words, worded := recovered.(string)
			if !worded {
				t.Fatalf("the server's start panicked with %v, want a refusal in words", recovered)
			}
			refusal = words
		}
	}()
	background := app.MountModules(modules)(http.NewServeMux(), t.Context(), deps)
	testcleanup.Add(t, background.Wait)
	return ""
}
