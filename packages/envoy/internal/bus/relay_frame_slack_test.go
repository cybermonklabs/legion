package bus

import (
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestSlackOriginSurvivesTheRelayScopeRoundTrip(t *testing.T) {
	t.Parallel()
	const stored = "notifications.agent.ses_slack_copy"
	for _, origin := range []string{
		"notifications.slack.T123.C123.message",
		"notifications.slack.T123.C123.thread.1700000000_000100.message",
	} {
		header := nats.Header{native.HeaderOriginSubject: {origin}}
		shown, scope := RelayFrameSubjects(stored, KeepOf(stored, header).Origin)
		if shown != stored || scope != origin {
			t.Fatalf("relay pair = %q, %q; want %q, %q", shown, scope, stored, origin)
		}
		frame := RelayFrameHeader(shown, 7, "stream", 1, time.Unix(0, 0), false, RelayGapRetention)
		MarkRelayScope(frame, scope)
		read, first, ok := RelayFrameCopy(frame.Get(RelayHeaderSubject), frame.Get(RelayHeaderScopeSubject))
		if !ok || read != stored || first != origin {
			t.Errorf("copy = %q, %q, %t; want %q, %q, true", read, first, ok, stored, origin)
		}
	}
	for _, pair := range [][2]string{
		{stored, "notifications.slack.T123.*.message"},
		{stored, "notifications.slack.T123..message"},
		{"notifications.team.example", "notifications.slack.T123.C123.message"},
		{contracts.AgentSubject("PRIV", "ses_slack_copy"), "notifications.slack.T123.C123.message"},
	} {
		if _, _, ok := RelayFrameCopy(pair[0], pair[1]); ok {
			t.Errorf("untrusted relay pair %q, %q was accepted", pair[0], pair[1])
		}
	}
}

func TestSlackOriginAddsScopeOnlyWhenTheTopicLacksItsChannel(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		origin string
		topic  string
		want   bool
	}{
		{"notifications.slack.T123.C123.message", "notifications.agent.ses_slack_copy", true},
		{"notifications.slack.T123.C123.thread.1700000000_000100.message", "notifications.team.example", true},
		{"notifications.slack.T123.C123.message", "notifications.slack.T123.C456.message", true},
		{"notifications.slack.T123.C123.message", "notifications.slack.T999.C123.thread.1700000000_000100.message", false},
		{"notifications.team.example", "notifications.agent.ses_slack_copy", false},
		{"notifications.role.PRIV.reviewer", "notifications.agent.ses_slack_copy", true},
		{"notifications.role.PRIV.reviewer", "notifications.role.PRIV.reviewer", false},
	} {
		if got := OriginNamesMore(row.origin, contracts.Envelope{Topic: row.topic}); got != row.want {
			t.Errorf("OriginNamesMore(%q, topic %q) = %t, want %t", row.origin, row.topic, got, row.want)
		}
	}
}
