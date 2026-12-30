package main

import (
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestSlackTopicsPreserveTheExemptCallersHold(t *testing.T) {
	t.Parallel()
	var hold *privateHold
	for _, topic := range []string{"notifications.slack.T123.C123.message", "notifications.slack.T123.>"} {
		if refused, err := hold.topicRefused("", topic); refused || err != nil {
			t.Errorf("exempt caller, topic %s: refused %t, error %v; want false, nil", topic, refused, err)
		}
	}
}

func TestSlackTopicListsHideOnlyNamedPrivateChannels(t *testing.T) {
	t.Parallel()
	private := newPrivateProjects(nil, nil)
	private.slackChannels = map[string][]string{"PRIV": {"C123"}, "OTHER": {"C123"}}
	private.recordRead([]string{"PRIV", "OTHER", "OLD"}, "", private.now())
	const exact, channel, thread = "notifications.slack.T123.C123.message", "notifications.slack.T123.C123.>", "notifications.slack.T999.C123.thread.1700000000_000100.message"
	public := []string{"notifications.slack.>", "notifications.slack.T123.>", "notifications.slack.T123.*.message", "notifications.slack.T123.C999.message", "notifications.github.example.widgets.>"}
	for _, row := range []struct {
		name     string
		projects []string
		refused  bool
	}{
		{"no project", nil, true},
		{"one owner", []string{"PRIV"}, true},
		{"both owners", []string{"PRIV", "OTHER"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			hold := &privateHold{allowed: row.projects, source: private}
			for _, topic := range []string{exact, channel, thread} {
				if refused, err := hold.topicRefused("ses_slack_topics", topic); err != nil || refused != row.refused {
					t.Errorf("topic %s: refused %t, error %v; want %t, nil", topic, refused, err, row.refused)
				}
			}
			asked := append(slices.Clone(public), exact, channel, thread)
			want := asked
			if row.refused {
				want = public
			}
			if shown, err := hold.topics("ses_slack_topics", asked); err != nil || !slices.Equal(shown, want) {
				t.Errorf("shown topics %v, error %v; want %v, nil", shown, err, want)
			}
			for _, topic := range public {
				if refused, err := hold.topicRefused("ses_slack_topics", topic); err != nil || refused {
					t.Errorf("public or broad topic %s: refused %t, error %v; want false, nil", topic, refused, err)
				}
			}
		})
	}
}

func TestSlackExactTopicsWaitForTheListAndRecheckChannelValues(t *testing.T) {
	t.Parallel()
	private := newPrivateProjects(nil, nil)
	hold := &privateHold{source: private}
	const exact = "notifications.slack.T123.C123.>"
	if _, err := hold.topicRefused("ses_slack_topics", exact); err != errPrivateProjectsUnknown {
		t.Errorf("exact topic without a list: error %v, want %v", err, errPrivateProjectsUnknown)
	}
	if refused, err := hold.topicRefused("ses_slack_topics", "notifications.slack.T123.>"); refused || err != nil {
		t.Errorf("workspace follow without a list: refused %t, error %v; want false, nil", refused, err)
	}
	for _, row := range []struct {
		channels []string
		refused  bool
	}{
		{nil, false},
		{[]string{}, false},
		{[]string{"C123"}, true},
		{[]string{"C456"}, false},
	} {
		private.slackChannels = map[string][]string{"PRIV": row.channels}
		private.recordRead([]string{"PRIV"}, "", private.now())
		if refused, err := hold.topicRefused("ses_slack_topics", exact); refused != row.refused || err != nil {
			t.Errorf("PRIV's channels %q: refused %t, error %v; want %t, nil", row.channels, refused, err, row.refused)
		}
	}
}

func TestSlackExactRegistrationAndSessionListsUseTheChannelRule(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	const follower, reader = "ses_slack_topic_follower", "ses_slack_topic_member"
	const exact = "notifications.slack.T123.C123.>"
	const broad = "notifications.slack.T123.>"
	member := rig.personToken(reader, "OPEN", "PRIV")
	outsider := rig.namedToken("ses_slack_topic_outsider", "OPEN")
	requireStatus(t, rig.subscribe(t, rig.namedToken(follower, "OPEN"), follower, exact, broad), http.StatusOK, "the Slack subscription before the channel is private")
	if _, err := rig.bucket.Put("PRIV", []byte(`123 committed ["C123"]`)); err != nil {
		t.Fatal(err)
	}
	rig.read(t)
	shown := requireTopicsHidden(t, rig.edgeRig, outsider, follower, exact)
	if !slices.Contains(shown, broad) {
		t.Errorf("the outsider's list removed broad topic %s: %v", broad, shown)
	}
	requireTopicRefusal(t, rig.subscribe(t, outsider, "ses_slack_topic_outsider", exact), edgeTopicNotInProject, exact)
	requireStatus(t, rig.subscribe(t, outsider, "ses_slack_topic_outsider", broad), http.StatusOK, "the workspace wildcard registration")
	requireStatus(t, rig.subscribe(t, member, reader, exact, broad), http.StatusOK, "the member's precise channel registration")
	for name, call := range rig.services(t) {
		service := "ses_slack_topic_" + strings.ReplaceAll(name, " ", "_")
		requireTopicRefusal(t, call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(service, "epoch-1", exact)), edgeTopicNotInProject, exact)
		requireStatus(t, call(http.MethodPost, "/v1/interests/subscribe", consumerRegistration(service, "epoch-1", broad)), http.StatusOK, "the broad Slack follow on "+name)
	}
	if projects, readable := rig.private.current(); !readable || !slices.Contains(projects, "PRIV") {
		t.Fatalf("private list %v, readable %t; want PRIV private", projects, readable)
	}
}
