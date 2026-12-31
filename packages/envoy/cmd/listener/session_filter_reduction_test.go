package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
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

// TestASessionsReducedFilterTakesItsOwnFormsAndKeepsEveryFollowExact holds each filter list a session's
// follows give: the reduction of the follows as they are, the private forms of each that reaches
// Dispatch's events or records, and beside them each own subject that no follow contains.
func TestASessionsReducedFilterTakesItsOwnFormsAndKeepsEveryFollowExact(t *testing.T) {
	t.Parallel()
	const session = "ses_own_forms"
	const dispatchOwn = "notifications.dispatch.agent.*.ses_own_forms"
	own := bus.SessionOwnSubjects(session)
	ownWith := func(filters ...string) []string { return append(slices.Clone(own), filters...) }
	const (
		everyRepository = "notifications.github.>"
		repository      = "notifications.github.acme.widgets.>"
		pullRequest     = "notifications.github.acme.widgets.pr.7.>"
		sessionKinds    = "notifications.github.*.*.*.ses_own_forms.>"
		formLane        = "notifications.dispatch.agent.INFRA.>"
		otherLiteral    = "notifications.dispatch.agent.INFRA.ses_other_forms"
		otherWildcard   = "notifications.dispatch.agent.*.ses_other_forms"
		everyFamily     = "notifications.dispatch.*.INFRA.>"
		otherProject    = "notifications.dispatch.*.OTHER.*.>"
		oneIssue        = "notifications.dispatch.*.INFRA-1.*.>"
		issueComments   = "notifications.dispatch.issue.INFRA.*.comment.>"
		everyComment    = "notifications.dispatch.*.INFRA.*.comment.>"

		mergeOfEveryOwner = "notifications.github.*.*.merge_state.ses_own_forms.acme.widgets.7"
		mergeOfOneOwner   = "notifications.github.acme.widgets.merge_state.ses_own_forms.acme.widgets.8"
	)
	for _, tc := range []struct {
		name   string
		topics []string
		want   []string
	}{
		{name: "a session with no row", want: own},
		{
			name:   "a follow of all of Dispatch's lane, which contains the own form",
			topics: []string{"notifications.dispatch.>"},
			want:   slices.DeleteFunc(ownWith("notifications.dispatch.>", "private.*.notifications.dispatch.issue.>", "private.*.notifications.dispatch.project.>", "private.*.notifications.dispatch.document.>", "private.*.notifications.dispatch.record.>"), func(subject string) bool { return subject == dispatchOwn }),
		},
		{name: "a follow of all of GitHub's lane", topics: []string{everyRepository}, want: ownWith(contracts.GithubSessionTopics(everyRepository)...)},
		{name: "a repository's follow", topics: []string{repository}, want: ownWith(contracts.GithubSessionTopics(repository)...)},
		{name: "a pull request's follow", topics: []string{pullRequest}, want: ownWith(pullRequest)},
		{name: "a follow of every kind of every repository under the session's id", topics: []string{sessionKinds}, want: ownWith(contracts.GithubSessionTopics(sessionKinds)...)},
		{name: "a Dispatch follow of every family of one project", topics: []string{everyFamily}, want: ownWith(everyFamily, "private.INFRA.notifications.dispatch.issue.INFRA.>", "private.INFRA.notifications.dispatch.project.INFRA.>", "private.INFRA.notifications.dispatch.document.INFRA.>", "private.INFRA.notifications.dispatch.record.INFRA.>")},
		{name: "another session's literal form and Dispatch's form lane of one project", topics: []string{otherLiteral, formLane}, want: ownWith(formLane)},
		{name: "disjoint Dispatch follows beside the own form", topics: []string{formLane, otherProject}, want: ownWith(formLane, otherProject, "private.OTHER.notifications.dispatch.issue.OTHER.*.>", "private.OTHER.notifications.dispatch.project.OTHER.*.>", "private.OTHER.notifications.dispatch.document.OTHER.*.>", "private.OTHER.notifications.dispatch.record.OTHER.*.>")},
		{name: "one issue's every family beside its project's issue comments", topics: []string{oneIssue, issueComments}, want: ownWith(oneIssue, issueComments, "private.INFRA.notifications.dispatch.issue.INFRA.INFRA-1.*.>", "private.INFRA.notifications.dispatch.issue.INFRA.*.comment.>")},
		{name: "one issue's every family alone", topics: []string{oneIssue}, want: ownWith(oneIssue, "private.INFRA.notifications.dispatch.issue.INFRA.INFRA-1.*.>")},
		{
			name:   "every family's comments of a project beside two narrower issue comment follows",
			topics: []string{everyComment, "notifications.dispatch.issue.INFRA.!.comment.>", "notifications.dispatch.issue.INFRA.*.comment.*"},
			want:   ownWith(everyComment, "private.INFRA.notifications.dispatch.issue.INFRA.*.comment.>", "private.INFRA.notifications.dispatch.project.INFRA.*.comment.>", "private.INFRA.notifications.dispatch.document.INFRA.*.comment.>", "private.INFRA.notifications.dispatch.record.INFRA.*.comment.>"),
		},
		{name: "two merge-state follows beside the session's own form", topics: []string{mergeOfEveryOwner, mergeOfOneOwner}, want: ownWith(mergeOfEveryOwner, mergeOfOneOwner)},
		{name: "another session's form under every project", topics: []string{otherWildcard}, want: ownWith(otherWildcard)},
		{name: "the session's own form under one project, which the own form contains", topics: []string{"notifications.dispatch.agent.INFRA." + session}, want: own},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := bus.SessionConsumerFilters(own, sessionConsumerFilter(session, tc.topics))
			if want := slices.Sorted(slices.Values(tc.want)); !slices.Equal(got, want) {
				t.Errorf("the consumer of %s following %v filters on\n%q\nwant\n%q", session, tc.topics, got, want)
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
				"notifications.github.acme.widgets.merge_state.ses_merge_state_pair.acme.widgets.7",
			},
			withheld: []string{
				"notifications.github.acme.widgets.merge_state.ses_merge_state_pair.acme.widgets.9",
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

// TestAnOwnFormAFollowAlsoMatchesArrivesOnceAndAnotherSessionsDoesNot holds a session whose follow of
// every Dispatch family of a project matches its own form there too: the consumer has both filters,
// and the session gets its own copy once, while the relay withholds another session's.
func TestAnOwnFormAFollowAlsoMatchesArrivesOnceAndAnotherSessionsDoesNot(t *testing.T) {
	t.Parallel()
	rig := newRelayRigPatient(t)
	const sessionID = "ses_own_form_followed"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", "notifications.dispatch.*.INFRA.>"))
	rig.storeEvent(t, formSubject(t, "INFRA", "ses_other_form"))
	followed, _ := rig.storeEvent(t, "notifications.dispatch.issue.INFRA.INFRA-1.comment.created")
	own, _ := rig.storeEvent(t, formSubject(t, "INFRA", sessionID))
	requireFrames(t, standIn.receive(t, 2), followed, own)
	rig.noneThroughMarker(t, standIn, sessionID)
}
