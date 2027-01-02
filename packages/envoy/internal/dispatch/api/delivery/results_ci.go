package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
)

func newCIGate(repo string, number int) *checkkit.CiGate {
	return &checkkit.CiGate{Heads: &checkkit.GateOpenHeads{Repo: repo, Number: number}, Reader: checkkit.MergeGateReader}
}
