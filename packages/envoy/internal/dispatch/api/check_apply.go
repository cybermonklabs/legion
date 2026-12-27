package api

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func checkapplyChecks(blocks []displaymodel.CheckBlock) []checkapply.Check {
	checks := make([]checkapply.Check, len(blocks))
	for i, block := range blocks {
		checks[i] = checkapply.Check{
			ID: resultApplicabilityID(block), When: block.When, CIRepo: block.CIRepo, Branches: block.Branches,
		}
	}
	return checks
}

func resultApplicabilityID(check displaymodel.CheckBlock) string {
	if check.ArtifactID == "" && check.Ref != "" {
		return check.Ref
	}
	// A quoted document block ID may contain a graph check's full address.
	// Reserve that address prefix for graph checks and escape block IDs that use it.
	const blockPrefix = "block:"
	if strings.HasPrefix(check.BlockID, "dispatch://check/") || strings.HasPrefix(check.BlockID, blockPrefix) {
		return blockPrefix + check.BlockID
	}
	return check.BlockID
}
