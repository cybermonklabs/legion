package config

import (
	"flag"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testgolden"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden fixtures this package pins")

type claimFirstTurnBound struct {
	ClaimFirstTurnBoundMs int64 `json:"claimFirstTurnBoundMs"`
}

func TestClaimFirstTurnBoundGolden(t *testing.T) {
	golden(t, "claim-first-turn-bound.json", claimFirstTurnBound{ClaimFirstTurnBoundMs: ClaimFirstTurnBound.Milliseconds()})
}

func golden(t *testing.T, name string, value any) {
	t.Helper()
	testgolden.Check(t, filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-api", name), value, *updateGolden,
		"go test ./internal/config/ -update")
}
