package routing

import "strings"

func Match(pattern string, topic string) bool {
	return MatchTokens(pattern, strings.Split(topic, "."))
}

func MatchTokens(pattern string, subjectTokens []string) bool {
	pp := strings.Split(pattern, ".")

	for len(pp) > 0 {
		part := pp[0]
		pp = pp[1:]

		if part == ">" {
			return len(subjectTokens) > 0
		}
		if len(subjectTokens) == 0 {
			return false
		}
		if part != "*" && part != subjectTokens[0] {
			return false
		}
		subjectTokens = subjectTokens[1:]
	}

	return len(subjectTokens) == 0
}
