package api

import (
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const claimWordsIssue = "LEGION-208"

func claimWordsClaim(role claim.Role, state supervise.ClaimState) supervise.Claim {
	token, _ := claim.NewToken("legion", claimWordsIssue, role)
	return supervise.Claim{Token: token, Issue: claimWordsIssue, Role: role, State: state, Session: "ses_" + string(role)}
}

func claimWordsState(state supervise.ClaimState) State {
	architect := ClaimViewOf(claimWordsClaim(claim.RoleArchitect, state))
	return State{Issues: map[string]Issue{claimWordsIssue: {
		Key: claimWordsIssue, Phase: phase.Implementing, Architect: &architect,
		Workers: map[claim.Role]PhaseView{
			claim.RoleImplementer: {Claim: ClaimViewOf(claimWordsClaim(claim.RoleImplementer, state))},
		},
	}}}
}
