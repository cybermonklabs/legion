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
	c.SessionLost = supervise.SessionLossGone
	lost, err := daemon.AddressingFragment("legion", c, ghrepo.Repository{}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if notice, found := strings.CutPrefix(lost, kept+" "); !found || strings.TrimSpace(notice) == "" {
		t.Errorf("the fresh agent is told %q, want recovery guidance after the ordinary addressing %q", lost, kept)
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
			if handoff := "dispatch handoff-read --issue " + c.Issue; !strings.Contains(told, tc.branch) || !strings.Contains(told, handoff) {
				t.Errorf("the resumed agent is told %q, want branch %q and command %q", told, tc.branch, handoff)
			}
		})
	}
}
