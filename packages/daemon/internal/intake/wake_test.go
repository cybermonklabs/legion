package intake

import (
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The Envoy listener's wake report arrives on one subject of its own, which the daemon's fourth
// durable consumer filters on whole. Its payload names the kind, the role token or the session,
// the topic for a followed report, and the listener's own clock in epoch milliseconds, the shape
// Envelope.KeptAt has. The stream's store time is the NATS server's clock, and the daemon
// measures a wake against its own.
//
// A report of a kind this build has no wake for, one that names neither a role nor a session,
// and one with no time are no fact rather than poison: a listener of a later release can report
// what this daemon cannot act on, and acknowledging it loses nothing. An envelope from another
// source on that subject, and a payload that is not an object, are poison.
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
			name:    "the listener's liveness report",
			source:  "envoy",
			payload: `{"kind":"listener_ready","at":` + strconv.FormatInt(millis, 10) + `}`,
			want:    ListenerWake{Kind: ListenerWakeReady, At: at, Report: "wake-1"},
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

// The wake subject is a new leaf under notifications.legion.>, which the stream already carries,
// and the fourth durable's name is the project's own, beside the other three.
func TestTheWakeConsumerNamesItsProjectOnItsOwnSubject(t *testing.T) {
	t.Parallel()
	if legionWakeSubject != "notifications.legion.wake" {
		t.Fatalf("the wake subject is %q, want notifications.legion.wake", legionWakeSubject)
	}
	if got := WakeConsumerName("CAPTURE"); got != "legion-go-CAPTURE-wake" {
		t.Fatalf("the wake durable is %q, want legion-go-CAPTURE-wake", got)
	}
	for _, other := range []string{dispatchConsumerName("CAPTURE"), githubConsumerName("CAPTURE")} {
		if other == WakeConsumerName("CAPTURE") {
			t.Fatalf("the wake durable shares the name %q with another consumer", other)
		}
	}
}

// Security[untrusted-input]: the report's clock is the payload's, and the payload is whatever
// reached the subject. The listener refuses a client publish on its own wake subject
// (packages/envoy/cmd/listener/api.go), but a publisher that reaches the stream another way
// chooses every field of the envelope and the payload, the envelope's source among them, so the
// daemon bounds the time it reads to its own: a `listener_ready` dated in the year 9999 would
// otherwise hold R7's release gate open for ever, since the stamp keeps the greatest time it is
// given (store.PodRecords.RecordListenerReady), and released pods would then miss every role
// and agent message while the listener itself said nothing.
func TestAListenerReportDatedInTheFutureIsReadAsNow(t *testing.T) {
	t.Parallel()
	const year9999 = 253370764800000
	before := time.Now().UTC()
	decoded, err := decodeMessage(legionWakeSubject, "CAPTURE", capturedRepositories, nil,
		envelopeJSON(t, "wake-forged", "envoy", `{"kind":"listener_ready","at":`+strconv.FormatInt(year9999, 10)+`}`), nil)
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

func TestTheWakeConsumerReadsOnlyItsProjectsControllerDeadLetters(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := countedFixturePool(migratedPool(t))
	js, _ := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	const own = "notifications.legion.CAPTURE.reports"
	const foreign = "notifications.legion.OTHER.reports"
	const key = "legion-outbox:12:1796011200000000"
	publishReport := func(topic, id, dedupe string) {
		body, err := json.Marshal(envoyEnvelope{EventID: id, Source: "envoy", SourceEventID: "original-delivery",
			SourceDedupeKey: key, Topic: topic, DedupeKey: dedupe, IssuedAt: time.Now().UnixMilli(),
			PayloadSummary: "Role delivery report", Payload: "Envoy dropped this copy.", TraceID: "trace-letter"})
		if err != nil {
			t.Fatal(err)
		}
		publish(t, js, topic, body)
	}
	old, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	publishReport(own, "earlier-letter", "envoy.dead-letter.legion-capture-controller.1")
	publish(t, js, legionWakeSubject, envelopeJSON(t, "later-wake", "envoy",
		`{"kind":"listener_ready","at":`+strconv.FormatInt(time.Now().UnixMilli(), 10)+`}`))
	wake, err := old.wake.Next()
	if err != nil {
		t.Fatal(err)
	}
	if wake.Subject() != legionWakeSubject {
		t.Fatalf("old consumer received %s, want its wake after the report", wake.Subject())
	}
	if err := wake.DoubleAck(ctx); err != nil {
		t.Fatal(err)
	}
	old.Close()
	spec.ControllerReports = true
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	var replayed []Fact
	handle := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		replayed = append(replayed, fact)
		return Result{}, nil
	})
	for range 2 {
		if err := consumers.replayControllerReports(ctx, []Handler{handle}); err != nil {
			t.Fatal(err)
		}
	}
	if want := []Fact{ControllerNoticeDeadLetter{Key: key}}; !reflect.DeepEqual(replayed, want) {
		t.Fatalf("replayed facts = %#v, want the earlier report once", replayed)
	}
	for _, row := range []struct{ topic, id, dedupe string }{
		{foreign, "other-project", "envoy.dead-letter.legion-capture-controller.1"},
		{own, "other-role", "envoy.dead-letter.legion-capture-architect.2"},
		{own, "receipt", "envoy.receipt.legion-capture-controller.3"},
		{own, "controller-letter", "envoy.dead-letter.legion-capture-controller.4"},
	} {
		publishReport(row.topic, row.id, row.dedupe)
	}
	batch, err := consumers.wake.Fetch(3)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for msg := range batch.Messages() {
		report, err := decodeMessage(msg.Subject(), spec.Project, nil, nil, msg.Data(), nil)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, report.EnvelopeID)
		if report.EnvelopeID == "controller-letter" {
			if report.Fact != (ControllerNoticeDeadLetter{Key: key}) {
				t.Fatalf("got fact %#v, want a controller dead letter naming %s", report.Fact, key)
			}
		} else if report.Fact != nil {
			t.Fatalf("got fact %#v for %s, want no cutover fact", report.Fact, report.EventID)
		}
	}
	if err := batch.Error(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"other-role", "receipt", "controller-letter"}; !reflect.DeepEqual(ids, want) {
		t.Fatalf("delivered IDs = %v, want %v", ids, want)
	}
}

func TestAWithdrawalReportNamesTheControllersOriginalPublication(t *testing.T) {
	t.Parallel()
	const own = "notifications.legion.CAPTURE.reports"
	const key = "legion-outbox:12:1796011200000000"
	const dedupe = "envoy.dead-letter.withdrawn.d1b4c7f6e0f92377dffaa9e53687cbe510f00da0190d4a771b82c4c3da308b38"
	for _, row := range []struct {
		name, project, original, report string
		want                            Fact
		rejected                        bool
	}{
		{"exact", "CAPTURE", key, dedupe, ControllerNoticeDeadLetter{Key: key}, false},
		{"different key", "CAPTURE", "legion-outbox:13:1796011200000000", dedupe, nil, false},
		{"wrong project", "OTHER", key, dedupe, nil, true},
		{"wrong digest", "CAPTURE", key, dedupe + "0", nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			body, err := json.Marshal(envoyEnvelope{EventID: "report", Source: "envoy", SourceEventID: "original",
				SourceDedupeKey: row.original, Topic: own, DedupeKey: row.report, IssuedAt: time.Now().UnixMilli(),
				PayloadSummary: "Withdrawal report", Payload: `{"report":"withdrawn"}`, TraceID: "trace"})
			if err != nil {
				t.Fatal(err)
			}
			got, err := decodeMessage(own, row.project, nil, nil, body, nil)
			if (err != nil) != row.rejected || got.Fact != row.want {
				t.Fatalf("decoded fact = %#v, err = %v; want %#v, rejected=%v", got.Fact, err, row.want, row.rejected)
			}
		})
	}
}
