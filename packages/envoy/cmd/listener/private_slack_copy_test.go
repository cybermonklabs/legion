package main

import (
	"encoding/json"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestSlackOriginScopeReachesTheEdgeWithoutChangingItsVerdict(t *testing.T) {
	t.Parallel()
	const reader = "ses_slack_scope_reader"
	own := contracts.LegacyAgentSubject(reader)
	private := newPrivateProjects(nil, nil)
	private.slackChannels = map[string][]string{"PRIV": {"C123"}}
	private.recordRead([]string{"PRIV"}, "", private.now())
	item := listenerTestEnvelope(own, "slack-origin-scope")
	data := marshalListenerEnvelope(t, item)
	for _, origin := range []string{"notifications.slack.T123.C123.message", "notifications.slack.T123.C123.thread.1700000000_000100.message"} {
		stored := bus.SessionMessage{Subject: own, Data: data, Header: natsgo.Header{native.HeaderOriginSubject: {origin}}}
		shown, scope := bus.RelayFrameSubjects(stored.Subject, bus.KeepOf(stored.Subject, stored.Header).Origin)
		if scope != origin || !scopeDecides(stored, scope) {
			t.Fatalf("origin %s produced scope %q, required %t; want it retained", origin, scope, scopeDecides(stored, scope))
		}
		header := natsgo.Header{}
		bus.MarkRelayScope(header, scope)
		subject, first, ok := relayFrameCopy(shown, header)
		if !ok || first != origin {
			t.Fatalf("the socket reconstructed %q, %q, %t; want trusted Slack origin %q", subject, first, ok, origin)
		}
		for _, row := range []struct {
			projects []string
			want     frameAction
		}{
			{[]string{"OPEN"}, frameDrop},
			{[]string{"PRIV"}, framePass},
		} {
			held := sessionScope{projects: row.projects, known: true}
			for _, judged := range []copyScope{messageScope(reader, stored), copyScopeOf(reader, subject, first, data)} {
				if got := privateFrameVerdictWithSlack(held, private, judged); got.action != row.want {
					t.Errorf("origin %s, projects %v: action %d (%q), want %d", origin, row.projects, got.action, got.reason, row.want)
				}
			}
		}
		if got := privateFrameVerdictWithSlack(sessionScope{projects: []string{"OPEN"}, known: true}, private, copyScopeOf(reader, own, own, data)); got.action != framePass {
			t.Fatal("control: the copy is already withheld without its Slack origin")
		}
	}
}

func TestSlackRelayKeepsItsOnlyChannelScopeWhenThatHeaderAloneIsTooLarge(t *testing.T) {
	t.Parallel()
	const reader = "ses_slack_scope_size"
	const origin = "notifications.slack.T123.C123.thread.1700000000_000100.message"
	rig, _ := newRelayRigOnFakeClock(t)
	standIn := startSessionStandIn(t, rig.url, reader, answerDone)
	rig.subscribe(t, consumerRegistration(reader, "epoch-1"))
	own := contracts.LegacyAgentSubject(reader)
	store := func(text string) contracts.Envelope {
		t.Helper()
		item := listenerTestEnvelope(own, "slack-size-"+text[:8])
		item.Payload = text
		if _, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: own, Header: natsgo.Header{native.HeaderOriginSubject: {origin}}, Data: marshalListenerEnvelope(t, item)}); err != nil {
			t.Fatal(err)
		}
		return item
	}
	store("first---" + strings.Repeat("m", 512))
	first := standIn.receive(t, 1)[0]
	if scope := first.msg.Header.Get(scopeSubjectHeader); scope != origin {
		t.Fatalf("first frame scope %q, want %q", scope, origin)
	}
	header := bus.MessageBytes(first.msg) - len(first.msg.Data)
	scopeLine := len(scopeSubjectHeader + ": " + origin + "\r\n")
	limit := int(rig.harness.client.Conn.MaxPayload())
	large := limit - header + scopeLine/2 - (len(first.msg.Data) - 520)
	store("second--" + strings.Repeat("m", large-8))
	second := standIn.receive(t, 1)[0]
	var notice relayTooLargePayload
	if err := json.Unmarshal([]byte(second.item.Payload), &notice); err != nil || notice.Reason != relayTooLargeReason {
		t.Fatalf("the oversized frame is %q (%v), want a too_large notice retaining its scope", second.item.Payload, err)
	}
	if scope := second.msg.Header.Get(scopeSubjectHeader); scope != origin {
		t.Errorf("notice scope %q, want %q", scope, origin)
	}
	if notice.FrameSize <= int64(limit) || notice.FrameSize-int64(scopeLine) > int64(limit) {
		t.Fatalf("frame %d, scope line %d, limit %d: the header alone did not decide its size", notice.FrameSize, scopeLine, limit)
	}
}
