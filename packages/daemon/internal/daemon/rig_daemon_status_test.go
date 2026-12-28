package daemon

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type rigDaemonStatus struct {
	At        string          `json:"at"`
	PaneAlive bool            `json:"paneAlive"`
	Turn      string          `json:"turn"`
	Activity  json.RawMessage `json:"activity"`
	Completed bool            `json:"completed"`
}

func rigStatus(held api.OperatorClaim, session string, calls []rigDaemonCall, transcript []byte, at time.Time) rigDaemonStatus {
	status := rigDaemonStatus{At: at.UTC().Format(time.RFC3339Nano), Turn: "idle", Activity: json.RawMessage("null")}
	if claimHeldIn(held, supervise.StateWorking, nil) {
		status.Turn = "running"
	} else {
		status.Activity = rigActivitySince(calls, session, time.UnixMilli(rigLastMessage(transcript)))
	}
	return status
}

func rigLastMessage(transcript []byte) int64 {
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
	return last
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
	transcript := func(writtenAfter time.Duration, messages ...string) []byte {
		var lines strings.Builder
		for _, message := range messages {
			clock, role, _ := strings.Cut(message, " ")
			ended, completed := at(clock), ""
			begun := ended
			if role == "assistant" {
				begun, completed = ended.Add(-500*time.Millisecond), fmt.Sprintf(`,"completedAt":%d`, ended.UnixMilli())
			}
			fmt.Fprintf(&lines, `{"type":"message","timestamp":%q,"message":{"role":%q,"timestamp":%d%s}}`+"\n",
				ended.Add(writtenAfter).Format(time.RFC3339Nano), role, begun.UnixMilli(), completed)
		}
		lines.WriteString(`{"type":"custom","customType":"legion-phase-stall","timestamp":"2026-12-28T04:41:45.100Z"}` + "\n" + `{"type":"mess`)
		return []byte(lines.String())
	}
	turn := []string{"04:41:42.911 user", "04:41:43.590 assistant", "04:41:43.714 toolResult", "04:41:44.259 assistant"}
	in := func(state supervise.ClaimState) api.OperatorClaim {
		return api.OperatorClaim{State: string(api.ClaimWordOf(state)), InTurn: api.InTurn(state)}
	}

	for _, tc := range []struct {
		name       string
		transcript []byte
		calls      []rigDaemonCall
		want       string
	}{
		{
			name:       "its report came before the last read that showed the claim working",
			transcript: transcript(2*time.Millisecond, turn...),
			calls:      []rigDaemonCall{report("04:41:44.934")},
			want:       "04:41:44.934",
		},
		{
			name:       "its report came before the transcript's write of its last message",
			transcript: transcript(time.Second, turn...),
			calls:      []rigDaemonCall{report("04:41:44.934")},
			want:       "04:41:44.934",
		},
		{
			name:       "the only report is of the turn before",
			transcript: transcript(2*time.Millisecond, append([]string{"04:41:30.000 user", "04:41:31.000 assistant"}, turn...)...),
			calls:      []rigDaemonCall{report("04:41:31.500")},
		},
		{
			name:       "the only report is from inside it, before the tool call that started background work",
			transcript: transcript(2*time.Millisecond, turn...),
			calls:      []rigDaemonCall{report("04:41:43.200")},
		},
		{
			name:       "its report of background work was answered before an earlier one from inside it",
			transcript: transcript(2*time.Millisecond, turn...),
			calls:      []rigDaemonCall{report("04:41:44.934", "async-job"), report("04:41:44.500")},
			want:       "04:41:44.934",
		},
		{
			name:       "its report was made in the millisecond in which its last message ended",
			transcript: transcript(2*time.Millisecond, turn...),
			calls:      []rigDaemonCall{report("04:41:44.259")},
			want:       "04:41:44.259",
		},
		{
			name:       "the only report was made while its last message was being written",
			transcript: transcript(2*time.Millisecond, turn...),
			calls:      []rigDaemonCall{report("04:41:44.100")},
		},
		{
			name:       "it ended with a tool's result and the only report is from before that",
			transcript: transcript(2*time.Millisecond, turn[:3]...),
			calls:      []rigDaemonCall{report("04:41:43.650")},
		},
		{
			name:       "another session reported after it",
			transcript: transcript(2*time.Millisecond, turn...),
			calls:      []rigDaemonCall{report("04:41:44.934"), reportOf("ses_other", "04:41:44.960")},
			want:       "04:41:44.934",
		},
		{
			name:       "no turn ran, so the session's first report counts",
			transcript: transcript(0),
			calls:      []rigDaemonCall{report("04:41:44.934")},
			want:       "04:41:44.934",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			working := rigStatus(in(supervise.StateWorking), session, tc.calls, tc.transcript, at("04:41:44.972"))
			if working.Turn != "running" || string(working.Activity) != "null" {
				t.Fatalf("the claim is working: turn %q, activity %s; want running and null", working.Turn, working.Activity)
			}
			idle := rigStatus(in(supervise.StateIdle), session, tc.calls, tc.transcript, at("04:41:54.972"))
			var activity *claim.SessionActivity
			if err := json.Unmarshal(idle.Activity, &activity); err != nil {
				t.Fatal(err)
			}
			got := ""
			if activity != nil {
				got = activity.At.Format("15:04:05.000")
			}
			if idle.Turn != "idle" || got != tc.want {
				t.Fatalf("the claim is idle: turn %q, the activity report made at %q; want idle and the one made at %q", idle.Turn, got, tc.want)
			}
		})
	}
}
