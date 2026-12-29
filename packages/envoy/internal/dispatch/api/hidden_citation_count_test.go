package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAnAskCountsAHiddenProjectsCommentForItsReadersAlone: comments of a visible and of a hidden project cite one visible ask.
// A reader of every project is answered the kept count and everybody else the live one, so the second reader, who sees the
// citing project and misses another, holds the live count to the hidden comment.
func TestAnAskCountsAHiddenProjectsCommentForItsReadersAlone(t *testing.T) {
	t.Parallel()
	const member, outsider, keeper, kept = "count-member@example.com", "count-outsider@example.com", "count-keeper@example.com", "KEPT"
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "A question cited from two projects", nil)
	ask := createReferenceAPIAsk(t, rig.handler, issue, "Which way does the issue go?").ID
	for _, project := range []string{brokerTestProject, privateTestProject} {
		from := rig.issue(t, project, "A citation from "+project, nil)
		createReferenceAPIComment(t, rig.handler, from, "It waits for dispatch://"+issue+"/ask/"+ask+".")
	}
	requireCounts := func(when string, want map[string]int) {
		t.Helper()
		for login, count := range want {
			for _, path := range []string{
				"/api/v1/asks/" + ask, "/api/v2/asks/" + ask, "/api/v2/asks", "/api/v1/inbox", "/api/v2/me/inbox", "/api/v1/issues/" + issue + "/asks",
				"/api/v1/issues/" + issue,
			} {
				answer := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
				requireTaken(t, login+" reads "+path, answer, http.StatusOK)
				got := listedCounts(t, answer.Body.Bytes(), []string{ask})[ask]
				if len(got) == 0 || slices.ContainsFunc(got, func(shown int) bool { return shown != count }) {
					t.Errorf("%s, GET %s counts %v references of the ask for %s, want %d: %s", when, path, got, login, count, answer.Body)
				}
			}
		}
	}
	every := map[string]int{brokerTestPerson: 2, member: 2, outsider: 2}
	requireCounts("with every project public", every)

	requireTaken(t, "create "+kept, rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": kept, "name": "Kept"}), http.StatusCreated)
	seedMember(t, rig.database, rig.deps, member, "full", privateTestProject)
	seedMember(t, rig.database, rig.deps, outsider, "full", "")
	rig.makePrivate(t)
	split := map[string]int{brokerTestPerson: 2, member: 2, outsider: 1}
	requireCounts("with the citing project private and no kept count", split)
	askCountFill(t, rig.database)
	requireCounts("with the citing project private and a kept count", split)

	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	accessWrite(t, rig.database, "make "+kept+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, rig.deps.Events, kept, keeper, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, rig.deps.Events, kept, model.ProjectPrivate, by)
		return err
	})
	askCountFill(t, rig.database)
	requireCounts("with nobody here a reader of every project", split)

	if stored := countRows(t, rig.database, `select coalesce(sum(count), 0)::bigint from backlink_counts where target_kind = 'ask' and target_id = $1`, ask); stored != 2 {
		t.Errorf("the kept count holds %d references of the ask, want both", stored)
	}
}
