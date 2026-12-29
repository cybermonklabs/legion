package api

import (
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestAWaitNewsFactIDReadsBackToOneClaimOneGenerationAndOneID(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct {
		name        string
		claimA, idA string
		genA, genB  uint64
		claimB, idB string
	}{
		{name: "a colon moved from the claim into the id", claimA: "a:b", idA: "c", genA: 1, claimB: "a", idB: "b:c", genB: 1},
		{name: "a slash moved from the claim into the id", claimA: "a/b", idA: "c", genA: 1, claimB: "a", idB: "b/c", genB: 1},
		{name: "a numbered agent's dash moved into the id", claimA: "legion-acme-acme-1-implementer", idA: "2-ci", genA: 1,
			claimB: "legion-acme-acme-1-implementer-2", idB: "ci", genB: 1},
		{name: "the generation moved into the id", claimA: "a", idA: "2:ci", genA: 1, claimB: "a", idB: "ci", genB: 12},
		{name: "two generations of one claim's wait", claimA: "a", idA: "ci", genA: 1, claimB: "a", idB: "ci", genB: 2},
	} {
		if a, b := waitNewsFactID(claim.Token(pair.claimA), pair.genA, pair.idA),
			waitNewsFactID(claim.Token(pair.claimB), pair.genB, pair.idB); a == b {
			t.Errorf("%s: the news of %s's wait %q at generation %d and of %s's wait %q at generation %d have one fact id %q, want two",
				pair.name, pair.claimA, pair.idA, pair.genA, pair.claimB, pair.idB, pair.genB, a)
		}
	}
}

func TestAWaitNewsFactIDCannotReadBackToAKeyOfTheReleaseBefore(t *testing.T) {
	t.Parallel()
	before := func(token claim.Token, id string) string {
		return "wait-news:" + strconv.Itoa(len(token)) + ":" + string(token) + ":" + id
	}
	for _, row := range []struct {
		name       string
		token      claim.Token
		generation uint64
		id, was    string
	}{
		{name: "the generation reads as the head of the older wait id", token: "a", generation: 2, id: "abc", was: "2:abc"},
		{name: "a wait id of digits alone", token: "legion-acme-acme-1-implementer", generation: 12, id: "7", was: "12:7"},
	} {
		if now, old := waitNewsFactID(row.token, row.generation, row.id), before(row.token, row.was); now == old {
			t.Errorf("%s: the news of %s's wait %q at generation %d and the release before's news of its wait %q have one fact id %q, want two: a record of the release before would drop this news as a repeat",
				row.name, row.token, row.id, row.generation, row.was, now)
		}
	}
}
