//go:build testhooks

package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestAPrivateRecordHidesWhatItsPublicFormHides judges each record of the project PRIV for a session
// that may see PRIV alone, on the record's private subject and in the session's own copy of it, as
// the frame arrives and as the walk records it once it expires (rulesBothWays.message).
func TestAPrivateRecordHidesWhatItsPublicFormHides(t *testing.T) {
	t.Parallel()
	const (
		others = `{"role":"tester","session":"` + foreignSession + `"}`
		own    = `{"role":"tester","session":"` + payloadSession + `"}`
		noOne  = `{"role":"tester","session":""}`
	)
	elsewhere := "PUB"
	foreignWriter := model.Actor{Kind: "session", ID: "ses_writer", Project: &elsewhere}
	rules := newRulesBothWays(t, payloadSession)
	for _, row := range []struct {
		name, issue, kind, stored, shown string
		whileUnread                      frameAction
		writer                           model.Actor
		shownWriter                      string
	}{
		{"the step of another session", "PRIV-1", "step.recorded", others, noOne, frameGiveBack, payloadPerson, payloadPerson.ID},
		{"the step of another session, on an issue with a key of another project", "MOVED-7", "step.recorded", others, noOne, frameGiveBack, payloadPerson, payloadPerson.ID},
		{"the reader's own step", "PRIV-1", "step.recorded", own, own, framePass, payloadPerson, payloadPerson.ID},
		{"the writer, a session of another project", "PRIV-1", "step.recorded", own, own, frameGiveBack, foreignWriter, contracts.DispatchHiddenWorkflowActorID},
		{"a plan that names an issue of another project", "PRIV-1", "plan.recorded",
			`{"tasks":[{"id":"a","child_issue":"PUB-2"},{"id":"b","child_issue":"PRIV-2"}]}`,
			`{"tasks":[{"id":"a"},{"id":"b","child_issue":"PRIV-2"}]}`, frameGiveBack, payloadPerson, payloadPerson.ID},
	} {
		t.Run(row.name, func(t *testing.T) {
			canonical := contracts.DispatchRecordSubject("PRIV", row.issue, row.kind)
			subject := contracts.PrivateSubject("PRIV", canonical)
			event := issueEvent("PRIV", row.kind, nil)
			event.IssueKey, event.Actor = &row.issue, row.writer
			data := outboxFrame(t, event, row.stored, canonical)
			for _, message := range []bus.SessionMessage{{Subject: subject, Data: data}, forwardedFrom(subject, payloadSession, data)} {
				rules.message(t, nil, []string{"PRIV"}, message)
				edge := &sessionRelays{delivery: &sessionDelivery{}, repositories: &edgeRepositories{}}
				edge.delivery.admissions.admit(payloadSession, []string{"PRIV"})
				relayed := func(private *privateProjects) frameVerdict {
					return (&sessionRelays{sessions: rules.sessions, private: private}).edgeWithholds(payloadSession, message)
				}
				for _, reader := range []struct {
					name    string
					verdict frameVerdict
					want    frameAction
					cut     bool
				}{
					{"an edge listener", edge.edgeWithholds(payloadSession, message), framePass, true},
					{"another project private", relayed(listedCopy("PRIV", "PUB")), framePass, true},
					{"nothing private", relayed(listedCopy()), framePass, false},
					{"no list read", relayed(newPrivateProjects(nil, logging.New("test"))), row.whileUnread, false},
				} {
					if reader.verdict.action != reader.want {
						t.Errorf("%s, on %s: action %d (%q), want %d", reader.name, message.Subject, reader.verdict.action, reader.verdict.reason, reader.want)
						continue
					}
					if reader.want != framePass {
						continue
					}
					want, writer := row.stored, row.writer.ID
					if reader.cut {
						want, writer = row.shown, row.shownWriter
					}
					_, got, shown := readFrame(t, reader.verdict.data(data))
					actor, _ := got["actor"].(map[string]any)
					if !reflect.DeepEqual(shown, decodedJSON(t, want)) || actor["id"] != writer {
						t.Errorf("%s, on %s: the session gets %v by %v, want %s by %s", reader.name, message.Subject, shown, actor["id"], want, writer)
					}
				}
			}
		})
	}
}

// TestARelaySocketCutsAPrivateRecordForItsOwnToken: the relay's registration may see both projects
// that a plan of PRIV names, and the socket's token PRIV alone.
func TestARelaySocketCutsAPrivateRecordForItsOwnToken(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1), bus.WithMaxPayloadCap(limit))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	streamID, err := client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	socket := &relaySocket{sockets: &relaySockets{client: client, logger: logging.New("test")}, session: payloadSession,
		admitted: ciphertoken.Caller{Projects: []string{"PRIV"}}, repositories: &edgeRepositories{}}
	canonical := contracts.DispatchRecordSubject("PRIV", "PRIV-1", "plan.recorded")
	subject := contracts.PrivateSubject("PRIV", canonical)
	hidden := "PUB-" + strings.Repeat("9", limit)
	data := outboxFrame(t, issueEvent("PRIV", "plan.recorded", nil), `{"tasks":[{"id":"a","child_issue":"`+hidden+`"}]}`, canonical)
	bustest.CarryPrivateRecords(t, client.JS())
	ack, err := client.JS().Publish(subject, data)
	if err != nil {
		t.Fatal(err)
	}
	header := bus.RelayFrameHeader(subject, ack.Sequence, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
	header.Set(bus.RelayHeaderProjects, "PRIV PUB")
	headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
	notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: ack.Sequence, Subject: subject, Data: data},
		streamID, int64(len(data))+headerBytes, limit, relayNoticeTestIssuedAt).fitting(limit - headerBytes)
	if err != nil {
		t.Fatal(err)
	}
	verdict, err := socket.noticeVerdict(&natsgo.Msg{Header: header, Data: notice}, subject)
	if err != nil || verdict.action != framePass {
		t.Fatalf("the notice of a private record: action %d (%q), %v, want a pass", verdict.action, verdict.reason, err)
	}
	frame := verdict.data(notice)
	if relayNoticeClaimed(frame) {
		t.Fatalf("the session gets the notice %s, want the record, which fits once it is cut", frame)
	}
	if _, _, shown := readFrame(t, frame); !reflect.DeepEqual(shown, decodedJSON(t, `{"tasks":[{"id":"a"}]}`)) {
		t.Errorf("the session gets %v, want the plan without the issue of PUB", shown)
	}
}
