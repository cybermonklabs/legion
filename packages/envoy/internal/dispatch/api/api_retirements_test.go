//go:build basebuild

package api

// apiRetirements lists deliberate removals. A removal adds one entry here in the same change for
// each thing it removes: its API version and exact method and path; its version and component
// schema, for a schema that is gone whole (a removed route's own answer schema); or its version,
// component schema and field. Each entry gives the public requirement and the proving check that
// retire it. An entry excuses only that thing's absence, never a change to anything that remains,
// and may be removed once the named baseline no longer holds its target.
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
