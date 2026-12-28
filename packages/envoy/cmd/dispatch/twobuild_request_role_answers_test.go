//go:build twobuild

package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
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

// newRolledPair has the build before write the same rows on its own schema and on one that is then migrated to this
// release, with the key fill paused.
func newRolledPair(t *testing.T, servers int) rolloutPair {
	t.Helper()
	own, rolled := newContentRollout(t), newContentRollout(t)
	dispatchSlots.reserve(t, servers)
	pair := rolloutPair{newRolloutSide(t, own), newRolloutSide(t, rolled)}
	pair.compare(t, "before the release", writesOfEachKind(t, "before"))
	rolled.migrateLane(t, rolled.executable)
	if paused := queryRows(t, rolled, "read whether the key fill is paused", `select paused::text from key_fill_control`); !slices.Equal(paused, []string{"true"}) {
		t.Fatalf("after the release key_fill_control holds %v, want the fill paused", paused)
	}
	pair.each(func(side *rolloutSide) { noteRoles(t, side.builds) })
	return pair
}

func (p rolloutPair) requireNothingRefused(t *testing.T) {
	t.Helper()
	if refused := refusedStatements(p.rolled.process.Output.String()); len(refused) > 0 {
		t.Errorf("the log of the build before names refused statements:\n%s", strings.Join(refused, "\n"))
	}
}

// TestTheEarlierBuildAnswersOnThisReleasesSchemaAsOnItsOwn: while nothing is private, a server of the build before answers
// each request on this release's schema as on its own. For that it works as the tables' owner.
func TestTheEarlierBuildAnswersOnThisReleasesSchemaAsOnItsOwn(t *testing.T) {
	t.Parallel()
	pair := newRolledPair(t, 2)
	pair.compare(t, "the rows from before the release", changesOfEachKind("after"))
	pair.compare(t, "new rows", writesOfEachKind(t, "after"))
	pair.compareSearches(t)
	pair.each(func(side *rolloutSide) { side.requireSaidOnce(t, "after") })
	pair.requireRoles(t)
	pair.requireNothingRefused(t)
}

// TestTheEarlierBuildGoesOnWithTheRowsOfThisReleasesBuild: a rollback starts the build before again on rows that a server
// of this release wrote, which works beside it as dispatch_open.
func TestTheEarlierBuildGoesOnWithTheRowsOfThisReleasesBuild(t *testing.T) {
	t.Parallel()
	pair := newRolledPair(t, 3)
	earlier, rolled := pair.rolled.process, pair.rolled.builds
	storetest.AskAsStepTwo(t, rolled.database, currentRolloutApplication)
	pair.rolled.process = rolled.startCurrent(t, rolloutEnv(currentRolloutApplication))
	for _, request := range writesOfEachKind(t, "current") {
		pair.own.send(t, request)
		pair.rolled.send(t, request)
	}
	if began := queryRows(t, rolled, "read the roles of this release's build", `select distinct began from twobuild_harness.roles
		where application = $1 and began <> '' order by 1`, currentRolloutApplication); !slices.Equal(began, []string{store.OpenRole}) {
		t.Errorf("beside the earlier build this release's requests begin as %q, want %s alone", began, store.OpenRole)
	}
	stop(t, earlier, pair.rolled.process)
	pair.rolled.process = earlier
	pair.requireNothingRefused(t)
	pair.rolled.process = rolled.startPrevious(t, rolloutEnv(earlierRolloutApplication))
	pair.each(func(side *rolloutSide) { side.named = map[string]string{} })
	pair.compare(t, "the rows of this release's build", changesOfEachKind("again"))
	pair.requireRoles(t)
	pair.requireNothingRefused(t)
}

// TestTheEarlierBuildAnswersAsOnItsOwnSchemaOnceTheKeysAreFilled: the fill gives every row from before its keys, and its
// triggers then judge what the build before writes.
func TestTheEarlierBuildAnswersAsOnItsOwnSchemaOnceTheKeysAreFilled(t *testing.T) {
	t.Parallel()
	pair := newRolledPair(t, 2)
	finishKeyFill(t, pair.rolled.builds)
	pair.compare(t, "the rows from before the key fill", changesOfEachKind("filled"))
	pair.compare(t, "new rows after the key fill", writesOfEachKind(t, "filled"))
	pair.requireRoles(t)
	pair.requireNothingRefused(t)

	t.Run("control: where artifact_deletions names its key project_key, as artifacts does, the issue's page fails", func(t *testing.T) {
		migrateSQL(t, pair.rolled.builds.database, `alter table artifact_deletions rename column subject_project to project_key`)
		logged := len(pair.rolled.process.Output.String())
		if answer := pair.rolled.request(t, rolloutRequest{method: http.MethodGet, path: "/api/v1/issues/{issue}"}); answer.status != http.StatusInternalServerError {
			t.Errorf("the %s answers %s, want 500", pair.rolled.builds.previousName(), answer)
		}
		testwait.Until(t, "the refused statement in the log", func() (string, bool) {
			log := pair.rolled.process.Output.String()[logged:]
			return log, slices.ContainsFunc(refusedStatements(log), func(line string) bool { return strings.Contains(line, "42702") })
		})
	})
}
