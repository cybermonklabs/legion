package intake

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDecodeTheListenerWakeReport(t *testing.T) {
	t.Parallel()
	const role = "legion-capture-capture-208-implementer"
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	millis := at.UnixMilli()
	for _, tc := range []struct {
		name    string
		source  string
		payload string
		want    Fact
		wantErr string
	}{
		{
			name:    "a role message",
			source:  "envoy",
			payload: `{"kind":"role_message","role":"` + role + `","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeRole, Role: role, At: at, Report: "wake-1"},
		},
		{
			name:   "a role message that names kept messages, once each, of at most the cap and of printable ids",
			source: "envoy",
			payload: `{"kind":"role_message","role":"` + role + `","kept":true,"at":` + strconv.FormatInt(millis, 10) + `,"messages":["","m-0","m-0","` +
				strings.Repeat("x", 256) + `","m\u0007bell",` + reportMessages(1, 33) + `]}`,
			want: ListenerWake{Kind: ListenerWakeRole, Role: role, Kept: true, At: at, Report: "wake-1",
				Messages: append([]string{"m-0"}, strings.Split(strings.ReplaceAll(reportMessages(1, 31), `"`, ""), ",")...)},
		},
		{
			name:    "an agent message",
			source:  "envoy",
			payload: `{"kind":"agent_message","session":"session-1","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeAgent, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "a message on a topic a released session follows",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications.team.x","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", Topic: "notifications.team.x", At: at, Report: "wake-1"},
		},
		{
			name:    "a plain followed topic with an underscore",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications.team_x","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", Topic: "notifications.team_x", At: at, Report: "wake-1"},
		},
		{
			name:    "a followed topic with a newline",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications.team.x\nnext","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "a followed topic with a space",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications.team.x next","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "a followed topic that is too long",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications.team.` + strings.Repeat("x", 256) + `","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "a followed topic with an empty token",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications..x","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "a followed topic with Unicode whitespace",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications.team.x\u00a0next","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "a followed topic with a control character",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications.team.x\u001b","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "a followed topic with a zero-width space",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications.team.x\u200b","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "a followed topic with a braille blank",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications.team.x\u2800","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "a followed topic with a Unicode tag",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications.team.x\udb40\udc41","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "a followed topic with a backtick",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":"notifications.team.x\u0060","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "a followed topic that is not a string",
			source:  "envoy",
			payload: `{"kind":"followed_topic","session":"session-1","topic":42,"at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeFollowed, Session: "session-1", At: at, Report: "wake-1"},
		},
		{
			name:    "messages reach a session again",
			source:  "envoy",
			payload: `{"kind":"delivery_ready","path":"new","session":"01a267a4-8b26","missing_since":1,"at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeReady, Session: "01a267a4-8b26", At: at, Report: "wake-1"},
		},
		{
			name:    "messages reach a session again, with the time in another form of the number",
			source:  "envoy",
			payload: `{"kind":"delivery_ready","path":"old","session":"01a267a4-8b26","at":1e3}`,
			want:    ListenerWake{Kind: ListenerWakeReady, Session: "01a267a4-8b26", At: time.UnixMilli(1000).UTC(), Report: "wake-1"},
		},
		{
			name:    "messages reach a session again, without the session",
			source:  "envoy",
			payload: `{"kind":"delivery_ready","path":"new","at":` + strconv.FormatInt(millis, 10) + `}`,
			wantErr: "delivery_ready report's session",
		},
		{
			name:    "the listener's liveness report, which only an earlier release reads",
			source:  "envoy",
			payload: `{"kind":"listener_ready","at":` + strconv.FormatInt(millis, 10) + `}`,
		},
		{name: "a role message naming no role", source: "envoy", payload: `{"kind":"role_message","at":` + strconv.FormatInt(millis, 10) + `}`},
		{name: "an agent message naming no session", source: "envoy", payload: `{"kind":"agent_message","at":` + strconv.FormatInt(millis, 10) + `}`},
		{name: "a followed report naming a role but no session", source: "envoy", payload: `{"kind":"followed_topic","role":"` + role + `","topic":"notifications.team.x","at":` + strconv.FormatInt(millis, 10) + `}`},
		{name: "a kind this build has no wake for", source: "envoy", payload: `{"kind":"something_later","at":` + strconv.FormatInt(millis, 10) + `}`},
		{name: "no time", source: "envoy", payload: `{"kind":"listener_ready"}`},
		{
			name:    "another source",
			source:  "dispatch",
			payload: `{"kind":"listener_ready","at":` + strconv.FormatInt(millis, 10) + `}`,
			wantErr: `the listener wake subject has envelope source "dispatch"`,
		},
		{
			name:    "a payload that is not the report",
			source:  "envoy",
			payload: `["listener_ready"]`,
			wantErr: "decode the listener's wake report",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded, err := decodeMessage(legionWakeSubject, "CAPTURE", envelopeJSON(t, "wake-1", tc.source, tc.payload), nil)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("decode = %v, want poison naming %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("decode the wake report: %v", err)
			}
			if !reflect.DeepEqual(decoded.Fact, tc.want) {
				t.Fatalf("decoded fact = %#v, want %#v", decoded.Fact, tc.want)
			}
			if tc.want != nil && (decoded.Source != "envoy" || decoded.EventID != "wake-1") {
				t.Fatalf("decoded = %#v, want it from envoy under its event id", decoded)
			}
		})
	}
}

func reportMessages(from, to int) string {
	var quoted []string
	for i := from; i <= to; i++ {
		quoted = append(quoted, `"m-`+strconv.Itoa(i)+`"`)
	}
	return strings.Join(quoted, ",")
}

func TestTheWakeConsumerNamesItsProjectOnItsOwnSubject(t *testing.T) {
	t.Parallel()
	if legionWakeSubject != "notifications.legion.wake" {
		t.Fatalf("the wake subject is %q, want notifications.legion.wake", legionWakeSubject)
	}
	if got := wakeConsumerName("CAPTURE"); got != "legion-go-CAPTURE-wake" {
		t.Fatalf("the wake durable is %q, want legion-go-CAPTURE-wake", got)
	}
	for _, other := range []string{dispatchConsumerName("CAPTURE"), githubConsumerName("CAPTURE"), keptConsumerName("CAPTURE")} {
		if other == wakeConsumerName("CAPTURE") {
			t.Fatalf("the wake durable shares the name %q with another consumer", other)
		}
	}
}

func TestAListenerReportDatedInTheFutureIsReadAsNow(t *testing.T) {
	t.Parallel()
	const year9999 = 253370764800000
	before := time.Now().UTC()
	decoded, err := decodeMessage(legionWakeSubject, "CAPTURE",
		envelopeJSON(t, "wake-forged", "envoy", `{"kind":"agent_message","session":"session-1","at":`+strconv.FormatInt(year9999, 10)+`}`), nil)
	if err != nil {
		t.Fatalf("decode the forged report: %v", err)
	}
	wake, ok := decoded.Fact.(ListenerWake)
	if !ok {
		t.Fatalf("decoded fact = %#v, want a listener wake", decoded.Fact)
	}
	after := time.Now().UTC()
	if wake.At.Before(before) || wake.At.After(after) {
		t.Fatalf("the report's time = %s, want it bounded to the daemon's own clock between %s and %s",
			wake.At, before, after)
	}
}
