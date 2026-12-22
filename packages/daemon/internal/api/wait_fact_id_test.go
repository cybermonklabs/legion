package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The fact id of a news report reads back to one claim and one wait id, whatever either holds: two
// reports whose claim and id join to one string under any one separator, or split at the last
// slash to one pair, have two fact ids, so the report of one claim never spends another's. A token
// the daemon mints holds no ":" or "/", but the fact id does not lean on that.
func TestAWaitNewsFactIDReadsBackToOneClaimAndOneID(t *testing.T) {
	for _, pair := range []struct {
		name        string
		claimA, idA string
		claimB, idB string
	}{
		{name: "a colon moved from the claim into the id", claimA: "a:b", idA: "c", claimB: "a", idB: "b:c"},
		{name: "a slash moved from the claim into the id", claimA: "a/b", idA: "c", claimB: "a", idB: "b/c"},
		{name: "a numbered agent's dash moved into the id", claimA: "legion-acme-acme-1-implementer", idA: "2-ci",
			claimB: "legion-acme-acme-1-implementer-2", idB: "ci"},
	} {
		if a, b := waitNewsFactID(claim.Token(pair.claimA), pair.idA), waitNewsFactID(claim.Token(pair.claimB), pair.idB); a == b {
			t.Errorf("%s: the news of %s's wait %q and of %s's wait %q have one fact id %q, want two", pair.name, pair.claimA, pair.idA,
				pair.claimB, pair.idB, a)
		}
	}
}
