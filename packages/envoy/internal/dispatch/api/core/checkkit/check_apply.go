package checkkit

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/checkapply"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

func CheckapplyChecks(blocks []displaymodel.CheckBlock) []checkapply.Check {
	checks := make([]checkapply.Check, len(blocks))
	for i, block := range blocks {
		checks[i] = checkapply.Check{
			ID: block.BlockID, When: block.When, CIRepo: block.CIRepo, Branches: block.Branches,
			RequiredWords: block.RequiredWords,
		}
	}
	return checks
}
