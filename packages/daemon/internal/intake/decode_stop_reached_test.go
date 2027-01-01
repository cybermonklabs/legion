package intake

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const (
	stopRecipient = "OTH-2"
	stopSource    = "BRK-1"
)

// stopEventJSON is one Dispatch event of the stop type, as the producer writes it: on the
// recipient's own issue, with the stopped issue and its own sequence in the payload.
func stopEventJSON(t *testing.T, payload map[string]any) []byte {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"id": 91, "issue_key": stopRecipient, "seq": 3, "type": StopReachedEventType, "notify": true,
		"created_at": "2026-12-27T12:00:00Z", "actor": map[string]any{"kind": "user", "id": "smoke"}, "payload": payload,
	})
	if err != nil {
		t.Fatalf("encode the stop event: %v", err)
	}
	return encoded
}

func wellFormedStop() map[string]any {
	return map[string]any{"by": stopSource, "by_seq": 14, "cause": "backlog"}
}

func decodeStopEvent(t *testing.T, payload map[string]any) (Fact, error) {
	t.Helper()
	fact, _, err := DecodeDispatchEvent("OTH", stopRecipient, stopEventJSON(t, payload))
	return fact, err
}

// TestAWellFormedStopDecodesIntoTheFactItsHandlerTakes is the acceptance every refusal below is
// paired against. Without it, a decoder and a rejector answer the same on every case.
func TestAWellFormedStopDecodesIntoTheFactItsHandlerTakes(t *testing.T) {
	t.Parallel()
	fact, err := decodeStopEvent(t, wellFormedStop())
	if err != nil {
		t.Fatalf("decode a well-formed stop: %v", err)
	}
	want := StopReached{Issue: stopRecipient, By: stopSource, Cause: record.StopBacklog, BySeq: 14, Seq: 3}
	if fact != Fact(want) {
		t.Fatalf("a well-formed stop decoded as %#v, want %#v", fact, want)
	}
}

// TestEveryCauseAProducerSendsDecodes pins the three causes against the one it must not take. A
// table of acceptances alone would not say that `ancestor` is refused, and a table of refusals
// alone would not say that the other three are not.
func TestEveryCauseAProducerSendsDecodes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		wire  string
		want  record.StopCause
		takes bool
	}{
		{wire: "backlog", want: record.StopBacklog, takes: true},
		{wire: "label_removed", want: record.StopLabelRemoved, takes: true},
		{wire: "cancelled", want: record.StopCancelled, takes: true},
		// `ancestor` has no producer by design: the originating cause goes on the wire, because
		// the handler picks the status it records from it.
		{wire: "ancestor"},
		{wire: ""},
		{wire: "Backlog"},
		{wire: "stopped"},
	} {
		t.Run("cause "+tc.wire, func(t *testing.T) {
			t.Parallel()
			payload := wellFormedStop()
			payload["cause"] = tc.wire
			fact, err := decodeStopEvent(t, payload)
			if !tc.takes {
				if err == nil {
					t.Fatalf("the cause %q decoded as %#v, want a refusal", tc.wire, fact)
				}
				if !strings.Contains(err.Error(), "which no producer sends") {
					t.Fatalf("the cause %q was refused with %q, want the refusal to name the cause", tc.wire, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the cause %q: %v", tc.wire, err)
			}
			if got := fact.(StopReached).Cause; got != tc.want {
				t.Fatalf("the cause %q decoded as %q, want %q", tc.wire, got, tc.want)
			}
		})
	}
}

// TestAStopNamingNoSourceIsRefused and the two cases after it are the three refusals, each beside
// the value that must still be taken. The zero and the empty string are the shapes that read as
// valid when a decoder forgets them: both arrive from a payload that simply omits the field.
func TestAStopNamingNoSourceIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		by    any
		takes bool
	}{
		{name: "the field omitted", by: nil},
		{name: "an empty string", by: ""},
		{name: "not an issue key", by: "not a key"},
		{name: "an issue key", by: stopSource, takes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := wellFormedStop()
			if tc.by == nil {
				delete(payload, "by")
			} else {
				payload["by"] = tc.by
			}
			fact, err := decodeStopEvent(t, payload)
			switch {
			case tc.takes && err != nil:
				t.Fatalf("by %v: %v", tc.by, err)
			case tc.takes:
				if got := fact.(StopReached).By; got != stopSource {
					t.Fatalf("by %v decoded as %q", tc.by, got)
				}
			case err == nil:
				t.Fatalf("by %v decoded as %#v, want a refusal", tc.by, fact)
			case !strings.Contains(err.Error(), "names no issue it is the stop of"):
				t.Fatalf("by %v was refused with %q, want the refusal to name what is missing", tc.by, err)
			}
		})
	}
}

func TestAStopCarryingNoSourceSequenceIsRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		seq   any
		takes bool
	}{
		// A missing number decodes as 0, and the fence takes a stop only when its sequence is
		// newer than the one it holds. A second zero would read as a stop already seen, so the
		// stop would be dropped rather than applied.
		{name: "the field omitted", seq: nil},
		{name: "zero", seq: 0},
		{name: "negative", seq: -1},
		{name: "one", seq: 1, takes: true},
		{name: "a sequence past the recipient's own", seq: 14, takes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := wellFormedStop()
			if tc.seq == nil {
				delete(payload, "by_seq")
			} else {
				payload["by_seq"] = tc.seq
			}
			fact, err := decodeStopEvent(t, payload)
			switch {
			case tc.takes && err != nil:
				t.Fatalf("by_seq %v: %v", tc.seq, err)
			case tc.takes:
				if got := fact.(StopReached).BySeq; got != int64(tc.seq.(int)) {
					t.Fatalf("by_seq %v decoded as %d", tc.seq, got)
				}
			case err == nil:
				t.Fatalf("by_seq %v decoded as %#v, want a refusal", tc.seq, fact)
			case !strings.Contains(err.Error(), "reads as a stop already seen"):
				t.Fatalf("by_seq %v was refused with %q, want the refusal to name why a zero is not a value", tc.seq, err)
			}
		})
	}
}

// TestAStopWithNoSourceNamesTheHiddenAncestorAtItsNoticesSequence: a notice has neither field where
// the daemon may not know the stopped issue. The cause is checked as before.
func TestAStopWithNoSourceNamesTheHiddenAncestorAtItsNoticesSequence(t *testing.T) {
	t.Parallel()
	fact, err := decodeStopEvent(t, map[string]any{"cause": "backlog"})
	if err != nil {
		t.Fatalf("decode a stop with no source: %v", err)
	}
	if want := (StopReached{Issue: stopRecipient, By: record.HiddenAncestor, Cause: record.StopBacklog, BySeq: 3, Seq: 3}); fact != Fact(want) {
		t.Fatalf("a stop with no source decoded as %#v, want %#v", fact, want)
	}
	if fact, err := decodeStopEvent(t, map[string]any{"cause": "ancestor"}); err == nil {
		t.Fatalf("a stop with no source and a cause no producer sends decoded as %#v, want a refusal", fact)
	}
}

// TestAStopWithAnEmptySourceIsRefused: a field that is there and empty is a fault of its producer,
// and no sign that the daemon may not know the stopped issue.
func TestAStopWithAnEmptySourceIsRefused(t *testing.T) {
	t.Parallel()
	for name, payload := range map[string]map[string]any{
		"a zero by_seq alone": {"by_seq": 0},
		"an empty by alone":   {"by": ""},
		"both empty":          {"by": "", "by_seq": 0},
		"both null":           {"by": nil, "by_seq": nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			payload["cause"] = "backlog"
			fact, err := decodeStopEvent(t, payload)
			if err == nil {
				t.Fatalf("%v decoded as %#v, want a refusal", payload, fact)
			}
			if !strings.Contains(err.Error(), "names no issue it is the stop of") {
				t.Fatalf("%v was refused with %q, want the refusal to name what is missing", payload, err)
			}
		})
	}
}

// TestTheStopFactIsRegisteredAsADispatchFact is the gate before any refusal above means anything
// in production: a decoder that is never reached refuses nothing. decodeDispatchEvent answers
// (nil, nil) for a type it does not list, which is indistinguishable from a decoder that ran and
// found nothing to say.
func TestTheStopFactIsRegisteredAsADispatchFact(t *testing.T) {
	t.Parallel()
	fact, _, err := DecodeDispatchEvent("OTH", stopRecipient, stopEventJSON(t, wellFormedStop()))
	if err != nil || fact == nil {
		t.Fatalf("the stop type is not registered: fact %#v, error %v", fact, err)
	}
	unregistered, err := json.Marshal(map[string]any{
		"id": 92, "issue_key": stopRecipient, "seq": 4, "type": "issue.unregistered", "notify": true,
		"created_at": "2026-12-27T12:00:00Z", "actor": map[string]any{"kind": "user", "id": "smoke"}, "payload": wellFormedStop(),
	})
	if err != nil {
		t.Fatalf("encode the control event: %v", err)
	}
	// The control: an unregistered type answers (nil, nil) through the same call, so the answer
	// above is registration and not the decoder being reached by some other route.
	if fact, _, err := DecodeDispatchEvent("OTH", stopRecipient, unregistered); fact != nil || err != nil {
		t.Fatalf("an unregistered type answered fact %#v, error %v; want nothing", fact, err)
	}
}

// TestALateStopNoticeIsLoggedAsTheStopItIs pairs the two lines a consumer logs for a fact that
// applied nothing: a stop notice older than its issue's readmission names the stop and the
// readmission, and an issue event keeps the line and fields it had.
func TestALateStopNoticeIsLoggedAsTheStopItIs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fact  Fact
		line  string
		attrs []any
	}{
		{
			name: "stop_notice",
			fact: StopReached{Issue: stopRecipient, By: stopSource, Cause: record.StopBacklog, BySeq: 14, Seq: 2},
			line: OutdatedStopNoticeLine,
			attrs: []any{"event_id", "dispatch:91", "issue", stopRecipient, "seq", int64(2),
				"by", stopSource, "by_seq", int64(14), "readmitted", int64(3)},
		},
		{
			name:  "issue_event",
			fact:  DispatchIssue{Key: stopRecipient, Seq: 2},
			line:  OutdatedIssueFactLine,
			attrs: []any{"event_id", "dispatch:91", "issue", stopRecipient, "seq", int64(2), "applied", int64(3)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line, attrs := outdatedFactLog("dispatch:91", tc.fact, 3)
			if line != tc.line || !slices.Equal(attrs, tc.attrs) {
				t.Fatalf("the outdated %T logs %q %v, want %q %v", tc.fact, line, attrs, tc.line, tc.attrs)
			}
		})
	}
}
