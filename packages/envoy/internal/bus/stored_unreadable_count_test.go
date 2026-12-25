package bus_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const unreadableReadsWriter = "stored_unreadable_test"

func unreadableReadsCounted(t *testing.T, registry *metrics.Registry) (int64, bool) {
	t.Helper()
	const name = "envoy_unreadable_subject_total"
	series := fmt.Sprintf("%s{stream=%q,writer=%q} ", name, bus.Stream, unreadableReadsWriter)
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return count, true
		}
	}
	return 0, false
}

// Each stored-message read that ends at a subject its leader lists and cannot read counts once on
// envoy_unreadable_subject_total under the stream and the writer the client was given, which the
// client exports at 0 from its start; a miss a second read clears, a real end, and a read whose end
// read already counted the miss add nothing more.
func TestEachStoredReadTheLeaderCannotServeCountsOnceOnItsWritersSeries(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	s := newUnreadableStream(t, bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), unreadableReadsWriter))
	if count, declared := unreadableReadsCounted(t, registry); !declared || count != 0 {
		t.Fatalf("at the client's start the series of writer %s is %d (declared %t); want it exported at 0", unreadableReadsWriter, count, declared)
	}
	requireCounted := func(what string, want int64) {
		t.Helper()
		if count, _ := unreadableReadsCounted(t, registry); count != want {
			t.Fatalf("after %s envoy_unreadable_subject_total{stream=%q,writer=%q} is %d, want %d", what, bus.Stream, unreadableReadsWriter, count, want)
		}
	}
	since := time.Now().Add(-time.Minute)
	var counted int64
	for _, row := range storedReads {
		subject := unreadableSubject()
		stored := s.store(t, subject, 1)
		s.reads.Fail(row.kind, subject, -1)
		_, err := row.read(testwait.Context(t), s.client, subject, stored[0], since)
		requireUnreadable(t, row.name, 0, err, subject)
		counted++
		requireCounted(row.name+" of a subject it cannot read", counted)

		once := unreadableSubject()
		stored = s.store(t, once, 1)
		s.reads.Fail(row.kind, once, 1)
		if _, err := row.read(testwait.Context(t), s.client, once, stored[0], since); err != nil {
			t.Fatalf("%s of a subject whose first read misses: %v", row.name, err)
		}
		requireCounted(row.name+" past a miss its second read cleared", counted)
	}

	subject := unreadableSubject()
	stored := s.store(t, subject, 1)
	s.reads.Fail(bustest.NextRead, subject, -1)
	s.reads.Fail(bustest.LastRead, subject, -1)
	_, err := s.client.NextStoredMessage(testwait.Context(t), subject, stored[0])
	requireUnreadable(t, "NextStoredMessage of a subject whose end cannot be read", 0, err, subject)
	requireCounted("NextStoredMessage of a subject whose end cannot be read", counted+1)

	if _, err := s.client.NextStoredMessage(testwait.Context(t), unreadableSubject(), 1); err == nil {
		t.Fatal("NextStoredMessage of a subject that holds nothing found a message")
	}
	requireCounted("NextStoredMessage at a subject's real end", counted+1)
}
