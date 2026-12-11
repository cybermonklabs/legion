//go:build basebuild

package api

// apiRetirements lists deliberate removals. A removal adds one entry here in the same change:
// its API version and exact method and path, or its version, component schema and field,
// with the public requirement and proving check that retire it.
// An entry may be removed once the named baseline no longer holds its target.
var apiRetirements = apiRetirementList{}

type apiRetirementTarget struct {
	version   apiVersion
	operation string
	schema    string
	field     string
}

type apiRetirementEvidence struct {
	requirement string
	check       string
}

type apiRetirementList map[apiRetirementTarget]apiRetirementEvidence

func (retirements apiRetirementList) permits(target apiRetirementTarget) bool {
	evidence, listed := retirements[target]
	return listed && evidence.requirement != "" && evidence.check != ""
}
