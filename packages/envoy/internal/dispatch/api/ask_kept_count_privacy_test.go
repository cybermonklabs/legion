package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestAKeptAskCountAnswersOnlyAReaderOfEveryProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const outsider, limited = "count-reader@example.com", "limited-count-reader@example.com"
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	seedMember(t, rig.database, rig.deps, limited, "full", brokerTestProject)
	issue := rig.issue(t, brokerTestProject, "A question cited from two projects", nil)
	opened := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way does the issue go?"})
	requireTaken(t, "open the ask", opened, http.StatusCreated)
	ask := decodeBody[model.Ask](t, opened).ID
	for _, project := range []string{privateTestProject, brokerTestProject} {
		from := rig.issue(t, project, "A citation from "+project, nil)
		cited := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+from+"/comments", map[string]any{"body": "It waits for dispatch://" + issue + "/ask/" + ask + "."})
		requireTaken(t, "cite the ask from "+project, cited, http.StatusCreated)
	}
	requireCounts := func(when string, want map[string]int) {
		t.Helper()
		askCountFill(t, rig.database)
		var stored int
		if err := rig.database.Pool.QueryRow(t.Context(), `select count from backlink_counts where target_kind = 'ask' and target_id = $1`, ask).Scan(&stored); err != nil || stored != 2 {
			t.Fatalf("%s, the kept count is %d (%v), want 2", when, stored, err)
		}
		for login, count := range want {
			read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/asks/"+ask, nil, login)
			requireTaken(t, "read the ask as "+login, read, http.StatusOK)
			if got := askReadCount(t, read.Body.Bytes()); got == nil || *got != count {
				t.Errorf("%s, the ask counts %s references for %s, want %d", when, jsonOf(got), login, count)
			}
		}
	}
	requireCounts("while every project is public", map[string]int{brokerTestPerson: 2, outsider: 2})
	accessFixture{handler: rig.handler, database: rig.database, deps: rig.deps}.makeRestricted(t, limited)
	requireCounts("while every project is public and one person is limited", map[string]int{brokerTestPerson: 2, outsider: 2, limited: 1})
	rig.makePrivate(t)
	requireCounts("once a citing project is private", map[string]int{brokerTestPerson: 2, outsider: 1, limited: 1})
}
