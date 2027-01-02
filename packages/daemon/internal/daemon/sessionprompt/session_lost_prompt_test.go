package sessionprompt

import (
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
	const issueBranch = "legion/LEGION-209"
	const separateBranch = "legion/LEGION-209.b"
	for _, tc := range []struct {
		name               string
		pending            *supervise.Delivery
		wantSeparateBranch bool
	}{
		{"a task on its own branch", &supervise.Delivery{ID: "outbox:7", Task: "test it", Branch: separateBranch}, true},
		{"a task on the issue's branch", &supervise.Delivery{ID: "outbox:7", Task: "test it"}, false},
		{"a claim that holds no delivery", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := resumed
			c.Pending = tc.pending
			told, err := daemon.AddressingFragment("legion", c, ghrepo.Repository{}, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			words := strings.Fields(told)
			if !slices.Contains(words, issueBranch) {
				t.Errorf("the resumed agent is told %q, want issue branch %q", told, issueBranch)
			}
			if slices.Contains(words, separateBranch) != tc.wantSeparateBranch {
				t.Errorf("the resumed agent is told %q, want its separate task branch named: %t", told, tc.wantSeparateBranch)
			}
			if handoff := "dispatch handoff-read --issue " + c.Issue; !strings.Contains(told, handoff) {
				t.Errorf("the resumed agent is told %q, want handoff command %q", told, handoff)
			}
		})
	}
}
