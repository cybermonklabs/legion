//go:build !testhooks

package main

import (
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The production build, the one with no testhooks tag, refuses to start with any of
// dispatchd-test's settings, the base's DISPATCH_TEST_* settings (baseTestSettingNames) and the
// later ones (laterTestSettingNames), naming it by its name; a setting of no build that only looks
// like one (the tests' DISPATCH_TEST_DATABASE_URL, dispatch-ui's DISPATCH_TEST_BUILD) is never
// read, so it is not refused either.
func TestTheProductionBuildRefusesEachTestSetting(t *testing.T) {
	t.Parallel()
	for _, name := range everyTestSettingName() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			want := name + " is a setting of dispatchd-test, the build with -tags testhooks, and this build refuses it"
			if _, err := resolveBootConfig(bootEnvironment(map[string]string{name: "1"})); err == nil || err.Error() != want {
				t.Errorf("%s=1: resolveBootConfig answered %v, want the refusal %q", name, err, want)
			}
		})
	}
	for _, name := range []string{"DISPATCH_TEST_DATABASE_URL", "DISPATCH_TEST_BUILD"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			environment := signInEnvironment(map[string]string{name: "postgres://test@127.0.0.1:1/never-read"})
			read := readSettings(func(variable string) (string, bool) {
				if variable == name {
					t.Errorf("the settings read looked %s up: it is no setting of either build", name)
				}
				value, set := environment[variable]
				return value, set
			})
			if _, err := resolveBootConfig(read); err != nil {
				t.Errorf("%s set: resolveBootConfig refused the start: %v", name, err)
			}
		})
	}
}

// baseHookRequests is the 32 test hook requests: each of the 16 hooks at its /api/v1 path and at
// its /api/v2/_test path. {id} is a document's id, {session_id} a session's and {point} a
// live-write pause point. dispatchd-test answers each 200 or 204, and the production build answers
// each 404.
var baseHookRequests = []struct{ method, path, body string }{
	{http.MethodPost, "/api/v1/agents/{session_id}/stream/_test/publish", `{"v":1,"text":"w1"}`},
	{http.MethodGet, "/api/v1/artifacts/_test/rooms", ""},
	{http.MethodGet, "/api/v1/artifacts/{id}/_test/ask-attributes", ""},
	{http.MethodGet, "/api/v1/artifacts/{id}/_test/room-counters", ""},
	{http.MethodPost, "/api/v1/artifacts/{id}/_test/hold-persistence", `{"duration":"50ms"}`},
	{http.MethodPut, "/api/v1/artifacts/{id}/_test/live-write-pauses/{point}", ""},
	{http.MethodGet, "/api/v1/artifacts/{id}/_test/live-write-pauses/{point}?wait=25ms", ""},
	{http.MethodDelete, "/api/v1/artifacts/{id}/_test/live-write-pauses/{point}", ""},
	{http.MethodPost, "/api/v1/artifacts/_test/quiesce", ""},
	{http.MethodPost, "/api/v1/live/_test/disconnect", ""},
	{http.MethodPost, "/api/v1/live/_test/rotate", ""},
	{http.MethodGet, "/api/v1/messages/_test/queued", ""},
	{http.MethodPost, "/api/v1/settings/new-issue/_test", `{"label":"w1","session":""}`},
	{http.MethodPost, "/api/v1/writes/_test/slow", `{"method":"POST","path":"/api/v1/issues","delay_ms":0}`},
	{http.MethodPost, "/api/v2/_test/agents/{session_id}/stream/publish", `{"v":1,"text":"w1"}`},
	{http.MethodGet, "/api/v2/_test/artifacts/rooms", ""},
	{http.MethodGet, "/api/v2/_test/artifacts/{id}/ask-attributes", ""},
	{http.MethodGet, "/api/v2/_test/artifacts/{id}/room-counters", ""},
	{http.MethodPost, "/api/v2/_test/artifacts/{id}/hold-persistence", `{"duration":"50ms"}`},
	{http.MethodPut, "/api/v2/_test/artifacts/{id}/live-write-pauses/{point}", ""},
	{http.MethodGet, "/api/v2/_test/artifacts/{id}/live-write-pauses/{point}?wait=25ms", ""},
	{http.MethodDelete, "/api/v2/_test/artifacts/{id}/live-write-pauses/{point}", ""},
	{http.MethodPost, "/api/v2/_test/artifacts/quiesce", ""},
	{http.MethodPost, "/api/v2/_test/live/disconnect", ""},
	{http.MethodPost, "/api/v2/_test/live/rotate", ""},
	{http.MethodGet, "/api/v2/_test/messages/queued", ""},
	{http.MethodPost, "/api/v2/_test/settings/new-issue", `{"label":"w1","session":""}`},
	{http.MethodPost, "/api/v2/_test/writes/slow", `{"method":"POST","path":"/api/v1/issues","delay_ms":0}`},
	{http.MethodPost, "/api/v1/artifacts/{id}/_test/newer-content", ""},
	{http.MethodPost, "/api/v1/artifacts/{id}/_test/outside-schema", ""},
	{http.MethodPost, "/api/v2/_test/artifacts/{id}/newer-content", ""},
	{http.MethodPost, "/api/v2/_test/artifacts/{id}/outside-schema", ""},
}

// The production build's binary, on Postgres with NATS off, serves no test hook. Started with
// DISPATCH_TEST_HOOKS=1, which the base took to mount its hooks, it refuses to start, naming the
// setting. Started with no DISPATCH_TEST_* setting at all, it answers each of the base's 32 hook
// requests 404, and its boot log says the agent conversation relay is off and a targeted message
// to a session no store holds fails: the twins of the in-process stream and recorder dispatchd-test
// serves (testHookAgentStream, testHookAgentPublisher) answer nil.
func TestTheProductionBuildServesNoHook(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-dispatch")
	databaseURL := storetest.Open(t).Pool.Config().ConnString()
	// startDispatchProcessWith gives every process the two horizon settings; Without: horizon
	// leaves the first start with DISPATCH_TEST_HOOKS=1 as its only DISPATCH_TEST_* setting, and
	// the second start with none.
	horizon := []string{"DISPATCH_TEST_HORIZON_STALL_AFTER", "DISPATCH_TEST_HORIZON_WARN_EVERY"}

	refused := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: binary, Without: horizon})
	refused.WaitExit(t, "its start with DISPATCH_TEST_HOOKS=1")
	if code := refused.Cmd.ProcessState.ExitCode(); code == 0 || !strings.Contains(refused.Output.String(), "DISPATCH_TEST_HOOKS is a setting of dispatchd-test") {
		t.Fatalf("started with DISPATCH_TEST_HOOKS=1, the production build exited %d, want a refusal naming the setting:\n%s", code, refused.Output.String())
	}

	process := startDispatchProcessWith(t, databaseURL, dispatchOptions{Binary: binary, Without: append(horizon, "DISPATCH_TEST_HOOKS")})
	for _, variable := range process.Cmd.Env {
		if strings.HasPrefix(variable, "DISPATCH_TEST_") {
			t.Fatalf("the production build was started with %s, want no DISPATCH_TEST_* setting", variable)
		}
	}
	process.waitHealthy(t)
	process.createProject(t, "HOOK", "Hook probe")
	_, artifactID := process.createIssueIn(t, "HOOK", "Hook seed issue", "# Seed\n\nHook probe document.\n")
	placed := strings.NewReplacer("{id}", artifactID, "{session_id}", "11111111-1111-4111-8111-111111111111", "{point}", "after-commit")
	if len(baseHookRequests) != 32 {
		t.Fatalf("the list holds %d hook requests, want the base's 32", len(baseHookRequests))
	}
	for _, request := range baseHookRequests {
		path := placed.Replace(request.path)
		if answer := process.send(t, request.method, path, request.body, asUser(dispatchTestLogin)); answer.status != http.StatusNotFound {
			t.Errorf("%s %s answered %s, want 404: the production build serves no test hook", request.method, path, answer)
		}
	}
	for _, line := range []string{
		"dispatch: agent conversation relay off: it needs NATS",
		"dispatch: a targeted message to a session no store holds fails: queueing it needs NATS",
	} {
		if !strings.Contains(process.Output.String(), line) {
			t.Errorf("the production build's boot log holds no %q:\n%s", line, process.Output.String())
		}
	}
}

// envoyModule is the module path of packages/envoy (go.mod).
const envoyModule = "github.com/sjawhar/envoy"

// The production build links no test-support package: no package of this module that `go list
// -deps` lists for ./cmd/dispatch, untagged, is docs/crafted, docs/docstest, or a package one of
// whose path elements ends in "test" (pmdoc/pmdoctest/crafted's pmdoctest among them). The
// sub-tests are the negative control: the same check over a listing of a build that linked
// docs/crafted (testdata/base-deps.txt), and rows that exercise every rule of testSupportPackages.
func TestTheProductionBuildLinksNoTestSupportPackage(t *testing.T) {
	t.Parallel()
	list := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", "./cmd/dispatch")
	list.Dir = filepath.Join("..", "..")
	var problems strings.Builder
	list.Stderr = &problems
	listing, err := list.Output()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/dispatch: %v\n%s", err, problems.String())
	}
	if !slices.Contains(strings.Fields(string(listing)), envoyModule+"/cmd/dispatch") {
		t.Fatalf("go list -deps ./cmd/dispatch listed no %s/cmd/dispatch, so this check read nothing:\n%s", envoyModule, listing)
	}
	for _, name := range testSupportPackages(string(listing)) {
		t.Errorf("the production build links %s, a test-support package", name)
	}

	t.Run("the base's listing names docs/crafted", func(t *testing.T) {
		base, err := os.ReadFile(filepath.Join("testdata", "base-deps.txt"))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{envoyModule + "/internal/dispatch/docs/crafted"}
		if got := testSupportPackages(string(base)); !slices.Equal(got, want) {
			t.Errorf("the check over the base's listing names %q, want %q", got, want)
		}
	})

	t.Run("every rule of testSupportPackages", func(t *testing.T) {
		listing := strings.Join([]string{
			envoyModule + "/internal/dispatch/docs",
			envoyModule + "/internal/dispatch/docs/crafted",
			envoyModule + "/internal/dispatch/docs/docstest",
			envoyModule + "/internal/dispatch/pmdoc/pmdoctest/crafted",
			"example.com/other/pkgtest",
		}, "\n") + "\n"
		want := []string{
			envoyModule + "/internal/dispatch/docs/crafted",
			envoyModule + "/internal/dispatch/docs/docstest",
			envoyModule + "/internal/dispatch/pmdoc/pmdoctest/crafted",
		}
		if got := testSupportPackages(listing); !slices.Equal(got, want) {
			t.Errorf("testSupportPackages named %q, want %q", got, want)
		}
	})
}

// testSupportPackages names each package of this module that listing, one import path a line,
// holds and that is test support: docs/crafted, docs/docstest, or one any of whose path elements
// ends in "test". A line of another module is not read.
func testSupportPackages(listing string) []string {
	var named []string
	for line := range strings.Lines(listing) {
		path := strings.TrimSpace(line)
		within, ours := strings.CutPrefix(path, envoyModule+"/")
		if !ours {
			continue
		}
		if strings.HasSuffix(path, "/docs/crafted") || strings.HasSuffix(path, "/docs/docstest") ||
			slices.ContainsFunc(strings.Split(within, "/"), func(element string) bool { return strings.HasSuffix(element, "test") }) {
			named = append(named, path)
		}
	}
	return named
}
