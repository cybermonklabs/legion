package bus

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

const propertySession = "ses_property"

var theFourFormLanes = []string{
	"notifications.dispatch.agent.>",
	"notifications.github._._.merge_state.>",
	"notifications.envoy.brokerwake.>",
	"notifications.envoy.notice.>",
}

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

type propertyFamily struct {
	prefix string
	named  string
}

var propertyFamilies = []propertyFamily{
	{prefix: "notifications.agent."},
	{prefix: "notifications.dispatch.document."},
	{prefix: "notifications.dispatch.issue."},
	{prefix: "notifications.dispatch.project."},
	{prefix: "notifications.dispatch.record."},
	{prefix: "notifications.dispatch.agent."},
	{prefix: "notifications.dispatch.server."},
	{prefix: "notifications.dispatch.ledger.", named: "a Dispatch family no row declares"},
	{prefix: "notifications.github."},
	{prefix: "notifications.github.acme.widgets.pr."},
	{prefix: "notifications.github.acme.widgets.merge_state.", named: "the merge-state kind outside its lane"},
	{prefix: "notifications.github.acme.widgets.zzz.", named: "a GitHub kind the contracts do not declare"},
	{prefix: "notifications.github._._.merge_state."},
	{prefix: "notifications.slack."},
	{prefix: "notifications.legion."},
	{prefix: "notifications.team."},
	{prefix: "notifications.envoy.brokerwake."},
	{prefix: "notifications.envoy.notice."},
	{prefix: "notifications.envoy.exceptions.notifications.agent."},
	{prefix: "notifications.foo.", named: "a subject the stream does not capture"},
	{prefix: "notifications.envoy.agent.", named: "a subject the stream does not capture"},
	{prefix: "foo.dispatch.issue.", named: "a subject the stream does not capture"},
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

type propertySubject struct {
	subject string
	tokens  []string
	inLane  bool
	named   string
}

func propertySubjects() []propertySubject {
	lanes := splitAll(theFourFormLanes)
	var subjects []propertySubject
	for _, family := range propertyFamilies {
		for _, tail := range propertyTails {
			subject := family.prefix + tail
			tokens := strings.Split(subject, ".")
			inLane := slices.ContainsFunc(lanes, func(lane []string) bool { return matchesTokens(lane, tokens) })
			subjects = append(subjects, propertySubject{subject: subject, tokens: tokens, inLane: inLane, named: family.named})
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

func mainFilters(session string, follows []string) []string {
	forms := contracts.TopicForms(contracts.LegacyAgentSubject(session))
	for _, follow := range follows {
		forms = append(forms, contracts.TopicForms(follow)...)
	}
	return ReduceFilterSubjects(forms)
}

func headFilters(session string, follows []string) []string {
	return SessionConsumerFilters(SessionOwnSubjects(session), follows)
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

func requireOwnFormsJoinOnlyInsideTheirLanes(t *testing.T, subjects []propertySubject, follows []string) {
	t.Helper()
	want := splitAll(mainFilters(propertySession, follows))
	own := SessionOwnSubjects(propertySession)
	for _, order := range permutations(follows) {
		filters := headFilters(propertySession, order)
		got := splitAll(filters)
		for _, subject := range subjects {
			if subject.inLane {
				continue
			}
			head, main := coveredBy(got, subject.tokens), coveredBy(want, subject.tokens)
			switch {
			case subject.named == "" && head != main:
				t.Fatalf("following %q, the head's filters %q cover %s: %t; main's %q: %t", order, filters, subject.subject, head, mainFilters(propertySession, follows), main)
			case subject.named != "" && head && !main:
				t.Fatalf("following %q, the head's filters %q cover %s, %s, which main's %q do not", order, filters, subject.subject, subject.named, mainFilters(propertySession, follows))
			}
		}
		for i, a := range filters {
			for _, b := range filters[i+1:] {
				if SubjectsOverlap(a, b) {
					t.Fatalf("following %q, the head's filters %q hold %s and %s, which overlap", order, filters, a, b)
				}
			}
		}
		for _, form := range own {
			if !slices.ContainsFunc(filters, func(filter string) bool { return SubjectContains(filter, form) }) {
				t.Fatalf("following %q, the head's filters %q leave out the own subject %s", order, filters, form)
			}
		}
	}
}

func TestOwnFormsJoinTheFollowsOnlyInsideTheirLanes(t *testing.T) {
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
		{name: "a follow of every kind over every owner beside a merge-state follow of one owner", follows: []string{everyKindOverEveryOwner, mergeStateOfOneOwner}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requireOwnFormsJoinOnlyInsideTheirLanes(t, subjects, row.follows)
		})
	}
	t.Run("drawn follow sets", func(t *testing.T) {
		t.Parallel()
		for _, set := range slices.Concat(drawnFollowSets(1, 120, 3), drawnFollowSets(2, 30, 4)) {
			requireOwnFormsJoinOnlyInsideTheirLanes(t, subjects, set)
		}
	})
	t.Run("a merge-state follow of one owner keeps its pull request and no other", func(t *testing.T) {
		t.Parallel()
		filters := splitAll(headFilters(propertySession, []string{mergeStateOverEveryOwner, mergeStateOfOneOwner}))
		for subject, want := range map[string]bool{
			"notifications.github.acme.widgets.merge_state." + propertySession + ".acme.widgets.8": true,
			"notifications.github.acme.widgets.merge_state." + propertySession + ".acme.widgets.9": false,
			"notifications.github._._.merge_state." + propertySession + ".acme.widgets.9":          true,
		} {
			if got := coveredBy(filters, strings.Split(subject, ".")); got != want {
				t.Errorf("the head's filters cover %s: %t, want %t", subject, got, want)
			}
		}
	})
	t.Run("the named cases", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			follow, subject string
		}{
			{follow: "notifications.dispatch.*.INFRA.>", subject: "notifications.dispatch.ledger.INFRA.guide.updated"},
			{follow: "notifications.*.agent.INFRA.>", subject: "notifications.foo.agent.INFRA.x"},
			{follow: "*.dispatch.*.INFRA.>", subject: "foo.dispatch.issue.INFRA.x"},
			{follow: mergeStateOverEveryOwner, subject: "notifications.github.acme.widgets.merge_state." + propertySession + ".acme.widgets.7"},
			{follow: everyKindOverEveryOwner, subject: "notifications.github.acme.widgets.zzz." + propertySession + ".acme.widgets.7"},
		} {
			tokens := strings.Split(row.subject, ".")
			follows := []string{row.follow}
			if !coveredBy(splitAll(mainFilters(propertySession, follows)), tokens) {
				t.Fatalf("UNKNOWN: main's filters of %s do not cover %s, so this row weighs nothing", row.follow, row.subject)
			}
			if filters := headFilters(propertySession, follows); coveredBy(splitAll(filters), tokens) {
				t.Errorf("the head's filters %q of %s cover %s: a split takes no subject of a Dispatch family or GitHub kind no row declares, of the merge-state kind outside its lane, nor one the stream does not capture", filters, row.follow, row.subject)
			}
		}
	})
}
