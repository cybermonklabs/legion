//go:build !testhooks

package main

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The production build, the one with no testhooks tag, refuses to start with any of
// dispatchd-test's settings (dispatchdTestSettingNames), naming it by its name; a setting of no
// build that only looks like one (the tests' DISPATCH_TEST_DATABASE_URL, dispatch-ui's
// DISPATCH_TEST_BUILD) is never read, so it is not refused either.
func TestTheProductionBuildRefusesEachTestSetting(t *testing.T) {
	t.Parallel()
	for _, name := range dispatchdTestSettingNames {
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

// baseHookRequests is the 44 test hook requests: each of the base's 16 hooks and of this issue's 6
// hooks at its /api/v1 path and at its /api/v2/_test path. {id} is a document's id, {session_id} a
// session's and {point} a live-write pause point. dispatchd-test answers each 200 or 204, and the
// production build answers each 404.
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
	{http.MethodPost, "/api/v1/_test/reset", `{}`},
	{http.MethodPost, "/api/v2/_test/reset", `{}`},
	{http.MethodPost, "/api/v1/_test/seed/timestamps", `{}`},
	{http.MethodPost, "/api/v2/_test/seed/timestamps", `{}`},
	{http.MethodPost, "/api/v1/_test/seed/issue-metadata", `{}`},
	{http.MethodPost, "/api/v2/_test/seed/issue-metadata", `{}`},
	{http.MethodPost, "/api/v1/_test/seed/comments", `{}`},
	{http.MethodPost, "/api/v2/_test/seed/comments", `{}`},
	{http.MethodPost, "/api/v1/_test/seed/messages", `{}`},
	{http.MethodPost, "/api/v2/_test/seed/messages", `{}`},
	{http.MethodGet, "/api/v1/_test/state?kind=inbox_unread&login=alice", ""},
	{http.MethodGet, "/api/v2/_test/state?kind=inbox_unread&login=alice", ""},
}

// The production build's binary, on Postgres with NATS off, serves no test hook. Started with
// DISPATCH_TEST_HOOKS=1, which the base took to mount its hooks, it refuses to start, naming the
// setting. Started with no DISPATCH_TEST_* setting at all, it answers each of the 44 hook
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
	if len(baseHookRequests) != 44 {
		t.Fatalf("the list holds %d hook requests, want 44: the base's 32 and this issue's 12", len(baseHookRequests))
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
