package sessionprompt

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/daemon"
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

	kept, err := daemon.AddressingFragment("legion", c, ghrepo.Repository{}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(kept, "no session store") {
		t.Fatalf("a claim whose session is intact is told %q, want nothing of a lost session", kept)
	}

	c.SessionLost = supervise.SessionLossGone
	lost, err := daemon.AddressingFragment("legion", c, ghrepo.Repository{}, "", nil)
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
		branch  string
	}{
		{"a task on its own branch", &supervise.Delivery{ID: "outbox:7", Task: "test it", Branch: "legion/LEGION-209.b"}, "legion/LEGION-209.b"},
		{"a task on the issue's branch", &supervise.Delivery{ID: "outbox:7", Task: "test it"}, "legion/LEGION-209"},
		{"a claim that holds no delivery", nil, "legion/LEGION-209"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := resumed
			c.Pending = tc.pending
			told, err := daemon.AddressingFragment("legion", c, ghrepo.Repository{}, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if want := "it holds what was pushed to " + tc.branch + " ("; !strings.Contains(told, want) {
				t.Errorf("the resumed agent is told %q, want it to say %q", told, want)
			}
		})
	}
}
