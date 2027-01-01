package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/frameprojects"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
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
			data := dispatchEventFrame(t, "PUB", "issue.updated", payload, subject, "")
			ack, err := client.JS().Publish(subject, data)
			if err != nil {
				t.Fatal(err)
			}
			unnamed := bus.RelayFrameHeader(subject, ack.Sequence, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
			header := maps.Clone(unnamed)
			header.Set(bus.RelayHeaderProjects, "MID PRIV PUB")
			headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: unnamed}))
			build := func(basis []byte, header natsgo.Header) []byte {
				t.Helper()
				headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
				notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: ack.Sequence, Subject: subject, Data: basis},
					streamID, int64(len(basis))+headerBytes, limit, relayNoticeTestIssuedAt).fitting(limit - headerBytes)
				if err != nil {
					t.Fatal(err)
				}
				return notice
			}
			notice := build(data, header)
			msg := &natsgo.Msg{Header: header, Data: notice}
			verdict, err := socket.noticeVerdict(msg, subject)
			if err != nil || verdict.action != framePass {
				t.Fatalf("the authentic original notice is held before projection: action=%d reason=%s err=%v", verdict.action, verdict.reason, err)
			}
			shown := verdict.data(notice)
			if bytes.Contains(shown, []byte(private)) || bytes.Contains(shown, []byte(middle)) {
				t.Fatalf("the socket exposed another project's item: %s", shown)
			}
			var safePayload map[string]any
			if row.references {
				safePayload = map[string]any{"title": row.title, "references_changed": []map[string]string{{"kind": "issue", "id": "PUB-2"}}}
			} else {
				safePayload = map[string]any{"title": row.title, "blocked_by": []string{"PUB-2"}}
			}
			want := dispatchEventFrame(t, "PUB", "issue.updated", safePayload, subject, "")
			if row.fits {
				if relayNoticeClaimed(shown) || !bytes.Equal(shown, want) {
					t.Fatalf("a projection that fits is not its event: got %s want %s", shown, want)
				}
			} else {
				_, detail := decodeNotice(t, shown)
				if detail.Size != len(want) || detail.FrameSize != int64(len(want))+headerBytes || detail.Size == len(data) {
					t.Fatalf("notice exposes the original's size: got %+v, projected data=%d header=%d original=%d", detail, len(want), headerBytes, len(data))
				}
			}
			cut := socket.judge(subject, "", data).data(data)
			claimed, err := socket.readNotice(msg, subject, streamID, ack.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := claimed.canonical(cut); err == nil && !row.references {
				t.Fatal("the project-first control accepted an original-basis notice")
			}
			older := natsgo.Msg{Header: unnamed}
			if !row.fits {
				older.Data = build(cut, unnamed)
				old, err := socket.noticeVerdict(&older, subject)
				if err != nil || old.action != framePass || !bytes.Equal(old.data(older.Data), older.Data) {
					t.Fatalf("an older relay with exactly the socket's projection: %+v, %v, got %s want its notice as it came: %s", old, err, old.data(older.Data), older.Data)
				}
			}
			if !row.references {
				intermediate, err := frameprojects.Read(data).Cut(frameprojects.Reader{Session: reader, Sees: func(project string) bool { return project == "PUB" || project == "MID" }})
				if err != nil {
					t.Fatal(err)
				}
				for _, basis := range [][]byte{data, intermediate} {
					older.Data = build(basis, unnamed)
					if old, err := socket.noticeVerdict(&older, subject); old.action != frameHold || old.reason != withheldNoticeNotCanonical || old.projected != nil || err == nil {
						t.Fatalf("an older relay's notice of another projection than the socket's must hold: %+v, %v", old, err)
					}
				}
			}
			reads.Fail(bustest.SequenceRead, "", -1)
			unread, unreadErr := socket.noticeVerdict(msg, subject)
			reads.Heal()
			if unread.action != frameHold || unread.reason != withheldNoticeUnread || unreadErr == nil {
				t.Fatalf("an unreadable original did not hold: %+v, %v", unread, unreadErr)
			}
		})
	}
	t.Run("an unchanged public notice is main's in every byte", func(t *testing.T) {
		data := dispatchEventFrame(t, "PUB", "issue.updated", map[string]string{"title": strings.Repeat("t", limit)}, subject, "")
		ack, err := client.JS().Publish(subject, data)
		if err != nil {
			t.Fatal(err)
		}
		build := func(header natsgo.Header) []byte {
			t.Helper()
			headerBytes := int64(bus.MessageBytes(&natsgo.Msg{Header: header}))
			notice, _, err := newTooLargeMessage(bus.SessionMessage{StreamSeq: ack.Sequence, Subject: subject, Data: data},
				streamID, int64(len(data))+headerBytes, limit, relayNoticeTestIssuedAt).fitting(limit - headerBytes)
			if err != nil {
				t.Fatal(err)
			}
			return notice
		}
		header := bus.RelayFrameHeader(subject, ack.Sequence, streamID, 1, time.Unix(1, 0), false, bus.RelayGapRetention)
		want := build(header)
		header.Set(bus.RelayHeaderProjects, "PUB")
		notice := build(header)
		verdict, err := socket.noticeVerdict(&natsgo.Msg{Header: header, Data: notice}, subject)
		if err != nil || verdict.action != framePass || !bytes.Equal(verdict.data(notice), want) {
			t.Fatalf("the notice of an event with nothing to cut is %s (%+v, %v), want the one that a frame without %s has: %s", verdict.data(notice), verdict, err, bus.RelayHeaderProjects, want)
		}
	})
}

func TestTheLastListenerFrameCutsEveryServerFieldAfterProjection(t *testing.T) {
	t.Parallel()
	const session = "ses_all_server_fields"
	subject := contracts.DispatchIssueSubject("PUB", "PUB-1", "issue.updated")
	data := protectedBy(t, dispatchEventFrame(t, "PUB", "issue.updated", json.RawMessage(`{"title":"Visible title","references_changed":[{"kind":"issue","id":"PUB-2","project":"PUB"}],"references_changed_truncated_projects":{"issue":{"PUB":101}},"result_sources":[{"project":"PUB","role":"tester"}],"event_projects":["PUB"]}`), subject, ""), `["PUB","login:PUB"]`)
	cut := edgeFrameVerdict(&edgeRepositories{}, []string{"PUB"}, storedScope(session, subject, data))
	if cut.action != framePass {
		t.Fatalf("the internal projection failed: %+v", cut)
	}
	for _, internal := range [][]byte{data, cut.data(data)} {
		event := frameprojects.Read(internal).Event
		if _, held := event[contracts.ProtectedProjectsField]; !held {
			t.Fatalf("the internal copy lost %s before the socket's final step: %s", contracts.ProtectedProjectsField, internal)
		}
		payload := event["payload"]
		for _, field := range []string{"project", "references_changed_truncated_projects", "result_sources", "event_projects"} {
			if !bytes.Contains(payload, []byte(`"`+field+`"`)) {
				t.Fatalf("the internal copy lost %s before the socket's final step: %s", field, internal)
			}
		}
	}
	verdict := lastFrameStep(cut, data, true, session, logging.NewWithWriter("test", &cmdtest.LockedBuffer{}))
	event := frameprojects.Read(verdict.data(data)).Event
	if _, held := event[contracts.ProtectedProjectsField]; held {
		t.Errorf("the final frame retained %s: %s", contracts.ProtectedProjectsField, verdict.data(data))
	}
	payload := event["payload"]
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
