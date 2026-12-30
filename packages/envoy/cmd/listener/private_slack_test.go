package main

import (
	"encoding/json"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestSlackFramesUseTheStoredChannelAndTheReadersProjects(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	for project, value := range map[string]string{
		"PRIV": `123 committed ["C123"]`,
		"OLD":  `124 preparing`,
		"NONE": `125 committed []`,
	} {
		if _, err := rig.bucket.Put(project, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	rig.read(t)
	for _, row := range []struct {
		name     string
		subject  string
		topic    string
		origin   string
		projects []string
		known    bool
		want     frameAction
	}{
		{"member", "notifications.slack.T123.C123.message", "", "", []string{"PRIV"}, true, framePass},
		{"outsider", "notifications.slack.T123.C123.message", "", "", []string{"OPEN"}, true, frameDrop},
		{"thread outsider", "notifications.slack.T123.C123.thread.1700000000_000100.message", "", "", []string{"OPEN"}, true, frameDrop},
		{"workspace does not change ownership", "notifications.slack.T999.C123.message", "", "", []string{"OPEN"}, true, frameDrop},
		{"no token", "notifications.slack.T123.C123.message", "", "", nil, true, frameDrop},
		{"unknown credential", "notifications.slack.T123.C123.message", "", "", nil, false, frameGiveBack},
		{"unknown channels wait", "notifications.slack.T123.C999.message", "", "", []string{"PRIV"}, true, frameGiveBack},
		{"unknown channels permitted", "notifications.slack.T123.C999.message", "", "", []string{"OLD"}, true, framePass},
		{"known stored channel ignores unrelated unknown topic", "notifications.slack.T123.C123.message", "notifications.slack.T123.C999.message", "", []string{"PRIV"}, true, framePass},
		{"known origin ignores unrelated unknown topic", contracts.LegacyAgentSubject("ses_reader"), "notifications.slack.T123.C999.message", "notifications.slack.T123.C123.message", []string{"PRIV"}, true, framePass},
		{"stored channel overrides envelope topic", "notifications.slack.T123.C123.message", "notifications.slack.T123.C999.message", "", []string{"OLD"}, true, frameDrop},
		{"forwarded topic", contracts.LegacyAgentSubject("ses_reader"), "notifications.slack.T123.C123.message", "", []string{"OPEN"}, true, frameDrop},
		{"forwarded origin", contracts.LegacyAgentSubject("ses_reader"), contracts.LegacyAgentSubject("ses_reader"), "notifications.slack.T123.C123.message", []string{"OPEN"}, true, frameDrop},
		{"untrusted origin on a public subject", "notifications.team.example", "", "notifications.slack.T123.C123.message", []string{"OPEN"}, true, framePass},
		{"other messages continue", "notifications.github.example.widgets.pr.1", "", "", nil, true, framePass},
	} {
		t.Run(row.name, func(t *testing.T) {
			topic := row.topic
			if topic == "" {
				topic = row.subject
			}
			data, err := json.Marshal(map[string]string{"topic": topic, "source": "slack"})
			if err != nil {
				t.Fatal(err)
			}
			msg := bus.SessionMessage{Subject: row.subject, Data: data, Header: natsgo.Header{native.HeaderOriginSubject: {row.origin}}}
			verdict := privateFrameVerdictWithSlack(sessionScope{projects: row.projects, known: row.known}, rig.private, messageScope("ses_reader", msg))
			if verdict.action != row.want {
				t.Errorf("action %d (%q), want %d", verdict.action, verdict.reason, row.want)
			}
			if row.want == frameDrop && verdict.reason != withheldPrivateProject {
				t.Errorf("drop reason %q, want %q", verdict.reason, withheldPrivateProject)
			}
		})
	}
}

func TestSlackFramesRequireEveryMatchingPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	for _, project := range []string{"PRIV", "OTHER"} {
		if _, err := rig.bucket.Put(project, []byte(`123 committed ["C123"]`)); err != nil {
			t.Fatal(err)
		}
	}
	rig.read(t)
	scope := messageScope("ses_reader", bus.SessionMessage{Subject: "notifications.slack.T123.C123.message", Data: []byte(`{"topic":"notifications.slack.T123.C123.message","source":"slack"}`)})
	for _, row := range []struct {
		projects []string
		want     frameAction
	}{
		{nil, frameDrop},
		{[]string{"PRIV"}, frameDrop},
		{[]string{"OTHER"}, frameDrop},
		{[]string{"PRIV", "OTHER"}, framePass},
	} {
		if got := privateFrameVerdictWithSlack(sessionScope{projects: row.projects, known: true}, rig.private, scope); got.action != row.want {
			t.Errorf("projects %v: action %d (%q), want %d", row.projects, got.action, got.reason, row.want)
		}
	}
}

func TestSlackChannelValuesRefreshWithoutAKeyChange(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	held := sessionScope{known: true}
	verdict := func(channel string) frameVerdict {
		subject := "notifications.slack.T123." + channel + ".message"
		data, err := json.Marshal(map[string]string{"topic": subject, "source": "slack"})
		if err != nil {
			t.Fatal(err)
		}
		return privateFrameVerdictWithSlack(held, rig.private, messageScope("ses_reader", bus.SessionMessage{Subject: subject, Data: data}))
	}
	var previous uint64
	for _, row := range []struct {
		value string
		first frameAction
		next  frameAction
	}{
		{`123 preparing`, frameGiveBack, frameGiveBack},
		{`123 preparing []`, framePass, framePass},
		{`123 preparing ["C123"]`, frameDrop, framePass},
		{`123 preparing ["C456"]`, framePass, frameDrop},
		{`123 preparing null`, frameGiveBack, frameGiveBack},
		{`123 preparing ["C456"]`, framePass, frameDrop},
		{`123 preparing ["C456"]`, framePass, frameDrop},
	} {
		revision, err := rig.bucket.Put("PRIV", []byte(row.value))
		if err != nil {
			t.Fatal(err)
		}
		if revision <= previous {
			t.Fatalf("KV revision %d, want greater than %d", revision, previous)
		}
		previous = revision
		rig.read(t)
		if projects, readable := rig.private.current(); !readable || !slices.Equal(projects, []string{"PRIV"}) {
			t.Fatalf("private projects %v, readable %t; want [PRIV], true for every value", projects, readable)
		}
		for channel, want := range map[string]frameAction{"C123": row.first, "C456": row.next} {
			if got := verdict(channel); got.action != want {
				t.Errorf("value %q, channel %s: action %d (%q), want %d", row.value, channel, got.action, got.reason, want)
			}
		}
		rig.read(t)
		for channel, want := range map[string]frameAction{"C123": row.first, "C456": row.next} {
			if got := verdict(channel); got.action != want {
				t.Errorf("unchanged value %q, channel %s: action %d (%q), want %d", row.value, channel, got.action, got.reason, want)
			}
		}
	}
	if _, err := rig.bucket.Put("PRIV", []byte(`unreadable entry`)); err != nil {
		t.Fatal(err)
	}
	rig.read(t)
	if got := verdict("C456"); got.action != frameGiveBack {
		t.Errorf("an old or invalid entry: action %d (%q), want give back", got.action, got.reason)
	}
	scope := messageScope("ses_reader", bus.SessionMessage{Subject: privEvent, Data: []byte(`{"topic":"notifications.dispatch.issue.PRIV.PRIV-1.comment.created"}`)})
	if got := privateFrameVerdictWithSlack(held, rig.private, scope); got.action != frameDrop || got.reason != withheldPrivateProject {
		t.Errorf("an invalid entry opened its project: action %d (%q), want private-project refusal", got.action, got.reason)
	}
}

func TestSlackChannelValuesAreRelistedWithinTenSecondsAfterALostUpdate(t *testing.T) {
	t.Parallel()
	base := time.Now()
	var offset atomic.Int64
	rig := newPrivateRigWith(t, privateRigOptions{now: func() time.Time {
		return base.Add(time.Duration(offset.Load()))
	}})
	if _, err := rig.bucket.Put("PRIV", []byte(`123 committed []`)); err != nil {
		t.Fatal(err)
	}
	rig.read(t)
	kv := rig.private.kv
	stream, err := kv.Streams().Stream(t.Context(), "KV_"+bus.PrivateProjectsBucket)
	if err != nil {
		t.Fatal(err)
	}
	rig.private.kv = bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), unchangedPrivateListStreams{
		JetStream: kv.Streams(), info: stream.CachedInfo(),
	})
	if _, err := rig.bucket.Put("PRIV", []byte(`123 committed ["C123"]`)); err != nil {
		t.Fatal(err)
	}
	scope := messageScope("ses_reader", bus.SessionMessage{Subject: "notifications.slack.T123.C123.message", Data: []byte(`{"topic":"notifications.slack.T123.C123.message","source":"slack"}`)})
	for second := 1; second <= 10; second++ {
		offset.Store(int64(time.Duration(second) * time.Second))
		rig.read(t)
		want := framePass
		if second == 10 {
			want = frameDrop
		}
		if got := privateFrameVerdictWithSlack(sessionScope{known: true}, rig.private, scope); got.action != want {
			t.Errorf("at second %d: action %d (%q), want %d", second, got.action, got.reason, want)
		}
	}
}

func TestSlackFramesUseTheOriginalProjectCheckTime(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC)
	private := newPrivateProjects(nil, nil)
	private.now = func() time.Time { return now }
	private.slackChannels = map[string][]string{"PRIV": {"C123"}}
	private.recordRead([]string{"PRIV"}, "", private.now())
	scope := messageScope("ses_reader", bus.SessionMessage{Subject: "notifications.slack.T123.C123.message", Data: []byte(`{"topic":"notifications.slack.T123.C123.message","source":"slack"}`)})
	for _, row := range []struct {
		name    string
		checked int64
		want    frameAction
	}{
		{"less than nine minutes", now.Add(-9*time.Minute + time.Millisecond).UnixMilli(), framePass},
		{"at nine minutes", now.Add(-9 * time.Minute).UnixMilli(), frameGiveBack},
		{"no recorded check", 0, frameGiveBack},
	} {
		t.Run(row.name, func(t *testing.T) {
			entry := session.SessionEntry{Projects: []string{"PRIV"}, BrokerToken: true, ProjectsCheckedAt: row.checked, CredentialAt: now.UnixMilli(), UpdatedAt: now.UnixMilli()}
			got := privateFrameVerdictWithSlack(mailScope(entry, now), private, scope)
			if got.action != row.want {
				t.Errorf("action %d (%q), want %d", got.action, got.reason, row.want)
			}
		})
	}
}

func TestSlackFramesWaitForAnUnreadableList(t *testing.T) {
	t.Parallel()
	source := newPrivateProjects(nil, nil)
	for _, row := range []struct {
		subject  string
		projects []string
		want     frameAction
	}{
		{"notifications.slack.T123.C123.message", []string{"PRIV"}, frameGiveBack},
		{"notifications.dispatch.issue.PRIV.PRIV-1.comment.created", []string{"PRIV"}, framePass},
		{"notifications.dispatch.issue.PRIV.PRIV-1.comment.created", nil, frameGiveBack},
		{"notifications.team.example", nil, framePass},
	} {
		data, err := json.Marshal(map[string]string{"topic": row.subject})
		if err != nil {
			t.Fatal(err)
		}
		scope := messageScope("ses_reader", bus.SessionMessage{Subject: row.subject, Data: data})
		if got := privateFrameVerdictWithSlack(sessionScope{projects: row.projects, known: true}, source, scope); got.action != row.want {
			t.Errorf("subject %s: action %d (%q), want %d", row.subject, got.action, got.reason, row.want)
		}
	}
}
