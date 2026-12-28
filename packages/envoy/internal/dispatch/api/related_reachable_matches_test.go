package api

import (
	"cmp"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
	"time"
)

// A related-item check fetches only the matches that can stand among the first depth of their kind,
// and answers as if it had fetched them all. The statement that fetches them orders a kind by rank
// and then by the owner's last change, which a match does not hold, so every match that ranks with
// the last place stays. It leaves out the items of excluded owners, which took places among the
// matches, so each kind keeps one place more for each match that such an owner can hold.
func TestACheckAnswersTheSameFromItsReachableMatches(t *testing.T) {
	t.Parallel()
	const depth = 4
	type fetched struct {
		relatedMatch
		owner   string
		changed int
	}
	first := func(items map[string]fetched, matches []relatedMatch, excluded []string) map[string][]string {
		kinds := make(map[string][]fetched)
		for _, match := range matches {
			if item := items[match.id]; !slices.Contains(excluded, item.owner) && !slices.Contains(excluded, "ask:"+match.id) {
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
	random, cut := rand.New(rand.NewPCG(7302, 1)), 0
	for round := range 2000 {
		items, matches := make(map[string]fetched), []relatedMatch(nil)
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
		}
		var excluded []string
		for _, owner := range []string{"issue:K-0", "issue:K-1", "document:0", "ask:1"} {
			if random.IntN(3) == 0 {
				excluded = append(excluded, owner)
			}
		}
		want := first(items, matches, excluded)
		reachable := reachableMatches(slices.Clone(matches), excluded, depth)
		cut += len(matches) - len(reachable)
		for kind, ids := range want {
			if got := first(items, reachable, excluded)[kind]; !slices.Equal(got, ids) {
				t.Fatalf("round %d, excluding %q: the reachable matches answer the %ss %v, want %v as all %d matches do", round, excluded, kind, got, ids, len(matches))
			}
		}
	}
	if cut == 0 {
		t.Error("no round left a match out, so this test compared equal lists")
	}
}
