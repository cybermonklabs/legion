package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// indexFixture is an explicitly identified test metadata write, never a production withdrawal.
func indexFixture(t *testing.T, client *bus.Client, hooks *takeoverFaultHooks, original bus.StoredMessage, mutate func(*withdrawalFact)) bus.StoredAck {
	t.Helper()
	frame, err := readRoleFrame(original.Data)
	if err != nil {
		t.Fatal(err)
	}
	fact, err := withdrawalFactOf(frame.envelope(), frame.role, original.Sequence, hooks.frameStoredAt(original.Subject, original.Sequence, original.Time))
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate(&fact)
	}
	data, err := json.Marshal(fact)
	if err != nil {
		t.Fatal(err)
	}
	subject, err := withdrawalIndexSubject(frame.role, original.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := client.PublishRetained(testwait.Context(t), subject, data, withdrawalFactMsgID(fact))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("fixture index write: role=%s frame_sequence=%d sequence=%d", frame.role, original.Sequence, ack.Sequence)
	return ack
}

func indexOriginal(t *testing.T, client *bus.Client, holder, role string) (contracts.Envelope, bus.StoredMessage) {
	t.Helper()
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, "an indexed role frame")
	item.DedupeKey = bus.PublishDedupePrefix + id.New()
	forward := roleForward{item: item, sessionID: holder}
	subject := contracts.LegacyAgentSubject(holder)
	ack, err := client.PublishStoredAck(testwait.Context(t), subject, forward.forwarded(), forward.msgID(subject))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := readStoredAt(testwait.Context(t), client, subject, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	return forward.forwarded(), stored
}

func TestEveryRoleFrameReaderHonorsTheWithdrawalIndex(t *testing.T) {
	t.Parallel()
	runWithdrawalRecoveryCases(t)
	runWithdrawalRecoveryInvariants(t)
	runKeptWithdrawalReceipts(t)
	runMismatchedWithdrawalWinners(t)
	t.Run("RD4", func(t *testing.T) {
		t.Run("empty-index-write-parity", func(t *testing.T) {
			for _, reader := range emptyIndexWriteReaders {
				for _, state := range emptyIndexWriteStates {
					t.Run(reader+"/"+state, func(t *testing.T) {
						got := map[string]int{}
						for subject, count := range emptyIndexWrites(t, reader, state) {
							// A takeover record's subject ends in its record's own id.
							if strings.HasPrefix(subject, bus.Stream+" notifications.envoy.takeover.") {
								subject = subject[:strings.LastIndex(subject, ".")+1] + "<id>"
							}
							got[subject] += count
						}
						if want := emptyIndexBaseWrites(reader, state); !maps.Equal(got, want) {
							t.Fatalf("healthy empty-index writes of %s/%s differ from the merge base: got=%v want=%v", reader, state, got, want)
						}
					})
				}
			}
		})
	})
	for _, reader := range []string{"HTTP confirmed repeat", "HTTP cold repeat", "HTTP held echo", "held role forward", "kept walk", "own holder relay", "moved holder relay", "takeover copying", "Dispatch marked send", "edge relay"} {
		t.Run(reader, func(t *testing.T) {
			for _, phase := range []time.Duration{0, 59 * time.Minute, 61 * time.Minute} {
				t.Run(fmt.Sprintf("age-%dm", int(phase/time.Minute)), func(t *testing.T) {
					for _, state := range []string{"absence", "valid fact", "unrelated exact subject", "conflicting role", "conflicting sequence", "conflicting key", "conflicting event", "conflicting meaning", "malformed fact", "read failure", "another requested role", "KeptAt", "legacy late"} {
						t.Run(state, func(t *testing.T) { runIndexReader(t, reader, state, phase) })
					}
				})
			}
		})
	}
	t.Run("another listener recipient", func(t *testing.T) {
		rig, url := newLateForwardRig(t)
		const holder, role = "ses_index_recovery", "index-recovery"
		rig.gone(holder)
		rig.claim(rig.away, holder, role)
		body := keyedRoleMessage(t, role, crashSender, "the retained original")
		first := requireAnswered(t, "original publish", rig.send(rig.mux, http.MethodPost, "/v1/messages/publish", body), holder)
		original, err := rig.harness.client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(holder))
		if err != nil {
			t.Fatal(err)
		}
		indexFixture(t, rig.harness.client, rig.cfg().takeoverFaults, original, nil)
		other, routes := rig.listenerOn(url, "another-machine")
		second := requireAnswered(t, "retry on another listener", rig.send(routes, http.MethodPost, "/v1/messages/publish", body), holder)
		if second.EventID != first.EventID {
			t.Fatalf("recovery changed original event %s to %s", first.EventID, second.EventID)
		}
		stand := rig.relayed(holder, answerDone)
		got := framesOf(rig.throughMarker(stand, holder), "the retained original")
		if len(got) != 1 || got[0].item.EventID != first.EventID {
			t.Fatalf("recipient got %v, want original once", frameEvents(got))
		}
		rig.idle(*other.delivery, role)
	})
}

// emptyIndexBaseWrites is every write emptyIndexWrites (role_withdrawal_parity_test.go) stored
// at the merge base f6e969538d9747d457ad3cf40e39593b7e7e07c6, by stream and subject, with a
// takeover record's own id written <id>. The same file measured them there, overlaid on that
// checkout, so these are merge-base measurements, not a first head sample.
func emptyIndexBaseWrites(reader, state string) map[string]int {
	const old, next, role = "ses_parity_old", "ses_parity_new", "write-parity"
	stream := bus.Stream + " "
	agentOld, agentNext := stream+contracts.LegacyAgentSubject(old), stream+contracts.LegacyAgentSubject(next)
	kept, cursor := stream+bus.KeptRoleSubject(role), stream+bus.KeptRoleCursorSubject(role)
	interests, sessions := "KV_envoy_interests $KV.envoy_interests."+old, "KV_envoy_sessions $KV.envoy_sessions."+old
	switch reader {
	case "HTTP confirmed repeat", "HTTP cold repeat":
		if state == "legacy late" {
			return map[string]int{kept: 1}
		}
	case "kept walk":
		if state == "legacy late" {
			return map[string]int{agentOld: 1, cursor: 4, kept: 1}
		}
		return map[string]int{cursor: 2}
	case "own holder relay":
		return map[string]int{agentOld: 2, interests: 1, sessions: 1, "KV_envoy_roles $KV.envoy_roles." + role: 1}
	case "moved holder relay":
		return map[string]int{agentNext: 1, agentOld: 2, cursor: 2, kept: 1, interests: 1, sessions: 1}
	case "takeover copying":
		return map[string]int{agentNext: 1, cursor: 2, kept: 1, stream + "notifications.envoy.takeover." + role + "." + old + ".<id>": 1}
	}
	return map[string]int{}
}

func runIndexReader(t *testing.T, reader, state string, phase time.Duration) {
	t.Helper()
	rig := newCrashRig(t, func(s *crashRigSettings) {
		if reader == "edge relay" {
			s.edge = &edgeGrant{}
		}
	})
	const holder, next, role = "ses_index_reader", "ses_index_current", "index-reader"
	rig.gone(holder)
	rig.gone(next)
	setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
	rig.claim(rig.away, holder, role)
	message := "the matrix role event"
	body := keyedRoleMessage(t, role, crashSender, message)
	if reader == "HTTP held echo" {
		body = keyedRoleMessage(t, role, next, message)
	}
	var request listenerwire.PublishRequest
	if err := json.Unmarshal([]byte(body), &request); err != nil {
		t.Fatal(err)
	}
	item := contracts.MessageEnvelope(listenerMessage(request.MessageBody, contracts.ExpectsReply("")), request.Topic, bus.PublishDedupePrefix+request.IdempotencyKey)
	forward := roleForward{item: item, sessionID: holder}
	storedFrame := forward.forwarded()
	if reader == "Dispatch marked send" {
		item = contracts.AgentSendEnvelope(holder, "matrix-marked-key", contracts.Message{Source: "dispatch", Text: message})
		item.Role = role
		storedFrame = item
	}
	if state == "KeptAt" {
		at := contracts.NowMillis()
		storedFrame.KeptAt = &at
	}
	if state == "legacy late" {
		storedFrame.IssuedAt -= lateFrameAge.Milliseconds()
	}
	subject := contracts.LegacyAgentSubject(holder)
	msgID := forward.msgID(subject)
	if reader == "Dispatch marked send" {
		msgID = bus.ForwardMsgID(item.DedupeKey, subject)
	}
	ack, err := rig.cfg().client.PublishStoredAck(testwait.Context(t), subject, storedFrame, msgID)
	if err != nil {
		t.Fatal(err)
	}
	original, err := readStoredAt(testwait.Context(t), rig.cfg().client, subject, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if state != "KeptAt" && state != "legacy late" {
		prepareIndexState(t, rig, original, state)
	}
	ordinary := state == "absence" || state == "unrelated exact subject" || state == "KeptAt" || state == "legacy late"
	crossRoleRequest := state == "another requested role" && (strings.HasPrefix(reader, "HTTP ") || reader == "held role forward" || reader == "kept walk" || reader == "Dispatch marked send")
	bad := !ordinary && state != "valid fact" && (state != "another requested role" || crossRoleRequest)
	requestedRole := role
	if crossRoleRequest {
		requestedRole = "index-requested-other"
		rig.claim(rig.away, holder, requestedRole)
		var fields map[string]any
		if err := json.Unmarshal([]byte(body), &fields); err != nil {
			t.Fatal(err)
		}
		fields["topic"] = contracts.RoleTopicPrefix + requestedRole
		data, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		body = string(data)
	}
	rig.clock.advance(phase)
	recipient := holder
	if reader == "HTTP held echo" || reader == "moved holder relay" || reader == "takeover copying" {
		rig.claim(rig.away, next, role)
		recipient = next
	}
	ctx := testwait.Context(t)
	switch reader {
	case "HTTP confirmed repeat", "HTTP cold repeat", "HTTP held echo":
		mux := rig.mux
		if reader != "HTTP cold repeat" {
			rig.deps.confirmed.RecordStored(item.DedupeKey, holder, original.Sequence)
			rig.deps.confirmed.RecordForward(forwardRequest(item), holder, original.Sequence)
		} else {
			_, mux = rig.listenerOn(rig.url, "restarted-reader")
		}
		response := rig.send(mux, http.MethodPost, "/v1/messages/publish", body)
		if bad {
			requireIndexRefusal(t, response, state)
			return
		}
		if response.Code != http.StatusOK {
			t.Fatalf("actual HTTP reader answered %d %s", response.Code, response.Body.String())
		}
		if reader == "HTTP held echo" && ordinary {
			if len(rig.stored(contracts.LegacyAgentSubject(next))) != 0 {
				t.Fatal("healthy held echo added a new holder publication")
			}
			return
		}
	case "Dispatch marked send":
		response := indexMarkedSend(t, rig, holder, requestedRole, "matrix-marked-key")
		if bad {
			requireIndexRefusal(t, response, state)
			return
		}
		if response.Code != http.StatusOK {
			t.Fatalf("actual marked send answered %d %s", response.Code, response.Body.String())
		}
	case "held role forward":
		pending := item
		pending.Topic = contracts.RoleTopicPrefix + requestedRole
		if err := rig.lane.Publish(pending.Topic, mustJSON(t, pending)); err != nil {
			t.Fatal(err)
		}
		if err := rig.lane.FlushWithContext(ctx); err != nil {
			t.Fatal(err)
		}
		if bad {
			// The role lane holds an original whose withdrawal is unsettled, pinned and counted,
			// for another attempt (roleForwarder.finishStored): it neither confirms delivery nor
			// gives the message up, and the stop rule ends it if no attempt settles it.
			waitFor(t, "the core role forward to hold the unsettled original", func() bool {
				return len(linesIn(rig.harness.logs.String(), roleHeldLine, map[string]any{"event_id": pending.EventID})) > 0
			})
			if strings.Contains(rig.harness.logs.String(), `"msg":"listener role forwarded"`) || rig.cfg().roleForwards.outstanding() != 1 {
				t.Fatal("core lane accepted an unsettled original")
			}
			return
		}
		testwait.Eventually(t, "the core role forward to report its outcome", func() bool {
			return strings.Contains(rig.harness.logs.String(), `"msg":"listener role forwarded"`)
		})
		if !rig.cfg().roleForwards.wait(ctx) {
			t.Fatal("the real core lane did not finish")
		}
	case "kept walk":
		pending := item
		pending.Topic = contracts.RoleTopicPrefix + requestedRole
		kept, err := rig.cfg().client.PublishStoredAck(ctx, bus.KeptRoleSubject(requestedRole), pending, bus.KeptMsgID(pending.DedupeKey, requestedRole))
		if err != nil {
			t.Fatal(err)
		}
		// The phase ages the original, not the kept copy just stored: the walk judges that
		// copy's hour on the wall clock, while recovery's bound reads the rig's moved clock.
		if bad {
			// An unsettled walk fails and its handover waits out a pause on its clock, which
			// the rig never moves: the drain runs on a fake clock, and the row ends once the
			// handover returned or armed that pause.
			clk := clocktest.New(time.Now())
			held := rig.cfg()
			held.clock = clk
			handover, stop := context.WithCancel(ctx)
			ended := startDrain(handover, held, requestedRole, time.Now)
			end := endedOrPaused(t, clk, roleKeepDrainRetryPause, ended)
			stop()
			if end.paused {
				testwait.Receive(t, "the paused kept handover to end", ended)
			}
		} else if err := drainKeptRole(ctx, rig.cfg(), requestedRole, time.Now); err != nil {
			t.Fatalf("kept handover: %v", err)
		}
		cursor, err := rig.cfg().client.ReadKeptRoleCursor(ctx, requestedRole)
		if err != nil {
			t.Fatal(err)
		}
		if bad {
			if state != "another requested role" && cursor.Cursor.Kept >= kept.Sequence {
				t.Fatal("unsettled kept walk advanced its cursor")
			}
			return
		}
		if cursor.Cursor.Kept < kept.Sequence {
			t.Fatal("the kept walk did not finish the stored outcome")
		}
	case "takeover copying":
		records, err := rig.cfg().client.TakeoverRecords(ctx, role)
		if err != nil || len(records) != 1 {
			t.Fatalf("takeover records: %+v %v", records, err)
		}
		result, err := runTakeoverPass(ctx, rig.cfg(), records[0])
		if phase > takeoverRecordLife {
			// The record's life has ended on the moved clock: as on main, its pass finishes it
			// without reading a frame, so no fact or absence is read and nothing is copied.
			if err != nil {
				t.Fatalf("expired takeover record: %v", err)
			}
			stand := rig.relayed(recipient, answerDone)
			if got := framesOf(rig.throughMarker(stand, recipient), message); len(got) != 0 {
				t.Fatalf("an expired takeover record copied %v", frameEvents(got))
			}
			return
		}
		if bad {
			if err == nil || result.record.Record.Next > original.Sequence {
				t.Fatalf("unsettled takeover advanced: %+v %v", result.record, err)
			}
			return
		}
		if err != nil || result.record.Record.Next <= original.Sequence {
			t.Fatalf("recovered original held the takeover cursor: %+v %v", result.record, err)
		}
		runKeptRoleDrain(rig.cfg(), role)
	case "own holder relay", "moved holder relay", "edge relay":
		stand := rig.relayed(holder, answerDone)
		got := rig.throughHandover(stand, holder, role)
		if bad {
			if len(framesOf(got, message)) != 0 {
				t.Fatal("unsettled original reached the real recipient")
			}
			floor := testwait.Until(t, "the relay to process its marker acknowledgement", func() (uint64, bool) {
				info, err := rig.consumers.Info(ctx, holder)
				if err != nil {
					t.Fatal(err)
				}
				return info.AckFloor.Stream, info.NumAckPending <= 1
			})
			if floor >= original.Sequence {
				t.Fatal("unsettled original advanced the acknowledgement floor")
			}
			return
		}
		if recipient == holder {
			if frames := framesOf(got, message); len(frames) != 1 || frames[0].item.EventID != storedFrame.EventID {
				t.Fatalf("real relay delivered %v, want original once", frameEvents(frames))
			}
			awaitAcked(t, rig.consumers, holder, original.Sequence)
			return
		}
		rig.idle(rig.cfg(), role)
	}
	if ordinary && reader == "moved holder relay" && phase > roleKeepWindow {
		// The relay's kept copy is past its hour on the moved clock, so the walk ends it, as on
		// main, and the recipient receives nothing.
		stand := rig.relayed(recipient, answerDone)
		if got := framesOf(rig.throughMarker(stand, recipient), message); len(got) != 0 {
			t.Fatalf("an expired kept copy reached the recipient: %v", frameEvents(got))
		}
		return
	}
	if state == "legacy late" && (reader == "HTTP confirmed repeat" || reader == "HTTP cold repeat" || reader == "held role forward" || reader == "kept walk") {
		requireLegacyLateOutcome(t, rig, reader, role, recipient, message, original, storedFrame.EventID, phase)
		return
	}
	stand := rig.relayed(recipient, answerDone)
	got := framesOf(rig.throughMarker(stand, recipient), message)
	if len(got) != 1 || got[0].item.EventID != storedFrame.EventID {
		t.Fatalf("actual recipient got %v, want original %s once", frameEvents(got), storedFrame.EventID)
	}
}

// requireLegacyLateOutcome states the outcome at the sites that keep main's late-frame arbitration.
// Each withdraws the late original by keeping a copy of it on the role's kept lane
// (notifications.envoy.kept.role.<role>) and makes no past-withdrawn forward on the holder's agent
// subject: the HTTP confirmed and cold repeats and the role lane's held forward, whose duplicate of
// the late frame the carry judges as the publish route does (judgeStoredForward,
// forwardPastLateFrame), keep one copy, and the kept walk keeps one beside the row's own pending
// kept copy. The kept copy reaches the recipient beside the late original, event E twice, unless
// its kept hour has ended on the moved clock; the kept walk judges hours on the wall clock, so its
// copy is always delivered. The prompt-withdrawal writer keeps this outcome: it marks only a copy on
// the subject of a pinned holder with no session record, and a late frame keeps its existing
// arbitration, subject and behaviour at these sites. A change that alters it fails this row by
// name, and RD4/empty-index-write-parity compares the same writes with the merge base.
func requireLegacyLateOutcome(t *testing.T, rig *crashRig, reader, role, recipient, message string, original bus.StoredMessage, event string, phase time.Duration) {
	t.Helper()
	ofEvent := func(stored bus.StoredMessage) bool {
		frame, err := readRoleFrame(stored.Data)
		return err == nil && frame.envelope().EventID == event
	}
	kept, past := countStoredMatching(t, rig, bus.KeptRoleSubject(role), ofEvent), pastForwards(t, rig, original.Subject)
	wantKept := 1
	if reader == "kept walk" {
		wantKept = 2
	}
	if kept != wantKept || past != 0 {
		t.Fatalf("legacy late %s stored %d copies of event %s on %s and %d past-withdrawn copies on %s; main stores %d and none", reader, kept, event, bus.KeptRoleSubject(role), past, original.Subject, wantKept)
	}
	stand := rig.relayed(recipient, answerDone)
	got := framesOf(rig.throughMarker(stand, recipient), message)
	// The late original at its own sequence, then, while its kept hour lasts, the copy once at a
	// later sequence: event E twice.
	want := []string{event}
	if reader == "kept walk" || phase <= roleKeepWindow {
		want = append(want, event)
	}
	if !slices.Equal(relayedEventIDs(got), want) || got[0].seq != original.Sequence || (len(got) == 2 && got[1].seq <= original.Sequence) {
		t.Fatalf("legacy late %s delivered %v; main delivers event %s %d times, first at the original's sequence %d", reader, frameEvents(got), event, len(want), original.Sequence)
	}
}

func prepareIndexState(t *testing.T, rig *crashRig, original bus.StoredMessage, state string) {
	t.Helper()
	switch state {
	case "absence":
	case "read failure":
		setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }, withdrawalRead: func(string, uint64) error { return errors.New("the withdrawal read did not answer") }})
	case "malformed fact":
		frame, _ := readRoleFrame(original.Data)
		subject, _ := withdrawalIndexSubject(frame.role, original.Sequence)
		if _, err := rig.harness.client.PublishRetained(testwait.Context(t), subject, []byte("{"), "malformed-fixture"); err != nil {
			t.Fatal(err)
		}
	case "unrelated exact subject":
		other := original
		frame, _ := readRoleFrame(original.Data)
		item := frame.envelope()
		item.Topic = contracts.RoleTopicPrefix + "another-role"
		other.Data = mustJSON(t, item)
		indexFixture(t, rig.harness.client, rig.cfg().takeoverFaults, other, nil)
	default:
		indexFixture(t, rig.harness.client, rig.cfg().takeoverFaults, original, func(fact *withdrawalFact) {
			switch state {
			case "conflicting role":
				fact.Role = "another-role"
			case "conflicting sequence":
				fact.FrameSequence++
			case "conflicting key":
				fact.DedupeKey += "-other"
			case "conflicting event":
				fact.EventID = id.New()
			case "conflicting meaning":
				fact.Kind = "copied"
			}
		})
	}
}

func requireIndexRefusal(t *testing.T, response *httptest.ResponseRecorder, state string) {
	t.Helper()
	if state == "another requested role" {
		if response.Code != http.StatusConflict {
			t.Fatalf("valid fact for another requested role answered %d %s, want 409", response.Code, response.Body.String())
		}
		return
	}
	requireIndexUnavailable(t, response)
}

func requireIndexUnavailable(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	var body listenerwire.APIError
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusServiceUnavailable || body.Code != listenerwire.CodeMaybeStored {
		t.Fatalf("unsettled withdrawal answered %d %s, want 503 maybe_stored", response.Code, response.Body.String())
	}
}
