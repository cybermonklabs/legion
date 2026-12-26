package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// reportRunner is an outbox of project legion that hears the listener's role-lane exceptions,
// with the tree of LEGION-1 recorded and its architect live and ready on ses_live, its log JSON
// into logs.
func reportRunner(t *testing.T, logs *syncBuffer) *outbox {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	return &outbox{log: slog.New(slog.NewJSONHandler(logs, nil)), pool: pool, dispatchProject: "LEGION", records: records,
		supervisor: sup, project: "legion", now: time.Now}
}

// withReadState is envelope, a role-lane exception as the listener publishes it, with readState
// beside the reason in its body: none where readState is nil, and its value whole otherwise.
func withReadState(t *testing.T, envelope []byte, readState *string) []byte {
	t.Helper()
	if readState == nil {
		return envelope
	}
	var outer map[string]any
	if err := json.Unmarshal(envelope, &outer); err != nil {
		t.Fatalf("read the exception envelope: %v", err)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(outer["payload"].(string)), &body); err != nil {
		t.Fatalf("read the exception body: %v", err)
	}
	body["read_state"] = *readState
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the exception body: %v", err)
	}
	outer["payload"] = string(encoded)
	data, err := json.Marshal(outer)
	if err != nil {
		t.Fatalf("encode the exception envelope: %v", err)
	}
	return data
}

// A report on the role-lane exception subject of a reason this daemon does not know, a later
// listener's, is logged once with its reason, its original message's dedupe key and its event,
// queues nothing, ends nothing and is no error: the core subject redelivers nothing, so nothing
// waits for an acknowledgement either. A second report of that reason, under another event id, is
// logged once more.
func TestTheDaemonTakesAnUnknownReasonOnTheExceptionSubject(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	runner := reportRunner(t, logs)
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	for i, event := range []string{"evt-later", "evt-later-again"} {
		report := laneReport{event, "a_later_reason", architectTopic(t, "LEGION-1"), "pull-request-missing on LEGION-2", notice, "legion-outbox:7", "ses_live"}
		if err := runner.rehold(context.Background(), report.envelope(t)); err != nil {
			t.Fatalf("rehold a report of a later reason = %v, want no error", err)
		}
		logged := slices.DeleteFunc(jsonLogLines(t, logs.String()), func(line map[string]any) bool { return line["reason"] != "a_later_reason" })
		if len(logged) != i+1 || logged[i]["key"] != "legion-outbox:7" || logged[i]["event_id"] != event {
			t.Fatalf("after the report %s the lines naming its reason are %v, want one more, naming the dedupe key legion-outbox:7 and the event", event, logged)
		}
	}
	if got := queuedNotices(t, runner.pool); len(got) != 0 {
		t.Fatalf("queued %v, want nothing", got)
	}
	if rows := outboxRows(t, runner.pool); rows != 0 {
		t.Fatalf("the outbox holds %d rows, want none", rows)
	}
}

// A read state in the listener's exception body changes no outcome of a reason the listener
// reports for traffic no lease holds, nor of a reason this daemon does not know. For each, a report
// whose body carries the read state unknown, a value this daemon does not know, or the empty
// string, is answered as the report without it: the same error or none, the same notices queued,
// each the original strict notice with no read state inside it, and the same lines at info and
// above but for the read state, which each line of such a report names verbatim beside the reason.
// A report whose original notice carries the read state inside it is no notice of this daemon's
// strict shape: it is no error, queues nothing and writes no line at info or above.
//
// It fails if the strict notice takes a read state inside it: the strict-payload row then queues
// the copy a re-held reason queues, or logs the line an unfamiliar reason logs.
func TestALegacyExceptionsReadStateChangesNoOutcome(t *testing.T) {
	t.Parallel()
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	unknown, unfamiliar, empty := "unknown", "some-future-state", ""
	for _, tc := range []struct {
		reason string
		queued int
	}{
		{"delivery_failed", 1},
		{"no_holder", 1},
		{"receipt_timeout", 1},
		{"unclaimed", 0},
		{"holder_lapsed", 0},
		{"a_later_reason", 0},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			t.Parallel()
			type outcome struct {
				refusal string
				queued  []string
				lines   []string
			}
			answer := func(payload any, readState *string) outcome {
				t.Helper()
				logs := &syncBuffer{}
				runner := reportRunner(t, logs)
				report := laneReport{"evt-read-state", tc.reason, architectTopic(t, "LEGION-1"), "pull-request-missing on LEGION-2", payload, "legion-outbox:7", "ses_live"}
				var got outcome
				if err := runner.rehold(context.Background(), withReadState(t, report.envelope(t), readState)); err != nil {
					got.refusal = err.Error()
				}
				got.queued = queuedNotices(t, runner.pool)
				for _, line := range jsonLogLines(t, logs.String()) {
					state, named := readStateOf(line)
					if named != (readState != nil) || named && state != *readState {
						t.Errorf("a report of the read state %v logged %v, naming the read state %q (%t), want it named verbatim when the report carries one", readState, line, state, named)
					}
					delete(line, "time")
					delete(line, "read_state")
					encoded, err := json.Marshal(line)
					if err != nil {
						t.Fatalf("encode the line %v: %v", line, err)
					}
					got.lines = append(got.lines, string(encoded))
				}
				return got
			}
			without := answer(notice, nil)
			if without.refusal != "" || len(without.queued) != tc.queued {
				t.Fatalf("the report with no read state = %+v, want no error and %d notices queued", without, tc.queued)
			}
			for _, readState := range []*string{&unknown, &unfamiliar, &empty} {
				if got := answer(notice, readState); !reflect.DeepEqual(got, without) {
					t.Errorf("the report with the read state %q = %+v, want %+v, as without it", *readState, got, without)
				}
			}
			encoded, err := json.Marshal(notice)
			if err != nil {
				t.Fatalf("encode the notice: %v", err)
			}
			var inside map[string]any
			if err := json.Unmarshal(encoded, &inside); err != nil {
				t.Fatalf("decode the notice: %v", err)
			}
			inside["read_state"] = unknown
			if got := answer(inside, nil); got.refusal != "" || len(got.queued) != 0 || len(got.lines) != 0 {
				t.Errorf("the report whose original notice carries read_state inside it = %+v, want no error, nothing queued and no line: the strict notice refuses the field", got)
			}
		})
	}
}
