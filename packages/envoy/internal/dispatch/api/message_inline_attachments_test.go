package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

type recordingInlineFileStore struct {
	*filestest.Memory
	reads []string
}

func (s *recordingInlineFileStore) Get(ctx context.Context, sha string) (*files.Object, error) {
	s.reads = append(s.reads, sha)
	return s.Memory.Get(ctx, sha)
}

func uploadInlineAttachment(t *testing.T, handler http.Handler, route, name, mediaType string, data []byte) string {
	t.Helper()
	response := multipartRequest(t, handler, route, map[string]string{"name": name}, name, mediaType, data, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("upload %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	result := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
		Version  model.Version  `json:"version"`
	}](t, response)
	return fmt.Sprintf("%s@v%d", artifactReference(result.Artifact), result.Version.Number)
}

func inlineAttachmentListener(t *testing.T) (*httptest.Server, <-chan listenerwire.SendRequest) {
	t.Helper()
	sends := make(chan listenerwire.SendRequest, 4)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
			_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["aside","steer","btw","dispatch-inline-attachments"]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var send listenerwire.SendRequest
			if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
				t.Errorf("decode addressed listener send: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sends <- send
			switch {
			case strings.HasPrefix(send.Message, "Old listener:"):
				_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1"}`))
			case strings.HasPrefix(send.Message, "Duplicate:"):
				_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1","duplicate":true}`))
			default:
				_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"s1","dispatch_attachments_stored":true}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(listener.Close)
	return listener, sends
}

func TestDirectSendInlineAttachments(t *testing.T) {
	t.Parallel()
	const session = "s1"
	listener, sends := inlineAttachmentListener(t)
	bucket := &recordingInlineFileStore{Memory: filestest.NewMemory()}
	handler, database, deps := newTestServer(t, testServerOptions{envoyURL: listener.URL, files: bucket, clock: clocktest.Held()})
	base := "/api/v1/agents/" + session + "/artifacts"
	const textType = "text/plain"
	const binaryType = "application/octet-stream"
	const rawBudget = 192 << 10
	notes := []byte("private file content marker")
	image := pngBytes("picture")
	first := uploadInlineAttachment(t, handler, base, "notes.txt", textType, notes)
	big := uploadInlineAttachment(t, handler, base, "large.bin", binaryType, bytes.Repeat([]byte("b"), rawBudget+1))
	picture := uploadInlineAttachment(t, handler, base, "paste.png", "image/png", image)
	uploadInlineAttachment(t, handler, base, "paste.png", "image/png", pngBytes("a newer picture"))
	lostBytes := []byte("the store no longer holds this file")
	lost := uploadInlineAttachment(t, handler, base, "lost.txt", textType, lostBytes)
	bucket.Delete(files.SHA256(lostBytes))
	empty := uploadInlineAttachment(t, handler, base, "empty.txt", textType, nil)
	remaining := bytes.Repeat([]byte("r"), rawBudget-len(notes)-len(image))
	last := uploadInlineAttachment(t, handler, base, "fits.bin", binaryType, remaining)
	past := uploadInlineAttachment(t, handler, base, "past.bin", binaryType, []byte("x"))
	foreign := uploadInlineAttachment(t, handler, "/api/v1/agents/s2/artifacts", "foreign.txt", textType, []byte("foreign session data"))
	issue := fileIssue(t, handler)
	issueFile := uploadInlineAttachment(t, handler, "/api/v1/issues/"+issue+"/artifacts", "issue.txt", textType, []byte("issue file data"))
	project := uploadInlineAttachment(t, handler, "/api/v1/projects/FILES/artifacts", "project.txt", textType, []byte("project file data"))

	// The chooser emits an unversioned link; paste emits a versioned picture. The extra
	// pinned link to the same notes version must not take another slot or consume bytes.
	unversioned, _, _ := strings.Cut(first, "@v")
	body := strings.Join([]string{
		"Here are the files.",
		"[notes](" + unversioned + ")",
		first,
		big,
		"![screenshot](" + picture + ")",
		lost,
		empty,
		last,
		past,
		foreign,
		issueFile,
		project,
	}, "\n\n")
	input := map[string]any{"body": body, "delivery": "aside"}
	const requestKey = "inline-attachment-send"
	created := postAgentMessageKeyed(t, handler, session, input, "alice", requestKey)
	if created.Code != http.StatusCreated {
		t.Fatalf("send: status=%d body=%s", created.Code, created.Body.String())
	}
	message := decodeBody[model.Message](t, created)
	if message.Body != body || len(message.Deliveries) != 1 {
		t.Fatalf("message %s should keep its body and one attempt", message.ID)
	}
	wantOmissions := []model.AttachmentOmission{
		{Name: "large.bin", MediaType: binaryType, Size: rawBudget + 1, Reason: "Too large to carry in this delivery."},
		{Name: "lost.txt", MediaType: textType, Size: int64(len(lostBytes)), Reason: inlineAttachmentUnreadable},
		{Name: "past.bin", MediaType: binaryType, Size: 1, Reason: "Too large to carry in this delivery."},
	}
	assertAttempt := func(attempt model.MessageDelivery) {
		t.Helper()
		if attempt.State != "sent" || attempt.Error != nil || !slices.Equal(attempt.AttachmentOmissions, wantOmissions) {
			t.Fatalf("attempt %d = state %q, error %v, omissions %+v; want sent with %+v", attempt.Attempt, attempt.State, attempt.Error, attempt.AttachmentOmissions, wantOmissions)
		}
	}
	assertAttempt(message.Deliveries[0])
	assertSend := func(mode string, attempt int) {
		t.Helper()
		var send listenerwire.SendRequest
		select {
		case send = <-sends:
		default:
			t.Fatal("no addressed send was recorded")
		}
		if send.TargetSession != session || send.IdempotencyKey != message.ID+":"+mode || send.Message != body || send.Payload == nil {
			t.Fatalf("send target=%q key=%q; want the original body for session %s in %s", send.TargetSession, send.IdempotencyKey, session, mode)
		}
		envelope := contracts.AgentSendEnvelope(send.TargetSession, send.IdempotencyKey, contracts.Message{Source: send.Source, Text: send.Message, Payload: send.Payload})
		envelope.DispatchAttachments = send.DispatchAttachments
		if envelope.Topic != contracts.LegacyAgentSubject(session) {
			t.Fatalf("envelope subject = %q, want session %s's subject", envelope.Topic, session)
		}
		encoded, err := json.Marshal(envelope)
		if err != nil || len(encoded) >= (1<<20) {
			t.Fatalf("envelope bytes=%d err=%v, want below 1 MiB", len(encoded), err)
		}
		var frame struct {
			Delivery struct {
				Attempt int    `json:"attempt"`
				Mode    string `json:"mode"`
			} `json:"delivery"`
			Event struct {
				Payload struct {
					Body string `json:"body"`
				} `json:"payload"`
			} `json:"event"`
		}
		if err := json.Unmarshal([]byte(*send.Payload), &frame); err != nil {
			t.Fatalf("decode base payload: %v", err)
		}
		if frame.Delivery.Attempt != attempt || frame.Delivery.Mode != mode {
			t.Fatalf("frame delivery = %+v, want attempt %d in %s", frame.Delivery, attempt, mode)
		}
		if frame.Event.Payload.Body != body || strings.Contains(*send.Payload, `"attachments"`) ||
			strings.Contains(*send.Payload, `"attachment_omissions"`) ||
			strings.Contains(*send.Payload, base64.StdEncoding.EncodeToString(notes)) {
			t.Fatal("base payload must keep the full message and references without attachment data or omissions")
		}
		var attachments []inlineAttachment
		if err := json.Unmarshal([]byte(send.DispatchAttachments), &attachments); err != nil {
			t.Fatalf("decode addressed attachments: %v", err)
		}
		want := []inlineAttachment{
			{AttachmentOmission: model.AttachmentOmission{Name: "notes.txt", MediaType: textType, Size: int64(len(notes))}, Data: new(base64.StdEncoding.EncodeToString(notes))},
			{AttachmentOmission: wantOmissions[0]},
			{AttachmentOmission: model.AttachmentOmission{Name: "paste.png", MediaType: "image/png", Size: int64(len(image))}, Data: new(base64.StdEncoding.EncodeToString(image))},
			{AttachmentOmission: wantOmissions[1]},
			{AttachmentOmission: model.AttachmentOmission{Name: "empty.txt", MediaType: textType}, Data: new("")},
			{AttachmentOmission: model.AttachmentOmission{Name: "fits.bin", MediaType: binaryType, Size: int64(len(remaining))}, Data: new(base64.StdEncoding.EncodeToString(remaining))},
			{AttachmentOmission: wantOmissions[2]},
		}
		if len(attachments) != len(want) {
			t.Fatalf("addressed envelope has %d attachments, want %d in reference order", len(attachments), len(want))
		}
		for i, got := range attachments {
			if got.AttachmentOmission != want[i].AttachmentOmission || (got.Data == nil) != (want[i].Data == nil) || deref(got.Data) != deref(want[i].Data) {
				t.Errorf("attachment %d = %+v (data present: %t), want %+v (data present: %t)", i, got.AttachmentOmission, got.Data != nil, want[i].AttachmentOmission, want[i].Data != nil)
			}
		}
	}
	assertSend("aside", 1)
	wantReads := []string{files.SHA256(notes), files.SHA256(image), files.SHA256(lostBytes), files.SHA256(nil), files.SHA256(remaining)}
	if !slices.Equal(bucket.reads, wantReads) {
		t.Fatalf("file reads = %v, want only the in-budget, same-session versions in order: %v", bucket.reads, wantReads)
	}
	if queued := publishedBy(t, deps); len(queued) != 0 {
		t.Fatalf("listener send also published %d fallback copies", len(queued))
	}

	assertNoPrivatePayload := func(label, raw string) {
		t.Helper()
		if strings.Contains(raw, `"dispatch_attachments"`) || strings.Contains(raw, `"attachments"`) ||
			strings.Contains(raw, `"data"`) || strings.Contains(raw, base64.StdEncoding.EncodeToString(notes)) {
			t.Errorf("%s exposed the private payload", label)
		}
	}
	assertNoPrivatePayload("send API", created.Body.String())
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+session+"/messages", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("conversation reload: status=%d body=%s", read.Code, read.Body.String())
	}
	assertNoPrivatePayload("conversation API", read.Body.String())
	conversation := decodeBody[[]messageRead](t, read)
	if len(conversation) != 1 || len(conversation[0].Message.Deliveries) != 1 {
		t.Fatal("conversation reload did not return the settled attempt")
	}
	assertAttempt(conversation[0].Message.Deliveries[0])
	var events string
	var receipts int
	if err := database.Pool.QueryRow(t.Context(), `
		select jsonb_agg(payload)::text, count(*) filter (where type = 'message.delivery')
		from events where payload->>'id' = $1 or payload->>'message_id' = $1
	`, message.ID).Scan(&events, &receipts); err != nil || receipts != 1 {
		t.Fatalf("read the message's events: %d receipts, %v", receipts, err)
	}
	assertNoPrivatePayload("event log", events)
	if strings.Contains(events, `"attachment_omissions"`) {
		t.Error("the event log exposed the attempt's omission metadata")
	}

	// A keyed repeat reads the saved omissions, and a new Send attempt in another mode
	// reads the original unversioned notes, not a newer upload under its name.
	repeat := postAgentMessageKeyed(t, handler, session, input, "alice", requestKey)
	if repeat.Code != http.StatusCreated {
		t.Fatalf("keyed repeat: status=%d body=%s", repeat.Code, repeat.Body.String())
	}
	assertAttempt(decodeBody[model.Message](t, repeat).Deliveries[0])
	if len(sends) != 0 || !slices.Equal(bucket.reads, wantReads) {
		t.Fatal("keyed repeat sent the message or reopened a file")
	}
	uploadInlineAttachment(t, handler, base, "notes.txt", textType, []byte("a newer version"))
	retry := dispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries", map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry: status=%d body=%s", retry.Code, retry.Body.String())
	}
	assertAttempt(decodeBody[model.MessageDelivery](t, retry))
	assertSend("steer", 2)

	btw := postAgentMessage(t, handler, session, map[string]any{"body": first, "delivery": "btw"}, "alice")
	if btw.Code != http.StatusCreated {
		t.Fatalf("BTW: status=%d body=%s", btw.Code, btw.Body.String())
	}
	select {
	case send := <-sends:
		if send.Payload == nil || send.DispatchAttachments != "" {
			t.Fatal("BTW must carry only its base frame")
		}
		assertNoPrivatePayload("BTW", *send.Payload)
	default:
		t.Fatal("BTW was not delivered")
	}

	// A successful legacy answer proves only the ordinary text went out; a duplicate
	// proves nothing about which files the earlier stored copy carried.
	for _, row := range []struct {
		prefix    string
		duplicate bool
		omissions []model.AttachmentOmission
	}{
		{"Old listener:", false, []model.AttachmentOmission{{
			Name: "notes.txt", MediaType: textType, Size: int64(len(notes)), Reason: inlineAttachmentNotStored,
		}}},
		{"Duplicate:", true, nil},
	} {
		text := row.prefix + " " + first
		response := postAgentMessage(t, handler, session, map[string]any{"body": text, "delivery": "aside"}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("%s status=%d body=%s", row.prefix, response.Code, response.Body.String())
		}
		attempts := decodeBody[model.Message](t, response).Deliveries
		if len(attempts) != 1 || attempts[0].State != "sent" || attempts[0].Duplicate != row.duplicate ||
			!slices.Equal(attempts[0].AttachmentOmissions, row.omissions) {
			t.Fatalf("%s attempts = %+v, want sent with duplicate=%t and omissions=%+v", row.prefix, attempts, row.duplicate, row.omissions)
		}
		select {
		case send := <-sends:
			if send.DispatchAttachments == "" || send.Payload == nil || !strings.Contains(*send.Payload, first) {
				t.Fatalf("%s send lost the addressed attachments or base reference", row.prefix)
			}
			assertNoPrivatePayload(row.prefix+" base payload", *send.Payload)
		default:
			t.Fatalf("%s was not sent", row.prefix)
		}
		assertNoPrivatePayload(row.prefix+" HTTP response", response.Body.String())
	}
}

func TestInlineAttachmentMetadataOverflow(t *testing.T) {
	t.Parallel()
	const session = "s1"
	const mediaType = "application/octet-stream"
	const marker = "Keep my message even if the list of omitted files does not fit."
	listener, sends := inlineAttachmentListener(t)
	bucket := &recordingInlineFileStore{Memory: filestest.NewMemory()}
	handler, _, _ := newTestServer(t, testServerOptions{envoyURL: listener.URL, files: bucket})

	// The names are valid upload names, but angle brackets take seven bytes after
	// both JSON encodings. The short artifact slugs keep the message body small.
	contents := bytes.Repeat([]byte{'x'}, (192<<10)+1)
	lines := []string{marker}
	var want []model.AttachmentOmission
	for i := range 72 {
		name := fmt.Sprintf("diagram-%02d-%s.bin", i, strings.Repeat("<", 2400))
		lines = append(lines, uploadInlineAttachment(t, handler, "/api/v1/agents/"+session+"/artifacts", name, mediaType, contents))
		want = append(want, model.AttachmentOmission{
			Name: name, MediaType: mediaType, Size: int64(len(contents)), Reason: inlineAttachmentTooLarge,
		})
	}
	body := strings.Join(lines, "\n\n")
	created := postAgentMessage(t, handler, session, map[string]any{"body": body, "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("send with an oversized omission list: status %d", created.Code)
	}
	message := decodeBody[model.Message](t, created)
	if message.Body != body || len(message.Deliveries) != 1 || message.Deliveries[0].State != "sent" {
		t.Fatal("the overflow case did not send the original message")
	}
	if !slices.Equal(message.Deliveries[0].AttachmentOmissions, want) {
		t.Fatalf("send API reported %d omissions, want all %d with their original metadata",
			len(message.Deliveries[0].AttachmentOmissions), len(want))
	}

	var addressed listenerwire.SendRequest
	select {
	case addressed = <-sends:
	default:
		t.Fatal("the listener did not take the addressed message")
	}
	envelope := contracts.AgentSendEnvelope(session, addressed.IdempotencyKey, contracts.Message{
		Source: addressed.Source, Text: addressed.Message, Payload: addressed.Payload,
	})
	envelope.DispatchAttachments = addressed.DispatchAttachments
	encoded, err := json.Marshal(envelope)
	if err != nil || len(encoded) >= 1<<20 || addressed.Message != body || !strings.Contains(envelope.Payload, marker) {
		t.Fatalf("encoded delivery uses %d bytes, err=%v; want original text and less than 1 MiB", len(encoded), err)
	}
	var items []struct {
		inlineAttachment
		OmittedCount int `json:"omitted_count"`
	}
	if err := json.Unmarshal([]byte(envelope.DispatchAttachments), &items); err != nil {
		t.Fatalf("decode the attachment list: %v", err)
	}
	listed := len(items) - 1
	if listed <= 0 || listed >= len(want) || items[listed].OmittedCount != len(want)-listed ||
		items[listed].Name != "" || items[listed].Data != nil {
		t.Fatalf("got %d items for %d omitted files; want file entries and a trailing count of the rest", len(items), len(want))
	}
	for i, item := range items[:listed] {
		if item.AttachmentOmission != want[i] || item.Data != nil || item.OmittedCount != 0 {
			t.Fatalf("wire item %d did not describe the omitted file in message order", i)
		}
	}
	if len(bucket.reads) != 0 {
		t.Fatal("opened the content of files past the raw budget")
	}

	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+session+"/messages", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("reload live view data: status %d", read.Code)
	}
	rows := decodeBody[[]messageRead](t, read)
	if len(rows) != 1 || rows[0].Message.ID != message.ID || len(rows[0].Message.Deliveries) != 1 ||
		!slices.Equal(rows[0].Message.Deliveries[0].AttachmentOmissions, want) {
		t.Fatal("reloading the conversation lost omitted file details")
	}
}

func TestUnknownSessionQueueHasNoInlineAttachments(t *testing.T) {
	t.Parallel()
	live := false
	var sent []map[string]any
	listener := sessionListener(t, &live, &sent)
	t.Cleanup(listener.Close)
	bucket := &recordingInlineFileStore{Memory: filestest.NewMemory()}
	handler, _, deps, fake := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.URL, files: bucket})
	ref := uploadInlineAttachment(t, handler, "/api/v1/agents/s1/artifacts", "notes.txt", "text/plain", []byte("private"))
	created := answerAfterTakeoverWindow(t, fake, func() *httptest.ResponseRecorder {
		return postAgentMessage(t, handler, "s1", map[string]any{"body": ref, "delivery": "steer"}, "alice")
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("send to unknown session: status=%d body=%s", created.Code, created.Body.String())
	}
	message := decodeBody[model.Message](t, created)
	if len(message.Deliveries) != 1 || message.Deliveries[0].State != "queued" || len(message.Deliveries[0].AttachmentOmissions) != 0 {
		t.Fatalf("attempts = %+v, want one ordinary queued send", message.Deliveries)
	}
	queued := publishedBy(t, deps)
	if len(queued) != 1 || len(sent) != 0 || len(bucket.reads) != 0 {
		t.Fatalf("unknown session: %d queued, %d listener sends, %d file reads; want only the queue", len(queued), len(sent), len(bucket.reads))
	}
	assertQueuedEnvelope(t, queued[0], "s1", message, 1, "steer")
	if queued[0].DispatchAttachments != "" || strings.Contains(queued[0].Payload, `"attachments"`) {
		t.Fatal("unknown session's queue carried attachments")
	}
}

func TestInlineAttachmentEligibility(t *testing.T) {
	person := model.Actor{Kind: "user", ID: "alice"}
	message := model.Message{Author: person, Target: new("session:s1")}
	resolved := ResolvedMention{Target: "session:s1", Delivery: "steer", SessionID: new("s1"), attemptSessionID: "s1", inlineAttachments: true}
	if got := inlineAttachmentSession(message, resolved, person); got != "s1" {
		t.Fatalf("a person's direct Send resolved to %q, want s1", got)
	}
	for _, row := range []struct {
		name   string
		change func(*model.Message, *ResolvedMention, *model.Actor)
	}{
		{"another target", func(m *model.Message, _ *ResolvedMention, _ *model.Actor) { m.Target = new("session:s2") }},
		{"role target", func(m *model.Message, _ *ResolvedMention, _ *model.Actor) { m.Target = new("role:reviewer") }},
		{"issue message", func(m *model.Message, _ *ResolvedMention, _ *model.Actor) { m.IssueKey = new("FILES-1") }},
		{"broadcast copy", func(m *model.Message, _ *ResolvedMention, _ *model.Actor) { m.BroadcastID = new("broadcast-id") }},
		{"agent author", func(m *model.Message, _ *ResolvedMention, _ *model.Actor) { m.Author.Act = &model.ActorAct{} }},
		{"agent retry", func(_ *model.Message, _ *ResolvedMention, a *model.Actor) { a.Kind = "session" }},
		{"different pinned session", func(_ *model.Message, r *ResolvedMention, _ *model.Actor) { r.attemptSessionID = "s2" }},
		{"old recipient", func(_ *model.Message, r *ResolvedMention, _ *model.Actor) { r.inlineAttachments = false }},
	} {
		t.Run(row.name, func(t *testing.T) {
			m, r, actor := message, resolved, person
			row.change(&m, &r, &actor)
			if got := inlineAttachmentSession(m, r, actor); got != "" {
				t.Errorf("allowed attachments for %q, want no eligible recipient", got)
			}
		})
	}
}

func TestInlineAttachmentEscapedBudget(t *testing.T) {
	// The base's first encoding uses six bytes per '<', while the envelope uses
	// seven. Leave space for metadata only and make an actual file read impossible:
	// the omission should be for the wire budget, not for failing to read a file.
	padding := strings.Repeat("<", (inlineAttachmentEscapedLimit-1024)/7)
	base, err := json.Marshal(map[string]string{"body": padding})
	if err != nil {
		t.Fatal(err)
	}
	want := model.AttachmentOmission{Name: "fits-raw.bin", MediaType: "application/octet-stream", Size: 192 << 10, Reason: inlineAttachmentTooLarge}
	files := []inlineAttachmentFile{{
		inlineAttachment: inlineAttachment{AttachmentOmission: model.AttachmentOmission{
			Name: want.Name, MediaType: want.MediaType, Size: want.Size,
		}},
		versionID: "stored-version",
	}}
	prepared := (&server{}).packInlineAttachments(t.Context(), base, files)
	omitted := prepared.omissions(true)
	if !slices.Equal(omitted, []model.AttachmentOmission{want}) {
		t.Fatalf("omissions = %+v; want %+v", omitted, want)
	}
	var attachments []inlineAttachment
	if err := json.Unmarshal([]byte(prepared.wire), &attachments); err != nil {
		t.Fatal(err)
	}
	if len(attachments) != 1 || attachments[0].Data != nil || attachments[0].AttachmentOmission != want {
		t.Fatal("the addressed field should describe the omitted file without data")
	}
	wrapped, err := json.Marshal(contracts.Envelope{Payload: string(base), DispatchAttachments: prepared.wire})
	if err != nil || len(wrapped) >= 1<<20 {
		t.Fatalf("encoded envelope length = %d (err %v), want less than 1 MiB", len(wrapped), err)
	}
}

func TestInlineAttachmentFitsWhenDataReplacesOmissionReason(t *testing.T) {
	content := []byte{0xff}
	want := model.AttachmentOmission{Name: `"<tiny>.bin`, MediaType: inlineAttachmentDefaultType, Size: 1}
	bucket := filestest.NewMemory()
	sha := files.SHA256(content)
	if err := bucket.Put(t.Context(), sha, want.MediaType, content); err != nil {
		t.Fatal(err)
	}
	file := inlineAttachmentFile{
		inlineAttachment: inlineAttachment{AttachmentOmission: want},
		versionID:        "stored-version",
		sha:              sha,
	}

	envelope := contracts.AgentSendEnvelope("s1", "wire-bound", contracts.Message{Text: "One byte"})
	envelopeBytes := func(payload, attachments string) int {
		t.Helper()
		envelope.Payload, envelope.DispatchAttachments = payload, attachments
		wrapped, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		return len(wrapped)
	}
	omission := want
	omission.Reason = inlineAttachmentTooLarge
	metadata, err := json.Marshal(omission)
	if err != nil {
		t.Fatal(err)
	}
	// Leave exactly enough room for omission metadata, the reserved count of up to
	// 20 digits, and the comma the packer reserves for each entry (even the first).
	const prefix, suffix = `{"body":"`, `"}`
	reserved := "[" + string(metadata) + `,{"omitted_count":10000000000000000000}]`
	limit := envelopeBytes("", "") + inlineAttachmentEscapedLimit
	padding := limit - envelopeBytes(prefix+suffix, reserved) - len(",")
	base := prefix + strings.Repeat("x", padding) + suffix

	s := &server{deps: Deps{Files: bucket}}
	prepared := s.packInlineAttachments(t.Context(), []byte(base), []inlineAttachmentFile{file})
	var attachments []inlineAttachment
	if err := json.Unmarshal([]byte(prepared.wire), &attachments); err != nil {
		t.Fatal(err)
	}
	if len(attachments) != 1 || attachments[0].Data == nil || attachments[0].AttachmentOmission != want {
		t.Fatalf("wire items = %+v; want the file with data and no omission reason", attachments)
	}
	data, err := base64.StdEncoding.DecodeString(*attachments[0].Data)
	if err != nil || !bytes.Equal(data, content) {
		t.Fatalf("decoded file = %x (err %v), want %x", data, err, content)
	}
	if size := envelopeBytes(base, prepared.wire); size > limit || size >= 1<<20 {
		t.Fatalf("encoded envelope length = %d, want at most %d and below 1 MiB", size, limit)
	}
}
