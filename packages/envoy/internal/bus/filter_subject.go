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
	return TokensContain(strings.Split(pattern, "."), strings.Split(subject, "."))
}

// TokensContain is SubjectContains on two subjects already split into their tokens, for a caller
// that weighs each subject against many others and splits it once: the reduction of a consumer's
// filters here, and natsgrant.ForCallout's weighing of a grant's entries against the stream calls.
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
	// An empty list reduces to itself, given back nil or empty as it came.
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

// reduceFilters is the reduction ReduceFilterSubjects makes of subjects, which are not empty, with
// the provenance of each filter when fedBy is given: fedBy[i] is what subjects[i] stands for, and
// a filter's fed holds the fedBy of each subject it stands for, its own where it is that subject
// as it came, and every one each merge that made it took in, through each merge before it. A
// subject another contains is dropped with its provenance, since nothing of it went into the
// filter that contains it, and two equal subjects are kept once with the provenance of both
// (compactFilters). With a nil fedBy every fed stays nil, and the reduction allocates nothing for
// it.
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

// filterSubject is one subject ReduceFilterSubjects weighs, with its tokens and, where its caller
// asks for it, its provenance (reduceFilters).
type filterSubject struct {
	subject string
	tokens  []string
	fed     []int
}

// compactFilters keeps each subject of subjects, which are sorted, once, with the provenance of
// every copy of it on the one kept. It changes subjects in place.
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

// reduceFilterPairs weighs the pairs of subjects, which are sorted and each held once, in order:
// it drops each subject another contains, and at the first pair that overlaps without either
// containing the other it merges that pair, with the provenance of both, and reports true, or
// reports false when it reaches the last pair with no merge. It changes subjects in place.
//
// It reports beside them how many pairs it weighed, which reduceFilters drops and
// TestReducingTheLargestRegistrationInProductionWeighsEachPairOnce reads. That number is the
// pass's work counted the same way on every machine: a clock reads the machine the test ran on as
// much as the reduction, and a count of allocations misses a scan that weighs pairs again on tokens
// already split, which allocates nothing.
//
// A pair that does not overlap is weighed by that test alone, which settles most pairs: a subject
// that contains another overlaps it, so such a pair is neither a drop nor a merge.
//
// A drop does not restart the scan. Every pair before the one that dropped a subject was weighed
// and holds no overlap, and a drop changes no other subject and keeps the rest in their order, so
// a scan from the first pair would weigh those pairs again to the same end. The scan goes on at
// the dropped subject's place instead: with the same first subject when the second went, and with
// the subject that follows when the first went. A merge does restart it, from a sorted list: the
// merged subject is new, so every subject must be weighed against it, and it takes its own place
// in the order.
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

// namedOnlyTokens cover every subject under each kind of GitHub's lane a subscriber gets only by
// naming it (contracts.GithubKindNamedOnly): the CI copies' and the Event Streams events'.
var namedOnlyTokens = func() [][]string {
	var named [][]string
	for _, kind := range contracts.GithubTopicKinds {
		if contracts.GithubKindNamedOnly(kind) {
			named = append(named, strings.Split(contracts.GithubTopicPrefix+"*.*."+kind+".>", "."))
		}
	}
	return named
}()

// takesNamedOnly reports whether a filter of tokens takes a subject of a kind a subscriber gets
// only by naming it (namedOnlyTokens).
func takesNamedOnly(tokens []string) bool {
	return slices.ContainsFunc(namedOnlyTokens, func(named []string) bool { return TokensOverlap(tokens, named) })
}

// mergeTokens is what a and b, two filters that overlap with neither containing the other, merge
// into: their longest common prefix followed by `>`, one filter. Two filters that both name a kind
// a subscriber gets only by naming it (contracts.NamesGithubNamedOnlyKind) merge into their
// generalization (generalTokens), which keeps the kind and the tokens after it they share. Where
// the common prefix would take a subject of such a kind (namedOnlyTokens), neither a nor b takes
// one, and their generalization is a filter of GitHub's lane, it is that generalization's filters
// of every other kind of the lane (contracts.GithubSessionTopics): a session that names those
// kinds nowhere gets none of their subjects from a merge, as it gets none from a topic of its own
// (cmd/listener sessionFilter). A pair whose generalization is no filter of GitHub's lane, such as
// one with a wildcard where the lane's name goes, merges into the common prefix and `>`.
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

// generalTokens is the least filter that contains both a and b, two filters that overlap: at each
// place the token they share, or `*` where they differ, up to the first `>` of either, which ends
// it. Two filters that overlap differ in a place only where one has `*` there, and are as long
// as each other unless one ends in `>`.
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

// commonTokenPrefix is the tokens a and b begin with alike, up to the first that differs or is `>`,
// none when their first tokens differ. It is a's own leading tokens with no room past them, so an
// append to it copies them rather than writing over a.
func commonTokenPrefix(a, b []string) []string {
	index := 0
	for index < len(a) && index < len(b) && a[index] == b[index] && a[index] != ">" {
		index++
	}
	return a[:index:index]
}
