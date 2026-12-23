package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/store"
)

// A session's consumer filter reaches no other session's private subjects even after the server's
// filter reduction merges its topics: bus.SessionConsumerFilters replaces two overlapping topics
// that neither contains with their longest common prefix of whole tokens followed by `>`, so two
// wildcard topics that each pass the private rule alone can reduce to one that reaches every
// session's inbox. The filter holds the row's topics whatever the deployed stream captures, so it
// must hold this line itself.
//
// The rows show the ways it happens. A wildcard first token takes the reduction out of the
// notification namespace altogether: *.team.foo, which an earlier build's registration stored
// (it does not begin with notifications., so the publish verdict sends it through JetStream and
// ReachesNoSession is false for it), beside notifications.team.*, which the stream captures,
// reduce to `>`, the whole stream. The filter carries only topics that begin with the literal
// notifications., so such a topic is left out. Inside the namespace, two wildcards an earlier
// build's row may hold, notifications.envoy.exceptions.foo.* and notifications.envoy.exceptions.*.bar,
// reduce to notifications.envoy.exceptions.>, which reaches every session's failed deliveries;
// both are left out, and the filter keeps everything else, a wildcard that merged with neither of
// them among it. Another session's agent subject as an earlier build left it is a literal topic
// that stays, whose new form (notifications.agent.*.<that session>) is a reduced subject that
// reaches another session and is that literal's own, no merge; it sorts before the exception
// lanes' merge, which is left out all the same.
//
// The last two rows are the reduction's own merges, which the filter follows by provenance: the
// topics left out are exactly those whose forms fed the merges that made a reduced subject
// reaching another session. In a chain, two wildcards merge into a subject that reaches nothing
// private, and that merge then merges with a third wildcard into one that does: all three fed it,
// and all three go, though no two of them overlap as the row spells them but the first pair. And a
// pair that merges only through one topic's new form (contracts.TopicForms) goes, while a third
// wildcard the merged subject contains, which fed no merge, stays.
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
				want := append(bus.SessionOwnSubjects(parent), legacy)
				slices.Sort(got)
				slices.Sort(want)
				if !slices.Equal(got, want) {
					t.Errorf("durable filters from %v = %v, want %v", topics, got, want)
				}
			}
		}
	})
	const (
		session = "ses_reduction"
		// The chain: chainA and chainB merge into the GitHub exception lanes, which reach no
		// session's private subjects, and that merge with chainC into every exception lane.
		chainA = "notifications.envoy.exceptions.notifications.github.*.pr"
		chainB = "notifications.envoy.exceptions.notifications.github.repo.*"
		chainC = "notifications.envoy.exceptions.*.github.foo"
		// The forms: issueOld is an issue's exception lane in the old form, whose new form
		// names the key's project; formMate overlaps that new form and not the old one.
		issueOld = "notifications.envoy.exceptions.notifications.dispatch.issue.KEY-1.>"
		issueNew = "notifications.envoy.exceptions.notifications.dispatch.issue.KEY.KEY-1.>"
		formMate = "notifications.envoy.exceptions.*.dispatch.issue.KEY.KEY-1.foo"
		github   = "notifications.envoy.exceptions.notifications.github.>"
		every    = "notifications.envoy.exceptions.>"
	)
	for _, tc := range []struct {
		name   string
		topics []string
		kept   []string
		left   []string
		// premise checks what makes the row the case it names, so a change to the reduction or
		// to the forms that unmakes the case fails here rather than passing on a row that no
		// longer shows it.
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
			// A literal topic of the row stays, and so do its own forms (contracts.TopicForms): they
			// name the subjects that topic names, and no reduction of the filter's wildcards.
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

// A session's consumer filter takes each of its own per-session forms beside its agent subject in
// either form, whether or not the deployed stream captures the form's lane, and the reduction the
// consumer carries (bus.SessionConsumerFilters) keeps every follow exactly as it covers its events:
// no filter is wider than a follow, as the filter expands it, or than an own subject, except a
// merge inside a form's lane, where the relay withholds a copy that names another session. A follow
// of all of Dispatch's lane contains the session's Dispatch form and takes it in. GitHub's follows
// are expanded by kind (contracts.GithubSessionTopics), and the merge-state form's kind token,
// merge_state, is no GitHub kind, so its own filter stays beside them. A Dispatch follow with a
// wildcard family under one project overlaps the session's Dispatch form without containing it, and
// the reduction would merge the two into a filter over all of Dispatch's lane, so it is followed as
// the lane's other families under that project. Another session's form, literal or under a
// wildcard project, is a follow like any other.
func TestASessionsReducedFilterTakesItsOwnFormsAndKeepsEveryFollowExact(t *testing.T) {
	t.Parallel()
	const session = "ses_own_forms"
	const dispatchOwn = "notifications.dispatch.agent.*.ses_own_forms"
	own := []string{
		"notifications.agent.*.ses_own_forms",
		"notifications.agent.ses_own_forms",
		dispatchOwn,
		"notifications.envoy.brokerwake.ses_own_forms",
		"notifications.envoy.notice.*.ses_own_forms",
		"notifications.github._._.merge_state.ses_own_forms.>",
	}
	ownWith := func(filters ...string) []string { return append(slices.Clone(own), filters...) }
	ownWithoutDispatchWith := func(filters ...string) []string {
		return append(slices.DeleteFunc(slices.Clone(own), func(subject string) bool { return subject == dispatchOwn }), filters...)
	}
	// lanes are the forms' lanes, the one place a follow may merge with an own form.
	lanes := []string{"notifications.dispatch.agent.>", "notifications.github._._.merge_state.>", "notifications.envoy.brokerwake.>", "notifications.envoy.notice.>"}
	const (
		everyRepository = "notifications.github.>"
		repository      = "notifications.github.acme.widgets.>"
		pullRequest     = "notifications.github.acme.widgets.pr.7.>"
		sessionKinds    = "notifications.github.*.*.*.ses_own_forms.>"
		otherLiteral    = "notifications.dispatch.agent.INFRA.ses_other_forms"
		otherWildcard   = "notifications.dispatch.agent.*.ses_other_forms"
	)
	for _, tc := range []struct {
		name   string
		topics []string
		// followed is what the topics are followed as: each as it is, or its expansion.
		followed []string
		want     []string
	}{
		{name: "a session with no row", want: own},
		{
			name:     "a follow of all of Dispatch's lane",
			topics:   []string{"notifications.dispatch.>"},
			followed: []string{"notifications.dispatch.>"},
			want:     ownWithoutDispatchWith("notifications.dispatch.>"),
		},
		{
			name:     "a follow of all of GitHub's lane",
			topics:   []string{everyRepository},
			followed: contracts.GithubSessionTopics(everyRepository),
			want:     ownWith(contracts.GithubSessionTopics(everyRepository)...),
		},
		{
			name:     "a repository's follow",
			topics:   []string{repository},
			followed: contracts.GithubSessionTopics(repository),
			want:     ownWith(contracts.GithubSessionTopics(repository)...),
		},
		{
			name:     "a pull request's follow",
			topics:   []string{pullRequest},
			followed: []string{pullRequest},
			want:     ownWith(pullRequest),
		},
		{
			name:     "a follow of every kind of every repository under the session's id",
			topics:   []string{sessionKinds},
			followed: contracts.GithubSessionTopics(sessionKinds),
			want:     ownWith(contracts.GithubSessionTopics(sessionKinds)...),
		},
		{
			name:   "a Dispatch follow of every family of one project",
			topics: []string{"notifications.dispatch.*.INFRA.>"},
			followed: []string{
				"notifications.dispatch.document.INFRA.>",
				"notifications.dispatch.issue.INFRA.>",
				"notifications.dispatch.project.INFRA.>",
				"notifications.dispatch.record.INFRA.>",
				"notifications.dispatch.server.INFRA.>",
			},
			want: ownWith(
				"notifications.dispatch.document.INFRA.>",
				"notifications.dispatch.issue.INFRA.>",
				"notifications.dispatch.project.INFRA.>",
				"notifications.dispatch.record.INFRA.>",
				"notifications.dispatch.server.INFRA.>",
			),
		},
		{
			name:     "another session's literal form and Dispatch's form lane of one project",
			topics:   []string{otherLiteral, "notifications.dispatch.agent.INFRA.>"},
			followed: []string{otherLiteral, "notifications.dispatch.agent.INFRA.>"},
			want:     ownWithoutDispatchWith("notifications.dispatch.agent.>"),
		},
		{
			name:     "another session's form under every project",
			topics:   []string{otherWildcard},
			followed: []string{otherWildcard},
			want:     ownWith(otherWildcard),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := bus.SessionConsumerFilters(sessionConsumerFilter(session, tc.topics))
			want := slices.Clone(tc.want)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("the consumer of %s following %v filters on\n%q\nwant\n%q", session, tc.topics, got, want)
			}
			bounds := append(slices.Clone(own), tc.followed...)
			for _, filter := range got {
				within := func(bound string) bool { return bus.SubjectContains(bound, filter) }
				if !slices.ContainsFunc(bounds, within) && !slices.ContainsFunc(lanes, within) {
					t.Errorf("the filter %s is wider than every follow %v and every own subject, and lies in no form's lane", filter, tc.followed)
				}
			}
		})
	}
}
