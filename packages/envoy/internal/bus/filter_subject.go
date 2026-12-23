package bus

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

// CheckFilterSubject refuses a subject a stored-message read cannot filter on: one NATS does not
// accept in a subject (checkSubject), or one with a `>` anywhere but as its last token.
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

// CanFilterOn reports whether a session's consumer filters on topic, a topic its interest row
// holds: a notification topic (NotificationTopicPrefix) a stored-message read can filter on
// (CheckFilterSubject) that is no role lane or exception lane of one. It asks nothing of the
// stream's subjects. nats-server (v2.15.1) takes a consumer filter subject no stream subject
// captures, on create and on update alike, since its consumer check (checkConsumerCfg) asks only
// that each filter be a valid subject that overlaps no other, and such a filter matches what the
// stream stores on it once a subject captures it. A topic out of the filter when that happens
// would lose every message stored on it before the filter took it in, because the consumer moves
// past a message its filter does not match as soon as it looks for its next one, at a pull request
// or a message on a subject it does filter on, and a filter update keeps that position. A role
// lane reaches its holder as a forward on the holder's agent subject, which the filter carries, and
// the stream never stores a role lane itself. Each topic it takes is filtered on in every form a
// reader takes it in (SessionConsumerFilters).
func CanFilterOn(topic string) bool {
	return strings.HasPrefix(topic, NotificationTopicPrefix) && CheckFilterSubject(topic) == nil &&
		!subjectsCapture(roleLaneSubjects, topic)
}

// SubjectContains reports whether every subject that subject matches is also matched by pattern,
// under NATS wildcard rules: `*` matches one token and `>`, as the last token, one or more. Either
// may hold wildcards; a wildcard in subject is contained only by a wildcard in pattern at least as
// wide (`a.>` contains `a.*.b` and `a.>`, `a.*` contains `a.*` but not `a.>`).
func SubjectContains(pattern, subject string) bool {
	return tokensContain(strings.Split(pattern, "."), strings.Split(subject, "."))
}

func tokensContain(patternTokens, subjectTokens []string) bool {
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

// ReduceFilterSubjects returns subjects as a set of consumer filters no two of which overlap, which
// JetStream requires of one consumer's filters, matching every subject any of them matched: a
// subject another contains (SubjectContains) is dropped, and two that overlap without either
// containing the other are replaced by their longest common prefix of whole tokens followed by `>`
// (`>` alone when the first tokens differ), until no two overlap. Two that both name a kind of
// GitHub's lane a subscriber gets only by naming it (contracts.NamesGithubNamedOnlyKind, the CI
// copies' or the Event Streams events') are replaced by the least filter that contains both, which
// names it too. Where the common prefix would take a subject of such a kind and neither of the two
// does, they are replaced by the filters of every other kind of the lane that contain both
// instead (mergeTokens). `X` and `X.>` do not overlap (one matches X alone, the other only what
// lies under X), so both stay. The result is sorted and holds each subject once, so the same set
// always reduces to the same list.
//
// A registration reduces its topics twice (sessionConsumerTarget), inside the request's own time
// budget, and a session can register hundreds of them. So each subject is split into its tokens
// once, and every pair is weighed on those tokens; a drop does not restart the scan of the pairs
// (reduceFilterPairs). SessionConsumerReduction makes the same reduction, through the same body
// (reduceFilters), and says which subjects fed each filter.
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
	reduced := make([]filterSubject, 0, len(subjects))
	for index, subject := range subjects {
		filter := filterSubject{subject: subject, tokens: strings.Split(subject, ".")}
		if fedBy != nil {
			filter.fed = []int{fedBy[index]}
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
			case !tokensOverlap(a.tokens, b.tokens):
				j++
			case tokensContain(a.tokens, b.tokens):
				subjects = slices.Delete(subjects, j, j+1)
			case tokensContain(b.tokens, a.tokens):
				subjects = slices.Delete(subjects, i, i+1)
				j = i + 1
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
	return slices.ContainsFunc(namedOnlyTokens, func(named []string) bool { return tokensOverlap(tokens, named) })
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
