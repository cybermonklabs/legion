//go:build e2e

package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const readbackCloseEventAPIVersion = "v2"

type readbackCloseRequest struct {
	At     time.Time `json:"at"`
	Method string    `json:"method"`
	Route  string    `json:"route"`
	Status int       `json:"status"`
	Scheme string    `json:"scheme"`
}

func readbackCloseRequestOf(record proxyRecord) readbackCloseRequest {
	return readbackCloseRequest{At: record.At, Method: record.Method, Route: record.Route, Status: record.Status, Scheme: record.Scheme}
}

func readbackCloseEventReads(t *testing.T, requests []proxyRecord, version, issue, eventID string) []readbackCloseRequest {
	t.Helper()
	path := "/api/" + version + "/issues/" + url.PathEscape(issue) + "/events"
	reads := []readbackCloseRequest{}
	for _, request := range requests {
		if request.Method != http.MethodGet {
			continue
		}
		route, err := url.ParseRequestURI(request.Route)
		if err != nil {
			t.Fatalf("parse recorded Dispatch route %q: %v", request.Route, err)
		}
		if route.EscapedPath() == path && slices.ContainsFunc(route.Query()["ids"], func(ids string) bool {
			return slices.Contains(strings.Split(ids, ","), eventID)
		}) {
			reads = append(reads, readbackCloseRequestOf(request))
		}
	}
	return reads
}

func (f *composedOutside) observeReadbackClose(eventID string, afterCheck int, request composedCloseRecord) {
	t := f.t
	t.Helper()
	ctx := t.Context()
	issue, revision := request.Issue, *request.Revision
	js, err := jetstream.New(testnats.Connect(t, f.home.cfg.NatsURLs[0]))
	if err != nil {
		t.Fatalf("open JetStream for the verified Close: %v", err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the verified Close notification stream: %v", err)
	}
	forms := []string{
		"notifications.dispatch.issue." + claim.ProjectOfKey(issue) + "." + issue + ".issue.closed",
		dispatchSubject(issue, "issue.closed"),
	}
	factID := "dispatch-" + eventID
	var subject string
	var raw *jetstream.RawStreamMsg
	var envelope struct {
		EventID       string `json:"event_id"`
		Source        string `json:"source"`
		SourceEventID string `json:"source_event_id"`
		Topic         string `json:"topic"`
		Payload       string `json:"payload"`
	}
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, fmt.Sprintf("the verified Close's original notification in JetStream on %v", forms), func() bool {
		for _, form := range forms {
			message, err := stream.GetLastMsgForSubject(ctx, form)
			if err != nil || json.Unmarshal(message.Data, &envelope) != nil || envelope.EventID != factID {
				continue
			}
			subject, raw = form, message
			return true
		}
		return false
	})
	var stored scratchEvent
	for _, event := range scratchEventsOf(t, f.board.base, issue) {
		if event.factID() == factID {
			stored = event
			break
		}
	}
	var delivered struct {
		scratchEvent
		Issue string `json:"issue_key"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &delivered); err != nil {
		t.Fatalf("decode verified Close notification payload: %v", err)
	}
	var content struct {
		Status string `json:"status"`
		Close  struct {
			RequestID   string       `json:"request_id"`
			Disposition string       `json:"disposition"`
			Actor       scratchActor `json:"actor"`
		} `json:"close"`
	}
	if err := json.Unmarshal(delivered.Payload, &content); err != nil {
		t.Fatalf("decode verified Close event body: %v", err)
	}
	if stored.ID <= 0 || stored.Type != "issue.closed" || stored.Seq != revision || stored.Actor != request.Actor ||
		raw.Subject != subject || envelope.Source != "dispatch" || envelope.Topic != subject || envelope.SourceEventID != eventID ||
		delivered.Issue != issue || delivered.ID != stored.ID || delivered.Seq != stored.Seq || delivered.Type != stored.Type || delivered.Actor != stored.Actor ||
		content.Status != "done" || content.Close.Disposition != "verified" || content.Close.RequestID != request.RequestID || content.Close.Actor != request.Actor {
		t.Fatalf("verified Close notification disagrees with the stored event or Close receipt: event=%s delivered=%+v stored=%+v receipt=%+v", eventID, delivered, stored, request)
	}

	consumerName := "legion-go-" + f.home.cfg.Project + "-dispatch"
	acknowledged := func(label string, sequence uint64) jetstream.SequenceInfo {
		t.Helper()
		var floor jetstream.SequenceInfo
		testwait.WithinPolling(t, 20*time.Second, testwait.Poll, fmt.Sprintf("the owner durable to acknowledge %s at stream sequence %d", label, sequence), func() bool {
			consumer, err := stream.Consumer(ctx, consumerName)
			if err != nil {
				return false
			}
			floor = consumer.CachedInfo().AckFloor
			return floor.Stream >= sequence
		})
		return floor
	}
	originalAck := acknowledged("the original verified Close", raw.Sequence)
	original := f.proxy.since(t, afterCheck)
	originalReads := readbackCloseEventReads(t, original, readbackCloseEventAPIVersion, issue, eventID)
	originalLegacyReads := readbackCloseEventReads(t, original, "v1", issue, eventID)
	exactRoute := "/api/v2/issues/" + url.PathEscape(issue) + "/events?" + url.Values{"ids": {eventID}}.Encode()
	originalExactRead := slices.ContainsFunc(originalReads, func(read readbackCloseRequest) bool {
		return read.Route == exactRoute && read.Status == http.StatusOK
	})
	sha := sha256.Sum256(raw.Data)
	composedCapture(t, f.name+"-close-original-intake.json", map[string]any{
		"issue": issue, "stored_event_id": eventID, "stored_event": stored, "stored_revision": revision, "close_receipt": request,
		"subject": subject, "owner_durable": consumerName, "original_stream_sequence": raw.Sequence, "original_ack_floor": originalAck,
		"original_envelope": json.RawMessage(raw.Data), "original_envelope_base64": raw.Data, "original_envelope_sha256": hex.EncodeToString(sha[:]),
		"expected_event_read_route": exactRoute, "original_exact_read_succeeded": originalExactRead,
		"original_event_id_requests": originalReads, "legacy_v1_original_event_id_requests": originalLegacyReads,
	})
	before := f.readClose("before-close-notice-duplicate", issue)
	receipts := func() map[string]bool {
		return map[string]bool{"dispatch": f.home.processed("dispatch", factID), "dispatch-notice": f.home.processed(dispatchNoticeSource, issue+"/"+factID)}
	}
	processedBefore := receipts()
	mark := f.proxy.count()
	duplicate, err := js.Publish(ctx, subject, raw.Data, jetstream.WithMsgID("test-duplicate-close-"+factID))
	if err != nil || duplicate.Duplicate || duplicate.Sequence <= raw.Sequence {
		t.Fatalf("publish a second delivery of verified Close %s: receipt=%+v error=%v", factID, duplicate, err)
	}
	storedDuplicate, err := stream.GetMsg(ctx, duplicate.Sequence)
	if err != nil {
		t.Fatalf("read back duplicate verified Close %s at stream sequence %d: %v", factID, duplicate.Sequence, err)
	}
	duplicateSHA := sha256.Sum256(storedDuplicate.Data)
	if storedDuplicate.Subject != subject || duplicateSHA != sha {
		t.Fatalf("duplicate verified Close %s at stream sequence %d has subject %q and payload digest %x, want %q and %x",
			factID, duplicate.Sequence, storedDuplicate.Subject, duplicateSHA, subject, sha)
	}
	duplicateAck := acknowledged("the separate duplicate verified Close delivery", duplicate.Sequence)
	duplicateRequests := f.proxy.since(t, mark)
	duplicateReads := readbackCloseEventReads(t, duplicateRequests, readbackCloseEventAPIVersion, issue, eventID)
	duplicateLegacyReads := readbackCloseEventReads(t, duplicateRequests, "v1", issue, eventID)
	duplicateCloses := []readbackCloseRequest{}
	for _, request := range duplicateRequests {
		if route, err := url.ParseRequestURI(request.Route); err == nil && request.Method == http.MethodPost && route.Path == "/api/v2/issues/"+issue+"/close" {
			duplicateCloses = append(duplicateCloses, readbackCloseRequestOf(request))
		}
	}
	after := f.readClose("after-close-notice-duplicate", issue)
	processedAfter := receipts()
	unchanged := reflect.DeepEqual(before, after)
	composedCapture(t, f.name+"-close-intake.json", map[string]any{
		"issue": issue, "stored_event_id": eventID, "stored_revision": revision, "subject": subject, "owner_durable": consumerName,
		"original_stream_sequence": raw.Sequence, "original_ack_floor": originalAck.Stream,
		"duplicate_stream_sequence": duplicate.Sequence, "duplicate_ack_floor": duplicateAck.Stream, "duplicate_ack": duplicateAck,
		"original_event_id_reads": len(originalReads), "original_exact_read_succeeded": originalExactRead,
		"legacy_v1_original_event_id_reads": len(originalLegacyReads), "legacy_v1_duplicate_event_id_requests": duplicateLegacyReads,
		"duplicate_event_id_reads": len(duplicateReads), "duplicate_event_id_requests": duplicateReads,
		"duplicate_close_posts": len(duplicateCloses), "duplicate_close_requests": duplicateCloses,
		"processed_before": processedBefore, "processed_after": processedAfter, "close_state_unchanged": unchanged,
		"original_envelope": json.RawMessage(raw.Data), "duplicate_envelope_sha256": hex.EncodeToString(duplicateSHA[:]),
	})
	if !originalExactRead {
		t.Errorf("verified Close %s was acknowledged without a successful GET %s", factID, exactRoute)
	}
	if !processedBefore["dispatch"] && !processedBefore["dispatch-notice"] {
		t.Errorf("verified Close %s was acknowledged with no processed_events receipt (source dispatch or dispatch-notice), want the notice settled once and recorded", factID)
	}
	if len(duplicateReads) != 0 || len(duplicateLegacyReads) != 0 || len(duplicateCloses) != 0 || !reflect.DeepEqual(processedBefore, processedAfter) || !unchanged {
		t.Errorf("duplicate verified Close %s caused %d current and %d v1 event-ID reads, %d Close requests, processed receipts %v to %v, close state unchanged=%t",
			factID, len(duplicateReads), len(duplicateLegacyReads), len(duplicateCloses), processedBefore, processedAfter, unchanged)
	}
}
