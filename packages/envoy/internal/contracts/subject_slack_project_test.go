package contracts

import (
	"slices"
	"testing"
)

func TestSlackSubjectChannelUsesTheSharedSlot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		subject string
		channel string
	}{
		{"notifications.slack.T123.C123.message", "C123"},
		{"notifications.slack.T123.C123.thread.1700000000_000100.message", "C123"},
		{"notifications.slack.*.C123.>", "C123"},
		{"notifications.slack.T123.*.message", ""},
		{"notifications.slack.T123.>", ""},
		{"notifications.slack.T123..message", ""},
		{"notifications.slack.T123", ""},
		{"notifications.slackish.T123.C123.message", ""},
	} {
		if channel, ok := SubjectSlackChannel(row.subject); channel != row.channel || ok != (row.channel != "") {
			t.Errorf("SubjectSlackChannel(%q) = %q, %t; want %q, %t", row.subject, channel, ok, row.channel, row.channel != "")
		}
	}
}

func TestSlackSubjectProjectsUseOnlyTheChannelID(t *testing.T) {
	t.Parallel()
	private := []PrivateProject{
		{Project: "PRIV", SlackChannels: []string{"C123", "C456"}},
		{Project: "OTHER", SlackChannels: []string{"C123"}},
		{Project: "OLD"},
	}
	for _, row := range []struct {
		subject string
		want    []string
	}{
		{"notifications.slack.T123.C123.message", []string{"PRIV", "OTHER"}},
		{"notifications.slack.T123.C123.mention", []string{"PRIV", "OTHER"}},
		{"notifications.slack.T123.C123.thread.1700000000_000100.message", []string{"PRIV", "OTHER"}},
		{"notifications.slack.T999.C123.thread.1700000000_000100.mention", []string{"PRIV", "OTHER"}},
		{"notifications.slack.C123.C456.message", []string{"PRIV"}},
	} {
		t.Run(row.subject, func(t *testing.T) {
			got, unknown := SubjectProjectsWithSlack(row.subject, private)
			if !slices.Equal(got, row.want) || len(unknown) != 0 {
				t.Errorf("SubjectProjectsWithSlack(%q) = %v, unknown %v; want %v, no unknown projects", row.subject, got, unknown, row.want)
			}
		})
	}
}

func TestSlackSubjectProjectsKeepUnknownChannelsApartFromNone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		subject string
		private []PrivateProject
		want    []string
		unknown []string
	}{
		{"no private projects", "notifications.slack.T123.C123.message", nil, nil, nil},
		{"known none", "notifications.slack.T123.C123.message", []PrivateProject{{Project: "PRIV", SlackChannels: []string{}}}, nil, nil},
		{"public unmatched channel", "notifications.slack.T123.C999.message", []PrivateProject{{Project: "PRIV", SlackChannels: []string{"C123"}}}, nil, nil},
		{"unknown channels", "notifications.slack.T123.C999.message", []PrivateProject{{Project: "OLD"}, {Project: "PRIV", SlackChannels: []string{"C123"}}, {Project: "NONE", SlackChannels: []string{}}}, nil, []string{"OLD"}},
		{"unknown thread channel", "notifications.slack.T123.C999.thread.1700000000_000100.message", []PrivateProject{{Project: "OLD"}}, nil, []string{"OLD"}},
		{"channel is not the workspace", "notifications.slack.C123.C999.message", []PrivateProject{{Project: "PRIV", SlackChannels: []string{"C123"}}, {Project: "OLD"}}, nil, []string{"OLD"}},
		{"channel is not the thread", "notifications.slack.T123.C999.thread.C123.message", []PrivateProject{{Project: "PRIV", SlackChannels: []string{"C123"}}, {Project: "OLD"}}, nil, []string{"OLD"}},
		{"channel is not the kind", "notifications.slack.T123.C999.C123", []PrivateProject{{Project: "PRIV", SlackChannels: []string{"C123"}}, {Project: "OLD"}}, nil, []string{"OLD"}},
		{"wildcard channel", "notifications.slack.T123.*.message", []PrivateProject{{Project: "PRIV", SlackChannels: []string{"C123"}}, {Project: "OLD"}}, nil, []string{"OLD"}},
		{"missing channel", "notifications.slack.T123", []PrivateProject{{Project: "OLD"}}, nil, []string{"OLD"}},
		{"empty channel", "notifications.slack.T123..message", []PrivateProject{{Project: "OLD"}}, nil, []string{"OLD"}},
		{"duplicate project", "notifications.slack.T123.C123.message", []PrivateProject{{Project: "PRIV", SlackChannels: []string{"C123", "C123"}}, {Project: "PRIV", SlackChannels: []string{"C123"}}, {Project: "OLD"}}, []string{"PRIV"}, nil},
		{"duplicate unknown project", "notifications.slack.T123.C123.message", []PrivateProject{{Project: "OLD"}, {Project: "OLD"}}, nil, []string{"OLD"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, unknown := SubjectProjectsWithSlack(row.subject, row.private)
			if !slices.Equal(got, row.want) || !slices.Equal(unknown, row.unknown) {
				t.Errorf("SubjectProjectsWithSlack(%q) = %v, unknown %v; want %v, unknown %v", row.subject, got, unknown, row.want, row.unknown)
			}
		})
	}
}

func TestSlackSubjectProjectsPreserveOtherSubjectProjects(t *testing.T) {
	t.Parallel()
	private := []PrivateProject{{Project: "OLD"}}
	for _, row := range []struct {
		subject string
		want    []string
	}{
		{"notifications.dispatch.issue.PRIV.PRIV-1.comment.created", []string{"PRIV"}},
		{"notifications.dispatch.issue.PRIV-1.comment.created", []string{"PRIV"}},
		{"notifications.role.PRIV.legion-other-controller", []string{"PRIV", "OTHER"}},
		{"notifications.agent.PRIV.ses_example", []string{"PRIV"}},
		{"notifications.github.example.widgets.pr.1", nil},
		{"notifications.team.example", nil},
		{"notifications.slackish.T123.C123.message", nil},
		{"", nil},
	} {
		t.Run(row.subject, func(t *testing.T) {
			got, unknown := SubjectProjectsWithSlack(row.subject, private)
			if !slices.Equal(got, row.want) || len(unknown) != 0 {
				t.Errorf("SubjectProjectsWithSlack(%q) = %v, unknown %v; want %v, no unknown projects", row.subject, got, unknown, row.want)
			}
		})
	}
}
