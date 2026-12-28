package bus

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/streamfloor"
)

const belowFloorMetric = "envoy_session_consumer_messages_below_floor_total"

// TestAFreshSessionConsumerStartsAtTheReadFloor stores two messages for a session and asks for the
// session's first own message with a floor at the stream's end. None lies at or above the floor,
// so the start is the one past the stream's end, and the two messages below it are logged and
// counted. Its twin reads the stream's state for another session, stores that session's message
// at the floor the state gives, and asks again: the start is that message, and nothing is logged
// or counted.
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
	state, err := consumers.streamState(ctx)
	if err != nil || state.lastSeq != last {
		t.Fatalf("the stream's state ends at %d (%v), want %d", state.lastSeq, err, last)
	}
	start, err := consumers.firstOwnMessage(ctx, below, state)
	if err != nil || start != last+1 {
		t.Fatalf("the start of session %s, whose messages all lie below the floor at %d, is %d (%v), want %d, past the stream's end", below, last+1, start, err, last+1)
	}
	if got := lines(below); len(got) != 1 || got[0]["messages_below_floor"] != float64(2) {
		t.Fatalf("the start of session %s logged %v, want one line naming its 2 messages below the floor", below, got)
	}
	if got := counted(); got != 2 {
		t.Fatalf("%s counts %d, want the 2 messages below the floor", belowFloorMetric, got)
	}

	const above = "ses_floor_start_above"
	publishStored(t, owner, contracts.LegacyAgentSubject(above), "a message the floor passes")
	state, err = consumers.streamState(ctx)
	if err != nil {
		t.Fatalf("read the stream's state: %v", err)
	}
	kept := publishStored(t, owner, contracts.LegacyAgentSubject(above), "a message past the floor")
	consumers.floors.Clear()
	if start, err := consumers.firstOwnMessage(ctx, above, state); err != nil || start != kept {
		t.Fatalf("the start of session %s with a message at the floor %d is %d (%v), want that message", above, kept, start, err)
	}
	if got := lines(above); len(got) != 0 || counted() != 2 {
		t.Fatalf("the start of session %s logged %v and the counter reads %d, want no line and the counter still at 2: the message at the floor was found", above, got, counted())
	}
}

// TestAFreshSessionConsumerStartsAtItsFirstMessageOnAnyOwnSubject stores, for each session, a
// message on its agent subject and one on a per-session form, waits past the read floor's window,
// and stores one more on that form and a last message of another session's. The floor is the
// first message stored within the window of the newest, so each session's start is its message on
// the form at the floor. A start that reads the agent subject alone finds nothing at or above the
// floor and starts past the stream's end.
func TestAFreshSessionConsumerStartsAtItsFirstMessageOnAnyOwnSubject(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	const window = time.Second
	consumers.readFloorBounds = streamfloor.Bounds{Window: window, Bytes: math.MaxUint64}
	ctx := testwait.Context(t)
	forms := map[string]string{
		"ses_floor_start_dispatch_form":    native.DispatchAgentPrefix + "PRIV.ses_floor_start_dispatch_form",
		"ses_floor_start_merge_state_form": native.GithubMergeStatePrefix + "ses_floor_start_merge_state_form.acme.widgets.7",
	}
	for sessionID, form := range forms {
		publishStored(t, owner, contracts.LegacyAgentSubject(sessionID), "a message on the agent subject the floor passed")
		publishStored(t, owner, form, "a message on the form the floor passed")
	}
	time.Sleep(window + window/2)
	kept := map[string]uint64{}
	for sessionID, form := range forms {
		kept[sessionID] = publishStored(t, owner, form, "a message on the form past the floor")
	}
	last := publishStored(t, owner, contracts.LegacyAgentSubject("ses_floor_start_other"), "another session's newest message")
	state, err := consumers.streamState(ctx)
	if err != nil || state.lastSeq < last {
		t.Fatalf("the stream's state ends at %d (%v), want at least %d", state.lastSeq, err, last)
	}
	for sessionID, form := range forms {
		consumers.floors.Clear()
		if start, err := consumers.firstOwnMessage(ctx, sessionID, state); err != nil || start != kept[sessionID] {
			t.Errorf("the start of session %s is %d (%v), want %d, its message on %s at the floor: the start reads each of the session's own subjects, not the agent subject alone",
				sessionID, start, err, kept[sessionID], form)
		}
	}
}
