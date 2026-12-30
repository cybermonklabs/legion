package topics

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const own = "ses_a"

var (
	ofACME  = native.CanonicalScope{Scope: native.RoleScopePerson, Projects: []string{"ACME"}}
	every   = []string{EveryTopic}
	unread  = visible.PrivateList{State: visible.ListUnread}
	partial = visible.PrivateList{State: visible.ListPartial}
)

func whole(private ...string) visible.PrivateList {
	channels := make(map[string][]string, len(private))
	for _, project := range private {
		channels[project] = nil
	}
	return naming(channels)
}

func naming(channels map[string][]string) visible.PrivateList {
	return visible.PrivateList{State: visible.ListWhole, Projects: slices.Sorted(maps.Keys(channels)), Channels: channels}
}

func withWord(scope native.CanonicalScope, member string) native.CanonicalScope {
	scope.Member = member
	return scope
}

func judged(t *testing.T, allowed []string, private visible.PrivateList, topic string) mailrules.TopicVerdict {
	t.Helper()
	verdicts := Judge(own, ofACME, allowed, private, []string{topic})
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
		{"another_session", "notifications.agent.ses_b", "name_of_another_session", ""},
		{"subagent_of_another_session", "notifications.agent.subagent~c2VzX2I~child", "name_of_another_session", ""},
		{"plain_id_in_a_subagents_name", "notifications.agent.subagent~" + own + "~child", "name_of_another_session", ""},
		{"every_session", "notifications.agent.>", "name_of_another_session", ""},
		{"own_name", "notifications.agent." + own, "omitted", ""},
		{"own_subagent", "notifications.agent.subagent~c2VzX2E~child", "omitted", ""},
		{"own_notice", native.NoticePrefix + "ACME." + own, "omitted", ""},
		{"private_project", "notifications.dispatch.issue.PRIV.>", "private_project", ""},
		{"private_issue_in_its_short_form", "notifications.dispatch.issue.PRIV-7.>", "private_project", ""},
		{"private_issue_behind_a_wildcard", "notifications.dispatch.issue.*.PRIV-7.>", "private_project", ""},
		{"repository", "notifications.github.owner.repo.>", "limited_member", ""},
		{"ci_of_a_repository", "notifications.github.owner.repo.ci.>", "limited_member", ""},
		{"merge_state", native.GithubMergeStatePrefix + "1.owner.repo.7", "limited_member", ""},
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
}

func TestALimitedSessionFollowsOnlyWhatIsItsOwn(t *testing.T) {
	t.Parallel()
	const ofACMEs, ofOthers = "C0123456789", "C9876543210"
	named := naming(map[string][]string{"ACME": {ofACMEs}, "PRIV": {ofOthers}})
	in := func(channel string) string { return "notifications.slack.T1." + channel }
	for _, row := range []struct {
		name, topic string
		private     visible.PrivateList
		want        string
	}{
		{"repository", "notifications.github.owner.repo.>", named, "limited_member"},
		{"merge_state", native.GithubMergeStatePrefix + "1.owner.repo.7", named, "limited_member"},
		{"team", "notifications.team.standup", named, "limited_member"},
		{"meeting", "notifications.ghostwispr.m1.*", named, "limited_member"},
		{"own_channel", in(ofACMEs) + ".>", named, "followed"},
		{"thread_in_an_own_channel", in(ofACMEs) + ".thread.1798387100_000100.reply", named, "followed"},
		{"channel_of_another_project", in(ofOthers) + ".>", named, "limited_member"},
		{"channel_that_none_names", in("C5555555555") + ".>", named, "limited_member"},
		{"own_channel_in_small_letters", in(strings.ToLower(ofACMEs)) + ".>", named, "limited_member"},
		{"own_channel_in_another_place", in("C5555555555.") + ofACMEs, named, "limited_member"},
		{"own_channel_that_is_not_known", in(ofACMEs) + ".>", whole("ACME", "PRIV"), "limited_member"},
		{"every_channel", in("*") + ".>", named, "limited_member"},
		{"all_of_a_workspace", in(">"), named, "limited_member"},
		{"own_channel_of_an_unread_list", in(ofACMEs) + ".>", unread, "later"},
		{"own_channel_of_a_partial_list", in(ofACMEs) + ".>", partial, "later"},
		{"every_channel_of_an_unread_list", in("*") + ".>", unread, "limited_member"},
		{"all_of_a_workspace_with_an_unread_list", in(">"), unread, "limited_member"},
		{"repository_with_an_unread_list", "notifications.github.owner.repo.>", unread, "limited_member"},
		{"team_with_an_unread_list", "notifications.team.standup", unread, "limited_member"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			judgedAs := func(member string) mailrules.TopicVerdict {
				return Judge(own, withWord(ofACME, member), every, row.private, []string{row.topic})[0]
			}
			for _, member := range []string{"", native.TokenMemberLimited} {
				got := judgedAs(member)
				require.Equal(t, row.want, outcome(got), "member %q", member)
				require.Empty(t, got.LeavesOut, "member %q", member)
			}
			require.Equal(t, "followed", outcome(judgedAs(native.TokenMemberFull)))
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
			for _, verdict := range Judge(own, ofACME, every, row.private, named) {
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
		for _, verdict := range Judge(own, ofACME, every, private, named) {
			got = append(got, verdict.Topic)
		}
		require.Equal(t, named, got, "with the list %+v", private)
	}
	require.Empty(t, Judge(own, ofACME, every, unread, nil))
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
