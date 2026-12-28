package cedarconvert

import "strings"

const target = "context.target"

func disjunction(terms []string) string {
	if len(terms) == 0 {
		return ""
	}
	return "(" + strings.Join(terms, " || ") + ")"
}

// guarded is term where the request's target has field, and true where it has none. An App
// operation that names no repository is therefore allowed whatever repositories its permit lists.
// That holds only while an operation that acts on a repository names it: one does today, and appops
// refuses it when it names none. A new operation that acts on a repository must set
// namesRepository in the appops table, or its permit's repository list restricts nothing.
func guarded(field, term string) string {
	return "(if " + target + " has " + field + " then (" + term + ") else true)"
}

func repositories(patterns []string) string {
	terms := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		pattern = strings.ToLower(pattern)
		if owner, any := strings.CutSuffix(pattern, "/*"); any {
			terms = append(terms, target+".repository in "+entity("GitHubAccount", owner))
		} else {
			terms = append(terms, target+".repository == "+entity("GitHubRepository", pattern))
		}
	}
	return guarded("repository", disjunction(terms))
}
