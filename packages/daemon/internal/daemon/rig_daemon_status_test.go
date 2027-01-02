package daemon

import (
	"bytes"
	"cmp"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type rigStatusReads struct {
	calls      func() []rigDaemonCall
	claim      func() api.OperatorClaim
	transcript func() []byte
}

func rigTurn(session string, read rigStatusReads) (string, json.RawMessage) {
	calls := read.calls()
	if claimHeldIn(read.claim(), supervise.StateWorking, nil) {
		return "running", json.RawMessage("null")
	}
	return "idle", rigActivitySince(calls, session, rigLastMessage(read.transcript()))
}

func rigLastMessage(transcript []byte) time.Time {
	var last int64
	for line := range bytes.Lines(transcript) {
		var entry struct {
			Type    string `json:"type"`
			Message struct {
				Timestamp   int64 `json:"timestamp"`
				CompletedAt int64 `json:"completedAt"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &entry) == nil && entry.Type == "message" {
			last = max(last, cmp.Or(entry.Message.CompletedAt, entry.Message.Timestamp))
		}
	}
	if last == 0 {
		return time.Time{}
	}
	return time.UnixMilli(last)
}

func rigActivitySince(calls []rigDaemonCall, session string, since time.Time) json.RawMessage {
	newest := json.RawMessage("null")
	for _, call := range calls {
		var body struct {
			SessionID string          `json:"sessionId"`
			Activity  json.RawMessage `json:"activity"`
		}
		var made struct {
			At time.Time `json:"at"`
		}
		if call.Method != http.MethodPost || call.Path != "/legion/v1/claims/activity" || call.Status/100 != 2 ||
			json.Unmarshal(call.Body, &body) != nil || body.SessionID != session ||
			json.Unmarshal(body.Activity, &made) != nil || made.At.Before(since) {
			continue
		}
		newest, since = body.Activity, made.At
	}
	return newest
}

func TestTheRigReadsTheActivityReportThatTheFinishedTurnLeft(t *testing.T) {
	t.Parallel()
	const session = "ses_pane"
	at := func(clock string) time.Time {
		read, err := time.Parse(time.RFC3339Nano, "2026-12-28T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return read
	}
	reportOf := func(session, clock string, kinds ...string) rigDaemonCall {
		body, err := json.Marshal(claim.ActivityRequest{SessionID: session, Activity: claim.SessionActivity{
			At: at(clock), BackgroundWork: claim.BackgroundWork{Running: len(kinds) > 0, Kinds: kinds},
		}})
		if err != nil {
			t.Fatal(err)
		}
		return rigDaemonCall{At: at(clock).Add(time.Millisecond).Format(time.RFC3339Nano), Method: http.MethodPost,
			Path: "/legion/v1/claims/activity", Status: http.StatusNoContent, Body: body}
	}
	report := func(clock string, kinds ...string) rigDaemonCall { return reportOf(session, clock, kinds...) }

	type message struct {
		role       string
		start, end string
	}
	type transcriptOf struct {
		messages     []message
		writtenAfter time.Duration
		tail         []string
	}
	write := func(of transcriptOf) []byte {
		var lines bytes.Buffer
		for _, m := range of.messages {
			var line struct {
				Type      string `json:"type"`
				Timestamp string `json:"timestamp"`
				Message   struct {
					Role        string `json:"role"`
					Timestamp   int64  `json:"timestamp"`
					CompletedAt int64  `json:"completedAt,omitempty"`
				} `json:"message"`
			}
			ended := at(cmp.Or(m.end, m.start))
			line.Type, line.Timestamp = "message", ended.Add(of.writtenAfter).Format(time.RFC3339Nano)
			line.Message.Role, line.Message.Timestamp = m.role, at(m.start).UnixMilli()
			if m.end != "" {
				line.Message.CompletedAt = ended.UnixMilli()
			}
			encoded, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			lines.Write(append(encoded, '\n'))
		}
		for i, tail := range of.tail {
			if i > 0 {
				lines.WriteByte('\n')
			}
			lines.WriteString(tail)
		}
		return lines.Bytes()
	}
	stall := `{"type":"custom","customType":"legion-phase-stall","timestamp":"2026-12-28T04:41:45.100Z"}`
	cutOff := `{"type":"mess`
	afterTheTurn := []string{stall, cutOff}
	turn := []message{
		{role: "user", start: "04:41:42.911"},
		{role: "assistant", start: "04:41:43.090", end: "04:41:43.590"},
		{role: "toolResult", start: "04:41:43.714"},
		{role: "assistant", start: "04:41:43.759", end: "04:41:44.259"},
	}
	in := func(state supervise.ClaimState) api.OperatorClaim {
		return api.OperatorClaim{State: string(api.ClaimWordOf(state)), InTurn: api.InTurn(state)}
	}
	reads := func(state supervise.ClaimState, calls []rigDaemonCall, transcript []byte) rigStatusReads {
		return rigStatusReads{
			calls:      func() []rigDaemonCall { return calls },
			claim:      func() api.OperatorClaim { return in(state) },
			transcript: func() []byte { return transcript },
		}
	}
	activityAt := func(t *testing.T, activity json.RawMessage) string {
		t.Helper()
		var made *claim.SessionActivity
		if err := json.Unmarshal(activity, &made); err != nil {
			t.Fatal(err)
		}
		if made == nil {
			return ""
		}
		return made.At.Format("15:04:05.000")
	}

	t.Run("a working claim is a running turn with no activity", func(t *testing.T) {
		t.Parallel()
		lines := write(transcriptOf{messages: turn, writtenAfter: 2 * time.Millisecond, tail: afterTheTurn})
		state, activity := rigTurn(session, reads(supervise.StateWorking, []rigDaemonCall{report("04:41:44.934")}, lines))
		if state != "running" || string(activity) != "null" {
			t.Fatalf("turn %q, activity %s; want running and null", state, activity)
		}
	})

	t.Run("a turn that begins while the claim is read does not lend its report to the idle claim", func(t *testing.T) {
		t.Parallel()
		calls := []rigDaemonCall{report("04:41:44.934")}
		lines := write(transcriptOf{messages: turn, writtenAfter: 2 * time.Millisecond})
		state, activity := rigTurn(session, rigStatusReads{
			calls: func() []rigDaemonCall { return slices.Clone(calls) },
			claim: func() api.OperatorClaim {
				calls = append(calls, report("04:41:45.800"))
				lines = append(lines, write(transcriptOf{messages: []message{{role: "user", start: "04:41:45.500"}}})...)
				return in(supervise.StateIdle)
			},
			transcript: func() []byte { return lines },
		})
		if got := activityAt(t, activity); state != "idle" || got != "" {
			t.Fatalf("turn %q, the activity report made at %q; want idle and none", state, got)
		}
	})

	for _, tc := range []struct {
		name       string
		transcript transcriptOf
		calls      []rigDaemonCall
		want       string
	}{
		{
			name:       "its report came after the transcript's write of its last message",
			transcript: transcriptOf{messages: turn, writtenAfter: 2 * time.Millisecond, tail: afterTheTurn},
			calls:      []rigDaemonCall{report("04:41:44.934")},
			want:       "04:41:44.934",
		},
		{
			name:       "its report came before the transcript's write of its last message",
			transcript: transcriptOf{messages: turn, writtenAfter: time.Second, tail: afterTheTurn},
			calls:      []rigDaemonCall{report("04:41:44.934")},
			want:       "04:41:44.934",
		},
		{
			name: "the only report is of the turn before",
			transcript: transcriptOf{messages: append([]message{
				{role: "user", start: "04:41:30.000"},
				{role: "assistant", start: "04:41:30.500", end: "04:41:31.000"},
			}, turn...), writtenAfter: 2 * time.Millisecond, tail: afterTheTurn},
			calls: []rigDaemonCall{report("04:41:31.500")},
		},
		{
			name:       "the only report is from inside it, before the tool call that started background work",
			transcript: transcriptOf{messages: turn, writtenAfter: 2 * time.Millisecond, tail: afterTheTurn},
			calls:      []rigDaemonCall{report("04:41:43.200")},
		},
		{
			name:       "its report of background work was answered before an earlier one from inside it",
			transcript: transcriptOf{messages: turn, writtenAfter: 2 * time.Millisecond, tail: afterTheTurn},
			calls:      []rigDaemonCall{report("04:41:44.934", "async-job"), report("04:41:44.500")},
			want:       "04:41:44.934",
		},
		{
			name:       "its report was made in the millisecond in which its last message ended",
			transcript: transcriptOf{messages: turn, writtenAfter: 2 * time.Millisecond, tail: afterTheTurn},
			calls:      []rigDaemonCall{report("04:41:44.259")},
			want:       "04:41:44.259",
		},
		{
			name:       "the only report was made after its last message began and before it ended",
			transcript: transcriptOf{messages: turn, writtenAfter: 2 * time.Millisecond, tail: afterTheTurn},
			calls:      []rigDaemonCall{report("04:41:44.100")},
		},
		{
			name:       "it ended with a tool's result and the only report is from before that",
			transcript: transcriptOf{messages: turn[:3], writtenAfter: 2 * time.Millisecond, tail: afterTheTurn},
			calls:      []rigDaemonCall{report("04:41:43.650")},
		},
		{
			name:       "another session reported after it",
			transcript: transcriptOf{messages: turn, writtenAfter: 2 * time.Millisecond, tail: afterTheTurn},
			calls:      []rigDaemonCall{report("04:41:44.934"), reportOf("ses_other", "04:41:44.960")},
			want:       "04:41:44.934",
		},
		{
			name:       "no turn ran, so the session's first report counts",
			transcript: transcriptOf{tail: afterTheTurn},
			calls:      []rigDaemonCall{report("04:41:44.934")},
			want:       "04:41:44.934",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state, activity := rigTurn(session, reads(supervise.StateIdle, tc.calls, write(tc.transcript)))
			if got := activityAt(t, activity); state != "idle" || got != tc.want {
				t.Fatalf("turn %q, the activity report made at %q; want idle and the one made at %q", state, got, tc.want)
			}
		})
	}
}
