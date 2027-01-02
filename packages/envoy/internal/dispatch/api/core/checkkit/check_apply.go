package checkkit

import (
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func CheckapplyChecks(blocks []displaymodel.CheckBlock) []checkapply.Check {
	checks := make([]checkapply.Check, len(blocks))
	for i, block := range blocks {
		checks[i] = checkapply.Check{
			ID: block.BlockID, When: block.When, CIRepo: block.CIRepo, Branches: block.Branches,
			RequiredWords: block.RequiredWords, Words: block.Words,
		}
	}
	return checks
}
