package cistore_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
)

// retainedStatusRecord is the record Dispatch's CI read wrote through cistore.Writer.RecordStatus
// for one commit status of acme/widgets#72, keyed by the lower-cased spelling Dispatch stores, on a
// clock fixed at retainedStatusWrittenAt: a record of the status alone, with no run. The listener
// writes no such record itself (Store.RecordStatusHeld writes only into a record it holds), so
// once the writer is gone a record like it is one the bucket kept from before, at most its
// MaxAge. TestTheRetainedStatusRecordIsWhatTheWriterWrote holds it to the writer's own bytes.
const retainedStatusRecord = `{"owner":"acme","repo":"widgets","number":"72","sha":"0000000000000000000000000000000000000072","checks":null,"suites":null,"statuses":{"ci/preview":{"context":"ci/preview","state":"success","created_at":"2026-12-01T09:00:00Z","url":"","description":"","observed_at":1796115900000}},"last_event_at":1796115900000,"generation":0,"emitted_count":0,"settled_emitted":false,"runs_whole":true,"schema":1}`

// retainedStatusWrittenAt is the writer's clock when it wrote retainedStatusRecord.
var retainedStatusWrittenAt = time.Date(2026, time.December, 1, 9, 5, 0, 0, time.UTC)

// retainedStatusHead is the head of retainedStatusRecord, under the spelling it is keyed by.
var retainedStatusHead = readerHead{"acme", "widgets", "72"}

// The record retainedStatusRecord holds is, byte for byte, the record cistore.Writer.RecordStatus
// writes for a success of ci/preview at acme/widgets#72 on a clock fixed at
// retainedStatusWrittenAt, so a test that seeds it reads a record the writer really wrote.
func TestTheRetainedStatusRecordIsWhatTheWriterWrote(t *testing.T) {
	_, uri := testnats.Start(t)
	conn := testnats.Connect(t, uri)
	store := openListener(t, conn)
	t.Cleanup(store.StopWatch)
	writer, err := cistore.OpenWriter(conn, writerJS(t, conn), logging.New("writer"), cistore.NewVerifyWatch(logging.New("writer")),
		cistore.WithWriterClock(clocktest.New(retainedStatusWrittenAt)))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}
	h := retainedStatusHead
	if changed, err := writer.RecordStatus(testnats.Context(t), contracts.StatusObservation{Owner: h.owner, Repo: h.repo, Number: h.number,
		SHA: h.sha(), Context: "ci/preview", State: "success", CreatedAt: "2026-12-01T09:00:00Z"}); err != nil || !changed {
		t.Fatalf("record the status: changed %t (%v)", changed, err)
	}
	entry, err := ciBucket(t, conn).Get(testnats.Context(t), h.key())
	if err != nil {
		t.Fatalf("read %s: %v", h.key(), err)
	}
	if got := string(entry.Value()); got != retainedStatusRecord {
		t.Fatalf("the writer wrote under %s:\n%s\nwant retainedStatusRecord:\n%s", h.key(), got, retainedStatusRecord)
	}
}
