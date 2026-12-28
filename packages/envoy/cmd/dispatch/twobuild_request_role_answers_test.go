//go:build twobuild

package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// compareSearches searches on both sides and compares what another person may do with the record and with a run of the
// command bar: both are refused while every project is public.
func (p rolloutPair) compareSearches(t *testing.T) {
	t.Helper()
	p.each(func(side *rolloutSide) { awaitNothingOwed(t, side.builds.database) })
	search := rolloutRequest{method: http.MethodGet, path: "/api/v1/search?q=lighthouse&project=" + rolloutProject, status: http.StatusOK, keep: map[string]string{"search": "search_id"}}
	p.compare(t, "the search", []rolloutRequest{search})
	p.each(func(side *rolloutSide) {
		side.ids["hit"] = awaitStoredID(t, side.builds, "the record of the search, with its results", `
			select jsonb_build_object('kind', result_kinds[1], 'id', result_ids[1], 'rank', page_offset + 1)::text
			from search_records where id = $1::uuid and cardinality(result_ids) > 0`, side.ids["search"])
		side.ids["run"] = uuid.NewString()
		migrateSQL(t, side.builds.database, `insert into going_runs (id, author_login, words, level, mode, state, shape)
			values ($1::uuid, $2, 'What does the lighthouse say?', 'standard', 'ask', 'done', 1)`, side.ids["run"], dispatchTestLogin)
	})
	const hits, run = "/api/v2/search-records/{search}/opened-hits", "/api/v2/going-runs/{run}"
	p.compare(t, "another person's search and run", []rolloutRequest{
		{method: http.MethodPost, path: hits, body: "{hit}", login: readBackReviewer, status: http.StatusForbidden},
		{method: http.MethodGet, path: run, login: readBackReviewer, status: http.StatusNotFound},
		{method: http.MethodPost, path: hits, body: "{hit}", status: http.StatusCreated},
		{method: http.MethodGet, path: run, status: http.StatusOK},
	})
}

// TestTheEarlierBuildAnswersOnThisReleasesSchemaAsOnItsOwn: while nothing is private, a server of the build before answers
// each request on this release's schema as on its own, whether it or a server of this release wrote the rows. For that it
// works as the tables' owner, and a server of this release beside it as dispatch_open.
func TestTheEarlierBuildAnswersOnThisReleasesSchemaAsOnItsOwn(t *testing.T) {
	t.Parallel()
	own, rolled := newContentRollout(t), newContentRollout(t)
	dispatchSlots.reserve(t, 3)
	pair := rolloutPair{newRolloutSide(t, own), newRolloutSide(t, rolled)}
	pair.compare(t, "before the release", writesOfEachKind(t, "before"))

	rolled.migrateLane(t, rolled.executable)
	if paused := queryRows(t, rolled, "read whether the key fill is paused", `select paused::text from key_fill_control`); !slices.Equal(paused, []string{"true"}) {
		t.Fatalf("after the release key_fill_control holds %v, want the fill paused", paused)
	}
	pair.each(func(side *rolloutSide) { noteRoles(t, side.builds) })
	pair.compare(t, "the rows from before the release", changesOfEachKind("after"))
	pair.compare(t, "new rows", writesOfEachKind(t, "after"))
	pair.compareSearches(t)
	pair.each(func(side *rolloutSide) { side.requireSaidOnce(t, "after") })
	pair.requireRoles(t)

	earlier := pair.rolled.process
	pair.rolled.process = rolled.startCurrent(t, rolloutEnv(currentRolloutApplication))
	for _, request := range writesOfEachKind(t, "current") {
		pair.own.send(t, request)
		pair.rolled.send(t, request)
	}
	if began := queryRows(t, rolled, "read the roles of this release's build", `select distinct setting from (
			select distinct on (transaction_id) setting from twobuild_harness.roles where application = $1 order by transaction_id, seq) first
		order by 1`, currentRolloutApplication); !slices.Equal(began, []string{store.OpenRole}) {
		t.Errorf("beside the earlier build this release's requests begin as %q, want %s alone", began, store.OpenRole)
	}
	stop(t, earlier, pair.rolled.process)
	pair.rolled.process = rolled.startPrevious(t, rolloutEnv(earlierRolloutApplication))
	pair.each(func(side *rolloutSide) { side.named = map[string]string{} })
	pair.compare(t, "the rows of this release's build", changesOfEachKind("again"))
	pair.requireRoles(t)

	for what, process := range map[string]*dispatchProcess{"the build that stopped": earlier, "the build that came back": pair.rolled.process} {
		if refused := refusedStatements(process.Output.String()); len(refused) > 0 {
			t.Errorf("the log of %s names refused statements:\n%s", what, strings.Join(refused, "\n"))
		}
	}
	finishKeyFill(t, rolled)
	pair.compare(t, "once the key fill has ended", writesOfEachKind(t, "filled"))
	pair.compare(t, "the rows from after the key fill", changesOfEachKind("filled"))

	t.Run("control: where artifact_deletions names its key project_key, as artifacts does, the issue's page fails", func(t *testing.T) {
		migrateSQL(t, rolled.database, `alter table artifact_deletions rename column subject_project to project_key`)
		back := pair.rolled.process
		logged := len(back.Output.String())
		answer := pair.rolled.request(t, rolloutRequest{method: http.MethodGet, path: "/api/v1/issues/{issue}"})
		refused := strings.Join(refusedStatements(back.Output.String()[logged:]), "\n")
		if answer.status != http.StatusInternalServerError || !strings.Contains(refused, "SQLSTATE 42702") {
			t.Errorf("the %s answers %s and logs %q, want 500 and SQLSTATE 42702", rolled.previousName(), answer, refused)
		}
	})
}
