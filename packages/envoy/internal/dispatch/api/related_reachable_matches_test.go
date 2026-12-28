package api

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// A related-item check fetches the matches that can stand among the first depth of their kind, and
// answers as if it had fetched them all: over random lists with excluded owners and matches deleted
// since, a kind that keeps depth of its matches answers the same first depth, and a cut kind that
// keeps fewer is one the statement names (relatedShortOfDepth), whose check fetches every match.
func TestACheckAnswersTheSameFromItsReachableMatches(t *testing.T) {
	t.Parallel()
	const depth = 4
	type fetched struct {
		relatedMatch
		owner   string
		changed int
	}
	first := func(items map[string]fetched, deleted map[string]bool, matches []relatedMatch, excluded []string) map[string][]string {
		kinds := make(map[string][]fetched)
		for _, match := range matches {
			if item := items[match.id]; !deleted[match.id] && !slices.Contains(excluded, item.owner) && !slices.Contains(excluded, "ask:"+match.id) {
				kinds[match.kind] = append(kinds[match.kind], item)
			}
		}
		answer := make(map[string][]string)
		for kind, of := range kinds {
			slices.SortFunc(of, func(a, b fetched) int {
				return cmp.Or(cmp.Compare(b.rank, a.rank), cmp.Compare(b.changed, a.changed), cmp.Compare(a.id, b.id))
			})
			for _, item := range of[:min(depth, len(of))] {
				answer[kind] = append(answer[kind], item.id)
			}
		}
		return answer
	}
	random := rand.New(rand.NewPCG(7302, 1))
	cuts, shorts, differing, needless := 0, 0, 0, 0
	for round := range 2000 {
		items, deleted, matches := make(map[string]fetched), make(map[string]bool), []relatedMatch(nil)
		for place := range random.IntN(60) {
			item := fetched{relatedMatch: relatedMatch{
				kind: []string{"issue", "comment", "ask"}[random.IntN(3)], id: strconv.Itoa(place),
				writtenAt: time.Unix(int64(place), 0), rank: float64(random.IntN(6)),
			}, changed: random.IntN(1000)}
			if key := "K-" + strconv.Itoa(random.IntN(5)); random.IntN(4) > 0 {
				item.issueKey, item.owner = &key, "issue:"+key
			} else {
				item.owner = "document:" + strconv.Itoa(random.IntN(3))
			}
			items[item.id], matches = item, append(matches, item.relatedMatch)
			deleted[item.id] = round%2 == 1 && random.IntN(8) == 0
		}
		var excluded []string
		for _, owner := range []string{"issue:K-0", "issue:K-1", "document:0", "ask:1"} {
			if random.IntN(3) == 0 {
				excluded = append(excluded, owner)
			}
		}
		want := first(items, deleted, matches, excluded)
		reachable, cut := reachableMatches(matches, excluded, depth)
		got := first(items, deleted, reachable, excluded)
		for _, kind := range []string{"issue", "comment", "ask"} {
			same := slices.Equal(got[kind], want[kind])
			switch {
			case !slices.Contains(cut, kind):
				if !same {
					t.Fatalf("round %d, excluding %q: the %ss, a kind it did not cut, answer %v, want %v", round, excluded, kind, got[kind], want[kind])
				}
				continue
			case len(got[kind]) == depth && !same:
				t.Fatalf("round %d, excluding %q: the reachable matches answer the %ss %v, want %v as all %d matches do", round, excluded, kind, got[kind], want[kind], len(matches))
			case len(got[kind]) < depth:
				shorts++
				if !same {
					differing++
				}
				if round%2 == 0 {
					needless++
				}
			}
			cuts++
		}
	}
	if cuts == 0 || differing == 0 {
		t.Errorf("%d kinds were cut and %d of them were short and answered otherwise, so this test compared equal lists", cuts, differing)
	}
	if needless > 0 {
		t.Errorf("%d of %d cut kinds were short with no match deleted, so a kind keeps too few places for its excluded owners", needless, cuts)
	}
}

// A match deleted since its row of search_items was written leaves its kind, and the match that was
// cut takes its place: both statements of a check answer the first depth of the matches that stand.
//
// Negative control: the reachable matches alone, with no kind named as cut, answer one item fewer.
func TestACheckFetchesEveryMatchWhereADeletedOneLeavesItsKindShort(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	host := createInteractionIssue(t, handler, "CUT", "Harbour survey", "").Key
	other := createSearchIssue(t, handler, "CUT", "Pier survey", "")
	const beyond = 5
	seedExec(t, database, "the comments", `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', case when n <= $2::int then 'Zebra and quagga ' else 'Zebra ' end || n
		  from generate_series(1, $2::int + $3::int) n`, host, contracts.SearchKindDepth, beyond)
	awaitBackgroundWrites(t, served)
	drainThenAnalyze(t, t.Context(), database, "analyze")
	picked := relatedTerms{Terms: []relatedTerm{{Lexeme: "quagga", IDF: 3}, {Lexeme: "zebra", IDF: 2}}, TSQuery: "'quagga' | 'zebra'"}
	exclusions := [][]string{nil, {"issue:" + other}}
	fetched := make([]relatedMatches, len(exclusions))
	for index, excluded := range exclusions {
		matches, err := relatedMatchKeywords(t.Context(), database.Pool, "CUT", everyProjectViewer, picked, excluded)
		if err != nil {
			t.Fatalf("match the comments: %v", err)
		}
		if len(matches.ids) != contracts.SearchKindDepth || !slices.Equal(matches.cut, []string{"comment"}) || len(matches.every) != contracts.SearchKindDepth+beyond {
			t.Fatalf("the check, excluding %q, fetches %d of %d matches and cut %q, want %d of %d and the comments cut",
				excluded, len(matches.ids), len(matches.every), matches.cut, contracts.SearchKindDepth, contracts.SearchKindDepth+beyond)
		}
		fetched[index] = matches
	}
	seedExec(t, database, "a comment's delete", `update comments set deleted_at = now() where id = $1::uuid`, fetched[0].ids[0])
	for index, excluded := range exclusions {
		matches := fetched[index]
		alone := matches
		alone.cut, alone.every = nil, nil
		for _, statement := range []struct {
			name    string
			of      relatedStatement
			meaning []any
		}{
			{"keyword", relatedKeywordStatement, nil},
			{"meaning", relatedMeaningScopedStatement, []any{embed.Literal(queryVector()), searchMeaningFloor, embedder.Identity()}},
		} {
			for _, run := range []struct {
				name    string
				matches relatedMatches
				want    int
			}{{"the check", matches, contracts.SearchKindDepth}, {"the control", alone, contracts.SearchKindDepth - 1}} {
				answer, err := served.relatedSearch(t.Context(), database.Pool, statement.of, "CUT", everyProjectViewer, picked, run.matches, excluded, false, statement.meaning...)
				if err != nil {
					t.Fatalf("the %s statement, excluding %q: %v", statement.name, excluded, err)
				}
				if answer.Reachable != run.want || answer.TotalCapped {
					t.Errorf("the %s statement, excluding %q, answers %s from %d items, capped %t; want %d", statement.name, excluded, run.name, answer.Reachable, answer.TotalCapped, run.want)
				}
			}
		}
	}
}
