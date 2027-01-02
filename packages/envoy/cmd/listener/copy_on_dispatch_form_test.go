package main

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const formProject = "INFRA"

func roleFrameTo(holder string, item contracts.Envelope) contracts.Envelope {
	item.DedupeKey = contracts.RoleForwardDedupeKey(item, holder)
	return item
}

func storeOnForm(t *testing.T, client *bus.Client, holder string, item contracts.Envelope, msgID string) uint64 {
	t.Helper()
	ack, err := client.PublishStoredAck(testwait.Context(t), formSubject(t, formProject, holder), item, msgID)
	if err != nil || ack.Duplicate {
		t.Fatalf("store Dispatch's copy for %s: %+v, %v; want it stored", holder, ack, err)
	}
	return ack.Sequence
}

func (rig *crashRig) dispatchKeeps(role, message string) contracts.Envelope {
	rig.t.Helper()
	item := outboxCopy(role, crashSender, message)
	if err := rig.harness.client.PublishStoredAs(rig.ctx, bus.KeptRoleSubject(role), item, bus.KeptAttemptMsgID(item.DedupeKey, role, 1)); err != nil {
		rig.t.Fatalf("keep %q for role %s: %v", message, role, err)
	}
	return item
}

func (rig *crashRig) dispatchForwards(holder string, item contracts.Envelope) uint64 {
	rig.t.Helper()
	frame := roleFrameTo(holder, item)
	return storeOnForm(rig.t, rig.harness.client, holder, frame, bus.ForwardMsgID(frame.DedupeKey, contracts.LegacyAgentSubject(holder)))
}

func (rig *crashRig) withdrawn(role, holder string, frame contracts.Envelope, seq uint64) {
	rig.t.Helper()
	rig.storeOffsets.Store(seq, lateFrameAge)
	stored, err := rig.harness.client.StoredMessageAtInTurn(rig.ctx, seq)
	if err != nil {
		rig.t.Fatalf("read the late forward at %d: %v", seq, err)
	}
	if withdrawn, err := withdrawLateForward(rig.ctx, rig.cfg(), role, holder, frame, seq, stored.Keep); err != nil || !withdrawn {
		rig.t.Fatalf("withdraw the late forward at %d: %t, %v; want it withdrawn", seq, withdrawn, err)
	}
}

func (rig *crashRig) withdrawnFromBoth(role, former, holder string, item contracts.Envelope, msgID func(frame contracts.Envelope, subject string) string) {
	rig.t.Helper()
	first := roleFrameTo(former, item)
	rig.withdrawn(role, former, first, storeOnForm(rig.t, rig.harness.client, former, first, msgID(first, contracts.LegacyAgentSubject(former))))
	second, agent := roleFrameTo(holder, item), contracts.LegacyAgentSubject(holder)
	ack, err := rig.harness.client.PublishStoredAckKeptFor(rig.ctx, agent, second, msgID(second, agent),
		bus.ForwardKeep(formSubject(rig.t, formProject, former), bus.Keep{}))
	if err != nil || ack.Duplicate {
		rig.t.Fatalf("store the forward for %s: %+v, %v; want it stored", holder, ack, err)
	}
	rig.withdrawn(role, holder, second, ack.Sequence)
}

func (rig *crashRig) requireSentAgainFromForm(holder, former, eventID string, earlier int) {
	rig.t.Helper()
	agent, form := contracts.LegacyAgentSubject(holder), formSubject(rig.t, formProject, former)
	stored, err := readStored(rig.ctx, rig.harness.client, agent)
	if err != nil {
		rig.t.Fatalf("read %s: %v", agent, err)
	}
	if len(stored) != earlier+1 {
		rig.t.Fatalf("the stream holds %d messages on %s, want %d and the one sent again past the withdrawn forward", len(stored), agent, earlier)
	}
	again := stored[earlier]
	var item contracts.Envelope
	if err := json.Unmarshal(again.Data, &item); err != nil {
		rig.t.Fatalf("decode %s: %v", again.Data, err)
	}
	if item.EventID != eventID || !strings.Contains(again.MsgID, withdrawnFrameMark) {
		rig.t.Errorf("%s holds event %s under %s, want the withdrawn forward's %s past its mark", agent, item.EventID, again.MsgID, eventID)
	}
	if origin := again.Keep.Origin; origin != form {
		rig.t.Errorf("the message sent again names %s as the subject it was first published on, want %s", origin, form)
	}
}

func keyedPublish(t *testing.T, role, message string) (body string, item contracts.Envelope) {
	t.Helper()
	body = keyedRoleMessage(t, role, crashSender, message)
	var asked struct {
		Key string `json:"idempotency_key"`
	}
	if err := json.Unmarshal([]byte(body), &asked); err != nil {
		t.Fatal(err)
	}
	item = contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: crashSender, Text: message}, contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+asked.Key)
	return body, item
}

func TestADrainGoesPastAForwardThatDispatchStoredOnItsForm(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const holder, role = "ses_form_drained", "form-drained"
	rig.gone(holder)
	rig.claim(rig.mux, holder, role)
	rig.idle(rig.cfg(), role)
	first, second := rig.dispatchKeeps(role, "Dispatch forwarded this one itself"), rig.dispatchKeeps(role, "this one waits behind it")
	rig.dispatchForwards(holder, first)

	startHandover(rig.cfg(), role, runKeptRoleDrain)
	rig.idle(rig.cfg(), role)

	if got := rig.events(contracts.LegacyAgentSubject(holder)); !slices.Equal(got, []string{second.EventID}) {
		t.Errorf("after the drain the holder's agent subject holds %q, want the second message alone, %s", got, second.EventID)
	}
	rig.clock.advance(2 * time.Hour)
	rig.sweep(rig.cfg(), role)
	if notices := rig.events(bus.KeptExpiredSubject(role)); len(notices) != 0 {
		t.Errorf("after the keep time Dispatch reads that %d messages expired, want none: the stream holds both for the holder", len(notices))
	}
	if letters := rig.events(contracts.LegacyAgentSubject(crashSender)); len(letters) != 0 {
		t.Errorf("the sender has %d letters, want none: the stream holds both messages for the holder", len(letters))
	}
}

func TestARepeatedSendWhoseFirstCopyLiesOnDispatchsFormIsADuplicate(t *testing.T) {
	t.Parallel()
	rig := newSenderLimitRig(t)
	for _, row := range []struct {
		name  string
		topic func(target string) string
	}{
		{"the copy names the session's agent subject", contracts.LegacyAgentSubject},
		{"the copy names the project's agent subject, as Dispatch's form does", func(target string) string { return contracts.AgentSubject(formProject, target) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			sender, target := "ses_form_repeat_sender", "ses_form_repeat_target_"+id.New()
			rig.live(t, target, nil)
			agent, key := contracts.LegacyAgentSubject(target), uuid.NewString()
			first := contracts.MessageEnvelope(contracts.Message{SourceSession: sender, Text: countedMessage}, row.topic(target), contracts.AgentSendDedupeKey(target, key))
			storeOnForm(t, rig.harness.client, target, first, bus.KeyedMsgID(first, agent))

			repeat := held(t, rig.sendFrom(t, sender, target, map[string]any{"idempotency_key": key}))
			repeat.requireHeld(t, "the repeated send", first, true)
			other := held(t, serveLimited(t, rig.mux, rig.harness.logs.String,
				readingKeyTaken(rig.sendRequestFrom(t, sender, target, map[string]any{"idempotency_key": key, "message": "the repeat's own body"}))))
			other.requireKeyTaken(t, "the send with other words under the key", http.StatusOK, first, countedMessage)
			if stored := rig.storedOn(t, agent); stored != 0 {
				t.Fatalf("the stream holds %d messages on %s after the repeats, want none", stored, agent)
			}
		})
	}
}

func TestARepeatedRolePublishWhoseForwardLiesOnDispatchsFormIsADuplicate(t *testing.T) {
	t.Parallel()
	rig := newCrashRig(t)
	const holder, role, message = "ses_form_role_repeat", "form-role-repeat", "the first publish"
	standIn := rig.relayed(holder, answerDone)
	rig.claim(rig.mux, holder, role)
	key := uuid.NewString()
	first := contracts.MessageEnvelope(contracts.Message{Source: "agent", SourceSession: crashSender, Text: message}, contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+key)
	frame := roleFrameTo(holder, first)
	storeOnForm(t, rig.harness.client, holder, frame, bus.KeyedMsgID(frame, contracts.LegacyAgentSubject(holder)))

	fields := roleMessage(role, crashSender, message)
	fields["idempotency_key"] = key
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	answer := requireAnswered(t, "the repeated role publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", string(body)), holder)

	if !answer.Duplicate || answer.EventID != first.EventID {
		t.Errorf("the repeated role publish answered event %s, duplicate %t; want the first publish's %s as a duplicate", answer.EventID, answer.Duplicate, first.EventID)
	}
	heardOnce(t, standIn, holder, message, first.EventID)
}

func TestALateForwardOnDispatchsFormIsSentAgainOnceWithdrawn(t *testing.T) {
	t.Parallel()
	const message = "stored for its holder an hour late"

	t.Run("by the drain of its kept copy", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const holder, role = "ses_form_late_drained", "form-late-drained"
		item := rig.dispatchKeeps(role, message)
		rig.withdrawn(role, holder, roleFrameTo(holder, item), rig.dispatchForwards(holder, item))
		rig.gone(holder)

		rig.claim(rig.mux, holder, role)
		rig.idle(rig.cfg(), role)

		rig.requireSentAgainFromForm(holder, holder, item.EventID, 0)
	})

	t.Run("by a repeat of its publish", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const holder, role = "ses_form_late_repeat", "form-late-repeat"
		body, item := keyedPublish(t, role, message)
		frame := roleFrameTo(holder, item)
		rig.withdrawn(role, holder, frame, storeOnForm(t, rig.harness.client, holder, frame, bus.KeyedMsgID(frame, contracts.LegacyAgentSubject(holder))))
		rig.relayed(holder, answerDone)
		rig.claim(rig.mux, holder, role)
		rig.idle(rig.cfg(), role)

		answer := requireAnswered(t, "the repeated publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), holder)

		if answer.EventID != item.EventID {
			t.Errorf("the repeated publish answered event %s, want the withdrawn forward's %s", answer.EventID, item.EventID)
		}
		rig.requireSentAgainFromForm(holder, holder, item.EventID, 0)
	})
}

// TestAForwardWithdrawnFromTwoHoldersStillNamesDispatchsForm proves that a message keeps the form that
// Dispatch first stored it on where its next holder's copy, which lies on that holder's agent subject,
// was withdrawn too and is met by a new request or by the drain.
func TestAForwardWithdrawnFromTwoHoldersStillNamesDispatchsForm(t *testing.T) {
	t.Parallel()
	const message = "stored late for two holders in turn"

	t.Run("met by a repeat of its publish", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const former, holder, role = "ses_form_twice_former", "ses_form_twice_repeat", "form-twice-repeat"
		body, item := keyedPublish(t, role, message)
		rig.withdrawnFromBoth(role, former, holder, item, bus.KeyedMsgID)
		rig.relayed(holder, answerDone)
		rig.claim(rig.mux, holder, role)
		rig.idle(rig.cfg(), role)

		answer := requireAnswered(t, "the repeated publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), holder)

		if answer.EventID != item.EventID {
			t.Errorf("the repeated publish answered event %s, want the withdrawn forwards' %s", answer.EventID, item.EventID)
		}
		rig.requireSentAgainFromForm(holder, former, item.EventID, 1)
	})

	t.Run("met by the drain of its kept copy", func(t *testing.T) {
		t.Parallel()
		rig := newCrashRig(t)
		const former, holder, role = "ses_form_twice_drained_former", "ses_form_twice_drained", "form-twice-drained"
		item := rig.dispatchKeeps(role, message)
		rig.withdrawnFromBoth(role, former, holder, item, func(frame contracts.Envelope, subject string) string {
			return bus.ForwardMsgID(frame.DedupeKey, subject)
		})
		rig.gone(holder)

		rig.claim(rig.mux, holder, role)
		rig.idle(rig.cfg(), role)

		rig.requireSentAgainFromForm(holder, former, item.EventID, 1)
	})
}

func TestACopyIsReadBackFromItsSessionsOwnSubjectsAlone(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t)
	const target, other = "ses_form_own", "ses_form_other"
	agent, form := contracts.LegacyAgentSubject(target), formSubject(t, formProject, target)
	subject := func(build func() (string, error)) string {
		t.Helper()
		built, err := build()
		if err != nil {
			t.Fatal(err)
		}
		return built
	}
	for _, row := range []struct {
		name, asked, on string
		taken           bool
	}{
		{"the agent subject", agent, agent, true},
		{"Dispatch's form for the session", agent, formSubject(t, formProject, target), true},
		{"Dispatch's form without a project", agent, formSubject(t, contracts.NoProject, target), true},
		{"Dispatch's form for another session", agent, formSubject(t, formProject, other), false},
		{"another session's agent subject", agent, contracts.LegacyAgentSubject(other), false},
		{"the session's merge-state form", agent, subject(func() (string, error) { return native.MergeStateSubject("acme", "widgets", "7", target) }), false},
		{"Dispatch's form, for a copy that no session is sent", "notifications.team." + target, form, false},
		{"Dispatch's form, for a copy sent there", form, form, true},
		{"another project's form, for a copy sent on Dispatch's form", form, formSubject(t, "PRIV", target), true},
		{"the agent subject, for a copy sent on Dispatch's form", form, agent, true},
		{"another session's form, for a copy sent on Dispatch's form", form, formSubject(t, formProject, other), false},
		{"another session's agent subject, for a copy sent on Dispatch's form", form, contracts.LegacyAgentSubject(other), false},
		{"the session's merge-state form, for a copy sent on Dispatch's form", form, subject(func() (string, error) { return native.MergeStateSubject("acme", "widgets", "7", target) }), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := listenerTestEnvelope(row.asked, "read-back-"+id.New())
			ack, err := client.PublishStoredAck(testwait.Context(t), row.on, item, "read-back-"+id.New())
			if err != nil {
				t.Fatalf("store a copy on %s: %v", row.on, err)
			}

			held, _, err := storedCopy(testwait.Context(t), client, row.asked, item, ack.Sequence)

			switch {
			case row.taken && (err != nil || !reflect.DeepEqual(held, item)):
				t.Fatalf("the copy on %s was read back as %+v (%v), want it whole", row.on, held, err)
			case !row.taken && (!errors.Is(err, errStoredCopyUnread) || held.EventID != ""):
				t.Fatalf("the copy on %s was read back as %+v (%v), want no copy", row.on, held, err)
			case !row.taken:
				recorder := httptest.NewRecorder()
				writeBusUnavailable(recorder, err)
				if body := recorder.Body.String(); recorder.Code != http.StatusServiceUnavailable || strings.Contains(body, row.on) || strings.Contains(body, errStoredCopyUnread.Error()) {
					t.Fatalf("the caller is answered %d %s, want 503 and nothing about where the message lies, which is %s", recorder.Code, body, row.on)
				}
			}
		})
	}
}

// TestACopyThatNoReadReturnsIsReportedWhereItLies proves that a copy which the stream's leader lists and
// no read returns costs one ERROR line and one count, whichever of its session's subjects holds it, and
// that the caller's refusal names no project that the caller did not name.
func TestACopyThatNoReadReturnsIsReportedWhereItLies(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	reads := bustest.StartUnreadableReads(t, url)
	logs, registry := &logtest.Buffer{}, metrics.New()
	client, err := bus.ConnectOwningStream([]string{reads.URL()}, heldClient(t, bus.WithReplicas(1),
		bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))),
		bus.WithUnreadableSubjects(bus.RegisterUnreadableSubjects(registry), "listener"))...)
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	agent, form := contracts.LegacyAgentSubject, func(session string) string { return formSubject(t, formProject, session) }
	elsewhere := func(session string) string { return formSubject(t, "PRIV", session) }
	for i, row := range []struct {
		name, session string
		asked, on     func(session string) string
		hidden        string
	}{
		{"on the agent subject", "ses_unread_agent", agent, agent, ".PRIV."},
		{"on Dispatch's form, for a copy sent on the agent subject", "ses_unread_form", agent, form, "." + formProject + "."},
		{"on the agent subject, for a copy sent on Dispatch's form", "ses_unread_before", form, agent, ".PRIV."},
		{"on another project's form, for a copy sent on Dispatch's form", "ses_unread_moved", form, elsewhere, ".PRIV."},
	} {
		item := listenerTestEnvelope(row.asked(row.session), "unread-"+id.New())
		ack, err := client.PublishStoredAck(testwait.Context(t), row.on(row.session), item, "unread-"+id.New())
		if err != nil {
			t.Fatalf("store a copy on %s: %v", row.on(row.session), err)
		}
		reads.Fail(bustest.SequenceRead, "", -1)
		reads.Fail(bustest.NextRead, row.on(row.session), -1)
		before := len(logs.String())

		_, _, err = storedCopy(testwait.Context(t), client, row.asked(row.session), item, ack.Sequence)

		reads.Heal()
		if !errors.Is(err, errStoredCopyUnread) || !errors.Is(err, bus.ErrUnreadableSubject) || strings.Contains(err.Error(), row.hidden) {
			t.Errorf("%s: the read answered %v, want a copy that cannot be read and no project %q", row.name, err, row.hidden)
		}
		requireUnreadableReadLine(t, logs.String()[before:], row.on(row.session), "agent", "session_id", row.session, "listener_session",
			map[string]any{"read": "next", "from_sequence": float64(ack.Sequence), "newest_sequence": float64(ack.Sequence)})
		const series = `envoy_unreadable_subject_total{stream="ENVOY_NOTIFICATIONS",writer="listener_session"}`
		if got, _ := bodySeriesValue(string(registry.Text("envoy_unreadable_subject_total")), series); got != float64(i+1) {
			t.Errorf("%s: %s is %g, want %d", row.name, series, got, i+1)
		}
	}
}
