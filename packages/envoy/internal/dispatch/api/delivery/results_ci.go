package delivery

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func newCIGate(repo string, number int) *core.CiGate {
	return &core.CiGate{Heads: &core.GateOpenHeads{Repo: repo, Number: number}, Reader: core.MergeGateReader}
}
