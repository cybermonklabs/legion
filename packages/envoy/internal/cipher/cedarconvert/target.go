package cedarconvert

import "strings"

const target = "context.target"

func disjunction(terms []string) string {
	if len(terms) == 0 {
		return ""
	}
	return "(" + strings.Join(terms, " || ") + ")"
}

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
