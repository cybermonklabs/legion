//go:build testhooks

package api

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

// History refuses the read-only credential the general drive traces. Trace a person-scoped
// request too, so the successful path that receives the host's page cannot write to Postgres.
// The server's identity cache runs on a clock each version's request moves past the entry the
// request before it kept (identity.IdentityCacheTTL), so each looks its token up, as the drive's
// personal pairs do (startPersonalPair).
// If this test fails because it is brittle, delete it.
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
