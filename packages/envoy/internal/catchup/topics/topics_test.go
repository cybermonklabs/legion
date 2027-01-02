package topics

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const own = "ses_a"

var (
	ofACME  = native.CanonicalScope{Scope: native.RoleScopePerson, Projects: []string{"ACME"}}
	every   = []string{EveryTopic}
	stored  = bus.StreamCapturableSubjects()
	unread  = visible.PrivateList{State: visible.ListUnread}
	partial = visible.PrivateList{State: visible.ListPartial}
)

func whole(private ...string) visible.PrivateList {
	return visible.PrivateList{State: visible.ListWhole, Projects: private}
}

func withWord(scope native.CanonicalScope, member string) native.CanonicalScope {
	scope.Member = member
	return scope
}

func judged(t *testing.T, allowed []string, private visible.PrivateList, topic string) mailrules.TopicVerdict {
	t.Helper()
	verdicts := Judge(own, ofACME, allowed, stored, private, []string{topic})
	require.Len(t, verdicts, 1)
	return verdicts[0]
}

func outcome(verdict mailrules.TopicVerdict) string {
	switch {
	case verdict.Later:
		return "later"
	case verdict.Omit:
		return "omitted"
	case verdict.Reason != "":
		return verdict.Reason
	}
	return "followed"
}

func TestEachReasonOfATopic(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, topic, want, instead string
	}{
		{"no_topic", "notifications..updated", "not_a_topic", ""},
		{"role", "notifications.role.ACME.worker", "private_lane", ""},
		{"list_of_a_session", native.SessionListPrefix + own, "private_lane", ""},
		{"daemon", "notifications.legion.acme.wake", "private_lane", ""},
		{"dispatch_form_of_another_session", native.DispatchAgentPrefix + "ACME.ses_b", "private_lane", ""},
		{"notice_to_another_session", native.NoticePrefix + "ACME.ses_b", "private_lane", ""},
		{"all_of_envoy", "notifications.envoy.>", "private_lane", ""},
		{"rate_lane", contracts.GithubRateTopicPrefix + ">", "limited_member", ""},
		{"rate_of_an_account", contracts.GithubRateTopicPrefix + "acme._", "limited_member", ""},
		{"another_session", "notifications.agent.ses_b", "name_of_another_session", ""},
		{"subagent_of_another_session", "notifications.agent.subagent~c2VzX2I~child", "name_of_another_session", ""},
		{"plain_id_in_a_subagents_name", "notifications.agent.subagent~" + own + "~child", "name_of_another_session", ""},
		{"every_session", "notifications.agent.>", "private_lane", ""},
		{"own_name", "notifications.agent." + own, "omitted", ""},
		{"own_name_under_a_project", "notifications.agent.ACME." + own, "omitted", ""},
		{"own_name_under_any_project", "notifications.agent.*." + own, "omitted", ""},
		{"own_subagent", "notifications.agent.subagent~c2VzX2E~child", "omitted", ""},
		{"own_subagent_under_a_project", "notifications.agent.ACME.subagent~c2VzX2E~child", "omitted", ""},
		{"own_dispatch_form", native.DispatchAgentPrefix + "ACME." + own, "omitted", ""},
		{"own_notice", native.NoticePrefix + "ACME." + own, "omitted", ""},
		{"own_wake", native.BrokerWakePrefix + own, "omitted", ""},
		{"wake_of_another_session", native.BrokerWakePrefix + "ses_b", "private_lane", ""},
		{"own_merge_state", native.GithubMergeStatePrefix + own + ".owner.repo.7", "limited_member", ""},
		{"own_merge_states", native.GithubMergeStatePrefix + own + ".>", "limited_member", ""},
		{"private_project", "notifications.dispatch.issue.PRIV.>", "private_project", ""},
		{"private_issue_in_its_short_form", "notifications.dispatch.issue.PRIV-7.>", "private_project", ""},
		{"private_issue_behind_a_wildcard", "notifications.dispatch.issue.*.PRIV-7.>", "private_project", ""},
		{"repository", "notifications.github.owner.repo.>", "limited_member", ""},
		{"ci_of_a_repository", "notifications.github.owner.repo.ci.>", "limited_member", ""},
		{"merge_state", native.GithubMergeStatePrefix + "1.owner.repo.7", "private_lane", ""},
		{"team", "notifications.team.standup", "limited_member", ""},
		{"every_team", "notifications.team.>", "limited_member", ""},
		{"meeting", "notifications.ghostwispr.m1.*", "limited_member", ""},
		{"slack_channel", "notifications.slack.t1.c1.>", "limited_member", ""},
		{"dispatch_server", "notifications.dispatch.server.>", "limited_member", ""},
		{"document_of_no_project", "notifications.dispatch.document._.>", "limited_member", ""},
		{"raw_ci", "notifications.ci.>", "raw_ci", "notifications.github.<owner>.<repo>.ci.>"},
		{"own_project", "notifications.dispatch.issue.ACME.>", "followed", ""},
		{"own_issue_behind_a_wildcard", "notifications.dispatch.issue.*.ACME-7.>", "followed", ""},
		{"public_project", "notifications.dispatch.issue.PUB.>", "followed", ""},
		{"every_project", "notifications.dispatch.issue.*.>", "followed", ""},
		{"all_of_dispatch", "notifications.dispatch.>", "followed", ""},
		{"everything", "notifications.>", "followed", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := judged(t, every, whole("ACME", "PRIV"), row.topic)
			require.Equal(t, row.want, outcome(got))
			require.Equal(t, row.instead, got.Instead)
		})
	}
	t.Run("beyond_what_the_caller_may_follow", func(t *testing.T) {
		t.Parallel()
		issues := []string{"notifications.dispatch.issue.>"}
		require.Equal(t, "followed", outcome(judged(t, issues, whole(), "notifications.dispatch.issue.ACME.>")))
		require.Equal(t, "no_right", outcome(judged(t, issues, whole(), "notifications.dispatch.document.ACME.>")))
		require.Equal(t, "no_right", outcome(judged(t, issues, whole(), EveryTopic)))
	})
	t.Run("either_form_of_an_issues_topic", func(t *testing.T) {
		t.Parallel()
		const short, full = "notifications.dispatch.issue.ACME-7.>", "notifications.dispatch.issue.ACME.ACME-7.>"
		for _, allowed := range []string{short, full, "notifications.dispatch.issue.ACME.>"} {
			for _, topic := range []string{short, full} {
				require.Equal(t, "followed", outcome(judged(t, []string{allowed}, whole(), topic)), "%s under %s", topic, allowed)
			}
			require.Equal(t, "no_right", outcome(judged(t, []string{allowed}, whole(), "notifications.dispatch.issue.PUB-7.>")), allowed)
		}
		require.Equal(t, "no_right", outcome(judged(t, []string{short}, whole(), "notifications.dispatch.issue.ACME-70.>")))
	})
}

func TestASubjectIsCoveredByARightInEitherFormOfItsTopic(t *testing.T) {
	t.Parallel()
	subjects := []string{
		contracts.DispatchIssueSubject("ACME", "ACME-7", "issue.updated"), contracts.DispatchIssueSubject("ACME", "ACME-70", "issue.updated"),
		contracts.DispatchIssueSubject("PUB", "PUB-7", "issue.updated"), "notifications.team.standup", "notifications.team",
	}
	for _, topic := range []string{
		"notifications.>", "notifications.dispatch.issue.>", "notifications.dispatch.issue.ACME.>", "notifications.dispatch.issue.*.ACME-7.>",
		"notifications.dispatch.issue.ACME.ACME-7.>", "notifications.dispatch.issue.ACME-7.>", "notifications.team.>", "notifications.team.standup", "notifications.team.standup.>",
	} {
		for _, subject := range subjects {
			matched := slices.ContainsFunc(contracts.TopicForms(topic), func(form string) bool { return bus.SubjectContains(form, subject) })
			require.Equal(t, matched, Cover([]string{"notifications.slack.>", topic}, subject), "%s on %s", subject, topic)
		}
	}
}

func TestARightCoversATopicInBothFormsAndNoWiderOne(t *testing.T) {
	t.Parallel()
	const issues = "notifications.dispatch.issue."
	for right, topics := range map[string]map[string]bool{
		"ACME.>":        {"ACME.>": true, "ACME-7.>": true, "ACME.ACME-7.>": true, "PUB-7.>": false, "PUB.>": false, "*.ACME-7.>": false, ">": false},
		"ACME-7.>":      {"ACME-7.>": true, "ACME.ACME-7.>": true, "ACME-70.>": false, "ACME.ACME-70.>": false, "ACME.>": false, "*.ACME-7.>": false, ">": false},
		"ACME.ACME-7.>": {"ACME-7.>": true, "ACME.ACME-7.>": true, "ACME-70.>": false, "ACME.>": false, ">": false},
	} {
		for topic, covered := range topics {
			require.Equal(t, covered, Cover([]string{issues + right}, issues+topic), "%s for %s", right, topic)
		}
	}
}

func TestALimitedSessionFollowsOnlyWhatIsItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, topic, full string
	}{
		{"repository", "notifications.github.owner.repo.>", "followed"},
		{"ci_of_a_repository", "notifications.github.owner.repo.ci.>", "ci_not_yet"},
		{"own_merge_states", native.GithubMergeStatePrefix + own + ".>", "omitted"},
		{"team", "notifications.team.standup", "followed"},
		{"meeting", "notifications.ghostwispr.m1.*", "followed"},
		{"slack_channel", "notifications.slack.t1.c1.>", "followed"},
		{"every_slack_channel", "notifications.slack.>", "followed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for member, want := range map[string]string{"": "limited_member", native.TokenMemberLimited: "limited_member", native.TokenMemberFull: row.full} {
				for _, private := range []visible.PrivateList{whole("ACME", "PRIV"), unread, partial} {
					got := Judge(own, withWord(ofACME, member), every, stored, private, []string{row.topic})[0]
					require.Equal(t, want, outcome(got), "member %q with the list %+v", member, private)
				}
			}
		})
	}
}

func TestATextThatIsNoTopicNeverWaits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, text string
	}{
		{"nothing", ""},
		{"project_alone", "PRIV"},
		{"without_the_first_word", "dispatch.issue.PRIV.>"},
		{"another_first_word", "envoy.dispatch.issue.PRIV.>"},
		{"first_word_alone", "notifications"},
		{"nothing_after_the_first_word", "notifications."},
		{"empty_token", "notifications.dispatch.issue.PRIV..updated"},
		{"dot_at_the_end", "notifications.dispatch.issue.PRIV."},
		{"space", "notifications.dispatch.issue.PRIV.issue updated"},
		{"wildcard_inside_a_token", "notifications.dispatch.issue.PRIV.issue*"},
		{"rest_before_the_end", "notifications.dispatch.issue.PRIV.>.updated"},
		{"not_utf8", "notifications.dispatch.issue.PRIV.\xff"},
		{"too_long", "notifications.dispatch.issue.PRIV." + strings.Repeat("x", native.SubjectMaxBytes)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, private := range []visible.PrivateList{unread, partial, whole(), whole("PRIV")} {
				require.Equal(t, mailrules.TopicVerdict{Topic: row.text, Reason: "not_a_topic"}, judged(t, every, private, row.text), "with the list %+v", private)
			}
		})
	}
}

func TestAnUnreadListHoldsUpOnlyTopicsThatNeedIt(t *testing.T) {
	t.Parallel()
	named := []string{
		"notifications.dispatch.issue.ACME.>",
		"notifications.dispatch.issue.*.ACME-7.>",
		"notifications.dispatch.issue.PUB.>",
		"notifications.dispatch.issue.PRIV.>",
		"notifications.dispatch.issue.*.PRIV-7.>",
		"notifications.dispatch.>",
		"notifications.team.standup",
	}
	for _, row := range []struct {
		name    string
		private visible.PrivateList
		want    []string
	}{
		{"unread", unread, []string{"followed", "followed", "later", "later", "later", "followed", "limited_member"}},
		{"without_its_synced_key", partial, []string{"followed", "followed", "later", "later", "later", "followed", "limited_member"}},
		{"whole", whole("ACME", "PRIV"), []string{"followed", "followed", "followed", "private_project", "private_project", "followed", "limited_member"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got := make([]string, 0, len(named))
			for _, verdict := range Judge(own, ofACME, every, stored, row.private, named) {
				got = append(got, outcome(verdict))
			}
			require.Equal(t, row.want, got)
		})
	}
}

func TestWhatAFollowedTopicLeavesOut(t *testing.T) {
	t.Parallel()
	lists := []visible.PrivateList{whole(), whole("PRIV"), whole("ACME", "PRIV"), unread, partial}
	for _, row := range []struct {
		name, topic string
		lists       []visible.PrivateList
		want        []string
	}{
		{"everything", EveryTopic, lists, []string{"private_projects", "github_events", "no_project", "ci_events", "direct_mail"}},
		{"all_of_dispatch", "notifications.dispatch.>", lists, []string{"private_projects", "no_project", "direct_mail"}},
		{"every_project", "notifications.dispatch.issue.*.>", lists, []string{"private_projects", "no_project"}},
		{"own_project", "notifications.dispatch.issue.ACME.>", lists, nil},
		{"public_project_of_others", "notifications.dispatch.issue.PUB.>", lists[:3], []string{"no_project"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			for _, private := range row.lists {
				require.Equal(t, mailrules.TopicVerdict{Topic: row.topic, LeavesOut: row.want}, judged(t, every, private, row.topic), "with the list %+v", private)
			}
		})
	}
}

func TestAMisspeltTopicIsFollowedAndSaysThatNothingComes(t *testing.T) {
	t.Parallel()
	got := Judge(own, withWord(ofACME, native.TokenMemberFull), every, stored, whole("PRIV"), []string{"notifications.tem.standup", "notifications.team.standup"})
	require.Equal(t, []mailrules.TopicVerdict{
		{Topic: "notifications.tem.standup", LeavesOut: []string{"not_stored"}},
		{Topic: "notifications.team.standup", LeavesOut: []string{"private_projects"}},
	}, got)
}

func TestAFullMemberHearsWhatTheRateLaneLeavesOut(t *testing.T) {
	t.Parallel()
	for _, topic := range []string{contracts.GithubRateTopicPrefix + ">", contracts.GithubRateTopicPrefix + "acme._"} {
		got := Judge(own, withWord(ofACME, native.TokenMemberFull), every, stored, whole("PRIV"), []string{topic})[0]
		require.Equal(t, mailrules.TopicVerdict{Topic: topic, LeavesOut: []string{"private_projects"}}, got)
	}
}

func TestEachTopicHasAVerdict(t *testing.T) {
	t.Parallel()
	named := []string{
		"notifications.dispatch.issue.PUB.>",
		"PRIV",
		"notifications.agent." + own,
		"notifications.dispatch.issue.ACME.>",
		"notifications.dispatch.issue.PRIV.>",
		"",
		"notifications.dispatch.issue.PUB.>",
	}
	for _, private := range []visible.PrivateList{unread, partial, whole("PRIV")} {
		got := make([]string, 0, len(named))
		for _, verdict := range Judge(own, ofACME, every, stored, private, named) {
			got = append(got, verdict.Topic)
		}
		require.Equal(t, named, got, "with the list %+v", private)
	}
	require.Empty(t, Judge(own, ofACME, every, stored, unread, nil))
}

func TestRightsThatOpenNoMailHaveNoProjects(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		scope native.CanonicalScope
		opens bool
	}{
		{"named", native.CanonicalScope{Scope: native.RoleScopeNamed}, true},
		{"person", native.CanonicalScope{Scope: native.RoleScopePerson}, true},
		{"public", native.CanonicalScope{Scope: native.RoleScopePublic}, true},
		{"all", native.CanonicalScope{Scope: native.RoleScopeAll}, true},
		{"read_only", native.CanonicalScope{Scope: native.RoleScopePerson, ReadOnly: true}, false},
		{"approve_only", native.CanonicalScope{Scope: native.RoleScopePerson, ApproveOnly: true}, false},
		{"none", native.CanonicalScope{Scope: native.RoleScopeNone}, false},
		{"results", native.CanonicalScope{Scope: native.RoleScopeResults}, false},
		{"unknown_word", native.CanonicalScope{Scope: "deploys"}, false},
		{"no_word", native.CanonicalScope{}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.scope.Projects = []string{"ACME", "PRIV"}
			want := mailrules.ListRights{}
			if row.opens {
				want = mailrules.ListRights{Projects: []string{"ACME", "PRIV"}, Others: 1}
			}
			require.Equal(t, want, Rights(own, row.scope))
		})
	}
}

func TestTheRightsOfAListFollowTheWord(t *testing.T) {
	t.Parallel()
	for member, others := range map[string]uint8{"": 1, native.TokenMemberLimited: 1, native.TokenMemberFull: 2} {
		scope := withWord(ofACME, member)
		require.Equal(t, mailrules.ListRights{Projects: []string{"ACME"}, Others: others}, Rights(own, scope), "member %q", member)
		scope.ReadOnly = true
		require.Zero(t, Rights(own, scope), "member %q", member)
	}
}

func TestATextLongerThanASubjectIsNotRead(t *testing.T) {
	private := whole("PRIV")
	allocations := func(start string) float64 {
		named := []string{start + strings.Repeat("x", native.SubjectMaxBytes)}
		return testing.AllocsPerRun(10, func() { Judge(own, ofACME, every, stored, private, named) })
	}
	require.Equal(t, allocations("notifications."), allocations("notifications.dispatch.issue.PRIV."))
}
