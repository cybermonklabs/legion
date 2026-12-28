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
			decoded, err := decodeMessage(legionWakeSubject, "CAPTURE", capturedRepositories, nil, envelopeJSON(t, "wake-1", tc.source, tc.payload), nil)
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

func TestProjectWakeDecodesLikeItsSharedCopy(t *testing.T) {
	t.Parallel()
	const payload = `{"kind":"role_message","role":"legion-capture-capture-208-implementer","at":1793610000000}`
	data := envelopeJSON(t, "wake-1", "envoy", payload)
	for _, subject := range []string{
		"notifications.legion.capture.wake",
		"private.CAPTURE.notifications.legion.capture.wake",
	} {
		t.Run(subject, func(t *testing.T) {
			got, err := decodeMessage(subject, "CAPTURE", nil, nil, data, nil)
			if err != nil {
				t.Fatal(err)
			}
			want := ListenerWake{Kind: ListenerWakeRole, Role: "legion-capture-capture-208-implementer", At: time.UnixMilli(1793610000000).UTC(), Report: "wake-1"}
			if got.Source != "envoy" || got.EventID != "wake-1" || !reflect.DeepEqual(got.Fact, want) {
				t.Fatalf("project wake = %+v, want fact %+v with the original Envoy event identity", got, want)
			}
		})
	}
}

// The listener's liveness report wakes nothing on any wake subject, so its copy on a project
// subject cannot stand in for a wake that the shared subject would refuse.
func TestTheListenersLivenessReportWakesNothingOnAProjectSubject(t *testing.T) {
	t.Parallel()
	data := envelopeJSON(t, "ready-1", "envoy", `{"kind":"listener_ready","at":1793610000000}`)
	for _, subject := range []string{
		legionWakeSubject,
		"notifications.legion.capture.wake",
		"private.CAPTURE.notifications.legion.capture.wake",
	} {
		t.Run(subject, func(t *testing.T) {
			got, err := decodeMessage(subject, "CAPTURE", nil, nil, data, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.Fact != nil {
				t.Fatalf("the liveness report on %s decodes to the fact %+v, want none", subject, got.Fact)
			}
		})
	}
}

func TestTheWakeConsumerNamesItsProjectOnItsOwnSubject(t *testing.T) {
	t.Parallel()
	if legionWakeSubject != "notifications.legion.wake" {
		t.Fatalf("the wake subject is %q, want notifications.legion.wake", legionWakeSubject)
	}
	if got := WakeConsumerName("CAPTURE"); got != "legion-go-CAPTURE-wake" {
		t.Fatalf("the wake durable is %q, want legion-go-CAPTURE-wake", got)
	}
	for _, other := range []string{dispatchConsumerName("CAPTURE"), githubConsumerName("CAPTURE"), keptConsumerName("CAPTURE")} {
		if other == WakeConsumerName("CAPTURE") {
			t.Fatalf("the wake durable shares the name %q with another consumer", other)
		}
	}
}

func TestAListenerReportDatedInTheFutureIsReadAsNow(t *testing.T) {
	t.Parallel()
	const year9999 = 253370764800000
	before := time.Now().UTC()
	decoded, err := decodeMessage(legionWakeSubject, "CAPTURE", capturedRepositories, nil,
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
