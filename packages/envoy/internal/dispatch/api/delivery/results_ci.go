package delivery

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"
)

func newCIGate(repo string, number int) *checkkit.CiGate {
	return &checkkit.CiGate{Heads: &checkkit.GateOpenHeads{Repo: repo, Number: number}}
}
