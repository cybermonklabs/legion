package recon

import "strings"

// MatchRef matches a GitHub ref condition against a short branch name.
// The second result is false for syntax outside the documented subset.
func MatchRef(pattern, branch, defaultBranch string) (bool, bool) {
	switch pattern {
	case "~ALL":
		return true, true
	case "~DEFAULT_BRANCH":
		if defaultBranch == "" {
			return false, false
		}
		return branch == defaultBranch, true
	}
	if strings.HasPrefix(pattern, "~") || strings.ContainsAny(pattern, "[]?{}\\") {
		return false, false
	}
	return matchGlob(pattern, "refs/heads/"+branch), true
}

// matchGlob uses two rows so repeated stars do not cause exponential backtracking.
func matchGlob(pattern, value string) bool {
	previous := make([]bool, len(value)+1)
	current := make([]bool, len(value)+1)
	previous[0] = true
	for i := 0; i < len(pattern); i++ {
		clear(current)
		if pattern[i] == '*' {
			crossesSlash := i+1 < len(pattern) && pattern[i+1] == '*'
			// A whole **/ component also matches zero directories.
			if crossesSlash && (i == 0 || pattern[i-1] == '/') && i+2 < len(pattern) && pattern[i+2] == '/' {
				reachable := false
				current[0] = previous[0]
				for j := 1; j <= len(value); j++ {
					reachable = reachable || previous[j-1]
					current[j] = previous[j] || (reachable && value[j-1] == '/')
				}
				i += 2
				previous, current = current, previous
				continue
			}
			if crossesSlash {
				i++
			}
			current[0] = previous[0]
			for j := 1; j <= len(value); j++ {
				current[j] = previous[j] || (current[j-1] && (crossesSlash || value[j-1] != '/'))
			}
		} else {
			for j := 1; j <= len(value); j++ {
				current[j] = previous[j-1] && pattern[i] == value[j-1]
			}
		}
		previous, current = current, previous
	}
	return previous[len(value)]
}

// matchConditions matches a condition's include and exclude patterns, each through match, and
// refuses the first pattern match does not support, naming it a pattern of kind.
func matchConditions(include, exclude []string, kind string, match func(pattern string) (matched, supported bool)) (bool, string) {
	included, excluded := false, false
	// Validate all patterns, even when another pattern has already matched.
	for _, patterns := range []struct {
		values  []string
		exclude bool
	}{{include, false}, {exclude, true}} {
		for _, pattern := range patterns.values {
			matched, supported := match(pattern)
			if !supported {
				return false, "unsupported " + kind + " pattern " + pattern
			}
			if patterns.exclude {
				excluded = excluded || matched
			} else {
				included = included || matched
			}
		}
	}
	return included && !excluded, ""
}
