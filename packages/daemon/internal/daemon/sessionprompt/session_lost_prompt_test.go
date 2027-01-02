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

func TestAFreshAgentHearsWhichSessionItReplaces(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("legion", "LEGION-209", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleTester, SessionAgent: "test-2"}
	left := supervise.AbandonedSession{Session: "ses-before", Why: "an operator asked for a fresh session of this agent", Agent: "test-2"}
	another := left
	another.Agent = "implement-1"
	const gone, notYours = "only what you pushed and committed survives", "nothing of that one is yours"
	for name, tc := range map[string]struct {
		left    supervise.AbandonedSession
		session string
		cause   supervise.SessionLoss
		want    string
		not     string
	}{
		"a fresh session on request":                      {left: left, want: gone, not: notYours},
		"a session of another agent before this one":      {left: another, want: notYours, not: gone},
		"a model that cannot go on with the session":      {left: left, cause: supervise.SessionLossTaskModelChanged, want: gone, not: "found in no session store"},
		"a later start that resumes the new session":      {left: left, session: "ses-now", not: "ses-before"},
		"the first session that the claim runs at all":    {not: "new session"},
		"a lost session, which has a sentence of its own": {left: left, cause: supervise.SessionLossGone, want: "found in no session store", not: left.Why},
	} {
		t.Run(name, func(t *testing.T) {
			c := c
			c.Abandoned, c.Session, c.SessionLost = tc.left, tc.session, tc.cause
			told, err := daemon.AddressingFragment("legion", c, ghrepo.Repository{}, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(told, tc.want) || strings.Contains(told, tc.not) {
				t.Errorf("the agent is told %q, want %q and not %q", told, tc.want, tc.not)
			}
			if named := strings.Contains(told, left.Session) && strings.Contains(told, left.Why); named != (tc.want != "" && tc.cause != supervise.SessionLossGone) {
				t.Errorf("the agent is told %q; it names the session before and why it was left: %t", told, named)
			}
		})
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
