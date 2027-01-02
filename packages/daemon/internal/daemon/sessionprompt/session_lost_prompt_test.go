package sessionprompt

import (
	"slices"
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
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleTester,
		Generation: 4, AgentResumeGeneration: 4}
	const issueBranch = "legion/LEGION-209"
	told, err := daemon.AddressingFragment("legion", c, ghrepo.Repository{}, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if words := strings.Fields(told); !slices.Contains(words, issueBranch) {
		t.Errorf("the resumed agent is told %q, want issue branch %q", told, issueBranch)
	}
	if handoff := "dispatch handoff-read --issue " + c.Issue; !strings.Contains(told, handoff) {
		t.Errorf("the resumed agent is told %q, want handoff command %q", told, handoff)
	}
}
