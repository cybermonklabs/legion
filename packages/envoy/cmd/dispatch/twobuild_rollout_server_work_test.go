//go:build twobuild

package main

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAServerOfTheReleaseBeforeKeepsItsAnswersInItsOwnWork runs the server's own work of the release before on this release's
// schema: the intake of GitHub's events, the merge window, the merge bot and the outbox. That work is the tables' owner in
// every state, so what can break it is a column, a constraint or a trigger, and not a policy.
func TestAServerOfTheReleaseBeforeKeepsItsAnswersInItsOwnWork(t *testing.T) {
	t.Parallel()
	older := openPreviousBuild(t)
	if _, commit := twoBuildCurrentSource(t); older.commit == commit {
		t.Skipf("%s holds this source's own build", previousBuildVariable)
	}
	var before map[string]string
	h := startMergeBotRuntime(t, "stage", runtimeScenario{Name: "release-before", Failure: "one", EventCI: true, Server: &older,
		BeforePublish: func(h *mergeBotRuntime) { before = rolloutActivity(t, h.database) }})
	h.awaitStaging("the staging with a failed run to end", func(s mergebot.Staging) bool { return !s.EndedAt.IsZero() })
	h.process.call(t, http.MethodGet, "/api/v1/merge-window/repos/"+runtimeRepo+"/tail", "", http.StatusOK)
	// A staging with a failed run merges nothing, and a server keeps the CI runs of merged pull requests alone.
	h.mu.Lock()
	_, refusal, reason := h.squash(0)
	merged := h.pulls[0]
	h.mu.Unlock()
	if refusal != 0 {
		t.Fatalf("merge #%d on GitHub: %d %s", merged.Number, refusal, reason)
	}
	h.publishPullAction(merged, "closed")
	requireRolloutReaches(t, h.database, before, rolloutBotTables)

	message := seededID(t, "a message to a role that nobody holds", h.process.call(t, http.MethodPost, "/api/v1/issues/ACME-1/messages",
		`{"body":"Said to a role that nobody holds."}`, http.StatusCreated))
	migrateSQL(t, h.database, `insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, window_opened_at)
		select id, 'planner', 'ACME-1', type, 1, 'no holder', now() - interval '2 hours' from events
		where issue_key = 'ACME-1' and type = 'message.created' and payload ->> 'id' = $1`, message)
	testwait.Until(t, "the outbox of the release before to post the note that is due", func() (withOutput[int], bool) {
		posted := migrateRead[int](t, h.database, `select count(*) from outbox_role_undelivered_notes where posted_at is not null`)
		return readWith(posted, h.process.Output), posted == 1
	})
	for _, refused := range refusedStatements(h.process.Output.String()) {
		t.Errorf("the release before logs a refused statement: %s", refused)
	}
}
