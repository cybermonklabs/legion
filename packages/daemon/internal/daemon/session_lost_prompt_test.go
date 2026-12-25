package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTheAddressingTellsAFreshAgentThatItsSessionWasLost(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("legion", "LEGION-209", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleTester}

	kept, err := AddressingFragment("legion", c, ghrepo.Repository{}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(kept, "no session store") {
		t.Fatalf("a claim whose session is intact is told %q, want nothing of a lost session", kept)
	}

	c.SessionLost = supervise.SessionLossGone
	lost, err := AddressingFragment("legion", c, ghrepo.Repository{}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"found in no session store", "only what you pushed and committed survives", "tell the architect named above what you found"} {
		if !strings.Contains(lost, want) {
			t.Errorf("the fresh agent is told %q, want it to say %q", lost, want)
		}
	}
}

func TestTheRecreatedWorkspaceSentenceNamesTheClaimsOwnBranch(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("legion", "LEGION-209", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	resumed := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleTester,
		Generation: 4, AgentResumeGeneration: 4}
	for _, tc := range []struct {
		name    string
		pending *supervise.Delivery
		own     string
	}{
		{"a task on its own branch", &supervise.Delivery{ID: "outbox:7", Task: "test it", Branch: "legion/LEGION-209.b"}, "Your working copy of legion/LEGION-209.b comes back when you run your brief's command for it."},
		{"a task on the issue's branch", &supervise.Delivery{ID: "outbox:7", Task: "test it"}, ""},
		{"a claim that holds no delivery", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := resumed
			c.Pending = tc.pending
			told, err := AddressingFragment("legion", c, ghrepo.Repository{}, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if want := "the issue's working copy starts from legion/LEGION-209 on origin, or from the repository's default branch if origin lacks that branch"; !strings.Contains(told, want) {
				t.Errorf("the resumed agent is told %q, want it to say %q", told, want)
			}
			if got := strings.Contains(told, "Your working copy of "); tc.own == "" && got || tc.own != "" && !strings.Contains(told, tc.own) {
				t.Errorf("the resumed agent is told %q, want its own task copy named only as %q", told, tc.own)
			}
			if want := "Fetch any recovery branch separately using the repository, full ref and exact commit you recorded on the Dispatch task."; !strings.Contains(told, want) {
				t.Errorf("the resumed agent is told %q, want it to say %q", told, want)
			}
		})
	}
}
