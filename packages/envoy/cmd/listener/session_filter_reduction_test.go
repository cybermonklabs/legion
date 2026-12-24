package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
)

func TestAFilterWhoseTopicsReduceToAnotherSessionsSubjectsLeavesThemOut(t *testing.T) {
	t.Parallel()
	t.Run("task subagent subscription uses only the parent's exact physical filter", func(t *testing.T) {
		const (
			parent = "ses_v"
			agent  = "notifications.agent."
			alias  = "subagent~c2VzX3Y~child"
			legacy = agent + alias
		)
		bad := []string{
			agent + "subagent~c2VzX3c~child",
			agent + "PRIV.subagent~c2VzX3c~child",
			agent + "*." + alias,
			agent + "PRIV.subagent~c2VzX3Y~*",
			legacy + ".lookalike",
			agent + "subagent~c2VzX3Y=~child",
		}
		for _, spelling := range []string{legacy, agent + "PRIV." + alias} {
			requested := append(slices.Clone(bad), spelling)
			row := store.MergedTopics(parent, nil, nil, requested)
			if !slices.Equal(row, []string{spelling}) {
				t.Errorf("planned interests = %v, want only %q", row, spelling)
			}
			for _, topics := range [][]string{row, requested} {
				got := bus.SessionConsumerFilters(sessionConsumerFilter(parent, topics))
				want := []string{agent + parent, agent + "*." + parent, legacy}
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Errorf("durable filters from %v = %v, want %v", topics, got, want)
				}
			}
		}
	})
	const (
		session  = "ses_reduction"
		chainA   = "notifications.envoy.exceptions.notifications.github.*.pr"
		chainB   = "notifications.envoy.exceptions.notifications.github.repo.*"
		chainC   = "notifications.envoy.exceptions.*.github.foo"
		issueOld = "notifications.envoy.exceptions.notifications.dispatch.issue.KEY-1.>"
		issueNew = "notifications.envoy.exceptions.notifications.dispatch.issue.KEY.KEY-1.>"
		formMate = "notifications.envoy.exceptions.*.dispatch.issue.KEY.KEY-1.foo"
		github   = "notifications.envoy.exceptions.notifications.github.>"
		every    = "notifications.envoy.exceptions.>"
	)
	for _, tc := range []struct {
		name    string
		topics  []string
		kept    []string
		left    []string
		premise func(t *testing.T)
	}{
		{
			name:   "a wildcard first token beside a team wildcard",
			topics: []string{"*.team.foo", "notifications.team.*"},
			kept:   []string{"notifications.team.*"},
			left:   []string{"*.team.foo"},
		},
		{
			name:   "two exception-lane wildcards an earlier build's row holds",
			topics: []string{"notifications.envoy.exceptions.foo.*", "notifications.envoy.exceptions.*.bar", "notifications.team.deploy"},
			kept:   []string{"notifications.team.deploy"},
			left:   []string{"notifications.envoy.exceptions.foo.*", "notifications.envoy.exceptions.*.bar"},
		},
		{
			name: "the same pair beside an exception-lane wildcard that merges with neither",
			topics: []string{
				"notifications.envoy.exceptions.foo.*", "notifications.envoy.exceptions.*.bar",
				github, "notifications.team.deploy",
			},
			kept: []string{github, "notifications.team.deploy"},
			left: []string{"notifications.envoy.exceptions.foo.*", "notifications.envoy.exceptions.*.bar"},
		},
		{
			name: "the pair beside another session's agent subject an earlier build left",
			topics: []string{
				contracts.LegacyAgentSubject("ses_other"),
				"notifications.envoy.exceptions.foo.*", "notifications.envoy.exceptions.*.bar", "notifications.team.deploy",
			},
			kept: []string{contracts.LegacyAgentSubject("ses_other"), "notifications.team.deploy"},
			left: []string{"notifications.envoy.exceptions.foo.*", "notifications.envoy.exceptions.*.bar"},
		},
		{
			name:   "a chain of merges whose last reaches every exception lane",
			topics: []string{chainA, chainB, chainC, "notifications.team.deploy"},
			kept:   []string{"notifications.team.deploy"},
			left:   []string{chainA, chainB, chainC},
			premise: func(t *testing.T) {
				if got := bus.SessionConsumerFilters([]string{chainA, chainB}); !slices.Equal(got, []string{github}) || bus.ReachesPrivateStreamSubject(session, github, nil) {
					t.Fatalf("%s and %s reduce to %v, want %s alone, which reaches no private subject", chainA, chainB, got, github)
				}
				for _, other := range []string{chainA, chainB} {
					if bus.SubjectsOverlap(chainC, other) {
						t.Fatalf("%s overlaps %s, so it would merge with it as the row spells them", chainC, other)
					}
				}
				if got := bus.SessionConsumerFilters([]string{chainA, chainB, chainC}); !slices.Equal(got, []string{every}) || !bus.ReachesPrivateStreamSubject(session, every, nil) {
					t.Fatalf("the chain reduces to %v, want %s, which reaches another session's failed deliveries", got, every)
				}
			},
		},
		{
			name:   "a pair that merges only through one topic's new form beside a wildcard that fed no merge",
			topics: []string{issueOld, formMate, github, "notifications.team.deploy"},
			kept:   []string{github, "notifications.team.deploy"},
			left:   []string{issueOld, formMate},
			premise: func(t *testing.T) {
				if got := contracts.TopicForms(issueOld); !slices.Equal(got, []string{issueOld, issueNew}) {
					t.Fatalf("the forms of %s are %v, want it and %s", issueOld, got, issueNew)
				}
				if bus.SubjectsOverlap(formMate, issueOld) || !bus.SubjectsOverlap(formMate, issueNew) {
					t.Fatalf("%s must overlap the new form %s and not the old %s", formMate, issueNew, issueOld)
				}
				for _, other := range []string{issueOld, issueNew, formMate} {
					if bus.SubjectsOverlap(github, other) {
						t.Fatalf("%s overlaps %s, so it would feed a merge", github, other)
					}
				}
				if got := bus.SessionConsumerFilters([]string{issueOld, formMate, github}); !slices.Equal(got, []string{every}) {
					t.Fatalf("the row reduces to %v, want %s, which contains %s", got, every, github)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.premise != nil {
				tc.premise(t)
			}
			for _, topic := range tc.topics {
				if hasWildcardToken(topic) && bus.ReachesPrivateStreamSubject(session, topic, nil) {
					t.Fatalf("%s reaches a private subject by itself; the row needs wildcards that pass the rule alone", topic)
				}
			}
			filter := sessionConsumerFilter(session, tc.topics)
			var literalForms []string
			for _, topic := range filter {
				if !hasWildcardToken(topic) {
					literalForms = append(literalForms, contracts.TopicForms(topic)...)
				}
			}
			for _, reduced := range bus.SessionConsumerFilters(filter) {
				if strings.ContainsAny(reduced, "*>") && !slices.Contains(literalForms, reduced) && bus.ReachesPrivateStreamSubject(session, reduced, nil) {
					t.Errorf("the filter %v reduces to %s, which reaches another session's private subjects", filter, reduced)
				}
			}
			for _, topic := range tc.kept {
				if !slices.Contains(filter, topic) {
					t.Errorf("the filter %v lacks %s, which fed no merge reaching another session", filter, topic)
				}
			}
			for _, topic := range tc.left {
				if slices.Contains(filter, topic) {
					t.Errorf("the filter %v holds %s", filter, topic)
				}
			}
			if !slices.Contains(filter, contracts.LegacyAgentSubject(session)) {
				t.Errorf("the filter %v lacks the session's own agent subject", filter)
			}
		})
	}
}
