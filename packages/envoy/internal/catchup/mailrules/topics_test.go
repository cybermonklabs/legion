package mailrules

import (
	"reflect"
	"slices"
	"testing"
)

func TestRefusedTopics(t *testing.T) {
	for _, tc := range []struct {
		name, topic     string
		change          func(*TopicFacts)
		reason, instead string
		later           bool
		leaves          []string
	}{
		{"invalid", "notifications..x", nil, "not_a_topic", "", false, nil},
		{"not notifications", "somewhere.>", nil, "not_a_topic", "", false, nil},
		{"bad wildcard", "notifications.foo>x", nil, "not_a_topic", "", false, nil},
		{"other direct", "notifications.agent.other", nil, "name_of_another_session", "", false, nil},
		{"own direct", "notifications.agent.self", nil, "", "", false, nil},
		{"role", "notifications.role.ACME.worker", nil, "private_lane", "", false, nil},
		{"envoy", "notifications.envoy.list.self", nil, "private_lane", "", false, nil},
		{"all of envoy", "notifications.envoy.>", nil, "private_lane", "", false, nil},
		{"wildcard in envoy's lanes", "notifications.envoy.*.acme", nil, "private_lane", "", false, nil},
		{"rate lane", "notifications.envoy.github_rate.>", func(f *TopicFacts) { f.ReachesPrivateProjects = true }, "", "", false, []string{"private_projects"}},
		{"topic of the rate lane", "notifications.envoy.github_rate.acme._", func(f *TopicFacts) { f.ReachesPrivateProjects = true }, "", "", false, []string{"private_projects"}},
		{"name of the rate lane alone", "notifications.envoy.github_rate", nil, "private_lane", "", false, nil},
		{"limited rate lane", "notifications.envoy.github_rate.>", func(f *TopicFacts) { f.Member = "limited"; f.NoProjectTopic = true }, "limited_member", "", false, nil},
		{"no right to the rate lane", "notifications.envoy.github_rate.>", func(f *TopicFacts) { f.Allowed = []string{"notifications.github.>"} }, "no_right", "", false, nil},
		{"other notice", "notifications.envoy.notice.ACME.other", nil, "private_lane", "", false, nil},
		{"own notice", "notifications.envoy.notice.ACME.self", nil, "", "", false, nil},
		{"dispatch form", "notifications.dispatch.agent.ACME.other", nil, "private_lane", "", false, nil},
		{"private project", "notifications.dispatch.project.ACME.>", func(f *TopicFacts) { f.ProjectAccess = "closed" }, "private_project", "", false, nil},
		{"unknown project", "notifications.dispatch.project.ACME.>", func(f *TopicFacts) { f.ProjectAccess = "unread" }, "", "", true, nil},
		{"missing project access", "notifications.dispatch.project.ACME.>", func(f *TopicFacts) { f.ProjectAccess = "" }, "", "", true, nil},
		{"unknown project access", "notifications.dispatch.project.ACME.>", func(f *TopicFacts) { f.ProjectAccess = "unknown" }, "", "", true, nil},
		{"limited github", "notifications.github.owner.repo.>", func(f *TopicFacts) { f.Member = "limited" }, "limited_member", "", false, nil},
		{"raw ci", "notifications.ci.>", nil, "raw_ci", "notifications.github.<owner>.<repo>.ci.>", false, nil},
		{"ci", "notifications.github.owner.repo.ci.>", nil, "ci_not_yet", "", false, nil},
		{"no right", "notifications.dispatch.>", func(f *TopicFacts) { f.Allowed = []string{"notifications.github.>"} }, "no_right", "", false, nil},
		{"whole repository", "notifications.github.owner.repo.>", nil, "", "", false, []string{"ci_events"}},
		{"all of github", "notifications.github.>", nil, "", "", false, []string{"ci_events", "direct_mail"}},
		{"all", "notifications.>", func(f *TopicFacts) { f.ReachesPrivateProjects = true }, "", "", false, []string{"private_projects", "ci_events", "direct_mail"}},
		{"limited all", "notifications.>", func(f *TopicFacts) { f.Member = "limited"; f.ReachesPrivateProjects = true; f.ReachesNoProject = true }, "", "", false, []string{"private_projects", "github_events", "no_project", "ci_events", "direct_mail"}},
		{"limited team", "notifications.team.a.>", func(f *TopicFacts) { f.Member = "limited"; f.NoProjectTopic = true }, "limited_member", "", false, nil},
		{"limited slack", "notifications.slack.a.>", func(f *TopicFacts) { f.Member = "limited"; f.NoProjectTopic = true }, "limited_member", "", false, nil},
		{"limited meeting", "notifications.meeting.a.>", func(f *TopicFacts) { f.Member = "limited"; f.NoProjectTopic = true }, "limited_member", "", false, nil},
		{"merge state", "notifications.github._._.merge_state.other.owner.repo.1", func(f *TopicFacts) { f.Member = "limited" }, "private_lane", "", false, nil},
		{"merge state to a full member", "notifications.github._._.merge_state.other.owner.repo.1", nil, "private_lane", "", false, nil},
		{"merge state of a longer name", "notifications.github._._.merge_state.selfish.owner.repo.1", nil, "private_lane", "", false, nil},
		{"merge states of every session", "notifications.github._._.merge_state.*.owner.repo.1", nil, "private_lane", "", false, nil},
		{"all merge states", "notifications.github._._.merge_state.>", nil, "private_lane", "", false, nil},
		{"own merge state", "notifications.github._._.merge_state.self.owner.repo.1", nil, "", "", false, nil},
		{"own merge state of a limited member", "notifications.github._._.merge_state.self.owner.repo.1", func(f *TopicFacts) { f.Member = "limited" }, "limited_member", "", false, nil},
		{"own merge states of a limited member", "notifications.github._._.merge_state.self.>", func(f *TopicFacts) { f.Member = "limited" }, "limited_member", "", false, nil},
		{"own merge states without a word on the member", "notifications.github._._.merge_state.self.>", func(f *TopicFacts) { f.Member = "" }, "limited_member", "", false, nil},
		{"other subagent", "notifications.agent.subagent~b3RoZXI~child", nil, "name_of_another_session", "", false, nil},
		{"plain id in a subagent's name", "notifications.agent.subagent~self~child", nil, "name_of_another_session", "", false, nil},
		{"name of another session under a project", "notifications.agent.ACME.other", nil, "name_of_another_session", "", false, nil},
		{"all names", "notifications.agent.*", nil, "private_lane", "", false, nil},
		{"longer name than the own subagent", "notifications.agent.subagent~c2VsZg~child.more", nil, "private_lane", "", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := TopicFacts{Session: "self", Allowed: []string{">"}, Member: "full", ProjectAccess: "open"}
			if tc.change != nil {
				tc.change(&f)
			}
			got := JudgeTopic(tc.topic, f)
			if got.Reason != tc.reason || got.Instead != tc.instead || got.Later != tc.later || !reflect.DeepEqual(got.LeavesOut, tc.leaves) {
				t.Fatalf("got %+v", got)
			}
		})
	}
	if got := JudgeTopic("notifications.github.owner.*.>", TopicFacts{Allowed: []string{"notifications.github.owner.repo.>"}, Member: "full"}); got.Reason != "no_right" {
		t.Fatalf("wildcard widened a grant: %+v", got)
	}
	for _, topic := range []string{
		"notifications.agent.self",
		"notifications.agent.ACME.self",
		"notifications.agent._.self",
		"notifications.agent.*.self",
		"notifications.agent.subagent~c2VsZg~child",
		"notifications.agent.ACME.subagent~c2VsZg~child",
		"notifications.dispatch.agent.ACME.self",
		"notifications.envoy.notice.ACME.self",
		"notifications.envoy.notice.*.self",
		"notifications.envoy.brokerwake.self",
	} {
		for _, member := range []string{"", "limited", "full"} {
			verdict := JudgeTopic(topic, TopicFacts{Session: "self", Allowed: []string{">"}, Member: member, ProjectAccess: "open"})
			got := addTo(topic, verdict)
			if !verdict.Omit || len(got.Refused) != 0 || got.List == nil || len(got.List.Topics) != 0 {
				t.Fatalf("own name was followed or refused to member %q: %+v", member, got)
			}
		}
	}
}

func addTo(topic string, verdict TopicVerdict) ListDecision {
	return ChangeList(ListFacts{LogID: "l", AllSlicesPlaced: true}, ListChange{Start: true, Whole: true, Add: []string{topic}}, []TopicVerdict{verdict})
}

func TestTheOwnMergeStatesInAList(t *testing.T) {
	for _, topic := range []string{"notifications.github._._.merge_state.self.owner.repo.1", "notifications.github._._.merge_state.self.>", "notifications.github._._.merge_state.self.*.repo.1"} {
		for member, refused := range map[string][]TopicRefusal{"": {{topic, "limited_member", ""}}, "limited": {{topic, "limited_member", ""}}, "full": nil} {
			verdict := JudgeTopic(topic, TopicFacts{Session: "self", Allowed: []string{">"}, Member: member, ProjectAccess: "open"})
			got := addTo(topic, verdict)
			if verdict.Omit != (member == "full") || !reflect.DeepEqual(got.Refused, refused) || got.List == nil || len(got.List.Topics) != 0 {
				t.Errorf("%s of member %q: verdict %+v, list %+v", topic, member, verdict, got)
			}
		}
	}
}

func TestWhichTopicsOfGithubLeaveDirectMailOut(t *testing.T) {
	for topic, want := range map[string]bool{
		"notifications.github.>":              true,
		"notifications.github.*.*.>":          true,
		"notifications.github.*.*.*.7":        true,
		"notifications.github.acme.>":         false,
		"notifications.github.*.widgets.>":    false,
		"notifications.github.*.*.pr.>":       false,
		"notifications.github.acme.widgets.>": false,
	} {
		got := JudgeTopic(topic, TopicFacts{Session: "self", Allowed: []string{">"}, Member: "full", ProjectAccess: "open"})
		if got.Reason != "" || slices.Contains(got.LeavesOut, "direct_mail") != want {
			t.Errorf("%s: %+v, want direct mail left out: %t", topic, got, want)
		}
	}
}

func TestAClosedTopicStaysOffUntilANewAdd(t *testing.T) {
	standing := TopicList{Topics: []string{"a", "b"}, TakenOff: []TopicRefusal{{Topic: "old", Reason: "no_right"}}}
	got := TakeOff(standing, []TopicVerdict{{Topic: "a", Reason: "private_project"}, {Topic: "b", Later: true}})
	if !reflect.DeepEqual(got.Topics, []string{"b"}) || len(got.TakenOff) != 2 {
		t.Fatalf("got %+v", got)
	}
	again := TakeOff(got, []TopicVerdict{{Topic: "a"}, {Topic: "b"}})
	if !reflect.DeepEqual(again, got) {
		t.Fatalf("reopened topic came back: %+v", again)
	}
}

func TestMissingMemberCountsAsLimitedForTopics(t *testing.T) {
	for _, topic := range []string{"notifications.github.owner.repo.>", "notifications.team.a.>", "notifications.slack.a.>", "notifications.meeting.a.>"} {
		for _, member := range []string{"", "limited", "full"} {
			got := JudgeTopic(topic, TopicFacts{Member: member, Allowed: []string{">"}, ProjectAccess: "open", NoProjectTopic: topic != "notifications.github.owner.repo.>"})
			if member != "full" && got.Reason != "limited_member" {
				t.Fatalf("%q on %s: %+v", member, topic, got)
			}
			if member == "full" && got.Reason != "" {
				t.Fatalf("full on %s: %+v", topic, got)
			}
		}
	}
}

func TestLimitedMemberCanFollowSlackOfAnOwnProject(t *testing.T) {
	for _, member := range []string{"", "limited"} {
		for _, tc := range []struct {
			name, topic, access   string
			ownChannel, noProject bool
			reason                string
			later                 bool
		}{
			{"own Slack", "notifications.slack.channel.>", "open", true, true, "", false},
			{"Slack of no own project", "notifications.slack.channel.>", "open", false, false, "limited_member", false},
			{"private Slack stays closed", "notifications.slack.channel.>", "closed", true, true, "private_project", false},
			{"unread private Slack waits", "notifications.slack.channel.>", "unread", true, true, "", true},
			{"own project team", "notifications.team.a.>", "open", false, false, "", false},
			{"own project meeting", "notifications.meeting.a.>", "open", false, false, "", false},
			{"GitHub never opens", "notifications.github.owner.repo.>", "open", true, false, "limited_member", false},
			{"merge state never opens", "notifications.github._._.merge_state.other.owner.repo.1", "open", true, false, "private_lane", false},
		} {
			t.Run(member+"/"+tc.name, func(t *testing.T) {
				got := JudgeTopic(tc.topic, TopicFacts{Member: member, Allowed: []string{">"}, ProjectAccess: tc.access, NoProjectTopic: tc.noProject, SlackInSessionProject: tc.ownChannel})
				if got.Reason != tc.reason || got.Later != tc.later {
					t.Fatalf("got %+v", got)
				}
				list := ChangeList(ListFacts{LogID: "l", AllSlicesPlaced: true}, ListChange{Start: true, Whole: true, Add: []string{tc.topic}}, []TopicVerdict{got})
				if list.Status != "stored" || (len(list.List.Topics) == 1) != (tc.reason == "" && !tc.later) {
					t.Fatalf("topic judgement was not applied to the list: %+v", list)
				}
			})
		}
	}
}

func TestClosedLane(t *testing.T) {
	closed := []string{
		"notifications.role.>",
		"notifications.role.ACME.worker",
		"notifications.legion.acme.wake",
		"notifications.dispatch.agent.ACME.other",
		"notifications.github._._.merge_state.>",
		"notifications.github._._.merge_state.other.owner.repo.1",
		"notifications.envoy.>",
		"notifications.envoy.*.acme",
		"notifications.envoy.list.other",
		"notifications.envoy.kept.role.reviewer",
		"notifications.envoy.exceptions.notifications.agent.other",
		"notifications.envoy.exceptions.notifications.envoy.github_rate._._",
		"notifications.envoy.github_rate",
		"notifications.envoy.github_rates.acme",
	}
	open := []string{
		"notifications.envoy.github_rate.>",
		"notifications.envoy.github_rate.*._",
		"notifications.envoy.github_rate.acme._",
		"notifications.>",
		"notifications.*.>",
		"notifications.agent.other",
		"notifications.roles.acme",
		"notifications.dispatch.>",
		"notifications.dispatch.issue.ACME.>",
		"notifications.github.>",
		"notifications.github.*.*.merge_state.>",
		"notifications.github.owner.repo.pr.1.comment",
	}
	for _, topic := range closed {
		if !ClosedLane(topic) {
			t.Errorf("%s is open", topic)
		}
	}
	for _, topic := range open {
		if ClosedLane(topic) {
			t.Errorf("%s is closed", topic)
		}
	}
}
