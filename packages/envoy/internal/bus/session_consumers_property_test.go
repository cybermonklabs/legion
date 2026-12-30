package bus

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

const propertySession = "ses_property"

const (
	mergeStateOverEveryOwner = "notifications.github.*.*.merge_state." + propertySession + ".acme.widgets.7"
	mergeStateOfOneOwner     = "notifications.github.acme.widgets.merge_state." + propertySession + ".acme.widgets.8"
	everyKindOverEveryOwner  = "notifications.github.*.*.*." + propertySession + ".acme.widgets.7"
)

var propertyFollows = []string{
	"notifications.dispatch.*.INFRA.*.comment.>",
	"notifications.dispatch.issue.INFRA.!.comment.>",
	"notifications.dispatch.issue.INFRA.*.comment.*",
	"notifications.dispatch.agent.INFRA.>",
	"notifications.dispatch.*.OTHER.*.>",
	"notifications.dispatch.*.INFRA-1.*.>",
	"notifications.dispatch.issue.INFRA.*.comment.>",
	"notifications.dispatch.*.INFRA.>",
	"notifications.dispatch.issue.INFRA-1.>",
	"notifications.dispatch.issue.INFRA.INFRA-2.>",
	"notifications.dispatch.document.INFRA.>",
	"notifications.dispatch.agent.*.ses_other",
	"notifications.dispatch.agent.INFRA." + propertySession,
	"notifications.envoy.notice.INFRA." + propertySession,
	"notifications.dispatch.>",
	"notifications.*.agent.INFRA.>",
	"notifications.*.*.INFRA.>",
	"*.dispatch.*.INFRA.>",
	"notifications.github.acme.widgets.>",
	"notifications.github.acme.widgets.pr.7.>",
	"notifications.github.*.*.*.7.>",
	"notifications.github.>",
	mergeStateOverEveryOwner,
	mergeStateOfOneOwner,
	everyKindOverEveryOwner,
	"notifications.envoy.brokerwake.>",
	"notifications.envoy.notice.INFRA.>",
	"notifications.envoy.notice.*.ses_other",
	"notifications.team.*",
}

var propertyFamilies = []string{
	"notifications.agent.",
	"notifications.dispatch.document.",
	"notifications.dispatch.issue.",
	"private.INFRA.notifications.dispatch.issue.",
	"private.OTHER.notifications.dispatch.issue.",
	"notifications.dispatch.project.",
	"notifications.dispatch.record.",
	"notifications.dispatch.agent.",
	"notifications.dispatch.server.",
	"notifications.dispatch.ledger.",
	"notifications.github.",
	"notifications.github.acme.widgets.pr.",
	"notifications.github.acme.widgets.merge_state.",
	"notifications.github.acme.widgets.zzz.",
	"notifications.github._._.merge_state.",
	"notifications.slack.",
	"notifications.legion.",
	"notifications.team.",
	"notifications.envoy.brokerwake.",
	"notifications.envoy.notice.",
	"notifications.envoy.exceptions.notifications.agent.",
	"notifications.foo.",
	"notifications.envoy.agent.",
	"foo.dispatch.issue.",
}

var propertyTails = []string{
	"INFRA.INFRA-1.comment.created",
	"INFRA.INFRA-2.comment.created",
	"INFRA.INFRA-2.issue.updated",
	"INFRA.!.comment.created",
	"INFRA-1.comment.created",
	"INFRA-1.issue.updated",
	"INFRA-2.issue.updated",
	"OTHER.OTHER-1.comment.created",
	"OTHER.guide.updated",
	"INFRA.guide.updated",
	"INFRA." + propertySession,
	"INFRA.ses_other",
	propertySession,
	"ses_other",
	propertySession + ".acme.widgets.7",
	propertySession + ".acme.widgets.8",
	propertySession + ".acme.widgets.9",
	"agent.INFRA.x",
	"acme.widgets.pull_request.opened",
	"acme.widgets.pr.7.review",
	"x.y.z.7.w",
	"deploy",
}

func propertySubjects() [][]string {
	var subjects [][]string
	for _, family := range propertyFamilies {
		for _, tail := range propertyTails {
			subjects = append(subjects, strings.Split(family+tail, "."))
		}
	}
	return subjects
}

func splitAll(subjects []string) [][]string {
	split := make([][]string, len(subjects))
	for i, subject := range subjects {
		split[i] = strings.Split(subject, ".")
	}
	return split
}

func matchesTokens(pattern, subject []string) bool {
	for i, token := range pattern {
		if token == ">" {
			return len(subject) > i
		}
		if i >= len(subject) || token != "*" && token != subject[i] {
			return false
		}
	}
	return len(pattern) == len(subject)
}

func coveredBy(filters [][]string, subject []string) bool {
	return slices.ContainsFunc(filters, func(filter []string) bool { return matchesTokens(filter, subject) })
}

func followFilters(session string, follows []string) []string {
	forms := contracts.TopicForms(contracts.LegacyAgentSubject(session))
	for _, follow := range follows {
		for _, form := range contracts.TopicForms(follow) {
			forms = append(append(forms, form), contracts.PrivateDispatchFilters(form)...)
		}
	}
	return ReduceFilterSubjects(forms)
}

func sessionFilters(session string, follows []string) []string {
	return SessionConsumerFilters(SessionOwnSubjects(session), follows)
}

func weighEveryPair(subjects []filterSubject) ([]filterSubject, bool) {
	for i := 0; i < len(subjects); i++ {
		for j := i + 1; j < len(subjects); {
			a, b := subjects[i], subjects[j]
			switch {
			case !TokensOverlap(a.tokens, b.tokens):
				j++
			case TokensContain(a.tokens, b.tokens):
				subjects = slices.Delete(subjects, j, j+1)
			case TokensContain(b.tokens, a.tokens):
				subjects = slices.Delete(subjects, i, i+1)
				j = i + 1
			case strings.HasPrefix(a.subject, contracts.PrivatePrefix) && strings.HasPrefix(b.subject, contracts.PrivatePrefix):
				j++
			default:
				fed := slices.Concat(a.fed, b.fed)
				subjects = slices.Delete(slices.Delete(subjects, j, j+1), i, i+1)
				for _, tokens := range mergeTokens(a, b) {
					subjects = append(subjects, filterSubject{subject: strings.Join(tokens, "."), tokens: tokens, fed: fed})
				}
				return subjects, true
			}
		}
	}
	return subjects, false
}

func requireThePassOfEveryPair(t *testing.T, subjects []string) {
	t.Helper()
	pass := make([]filterSubject, len(subjects))
	for i, subject := range subjects {
		pass[i] = filterSubject{subject: subject, tokens: strings.Split(subject, "."), fed: []int{i}}
	}
	for merged := true; merged; {
		slices.SortStableFunc(pass, func(a, b filterSubject) int { return strings.Compare(a.subject, b.subject) })
		pass = compactFilters(pass)
		want, wantMerged := weighEveryPair(slices.Clone(pass))
		pass, merged, _ = reduceFilterPairs(pass)
		same := slices.EqualFunc(pass, want, func(a, b filterSubject) bool {
			return a.subject == b.subject && slices.Equal(a.tokens, b.tokens) && slices.Equal(a.fed, b.fed)
		})
		if merged != wantMerged || !same {
			t.Fatalf("a pass over %q left %v, merged %t; one that weighs every pair leaves %v, merged %t", subjects, pass, merged, want, wantMerged)
		}
	}
}

func TestAPassThatSkipsPairsLeavesWhatOneThatWeighsEveryPairLeaves(t *testing.T) {
	t.Parallel()
	t.Run("drawn follow sets", func(t *testing.T) {
		t.Parallel()
		for _, set := range slices.Concat(drawnFollowSets(3, 200, 3), drawnFollowSets(4, 100, 8), [][]string{propertyFollows}) {
			forms, _ := sessionConsumerForms(set, false)
			requireThePassOfEveryPair(t, forms)
		}
	})
	t.Run("drawn subjects", func(t *testing.T) {
		t.Parallel()
		draw := rand.New(rand.NewPCG(5, 9529))
		tokens := []string{"*", "*", "!", "0", "a", "aa", "b"}
		for range 3000 {
			subjects := make([]string, 1+draw.IntN(12))
			for i := range subjects {
				subject := make([]string, 1+draw.IntN(4))
				for at := range subject {
					subject[at] = tokens[draw.IntN(len(tokens))]
				}
				if draw.IntN(3) == 0 {
					subject[len(subject)-1] = ">"
				}
				subjects[i] = strings.Join(subject, ".")
			}
			requireThePassOfEveryPair(t, subjects)
		}
	})
}

func permutations(follows []string) [][]string {
	var all [][]string
	var permute func(int)
	order := slices.Clone(follows)
	permute = func(k int) {
		if k == len(order) {
			all = append(all, slices.Clone(order))
			return
		}
		for i := k; i < len(order); i++ {
			order[k], order[i] = order[i], order[k]
			permute(k + 1)
			order[k], order[i] = order[i], order[k]
		}
	}
	permute(0)
	return all
}

func drawnFollowSets(seed uint64, sets, size int) [][]string {
	draw := rand.New(rand.NewPCG(seed, 9529))
	drawn := make([][]string, 0, sets)
	for len(drawn) < sets {
		picked := draw.Perm(len(propertyFollows))[:size]
		set := make([]string, size)
		for i, at := range picked {
			set[i] = propertyFollows[at]
		}
		drawn = append(drawn, set)
	}
	return drawn
}

func requireOwnFormsBesideTheFollows(t *testing.T, subjects [][]string, follows []string) {
	t.Helper()
	reduced := followFilters(propertySession, follows)
	wanted := splitAll(slices.Concat(reduced, SessionOwnSubjects(propertySession)))
	for _, order := range permutations(follows) {
		filters := sessionFilters(propertySession, order)
		tokens := splitAll(filters)
		for _, subject := range subjects {
			if covered, want := coveredBy(tokens, subject), coveredBy(wanted, subject); covered != want {
				t.Fatalf("following %q, the filters %q cover %s: %t; the follows' own reduction %q or an own subject: %t", order, filters, strings.Join(subject, "."), covered, reduced, want)
			}
		}
		for i, a := range filters {
			for j, b := range filters {
				if i != j && SubjectContains(a, b) {
					t.Fatalf("following %q, the filters %q hold %s and %s, which it contains: the server refuses them", order, filters, a, b)
				}
			}
		}
	}
}

// TestAConsumersFiltersCoverItsFollowsReductionAndItsOwnSubjectsAlone holds the filters of a
// session's consumer, whatever the order of its follows: they cover a subject exactly when the
// reduction of the follows or one of the session's own subjects does, and none contains another,
// which is the one overlap the server refuses.
func TestAConsumersFiltersCoverItsFollowsReductionAndItsOwnSubjectsAlone(t *testing.T) {
	t.Parallel()
	subjects := propertySubjects()
	for _, row := range []struct {
		name    string
		follows []string
	}{
		{name: "Dispatch's form lane of one project beside every family of another", follows: []string{"notifications.dispatch.agent.INFRA.>", "notifications.dispatch.*.OTHER.*.>"}},
		{name: "one issue's every family beside its project's issue comments", follows: []string{"notifications.dispatch.*.INFRA-1.*.>", "notifications.dispatch.issue.INFRA.*.comment.>"}},
		{name: "one issue's every family alone", follows: []string{"notifications.dispatch.*.INFRA-1.*.>"}},
		{name: "every family's comments of a project beside two narrower issue comment follows", follows: []string{
			"notifications.dispatch.*.INFRA.*.comment.>",
			"notifications.dispatch.issue.INFRA.!.comment.>",
			"notifications.dispatch.issue.INFRA.*.comment.*",
		}},
		{name: "a merge-state follow over every owner beside a merge-state follow of one owner", follows: []string{mergeStateOverEveryOwner, mergeStateOfOneOwner}},
		{name: "a follow of the session's own form under one project", follows: []string{
			"notifications.dispatch.agent.INFRA." + propertySession,
			"notifications.dispatch.*.INFRA-1.*.>",
		}},
		{name: "three merge-state follows of another session, each wider at another token", follows: []string{
			"notifications.github._._.merge_state.*.acme.widgets.7",
			"notifications.github.*.*.merge_state.ses_other.acme.widgets.8",
			"notifications.github.acme.widgets.merge_state.ses_other.acme.widgets.9",
		}},
		{name: "a follow of every kind over every owner beside a merge-state follow of one owner", follows: []string{everyKindOverEveryOwner, mergeStateOfOneOwner}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireOwnFormsBesideTheFollows(t, subjects, row.follows)
		})
	}
	t.Run("drawn follow sets", func(t *testing.T) {
		t.Parallel()
		for _, set := range slices.Concat(drawnFollowSets(1, 120, 3), drawnFollowSets(2, 30, 4)) {
			requireOwnFormsBesideTheFollows(t, subjects, set)
		}
	})
}

type privateEventSubjects struct {
	private []string
	public  [][]string
}

func propertyPrivateEvents() []privateEventSubjects {
	var events []privateEventSubjects
	add := func(project, canonical string, legacy ...string) {
		events = append(events, privateEventSubjects{
			private: strings.Split(contracts.PrivateSubject(project, canonical), "."),
			public:  splitAll(append([]string{canonical}, legacy...)),
		})
	}
	for _, kind := range tokenSequences([]string{"comment", "created"}, 3) {
		for _, issue := range []struct{ project, key string }{{"INFRA", "INFRA-1"}, {"INFRA", "INFRA-2"}, {"OTHER", "OTHER-1"}} {
			add(issue.project, contracts.DispatchIssueSubject(issue.project, issue.key, kind), contracts.LegacyDispatchIssueSubject(issue.key, kind))
		}
		for _, project := range []string{"INFRA", "OTHER"} {
			add(project, "notifications.dispatch.project."+project+"."+kind)
			add(project, "notifications.dispatch.document."+project+".INFRA-1."+kind)
		}
	}
	for _, kind := range []string{"plan.recorded", "step.recorded"} {
		for _, issue := range []struct{ project, key string }{{"INFRA", "INFRA-1"}, {"INFRA", "INFRA-2"}, {"OTHER", "OTHER-1"}} {
			add(issue.project, contracts.DispatchRecordSubject(issue.project, issue.key, kind))
		}
	}
	return events
}

func tokenSequences(alphabet []string, most int) []string {
	sequences, longest := slices.Clone(alphabet), alphabet
	for range most - 1 {
		var longer []string
		for _, sequence := range longest {
			for _, token := range alphabet {
				longer = append(longer, sequence+"."+token)
			}
		}
		sequences, longest = append(sequences, longer...), longer
	}
	return sequences
}

// TestAFollowsPrivateFiltersTakeAPrivateEventExactlyWhenTheFollowTakesItsPublicTwin compares each
// follow of up to four tokens past the issue and record families and three past the project and
// document families, and each such follow with `>` after it, with every event of three issues, two
// projects and two documents and every record of those issues on the subjects it has in a public
// project.
func TestAFollowsPrivateFiltersTakeAPrivateEventExactlyWhenTheFollowTakesItsPublicTwin(t *testing.T) {
	t.Parallel()
	follows := []string{
		"notifications.>",
		"notifications.dispatch.>",
		"notifications.dispatch.issue.>",
		"*.dispatch.*.INFRA.>",
		"notifications.*.issue.*.comment.created",
		"notifications.dispatch.project.>",
		"notifications.dispatch.document.>",
		"notifications.dispatch.record.>",
		"notifications.dispatch.*.INFRA.*.created",
		"notifications.dispatch.*.INFRA.*.*.recorded",
	}
	alphabet := []string{"*", "INFRA", "OTHER", "INFRA-1", "comment", "created"}
	for _, rest := range tokenSequences(alphabet, 4) {
		follows = append(follows, contracts.DispatchIssueTopicPrefix+rest, contracts.DispatchIssueTopicPrefix+rest+".>")
	}
	for _, rest := range tokenSequences(alphabet, 3) {
		for _, family := range []string{"notifications.dispatch.project.", "notifications.dispatch.document."} {
			follows = append(follows, family+rest, family+rest+".>")
		}
	}
	for _, rest := range tokenSequences([]string{"*", "INFRA", "OTHER", "INFRA-1", "plan", "recorded"}, 4) {
		follows = append(follows, contracts.DispatchRecordTopicPrefix+rest, contracts.DispatchRecordTopicPrefix+rest+".>")
	}
	events := propertyPrivateEvents()
	taken := 0
	for _, follow := range follows {
		tokens := strings.Split(follow, ".")
		filters := contracts.PrivateDispatchFilters(follow)
		private := splitAll(filters)
		for _, event := range events {
			want := slices.ContainsFunc(event.public, func(twin []string) bool { return matchesTokens(tokens, twin) })
			if got := coveredBy(private, event.private); got != want {
				t.Fatalf("the private filters %q of %s take %s: %t; the follow takes its public twin: %t", filters, follow, strings.Join(event.private, "."), got, want)
			}
			if want {
				taken++
			}
		}
		for i, a := range filters {
			for j, b := range filters {
				if i != j && SubjectContains(a, b) {
					t.Fatalf("the private filters %q of %s hold %s, which %s contains", filters, follow, b, a)
				}
			}
		}
	}
	if taken == 0 {
		t.Fatal("control: no follow takes any event")
	}
}
