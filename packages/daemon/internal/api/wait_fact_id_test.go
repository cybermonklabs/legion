package api

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestAWaitNewsFactIDReadsBackToOneClaimAndOneID(t *testing.T) {
	t.Parallel()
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
