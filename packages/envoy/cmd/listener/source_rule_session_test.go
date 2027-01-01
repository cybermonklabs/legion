package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	natsgo "github.com/nats-io/nats.go"
)

func TestSourceRuleKnowsAPublisherByTheSharedRows(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../contracts/fixtures/envoy-native/source-session.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Vectors []struct {
			SourceSession  string `json:"source_session"`
			NamesPublisher bool   `json:"names_publisher"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(data, &shared); err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for _, row := range shared.Vectors {
		named[row.SourceSession] = row.NamesPublisher
		if got := sourceSessionNamesPublisher(row.SourceSession); got != row.NamesPublisher {
			t.Errorf("the session %q names a publisher: %t, want %t", row.SourceSession, got, row.NamesPublisher)
		}
	}
	for _, source := range sourceRuleSources {
		if !named[source] {
			t.Errorf("no shared row holds the source %q", source)
		}
	}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.IsSpace(r) && !named[string(r)+"slack"+string(r)] {
			t.Errorf("no shared row holds the white space %U", r)
		}
	}
}

func sourceRuleSenderBody(t *testing.T, item contracts.Envelope, sender, add string) []byte {
	t.Helper()
	item.SourceSession = sender
	return []byte(strings.TrimSuffix(string(marshalListenerEnvelope(t, item)), "}") + add + "}")
}

func TestSourceRuleTakesTheSenderOfEachCopyFromItsExactKey(t *testing.T) {
	t.Parallel()
	const own = "ses_source_own"
	rows := []struct {
		name, sender, add, read string
		refused                 bool
	}{
		{"its own id, then a publisher under another spelling", own, `,"Source_Session":"slack"`, own, false},
		{"a publisher, then its own id under another spelling", "slack", `,"Source_Session":"` + own + `"`, "slack", true},
		{"a publisher, then null", "slack", `,"source_session":null`, "", false},
		{"a publisher under another spelling alone", "", `,"SOURCE_SESSION":"slack"`, "", false},
	}
	for _, path := range []string{"drain", "takeover", "handover"} {
		for _, on := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/on=%t", path, on), func(t *testing.T) {
				t.Parallel()
				rig := sourceRuleRig(t, on)
				if on {
					addStreamSubject(t, rig.harness.client.JS(), "notifications.envoy.notice.>")
				}
				const holder, previous, role = "ses_source_exact_holder", "ses_source_exact_previous", "PP.source-exact"
				cfg := rig.harness.config
				cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
				reader := startSessionStandIn(t, rig.url, holder, answerDone)
				rig.register(t, holder, nil)
				type arrival struct{ name, event, sender string }
				var want []arrival
				for _, row := range rows {
					topic, subject := contracts.RoleTopicPrefix+role, contracts.LegacyAgentSubject(previous)
					if path == "drain" {
						subject = bus.KeptRoleSubject(role)
					}
					if path == "handover" {
						topic = subject
					}
					item := listenerTestEnvelope(topic, "exact-sender-"+id.New())
					body := sourceRuleSenderBody(t, item, row.sender, row.add)
					if _, err := rig.harness.client.JS().Publish(subject, body, natsgo.MsgId(item.DedupeKey), natsgo.Context(sourceRuleContext(t))); err != nil {
						t.Fatal(err)
					}
					if !on || !row.refused {
						want = append(want, arrival{row.name, item.EventID, row.read})
					}
				}
				if path != "drain" {
					pass := &sizedRig{harness: rig.harness, cfg: cfg, writer: rig.harness.client}
					sourceRulePass(t, pass, path == "handover", role, previous, holder)
				}
				if path != "handover" {
					sourceRuleClaim(t, rig.harness, holder, role)
					if err := drainKeptRole(sourceRuleContext(t), cfg, role, time.Now); err != nil {
						t.Fatal(err)
					}
				}
				frames := reader.collect(t, len(want), 10*time.Second)
				for i, frame := range frames {
					keys := strings.Count(strings.ToLower(string(frame.msg.Data)), `"source_session"`)
					if got := (arrival{want[i].name, frame.item.EventID, frame.item.SourceSession}); got != want[i] || keys > 1 {
						t.Errorf("received %+v under %d keys, want %+v", got, keys, want[i])
					}
				}
				sourceRuleMarker(t, rig, reader, holder)
				refused := int64(0)
				if on {
					refused = 1
				}
				requireSourceRuleCount(t, rig.harness, "forged_source", "agent", refused)
			})
		}
	}
}

type oneStoredMessage struct{ stored bus.StoredMessage }

func (r oneStoredMessage) StoredMessageAt(context.Context, string, uint64) (bus.StoredMessage, error) {
	return r.stored, nil
}

func (r oneStoredMessage) StoredCopyAt(context.Context, uint64, ...string) (bus.StoredMessage, error) {
	return r.stored, nil
}

func TestTheAnswersMadeFromAStoredMessageNameTheSenderOfItsExactKey(t *testing.T) {
	t.Parallel()
	item := listenerTestEnvelope(contracts.LegacyAgentSubject("ses_source_answers"), "exact-answer-"+id.New())
	for _, row := range []struct{ sender, add, want string }{
		{"ses_source_own", `,"Source_Session":"slack"`, "ses_source_own"},
		{"slack", `,"source_session":null`, ""},
	} {
		data := sourceRuleSenderBody(t, item, row.sender, row.add)
		held, _, err := storedCopy(sourceRuleContext(t), oneStoredMessage{bus.StoredMessage{Subject: item.Topic, Sequence: 7, Data: data}}, item.Topic, item, 7)
		if err != nil || held.SourceSession != row.want {
			t.Errorf("the stored copy of %s names the sender %q, %v; want %q", data, held.SourceSession, err, row.want)
		}
		notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: 7, Subject: item.Topic, Data: data}, "stream", 1<<20+1, 1<<20, relayNoticeTestIssuedAt).fitting(1 << 20)
		if err != nil {
			t.Fatal(err)
		}
		if _, payload := decodeNotice(t, notice); payload.SourceSession != row.want {
			t.Errorf("the too-large notice of %s names the sender %q, want %q", data, payload.SourceSession, row.want)
		}
	}
}

func TestSourceRuleRefusalLineNamesTheSenderUnderEachCause(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, sourceRuleClient(t, testnats.URL(t), true))
	const subject = "notifications.role.PP.source-line"
	long := "ses_" + strings.Repeat("x", 1000)
	for _, row := range []struct{ cause, source, topic, sender, shown, reason string }{
		{"a source that may not stand on the subject", "github", subject, "ses_source_line", "ses_source_line", "forged_source"},
		{"a session that is a publisher's name", "agent", subject, "Slack\t", "Slack", "forged_source"},
		{"a topic of another role, from a long session", "agent", "notifications.role.PP.source-other", long, long[:159] + "…", topicMismatchReason},
	} {
		item := listenerTestEnvelope(row.topic, "refusal-line-"+id.New())
		item.Source, item.SourceSession = row.source, row.sender
		if !sourceDeliveryRefused(harness.config, deliveryMessage{subject: subject, mode: coreDelivery, msg: &natsgo.Msg{Data: marshalListenerEnvelope(t, item)}}) {
			t.Errorf("%s: the message was not refused", row.cause)
		}
		lines := linesIn(harness.logs.String(), sourceRefusedLine, map[string]any{"event_id": item.EventID, "reason": row.reason, "source_session": row.shown})
		if len(lines) != 1 {
			t.Errorf("%s: %d refusal lines name the sender %.200q, want one", row.cause, len(lines), row.shown)
		}
	}
}

func TestSourceRuleRefusalLineNamesAKeyedCopyByItsPlaceInTheStream(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, func(t *testing.T, options ...bus.ConnectOption) {
		const sid, logical = "ses_source_publication", "source-publication"
		rig := sourceRuleRig(t, true, options...)
		client := rig.harness.client
		standIn := startSessionStandIn(t, rig.url, sid, answerDone)
		rig.register(t, sid, nil)
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(sid), logical)
		item.Source = "dispatch"
		ack, err := client.PublishStoredAck(sourceRuleContext(t), item.Topic, item, logical)
		if err != nil {
			t.Fatal(err)
		}
		sourceRuleMarker(t, rig, standIn, sid)
		streamID, err := client.StreamID(sourceRuleContext(t))
		if err != nil {
			t.Fatal(err)
		}
		stored := rawCopy(t, client, item.Topic, item.EventID).Header.Get(natsgo.MsgIdHdr)
		want, unplaced := native.MsgIDPublicationID(logical).Text, native.MsgIDPublicationID(logical).Text
		if client.UsesKeyedMessageIDs() {
			want, unplaced = native.PositionPublicationID(streamID, ack.Sequence).Text, ""
		}
		named := map[string]any{"event_id": item.EventID, "path": originCopyRelay, "publication_id": want}
		if lines := linesIn(rig.harness.logs.String(), sourceRefusedLine, named); len(lines) != 1 {
			t.Errorf("want one refusal line with %v for the copy stored under %q, got %v", named, stored, lines)
		}
		for _, row := range []struct {
			stream   string
			sequence uint64
			want     string
		}{{"", ack.Sequence, want}, {"", 0, unplaced}, {streamID, 0, unplaced}} {
			if got := rig.harness.config.refusedPublication(stored, row.stream, row.sequence); got != row.want {
				t.Errorf("sequence %d of stream %q under %q is named %q, want %q", row.sequence, row.stream, stored, got, row.want)
			}
		}
	})
}
