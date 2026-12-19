//go:build testhooks

package api

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"maps"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// History refuses the read-only credential the general drive traces. Trace a person-scoped
// request too, so the successful path that receives the host's page cannot write to Postgres.
// The server's identity cache runs on a clock each version's request moves past the entry the
// request before it kept (identity.IdentityCacheTTL), so each looks its token up, as the drive's
// personal pairs do (startPersonalPair).
func TestAgentStreamHistoryWritesNothingToPostgres(t *testing.T) {
	t.Parallel()
	const page = `{"v":1,"kind":"history","session_id":"` + plannerSessionID + `","frames":[{"kind":"message","seq":1}],"earlier":"older"}`
	source := agentstream.NewMemory()
	source.SetHistory(plannerSessionID, "cursor", agentstream.Frame(page))
	world := &driveWorld{raw: storetest.Open(t), tracer: &poolStatements{}, entries: clocktest.New(time.Now())}
	world.rig = newBrokerTokenRigOn(t, testServerOptions{store: world.raw, tracer: world.tracer, agentStream: source, identityCache: identity.NewCache(world.entries)})
	world.rig.served.readWorkers = &duty.Work{}
	world.tracer.waitWork = world.waitReadWork
	viewer := personalSend("a person-scoped token", personalTokenHolding(t, world.raw, model.ScopePerson))
	world.tracer.settle(t, "before requesting history")

	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			target := "/api/" + version + agentHistoryPath + "?before=cursor"
			world.entries.Advance(identity.IdentityCacheTTL)
			var answer *httptest.ResponseRecorder
			statements := world.tracer.window(t, target, 0, func() {
				answer = world.rig.serve(viewer.request(t, target))
			})
			requireHistoryPage(t, answer, page)
			if !holdsStatement(statements, agentTokenLookup) {
				t.Fatalf("the window did not trace the request's credential lookup:\n%s", statementList(statements))
			}
			for _, statement := range statements {
				if statement.readable && (len(statement.writes) == 0 ||
					len(statement.writes) == 1 && lastUsedUpdate.MatchString(statement.sql)) {
					continue
				}
				t.Errorf("the history request ran a statement that was not a read or the credential's last-use update: %s", statement.sql)
			}
		})
	}
}

// testHookRead is why a test hook's read reads nothing: it reads this process's memory.
const testHookRead = "a test hook, it reads this process's memory and no row"

// documentHookRead is why a document test hook's read reads nothing and answers 404: the rig's
// document service is built without its test hooks (newRegisteredTestServer), so the hook
// answers TEST_HOOKS_OFF from memory, to the read-only credential and its writer alike.
const documentHookRead = "a document test hook on a document service built without its hooks, it answers TEST_HOOKS_OFF from memory"

// The drives of the test hooks' GET rows, which only the testhooks build mounts: each at its
// /api/v1 path, and at its /api/v2/_test path with the same drive (read_class_drive_v2_test.go
// copies the other rows of readRowDrives so).
func init() {
	hooks := map[string]rowDrive{
		"GET /api/v1/artifacts/_test/rooms": {target: "/api/v1/artifacts/_test/rooms", fromMemory: testHookRead},
		"GET /api/v1/artifacts/_test/schema-rechecks": {target: "/api/v1/artifacts/_test/schema-rechecks",
			fromMemory: testHookRead, status: http.StatusNotFound},
		"GET /api/v1/artifacts/{id}/_test/ask-attributes": {target: "/api/v1/artifacts/$spec/_test/ask-attributes",
			fromMemory: documentHookRead, status: http.StatusNotFound},
		"GET /api/v1/artifacts/{id}/_test/room-counters": {target: "/api/v1/artifacts/$spec/_test/room-counters",
			fromMemory: documentHookRead, status: http.StatusNotFound},
		"GET /api/v1/artifacts/{id}/_test/yjs-state": {target: "/api/v1/artifacts/$spec/_test/yjs-state",
			fromMemory: documentHookRead, status: http.StatusNotFound},
		"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}": {target: "/api/v1/artifacts/$spec/_test/live-write-pauses/after-commit?wait=100ms",
			fromMemory: documentHookRead, status: http.StatusNotFound},
		"GET /api/v1/messages/_test/queued": {target: "/api/v1/messages/_test/queued", fromMemory: testHookRead},
		"GET /api/v1/github/_test/authority": {
			target:    "/api/v1/github/_test/authority?kind=generation&repository=acme/widgets",
			statement: statementOf(`\bfrom\s+github_repository_generations\s+where\s+repository\b`),
		},
		"GET /api/v1/issues/_test/task-progress-worker": {target: "/api/v1/issues/_test/task-progress-worker",
			fromMemory: documentHookRead, status: http.StatusNotFound},
	}
	maps.Copy(readRowDrives, hooks)
	copyRead("/_test/artifacts/rooms", "/artifacts/_test/rooms", "/_test/artifacts/rooms")
	copyRead("/_test/artifacts/schema-rechecks", "/artifacts/_test/schema-rechecks", "/_test/artifacts/schema-rechecks")
	copyRead("/_test/artifacts/{id}/ask-attributes", "/artifacts/{id}/_test/ask-attributes", "/_test/artifacts/$spec/ask-attributes")
	copyRead("/_test/artifacts/{id}/room-counters", "/artifacts/{id}/_test/room-counters", "/_test/artifacts/$spec/room-counters")
	copyRead("/_test/artifacts/{id}/live-write-pauses/{point}", "/artifacts/{id}/_test/live-write-pauses/{point}", "/_test/artifacts/$spec/live-write-pauses/after-commit?wait=100ms")
	copyRead("/_test/artifacts/{id}/yjs-state", "/artifacts/{id}/_test/yjs-state", "/_test/artifacts/$spec/yjs-state")
	copyRead("/_test/messages/queued", "/messages/_test/queued", "/_test/messages/queued")
	copyRead("/_test/github/authority", "/github/_test/authority", "/_test/github/authority?kind=generation&repository=acme/widgets")
	copyRead("/_test/issues/task-progress-worker", "/issues/_test/task-progress-worker", "/_test/issues/task-progress-worker")
}
