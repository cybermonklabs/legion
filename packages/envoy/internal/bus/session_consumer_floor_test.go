package bus

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/streamfloor"
)

const belowFloorMetric = "envoy_session_consumer_messages_below_floor_total"

// TestAFreshSessionConsumerStartsAtTheReadFloor stores two messages for a session, reads the floor
// at the stream's end, and asks for the session's first own message. None lies at or above the
// floor, so the start is the one past the stream's end, and the two messages below it are logged
// and counted. Its twin stores one more message for another session past the floor, so the start
// is that message, and nothing is logged or counted.
func TestAFreshSessionConsumerStartsAtTheReadFloor(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	var logs bytes.Buffer
	consumers.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	registry := metrics.New()
	consumers.SetBelowFloorCounter(registry.NewCounter(belowFloorMetric, "test"))
	consumers.readFloorBounds = streamfloor.Bounds{Window: time.Hour, Bytes: 1}
	ctx := testwait.Context(t)
	counted := func() int64 {
		t.Helper()
		for line := range strings.SplitSeq(string(registry.Text(belowFloorMetric)), "\n") {
			if value, ok := strings.CutPrefix(line, belowFloorMetric+" "); ok {
				count, err := strconv.ParseInt(value, 10, 64)
				if err != nil {
					t.Fatalf("read %q: %v", line, err)
				}
				return count
			}
		}
		return 0
	}
	lines := func(sessionID string) []map[string]any {
		t.Helper()
		var found []map[string]any
		for line := range strings.SplitSeq(logs.String(), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["session_id"] == sessionID && record["msg"] == sessionStartBelowFloorLine {
				found = append(found, record)
			}
		}
		return found
	}

	const below = "ses_floor_start_below"
	publishStored(t, owner, contracts.LegacyAgentSubject(below), "a message the floor passed")
	last := publishStored(t, owner, contracts.LegacyAgentSubject(below), "another message the floor passed")
	floor, err := consumers.client.ReadFloorNow(ctx, consumers.readFloorBounds)
	if err != nil || floor.Seq != last+1 {
		t.Fatalf("the floor is %+v (%v), want %d, past the stream's end", floor, err, last+1)
	}
	start, err := consumers.firstOwnMessage(ctx, below, last+1)
	if err != nil || start != last+1 {
		t.Fatalf("the start of session %s, whose messages all lie below the floor %d, is %d (%v), want %d, past the stream's end", below, floor.Seq, start, err, last+1)
	}
	if got := lines(below); len(got) != 1 || got[0]["messages_below_floor"] != float64(2) {
		t.Fatalf("the start of session %s logged %v, want one line naming its 2 messages below the floor", below, got)
	}
	if got := counted(); got != 2 {
		t.Fatalf("%s counts %d, want the 2 messages below the floor", belowFloorMetric, got)
	}

	const above = "ses_floor_start_above"
	publishStored(t, owner, contracts.LegacyAgentSubject(above), "a message the floor passes")
	if _, err := consumers.client.ReadFloorNow(ctx, consumers.readFloorBounds); err != nil {
		t.Fatalf("read the floor: %v", err)
	}
	kept := publishStored(t, owner, contracts.LegacyAgentSubject(above), "a message past the floor")
	if start, err := consumers.firstOwnMessage(ctx, above, kept+1); err != nil || start != kept {
		t.Fatalf("the start of session %s with a message past the floor is %d (%v), want that message at %d", above, start, err, kept)
	}
	if got := lines(above); len(got) != 0 || counted() != 2 {
		t.Fatalf("the start of session %s logged %v and the counter reads %d, want no line and the counter still at 2", above, got, counted())
	}
}
