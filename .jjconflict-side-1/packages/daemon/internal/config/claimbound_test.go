package config

import "testing"

type claimFirstTurnBound struct {
	ClaimFirstTurnBoundMs int64 `json:"claimFirstTurnBoundMs"`
}

func TestClaimFirstTurnBoundGolden(t *testing.T) {
	golden(t, "claim-first-turn-bound.json", claimFirstTurnBound{ClaimFirstTurnBoundMs: ClaimFirstTurnBound.Milliseconds()})
}
