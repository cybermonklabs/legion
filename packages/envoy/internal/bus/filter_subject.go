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
	gone := make([]bool, len(subjects))
	wildcards := indexWildcards(subjects)
	var later []int
	for i, a := range subjects {
		if gone[i] {
			continue
		}
		later = appendMayOverlap(later[:0], subjects, wildcards, i)
		for _, j := range later {
			if gone[i] {
				break
			}
			if gone[j] {
				continue
			}
			b := subjects[j]
			weighed++
			switch {
			case !TokensOverlap(a.tokens, b.tokens):
			case TokensContain(a.tokens, b.tokens):
				gone[j] = true
			case TokensContain(b.tokens, a.tokens):
				gone[i] = true
			case strings.HasPrefix(a.subject, contracts.PrivatePrefix) && strings.HasPrefix(b.subject, contracts.PrivatePrefix):
			default:
				var fed []int
				if a.fed != nil || b.fed != nil {
					fed = slices.Concat(a.fed, b.fed)
				}
				gone[i], gone[j] = true, true
				subjects = withoutGone(subjects, gone)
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
	return withoutGone(subjects, gone), false, weighed
}

func withoutGone(subjects []filterSubject, gone []bool) []filterSubject {
	kept := subjects[:0]
	for index, subject := range subjects {
		if !gone[index] {
			kept = append(kept, subject)
		}
	}
	clear(subjects[len(kept):])
	return kept
}

func (f filterSubject) literalLead() (tokens, end int) {
	for _, token := range f.tokens {
		if token == "*" || token == ">" {
			return tokens, end
		}
		tokens, end = tokens+1, end+len(token)+1
	}
	return tokens, len(f.subject)
}

type wildcardIndex struct {
	first map[string]int
	next  []int
}

func indexWildcards(subjects []filterSubject) wildcardIndex {
	index := wildcardIndex{first: make(map[string]int, len(subjects)), next: make([]int, len(subjects))}
	for i := len(subjects) - 1; i >= 0; i-- {
		tokens, end := subjects[i].literalLead()
		if tokens == len(subjects[i].tokens) {
			continue
		}
		lead := subjects[i].subject[:end]
		later, found := index.first[lead]
		if !found {
			later = len(subjects)
		}
		index.first[lead], index.next[i] = i, later
	}
	return index
}

func appendMayOverlap(later []int, subjects []filterSubject, wildcards wildcardIndex, i int) []int {
	a := subjects[i]
	tokens, end := a.literalLead()
	if tokens < len(a.tokens) {
		for j := i + 1; j < len(subjects) && strings.HasPrefix(subjects[j].subject, a.subject[:end]); j++ {
			later = append(later, j)
		}
	}
	at := 0
	for _, token := range a.tokens[:tokens] {
		j, found := wildcards.first[a.subject[:at]]
		for found && j < len(subjects) {
			if j > i {
				later = append(later, j)
			}
			j = wildcards.next[j]
		}
		at += len(token) + 1
	}
	slices.Sort(later)
	return later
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
