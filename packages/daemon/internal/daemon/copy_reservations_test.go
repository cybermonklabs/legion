package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A last check whose read of another claim's copies is slow (claimInTurn reads the record for a
// holder whose agent's placement is unknown) holds only the last checks of its own issue
// (reserveCopy): a check of another issue answers meanwhile. The controls: a second check of the
// same issue's copy waits for the first, then reads the first check's reservation.
func TestASlowLastCheckHoldsOnlyTheLastChecksOfItsOwnIssue(t *testing.T) {
	t.Parallel()
	const slowClaim claim.Token = "legion-LEGION-1-implementer"
	entered, release := make(chan struct{}), make(chan struct{})
	s := &supervisor{deps: supervise.Deps{IssueInTurn: func(a supervise.AdoptionCopy) (claim.Token, bool) {
		if a.Claim == slowClaim {
			close(entered)
			<-release
		}
		return "", false
	}}}
	slow := make(chan bool, 1)
	go func() {
		_, held := s.reserveCopy(supervise.AdoptionCopy{Issue: "LEGION-1", Branch: "legion/LEGION-1", Claim: slowClaim})
		slow <- held
	}()
	<-entered
	other := make(chan bool, 1)
	go func() {
		_, held := s.reserveCopy(supervise.AdoptionCopy{Issue: "LEGION-2", Branch: "legion/LEGION-2", Claim: "legion-LEGION-2-implementer"})
		other <- held
	}()
	sameIssue := make(chan claim.Token, 1)
	go func() {
		token, _ := s.reserveCopy(supervise.AdoptionCopy{Issue: "LEGION-1", Branch: "legion/LEGION-1", Claim: "legion-LEGION-1-tester"})
		sameIssue <- token
	}()
	select {
	case held := <-other:
		if held {
			close(release)
			t.Fatal("control: the check of LEGION-2's copy read it held, want it reserved")
		}
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("a last check of LEGION-2 waited for a slow last check of LEGION-1, want it answered meanwhile")
	}
	select {
	case token := <-sameIssue:
		close(release)
		t.Fatalf("control: a second check of LEGION-1's copy answered (%q) while the first still read, want it to wait", token)
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	if held := <-slow; held {
		t.Fatal("control: the slow check read its copy held, want it reserved")
	}
	if token := <-sameIssue; token != slowClaim {
		t.Fatalf("the second check of LEGION-1's copy read holder %q, want the first check's reservation, %q", token, slowClaim)
	}
}
