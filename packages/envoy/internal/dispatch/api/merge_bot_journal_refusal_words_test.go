package api

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// The refusal's words name no issue and no number, so nothing in them tells that they are about a layer that the reader
// does not see.
func TestAJournalEntryKeepsItsRefusalsWordsFromAReaderWhoMissesALayer(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "PRIV")
	createPlainIssue(t, handler, "OPEN")
	seedExec(t, database, "a visible project that holds the repository", `update projects set default_repo='acme/widgets' where key='OPEN'`)
	seedExec(t, database, "a private project", `update projects set owner='alice', visibility='private' where key='PRIV'`)
	seedRelationshipHead(t, database, "acme/widgets", 7007, "hidden-head", "PRIV-7007")
	seedReadPullRequest(t, database, "acme/widgets", 8, "visible-head")
	const words = "Required status check is expected."
	day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC)
	staging := stagingDayRow(t, database, "acme/widgets", day, []mergebot.Member{{Number: 8, Head: "visible-head"}, {Number: 7007, Head: "hidden-head", Lower: 8}})
	seedExec(t, database, "two refused merges", `insert into merge_bot_merges (repo, staging, action, main_before, intended_at, refused_kind, refused_reason, refused_at, layers) values
		('acme/widgets', $1, 'failure_posted', 'base', $2::timestamptz + interval '1 hour', $3, $4, $2::timestamptz + interval '1 hour', '[{"number":8,"head":"visible-head","commit":""},{"number":7007,"head":"hidden-head","commit":""}]'),
		('acme/widgets', $1, 'failure_posted', 'base', $2::timestamptz + interval '2 hours', $3, $4, $2::timestamptz + interval '2 hours', '[{"number":8,"head":"visible-head","commit":""}]')`,
		staging, day, mergebot.RefusedByGitHub, words)
	type entry struct {
		layers []int
		words  string
	}
	for login, want := range map[string][]entry{
		"alice": {{[]int{8, 7007}, words}, {[]int{8}, words}},
		"bob":   {{[]int{8}, ""}, {[]int{8}, words}},
	} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-bot/journal?repo=acme/widgets&day=2026-12-07", nil, login)
		requireTaken(t, "read the journal as "+login, response, http.StatusOK)
		var got []entry
		for _, answered := range decodeBody[mergeBotJournalV2](t, response).Entries {
			if answered.RefusedKind != mergebot.RefusedByGitHub {
				t.Errorf("%s reads the refusal's kind %q, want %q", login, answered.RefusedKind, mergebot.RefusedByGitHub)
			}
			var layers []int
			for _, layer := range answered.Layers {
				layers = append(layers, layer.Number)
			}
			got = append(got, entry{layers, answered.RefusedReason})
		}
		if !slices.EqualFunc(got, want, func(a, b entry) bool { return slices.Equal(a.layers, b.layers) && a.words == b.words }) {
			t.Errorf("%s reads the entries %v, want %v", login, got, want)
		}
	}
}
