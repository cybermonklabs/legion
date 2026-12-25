package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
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
				got := bus.SessionConsumerFilters(bus.SessionOwnSubjects(parent), sessionConsumerFilter(parent, topics))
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
				if got := bus.SessionConsumerFilters(nil, []string{chainA, chainB}); !slices.Equal(got, []string{github}) || bus.ReachesPrivateStreamSubject(session, github, nil) {
					t.Fatalf("%s and %s reduce to %v, want %s alone, which reaches no private subject", chainA, chainB, got, github)
				}
				for _, other := range []string{chainA, chainB} {
					if bus.SubjectsOverlap(chainC, other) {
						t.Fatalf("%s overlaps %s, so it would merge with it as the row spells them", chainC, other)
					}
				}
				if got := bus.SessionConsumerFilters(nil, []string{chainA, chainB, chainC}); !slices.Equal(got, []string{every}) || !bus.ReachesPrivateStreamSubject(session, every, nil) {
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
				if got := bus.SessionConsumerFilters(nil, []string{issueOld, formMate, github}); !slices.Equal(got, []string{every}) {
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
			filters := bus.SessionConsumerFilters(bus.SessionOwnSubjects(session), filter)
			for _, reduced := range filters {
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
			if !slices.Contains(filters, contracts.LegacyAgentSubject(session)) {
				t.Errorf("the consumer filters %v lack the session's own agent subject", filters)
			}
		})
	}
}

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
		name     string
		topics   []string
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
			want: ownWithoutDispatchWith(
				"notifications.dispatch.agent.>",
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
			name:   "disjoint Dispatch follows beside the own form",
			topics: []string{"notifications.dispatch.agent.INFRA.>", "notifications.dispatch.*.OTHER.*.>"},
			followed: []string{
				"notifications.dispatch.agent.INFRA.>",
				"notifications.dispatch.*.OTHER.*.>",
			},
			want: ownWithoutDispatchWith(
				"notifications.dispatch.agent.>",
				"notifications.dispatch.document.OTHER.*.>",
				"notifications.dispatch.issue.OTHER.*.>",
				"notifications.dispatch.project.OTHER.*.>",
				"notifications.dispatch.record.OTHER.*.>",
				"notifications.dispatch.server.OTHER.*.>",
			),
		},
		{
			name:   "one issue's every family beside its project's issue comments",
			topics: []string{"notifications.dispatch.*.INFRA-1.*.>", "notifications.dispatch.issue.INFRA.*.comment.>"},
			followed: []string{
				"notifications.dispatch.*.INFRA-1.*.>",
				"notifications.dispatch.issue.INFRA.*.comment.>",
			},
			want: ownWith(
				"notifications.dispatch.agent.INFRA-1.*.>",
				"notifications.dispatch.document.INFRA-1.*.>",
				"notifications.dispatch.issue.INFRA-1.*.>",
				"notifications.dispatch.issue.INFRA.*.comment.>",
				"notifications.dispatch.project.INFRA-1.*.>",
				"notifications.dispatch.record.INFRA-1.*.>",
				"notifications.dispatch.server.INFRA-1.*.>",
			),
		},
		{
			name:     "one issue's every family alone",
			topics:   []string{"notifications.dispatch.*.INFRA-1.*.>"},
			followed: []string{"notifications.dispatch.*.INFRA-1.*.>"},
			want: ownWith(
				"notifications.dispatch.agent.INFRA-1.*.>",
				"notifications.dispatch.document.INFRA-1.*.>",
				"notifications.dispatch.issue.INFRA-1.*.>",
				"notifications.dispatch.project.INFRA-1.*.>",
				"notifications.dispatch.record.INFRA-1.*.>",
				"notifications.dispatch.server.INFRA-1.*.>",
			),
		},
		{
			name:     "another session's form under every project",
			topics:   []string{otherWildcard},
			followed: []string{otherWildcard},
			want:     ownWith(otherWildcard),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := bus.SessionConsumerFilters(bus.SessionOwnSubjects(session), sessionConsumerFilter(session, tc.topics))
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

func TestDisjointDispatchFollowsDeliverNoUnrelatedOwnerEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		session   string
		follows   []string
		delivered []string
		withheld  []string
	}{
		{
			name:    "the own form's project lane beside every family of another project",
			session: "ses_disjoint_dispatch_follows",
			follows: []string{"notifications.dispatch.agent.INFRA.>", "notifications.dispatch.*.OTHER.*.>"},
			delivered: []string{
				"notifications.dispatch.issue.OTHER.OTHER-1.comment.created",
				"notifications.dispatch.document.OTHER.guide.updated",
				"notifications.dispatch.project.OTHER.members.changed",
				"notifications.dispatch.record.OTHER.item.updated",
				"notifications.dispatch.server.OTHER.instance.changed",
			},
			withheld: []string{
				"notifications.dispatch.issue.INFRA.INFRA-1.comment.created",
				"notifications.dispatch.issue.PUBLIC.PUBLIC-1.comment.created",
				"notifications.dispatch.document.PUBLIC.guide.updated",
				"notifications.dispatch.issue.OTHER.OTHER-1",
			},
		},
		{
			name:    "one issue's every family beside its project's issue comments",
			session: "ses_disjoint_issue_follows",
			follows: []string{"notifications.dispatch.*.INFRA-1.*.>", "notifications.dispatch.issue.INFRA.*.comment.>"},
			delivered: []string{
				"notifications.dispatch.issue.INFRA-1.issue.updated",
				"notifications.dispatch.issue.INFRA-1.comment.created",
				"notifications.dispatch.record.INFRA-1.item.updated",
				"notifications.dispatch.issue.INFRA.INFRA-1.comment.created",
				"notifications.dispatch.issue.INFRA.INFRA-2.comment.created",
			},
			withheld: []string{
				"notifications.dispatch.issue.INFRA.INFRA-2.issue.updated",
				"notifications.dispatch.issue.INFRA.INFRA-2.updated",
				"notifications.dispatch.issue.INFRA-2.issue.updated",
				"notifications.dispatch.issue.INFRA.INFRA-1.issue.updated",
				"notifications.dispatch.issue.INFRA.INFRA-1",
			},
		},
		{
			name:    "one issue's every family alone",
			session: "ses_lone_issue_follow",
			follows: []string{"notifications.dispatch.*.INFRA-1.*.>"},
			delivered: []string{
				"notifications.dispatch.issue.INFRA-1.issue.updated",
				"notifications.dispatch.issue.INFRA-1.comment.created",
				"notifications.dispatch.document.INFRA-1.guide.updated",
				"notifications.dispatch.record.INFRA-1.item.updated",
			},
			withheld: []string{
				"notifications.dispatch.issue.INFRA.INFRA-1.issue.updated",
				"notifications.dispatch.issue.INFRA.INFRA-1.comment.created",
				"notifications.dispatch.issue.INFRA.INFRA-2.issue.updated",
				"notifications.dispatch.issue.INFRA-2.issue.updated",
				"notifications.dispatch.issue.INFRA-1.updated",
			},
		},
		{
			name:    "every family's comments of a project beside two narrower issue comment follows",
			session: "ses_k_triple_follows",
			follows: []string{
				"notifications.dispatch.*.INFRA.*.comment.>",
				"notifications.dispatch.issue.INFRA.!.comment.>",
				"notifications.dispatch.issue.INFRA.*.comment.*",
			},
			delivered: []string{
				"notifications.dispatch.issue.INFRA.INFRA-1.comment.created",
				"notifications.dispatch.issue.INFRA.!.comment.created",
				"notifications.dispatch.document.INFRA.spec.comment.added",
			},
			withheld: []string{
				"notifications.dispatch.issue.INFRA.INFRA-2.issue.updated",
				"notifications.dispatch.issue.INFRA.INFRA-1",
				"notifications.dispatch.issue.OTHER.OTHER-1.comment.created",
			},
		},
		{
			name:    "a merge-state follow over every owner beside a merge-state follow of one owner",
			session: "ses_merge_state_pair",
			follows: []string{
				"notifications.github.*.*.merge_state.ses_merge_state_pair.acme.widgets.7",
				"notifications.github.acme.widgets.merge_state.ses_merge_state_pair.acme.widgets.8",
			},
			delivered: []string{
				"notifications.github.acme.widgets.merge_state.ses_merge_state_pair.acme.widgets.8",
			},
			withheld: []string{
				"notifications.github.acme.widgets.merge_state.ses_merge_state_pair.acme.widgets.9",
				"notifications.github.acme.widgets.merge_state.ses_merge_state_pair.acme.widgets.7",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			filters := bus.SessionConsumerFilters(bus.SessionOwnSubjects(tc.session), sessionConsumerFilter(tc.session, tc.follows))
			for _, subject := range slices.Concat(tc.delivered, tc.withheld) {
				want := slices.Contains(tc.delivered, subject)
				got := slices.ContainsFunc(filters, func(filter string) bool { return bus.SubjectContains(filter, subject) })
				if got != want {
					t.Errorf("consumer filters %q cover %s: %v, want %v", filters, subject, got, want)
				}
			}
			rig := newRelayRigPatient(t)
			standIn := startSessionStandIn(t, rig.url, tc.session, answerDone)
			rig.subscribe(t, consumerRegistration(tc.session, "epoch-1", tc.follows...))
			for _, subject := range tc.delivered {
				item, _ := rig.storeEvent(t, subject)
				requireFrames(t, standIn.receive(t, 1), item)
			}
			for _, subject := range tc.withheld {
				rig.storeEvent(t, subject)
			}
			rig.noneThroughMarker(t, standIn, tc.session)
		})
	}
}

func TestAPauseProbeOfAFrameOnTheSessionsOwnSubjectResendsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		subject func(t *testing.T, sessionID string) string
	}{
		{name: "the legacy agent subject", subject: func(_ *testing.T, sessionID string) string { return contracts.LegacyAgentSubject(sessionID) }},
		{name: "Dispatch's form", subject: func(t *testing.T, sessionID string) string { return formSubject(t, "INFRA", sessionID) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
			fake := clocktest.New(time.Unix(0, 0))
			rig.relays.clock = fake
			sessionID := "ses_probe_own_" + id.New()
			standIn := startSessionStandIn(t, rig.url, sessionID, nil)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			stored, _ := rig.storeEvent(t, tc.subject(t, sessionID))
			rig.relays.setOwned(true)
			frame := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, stored)
			expireReceiptWait(t, fake)
			backoff := fake.Now().Add(relayPauseFirst)
			fake.AwaitArmedAt(t, "the pause on the unanswered frame", backoff)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
			fake.Set(backoff)
			resend := standIn.receive(t, 1)[0]
			requireRewinds(t, rig, sessionID)
			if resend.seq != frame.seq || resend.msg.Reply != frame.msg.Reply {
				t.Fatalf("after the backoff the session got %d on reply subject %s, want the probe's resend of %d on %s", resend.seq, resend.msg.Reply, frame.seq, frame.msg.Reply)
			}
		})
	}
}

func TestASessionWhoseSplitFiltersPassTheServersBoundGetsNoOtherSessionsForm(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "max_payload: 65536\n", []string{"-js"}, true)
	rig := newRelayRigUnownedOn(t, relayRigClient(t, url), url, relayPauseFirst, relayPauseMax)
	rig.relays.receiptWait = math.MaxInt64
	rig.relays.setOwned(true)
	const sessionID = "ses_split_past_bound"
	project := "P000000000"
	var follows []string
	for i := range 300 {
		follows = append(follows, fmt.Sprintf("notifications.dispatch.*.P%09d.>", i))
	}
	met := metrics.New()
	rig.deps.consumers.ownFormsLeftOut = newListenerDeliverySeries(met).ownFormsLeftOut
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", follows...))
	followed, _ := rig.storeEvent(t, "notifications.dispatch.issue."+project+".comment.created")
	requireFrames(t, standIn.receive(t, 1), followed)
	rig.storeEvent(t, "notifications.dispatch.agent."+project+".ses_other_form")
	rig.noneThroughMarker(t, standIn, sessionID)
	if counted := seriesOf(t, chainMetrics(met)(t), "envoy_session_own_form_left_out_total"); counted[`lane="dispatch"`] != 1 {
		t.Fatalf("the registration's create counted %v own forms left out, want lane dispatch once", counted)
	}
}
