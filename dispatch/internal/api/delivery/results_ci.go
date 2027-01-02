package delivery

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/checkkit"
)

func newCIGate(repo string, number int) *checkkit.CiGate {
	return &checkkit.CiGate{Heads: &checkkit.GateOpenHeads{Repo: repo, Number: number}}
}
