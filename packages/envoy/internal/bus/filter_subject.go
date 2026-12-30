package bus

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

func CheckFilterSubject(subject string) error {
	if err := checkSubject(subject); err != nil {
		return err
	}
	tokens := strings.Split(subject, ".")
	for _, token := range tokens[:len(tokens)-1] {
		if token == ">" {
			return fmt.Errorf("%w: %q has a `>` before its last token", ErrInvalidSubject, subject)
		}
	}
	return nil
}

func CanFilterOn(topic string) bool {
	return strings.HasPrefix(topic, NotificationTopicPrefix) && CheckFilterSubject(topic) == nil &&
		!subjectsCapture(roleLaneSubjects, topic)
}

func SubjectContains(pattern, subject string) bool {
	return TokensContain(strings.Split(pattern, "."), strings.Split(subject, "."))
}

// TokensContain is SubjectContains on subjects already split on their dots, for a caller that
// compares one subject with many.
func TokensContain(patternTokens, subjectTokens []string) bool {
	for index, patternToken := range patternTokens {
		if patternToken == ">" {
			return index < len(subjectTokens)
		}
		if index >= len(subjectTokens) {
			return false
		}
		subjectToken := subjectTokens[index]
		if subjectToken == ">" {
			return false
		}
		if patternToken != "*" && patternToken != subjectToken {
			return false
		}
	}
	return len(patternTokens) == len(subjectTokens)
}

func ReduceFilterSubjects(subjects []string) []string {
	if len(subjects) == 0 {
		return slices.Clone(subjects)
	}
	reduced := reduceFilters(subjects, nil)
	filters := make([]string, len(reduced))
	for index, filter := range reduced {
		filters[index] = filter.subject
	}
	return filters
}

func reduceFilters(subjects []string, fedBy []int) []filterSubject {
	size := 0
	for _, subject := range subjects {
		size += strings.Count(subject, ".") + 1
	}
	tokens := make([]string, 0, size)
	reduced := make([]filterSubject, 0, len(subjects))
	for index, subject := range subjects {
		start := len(tokens)
		for rest, more := subject, true; more; {
			var token string
			token, rest, more = strings.Cut(rest, ".")
			tokens = append(tokens, token)
		}
		filter := filterSubject{subject: subject, tokens: tokens[start:len(tokens):len(tokens)]}
		if fedBy != nil {
			filter.fed = fedBy[index : index+1 : index+1]
		}
		reduced = append(reduced, filter)
	}
	for merged := true; merged; {
		slices.SortFunc(reduced, func(a, b filterSubject) int { return strings.Compare(a.subject, b.subject) })
		reduced = compactFilters(reduced)
		reduced, merged, _ = reduceFilterPairs(reduced)
	}
	return reduced
}

type filterSubject struct {
	subject string
	tokens  []string
	fed     []int
}

func compactFilters(subjects []filterSubject) []filterSubject {
	kept := 0
	for _, subject := range subjects {
		if kept > 0 && subjects[kept-1].subject == subject.subject {
			if subject.fed != nil {
				subjects[kept-1].fed = slices.Concat(subjects[kept-1].fed, subject.fed)
			}
			continue
		}
		subjects[kept] = subject
		kept++
	}
	clear(subjects[kept:])
	return subjects[:kept]
}

func reduceFilterPairs(subjects []filterSubject) ([]filterSubject, bool, int) {
	weighed := 0
	for i := 0; i < len(subjects); i++ {
		for j := i + 1; j < len(subjects); {
			a, b := subjects[i], subjects[j]
			weighed++
			switch {
			case !TokensOverlap(a.tokens, b.tokens):
				j++
			case TokensContain(a.tokens, b.tokens):
				subjects = slices.Delete(subjects, j, j+1)
			case TokensContain(b.tokens, a.tokens):
				subjects = slices.Delete(subjects, i, i+1)
				j = i + 1
			case strings.HasPrefix(a.subject, contracts.PrivatePrefix+"!") && strings.HasPrefix(b.subject, contracts.PrivatePrefix):
				j++
			default:
				var fed []int
				if a.fed != nil || b.fed != nil {
					fed = slices.Concat(a.fed, b.fed)
				}
				subjects = slices.Delete(subjects, j, j+1)
				subjects = slices.Delete(subjects, i, i+1)
				for k, tokens := range mergeTokens(a, b) {
					part := fed
					if k > 0 {
						part = slices.Clone(fed)
					}
					subjects = append(subjects, filterSubject{subject: strings.Join(tokens, "."), tokens: tokens, fed: part})
				}
				return subjects, true, weighed
			}
		}
	}
	return subjects, false, weighed
}

// TokensOverlap is subjectsOverlap on patterns that are split already, for a filter that is compared with
// many others.
func TokensOverlap(aTokens, bTokens []string) bool {
	for index := 0; index < len(aTokens) && index < len(bTokens); index++ {
		aToken, bToken := aTokens[index], bTokens[index]
		if aToken == ">" || bToken == ">" {
			return true
		}
		if aToken != "*" && bToken != "*" && aToken != bToken {
			return false
		}
	}
	return len(aTokens) == len(bTokens)
}

var namedOnlyTokens = func() [][]string {
	var named [][]string
	for _, kind := range contracts.GithubTopicKinds {
		if contracts.GithubKindNamedOnly(kind) {
			named = append(named, strings.Split(contracts.GithubTopicPrefix+"*.*."+kind+".>", "."))
		}
	}
	return named
}()

func takesNamedOnly(tokens []string) bool {
	return slices.ContainsFunc(namedOnlyTokens, func(named []string) bool { return TokensOverlap(tokens, named) })
}

func mergeTokens(a, b filterSubject) [][]string {
	if contracts.NamesGithubNamedOnlyKind(a.subject) && contracts.NamesGithubNamedOnlyKind(b.subject) {
		return [][]string{generalTokens(a.tokens, b.tokens)}
	}
	merged := append(commonTokenPrefix(a.tokens, b.tokens), ">")
	if !takesNamedOnly(merged) || takesNamedOnly(a.tokens) || takesNamedOnly(b.tokens) {
		return [][]string{merged}
	}
	general := strings.Join(generalTokens(a.tokens, b.tokens), ".")
	if !strings.HasPrefix(general, contracts.GithubTopicPrefix) {
		return [][]string{merged}
	}
	parts := contracts.GithubSessionTopics(general)
	split := make([][]string, 0, len(parts))
	for _, part := range parts {
		tokens := strings.Split(part, ".")
		if takesNamedOnly(tokens) {
			return [][]string{merged}
		}
		split = append(split, tokens)
	}
	return split
}

func generalTokens(a, b []string) []string {
	general := make([]string, 0, max(len(a), len(b)))
	for index := 0; index < len(a) && index < len(b); index++ {
		switch {
		case a[index] == ">" || b[index] == ">":
			return append(general, ">")
		case a[index] == b[index]:
			general = append(general, a[index])
		default:
			general = append(general, "*")
		}
	}
	if len(a) != len(b) {
		general = append(general, ">")
	}
	return general
}

func commonTokenPrefix(a, b []string) []string {
	index := 0
	for index < len(a) && index < len(b) && a[index] == b[index] && a[index] != ">" {
		index++
	}
	return a[:index:index]
}
