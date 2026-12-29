package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestANoticeAuthenticatesTheStoredEventBeforeTheSocketsProjection(t *testing.T) {
	t.Parallel()
	const limit = 4 << 10
	const reader = "ses_notice_projection"
	reads := bustest.StartUnreadableReads(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{reads.URL()}, bus.WithReplicas(1), bus.WithMaxPayloadCap(limit))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	streamID, err := client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	logs := &cmdtest.LockedBuffer{}
	socket := &relaySocket{sockets: &relaySockets{client: client, logger: logging.NewWithWriter("test", logs)},
		session: reader, admitted: ciphertoken.Caller{Projects: []string{"PUB"}}, repositories: &edgeRepositories{}}
	subject := contracts.DispatchIssueSubject("PUB", "PUB-1", "issue.updated")
	private := "PRIV-" + strings.Repeat("9", limit)
	middle := "MID-" + strings.Repeat("8", limit)
	for _, row := range []struct {
		name, title string
		references  bool
		fits        bool
	}{
		{name: "a wider relay and narrower socket", title: strings.Repeat("t", limit)},
		{name: "the projected event fits", title: "Visible title", fits: true},
		{name: "public server metadata", title: strings.Repeat("t", limit), references: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			payload := map[string]any{"title": row.title}
			if row.references {
				payload["references_changed"] = []map[string]string{{"kind": "issue", "id": "PUB-2", "project": "PUB"}}
			} else {
				payload["blocked_by"] = []string{"PUB-2", middle, private}
			}
			data := routed(t, issueEvent("PUB", "issue.updated", payload), subject, "")
			ack, err := client.JS().Publish(subject, data)
			if err != nil {
				t.Fatal(err)
			}
			header := bus.RelayFrameHeader(subject, ack.Sequence, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
			headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
			build := func(basis []byte) []byte {
				t.Helper()
				notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: ack.Sequence, Subject: subject, Data: basis},
					streamID, int64(len(basis))+headerBytes, limit, relayNoticeTestIssuedAt).fitting(limit - headerBytes)
				if err != nil {
					t.Fatal(err)
				}
				return notice
			}
			notice := build(data)
			msg := &natsgo.Msg{Header: header, Data: notice}
			verdict, err := socket.noticeVerdict(msg, subject)
			if err != nil || verdict.action != framePass {
				t.Fatalf("the authentic original notice is held before projection: action=%d reason=%s err=%v", verdict.action, verdict.reason, err)
			}
			shown := verdict.data(notice)
			if bytes.Contains(shown, []byte(private)) || bytes.Contains(shown, []byte(middle)) {
				t.Fatalf("the socket exposed another project's item: %s", shown)
			}
			requireBareNotice(t, shown, header, subject, data, ack.Sequence)
			cut := socket.judge(subject, "", data).data(data)
			projectFirst := bus.StoredMessage{Subject: subject, Sequence: ack.Sequence, Data: cut}
			if err := socket.canonicalNotice(msg, subject, projectFirst, streamID); err == nil && !row.references {
				t.Fatal("the project-first control accepted an original-basis notice")
			}
			older := *msg
			if !row.fits {
				older.Data = build(cut)
				if old, err := socket.noticeVerdict(&older, subject); err != nil || old.action != framePass || !bytes.Equal(old.data(older.Data), shown) {
					t.Fatalf("an older relay with exactly the socket's projection: %+v, %v, want the notice %s", old, err, shown)
				}
			}
			if !row.references {
				intermediate, err := frameprojects.Read(data).Cut(frameprojects.Reader{Session: reader, Sees: func(project string) bool { return project == "PUB" || project == "MID" }})
				if err != nil {
					t.Fatal(err)
				}
				older.Data = build(intermediate)
				if old, err := socket.noticeVerdict(&older, subject); old.action != frameHold || old.reason != withheldNoticeNotCanonical || err == nil {
					t.Fatalf("an older intermediate projection must hold, not weaken proof: %+v, %v", old, err)
				}
			}
			reads.Fail(bustest.NextRead, subject, -1)
			unread, unreadErr := socket.noticeVerdict(msg, subject)
			reads.Heal()
			if unread.action != frameHold || unread.reason != withheldNoticeUnread || unreadErr == nil {
				t.Fatalf("an unreadable original did not hold: %+v, %v", unread, unreadErr)
			}
		})
	}
	t.Run("an event that the socket sees whole becomes a bare notice too", func(t *testing.T) {
		data := routed(t, issueEvent("PUB", "issue.updated", map[string]string{"title": strings.Repeat("t", limit)}), subject, "")
		ack, err := client.JS().Publish(subject, data)
		if err != nil {
			t.Fatal(err)
		}
		header := bus.RelayFrameHeader(subject, ack.Sequence, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
		headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
		notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: ack.Sequence, Subject: subject, Data: data},
			streamID, int64(len(data))+headerBytes, limit, relayNoticeTestIssuedAt).fitting(limit - headerBytes)
		if err != nil {
			t.Fatal(err)
		}
		verdict, err := socket.noticeVerdict(&natsgo.Msg{Header: header, Data: notice}, subject)
		if err != nil || verdict.action != framePass {
			t.Fatalf("the notice of an event that the socket sees whole: %+v %v", verdict, err)
		}
		requireBareNotice(t, verdict.data(notice), header, subject, data, ack.Sequence)
	})
}

func requireBareNotice(t *testing.T, shown []byte, header natsgo.Header, subject string, data []byte, seq uint64) {
	t.Helper()
	notice, detail := decodeNotice(t, shown)
	frameSize := int64(len(data) + bus.MessageBytes(&natsgo.Msg{Header: header}))
	if detail.StreamSeq != seq || detail.Size != len(data) || detail.FrameSize != frameSize {
		t.Errorf("the notice says %+v, want sequence %d, the %d stored bytes and their frame of %d", detail, seq, len(data), frameSize)
	}
	if notice.Source != "envoy" || notice.Topic != subject || detail.OriginalTopic != subject || notice.Role != "" || notice.HolderEpoch != nil ||
		notice.SourceEventID != notice.EventID || notice.TraceID != notice.EventID ||
		detail.EventID+detail.Source+detail.SourceSession+detail.PayloadSummary+detail.Repo != "" {
		t.Errorf("the notice is %+v, want envoy's on %s with none of the event's texts", notice, subject)
	}
}

func TestANoticeNamesNothingThatTheRegistrationOrTheSocketsTokenHides(t *testing.T) {
	t.Parallel()
	const session, token = "ses_notice_crossed_scopes", "crossed-scopes-token"
	const limit = 4 << 10
	url := testnats.URL(t)
	window := newNoticeAckWindow(t)
	registered, admitted := []string{"ALT", "PUB"}, []string{"MID", "PUB"}
	grant, err := newEdgeGrant("test-machine", registered, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	capped := []bus.ConnectOption{bus.WithMaxPayloadCap(limit)}
	relay := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil, capped),
		url, relayPauseFirst, relayPauseMax, grant)
	rig := newEdgeRigServingOn(t, registered, relay, window.configure, shortenEdgeNakLadder)
	current := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck, connectOptions: capped})
	current.broker.Says(token, relaySocketAnswer(session, current.caller.JKT(), time.Hour, admitted...))
	client := current.openWith(t, session, token)
	client.subscribeOwn(session)
	requireStatus(t, rig.subscribe(t, rig.personToken(session, registered...), session), http.StatusOK, "register the relay's own scope")
	window.require(t, relay.consumers, session)
	subject := contracts.LegacyAgentSubject(session)
	build := func(title string) []byte {
		return routed(t, issueEvent("PUB", "issue.updated", map[string]any{
			"title": title,
			"references_changed": []map[string]string{
				{"kind": "issue", "id": "MID-1", "project": "MID"},
				{"kind": "issue", "id": "ALT-1", "project": "ALT"},
				{"kind": "issue", "id": "ALT-2", "project": "ALT"},
			},
		}), subject, "crossed-scopes-notice")
	}
	cutFor := func(projects []string, data []byte) []byte {
		t.Helper()
		verdict := edgeFrameVerdict(&edgeRepositories{}, projects, storedScope(session, subject, data))
		if verdict.action != framePass {
			t.Fatalf("UNKNOWN: the event does not reach a reader of %v: %+v", projects, verdict)
		}
		return verdict.data(data)
	}
	const pastTheLimit = 30
	header := bus.MessageBytes(&natsgo.Msg{Header: bus.RelayFrameHeader(subject, 1, relay.streamID(t), 1, time.Unix(0, 1), false, bus.RelayGapRetention)})
	data := build(bandText(t, func(title string) int { return len(cutFor(registered, build(title))) + header }, limit+pastTheLimit))
	ack, err := relay.harness.client.JS().Publish(subject, data)
	if err != nil {
		t.Fatal(err)
	}
	frame := client.next(listenerWaitBound(t))
	socketCut, err := frameprojects.WithoutListenerFields(cutFor(admitted, data))
	if err != nil {
		t.Fatal(err)
	}
	sent := bus.MessageBytes(&natsgo.Msg{Header: frame.Headers})
	if relayed, fitted := len(cutFor(registered, data))+sent, len(socketCut)+sent; relayed <= limit || fitted > limit {
		t.Fatalf("UNKNOWN: the registration's cut takes a frame of %d bytes and the socket's one of %d, want only the first past %d", relayed, fitted, limit)
	}
	shown := frame.data(t)
	for _, hidden := range []string{"MID-1", "ALT-1", "ALT-2"} {
		if bytes.Contains(shown, []byte(hidden)) {
			t.Fatalf("the session got %s, which its registration or its socket's token hides: %s", hidden, shown)
		}
	}
	requireBareNotice(t, shown, frame.Headers, subject, data, ack.Sequence)
	answer(client, frame)
	requireFenceNext(t, relay, client, session, ack.Sequence)
}

func TestTheLastListenerFrameCutsEveryServerFieldAfterProjection(t *testing.T) {
	t.Parallel()
	const session = "ses_all_server_fields"
	subject := contracts.DispatchIssueSubject("PUB", "PUB-1", "issue.updated")
	data := routed(t, issueEvent("PUB", "issue.updated", json.RawMessage(`{"title":"Visible title","references_changed":[{"kind":"issue","id":"PUB-2","project":"PUB"}],"references_changed_truncated_projects":{"issue":{"PUB":101}},"result_sources":[{"project":"PUB","role":"tester"}],"event_projects":["PUB"]}`)), subject, "")
	cut := edgeFrameVerdict(&edgeRepositories{}, []string{"PUB"}, storedScope(session, subject, data))
	if cut.action != framePass {
		t.Fatalf("the internal projection failed: %+v", cut)
	}
	for _, internal := range [][]byte{data, cut.data(data)} {
		payload := frameprojects.Read(internal).Event["payload"]
		for _, field := range []string{"project", "references_changed_truncated_projects", "result_sources", "event_projects"} {
			if !bytes.Contains(payload, []byte(`"`+field+`"`)) {
				t.Fatalf("the internal copy lost %s before the socket's final step: %s", field, internal)
			}
		}
	}
	verdict := lastFrameStep(cut, data, true, session, logging.NewWithWriter("test", &cmdtest.LockedBuffer{}))
	payload := frameprojects.Read(verdict.data(data)).Event["payload"]
	var fields map[string]json.RawMessage
	if verdict.action != framePass || json.Unmarshal(payload, &fields) != nil {
		t.Fatalf("the final frame failed: %+v %s", verdict, payload)
	}
	for _, field := range []string{"references_changed_truncated_projects", "result_sources", "event_projects"} {
		if _, held := fields[field]; held {
			t.Errorf("the final frame retained %s: %s", field, payload)
		}
	}
	if bytes.Contains(fields["references_changed"], []byte(`"project"`)) || roleframe.JSONText(fields["title"]) != "Visible title" {
		t.Errorf("the final frame did not cut only server fields: %s", payload)
	}
}
