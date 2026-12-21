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

// indexOriginal is indexOriginalKeptFor with the default keep, which writes no keep headers.
func indexOriginal(t *testing.T, client *bus.Client, holder, role string) (contracts.Envelope, bus.StoredMessage) {
	t.Helper()
	return indexOriginalKeptFor(t, client, holder, role, 0)
}

// indexOriginalKeptFor stores a new role frame on holder's agent subject as the role lane forwards
// it (roleForward.forwarded and msgID), with the keep headers of a send that asked for keepFor
// (bus.KeepFor, none for zero), and returns the forwarded envelope and the record the stream holds.
func indexOriginalKeptFor(t *testing.T, client *bus.Client, holder, role string, keepFor time.Duration) (contracts.Envelope, bus.StoredMessage) {
	t.Helper()
	item := newEnvelope("agent", contracts.RoleTopicPrefix+role, "an indexed role frame")
	item.DedupeKey = bus.PublishDedupePrefix + id.New()
	keep := bus.KeepFor(keepFor, item.DedupeKey)
	forward := roleForward{item: item, sessionID: holder}
	subject := contracts.LegacyAgentSubject(holder)
	ack, err := client.PublishStoredAckKeptFor(testwait.Context(t), subject, forward.forwarded(), forward.msgID(subject), keep)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := readStoredAt(testwait.Context(t), client, subject, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Keep != keep {
		t.Fatalf("the original on %s keeps %+v, want %+v", subject, stored.Keep, keep)
	}
	return forward.forwarded(), stored
}

func TestEveryRoleFrameReaderHonorsTheWithdrawalIndex(t *testing.T) {
	t.Parallel()
	runWithdrawalRecoveryCases(t)
	runWithdrawalRecoveryInvariants(t)
	runKeptWithdrawalReceipts(t)
	runMismatchedWithdrawalWinners(t)
	runRecoveryVerdicts(t)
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
// at the measured commit, by stream and subject, with a takeover record's own id written <id>.
// Measured commit: 69dae6245ca1d8b91d10e078379e7af1e5d15a22.
// Three agreeing runs measured all 27 rows there with the parity/observer/proxy overlays
// (role_withdrawal_parity_test.go, role_withdrawal_observer_test.go, internal/testnats/proxy.go)
// and fixture-only teardown overlays (role_takeover_crash_rig_test.go,
// role_late_forward_helpers_test.go). No product file was replaced. These are merge-base
// measurements, not a first head sample, with one exception: the held role forward's legacy-late
// row. The merge base's lane made no late-site check, so it measured nothing there; the carried
// lane keeps one (forwardPastLateFrame), whose writes the row names.
func emptyIndexBaseWrites(reader, state string) map[string]int {
	const old, next, role = "ses_parity_old", "ses_parity_new", "write-parity"
	stream := bus.Stream + " "
	agentOld, agentNext := stream+contracts.LegacyAgentSubject(old), stream+contracts.LegacyAgentSubject(next)
	kept, cursor := stream+bus.KeptRoleSubject(role), stream+bus.KeptRoleCursorSubject(role)
	interests, sessions := "KV_envoy_interests $KV.envoy_interests."+old, "KV_envoy_sessions $KV.envoy_sessions."+old
	switch reader {
	case "HTTP confirmed repeat", "HTTP cold repeat":
		if state == "legacy late" {
			return map[string]int{agentOld: 1, cursor: 2, kept: 1}
		}
	case "held role forward":
		if state == "legacy late" {
			return map[string]int{
				// The takeover copy of the late frame under its arbitration id (takenFrameMsgID):
				// keepTakenRoleFrame in lateFrameWithdrawn (role_forward_retry.go), which the
				// lane's judgeStoredForward reaches through forwardPastLateFrame (role_keep.go).
				kept: 1,
				// The kept drain that copy starts (startHandover in lateFrameWithdrawn): the
				// walk's forward of the copy to the holder its claim names (walkKeptRole's
				// forwardAndWait, role_keep.go) and its two writes of the role's drain cursor
				// (roleKeepLaneCursor.write, role_keep.go), as the HTTP repeats' legacy-late rows
				// count them.
				agentOld: 1,
				cursor:   2,
			}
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
	item := publishedEnvelope(t, body)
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
		body = withRoleTopic(t, body, requestedRole)
	}
	rig.clock.advance(phase)
	recipient := holder
	if reader == "HTTP held echo" || reader == "moved holder relay" || reader == "takeover copying" {
		rig.claim(rig.away, next, role)
		recipient = next
	}
	ctx := testwait.Context(t)
	readerCfg := rig.cfg()
	switch reader {
	case "HTTP confirmed repeat", "HTTP cold repeat", "HTTP held echo":
		mux := rig.mux
		if reader != "HTTP cold repeat" {
			rig.deps.confirmed.RecordStored(item.DedupeKey, holder, original.Sequence)
			rig.deps.confirmed.RecordForward(forwardRequest(item), holder, original.Sequence)
		} else {
			var restarted *listenerDeps
			restarted, mux = rig.listenerOn(rig.url, "restarted-reader")
			readerCfg = *restarted.delivery
		}
		response := rig.send(mux, http.MethodPost, "/v1/messages/publish", body)
		if bad {
			requireIndexRefusal(t, response, state)
			return
		}
		if reader == "HTTP held echo" && state == "valid fact" {
			if !contracts.DedupeKeyNamesTheUpstreamEvent(item) {
				t.Fatal("held-echo retry requires a key that names the upstream event")
			}
			requireIndexUnavailable(t, response)
			previous := rig.relayed(holder, answerDone)
			if got := framesOf(rig.throughMarker(previous, holder), message); len(got) != 0 {
				t.Fatalf("withdrawn original reached its previous holder: %v", frameEvents(got))
			}
			if floor := processedAckFloor(t, rig, holder); floor >= original.Sequence {
				t.Fatalf("echo refusal acknowledged the original: floor=%d original=%d", floor, original.Sequence)
			}
			if got := rig.stored(contracts.LegacyAgentSubject(next)); len(got) != 0 {
				t.Fatalf("echo refusal stored replacement copies: %+v", got)
			}
			if got := rig.kept(role); len(got) != 0 {
				t.Fatalf("echo refusal stored kept copies: %v", got)
			}

			const target = "ses_index_recovered"
			rig.gone(target)
			rig.claim(rig.away, target, role)
			answer := requireAnswered(t, "eligible held-echo retry", rig.send(mux, http.MethodPost, "/v1/messages/publish", body), target)
			if answer.EventID == "" {
				t.Fatal("eligible held-echo retry answered no canonical event")
			}
			targetSubject := contracts.LegacyAgentSubject(target)
			stored := rig.stored(targetSubject)
			if len(stored) != 1 || stored[0].item.EventID != answer.EventID {
				t.Fatalf("recovery stored %+v, want canonical event %s once", stored, answer.EventID)
			}
			if stored[0].item.Payload != storedFrame.Payload || stored[0].item.PayloadSummary != storedFrame.PayloadSummary {
				t.Fatal("recovery changed the original message meaning")
			}
			actual, err := readStoredAt(ctx, rig.cfg().client, targetSubject, stored[0].seq)
			if err != nil {
				t.Fatal(err)
			}
			expected := roleForward{item: item, sessionID: target}
			if err := validateRoleWinner(roleStoredFrame{frame: stored[0].item, stored: actual}, expected.forwarded(), targetSubject, expected.msgID(targetSubject), role); err != nil {
				t.Fatalf("stored replacement is not the validated winner: %v", err)
			}
			stand := rig.relayed(target, answerDone)
			got := framesOf(rig.throughMarker(stand, target), message)
			if len(got) != 1 || got[0].item.EventID != answer.EventID {
				t.Fatalf("actual recipient got %v, want canonical event %s once", frameEvents(got), answer.EventID)
			}
			// Restart at the unchanged ack floor; the held retry clock need not move.
			rig.register(rig.mux, holder, "epoch-2")
			if got := framesOf(rig.throughMarker(previous, holder), message); len(got) != 0 {
				t.Fatalf("settled original reached its previous holder: %v", frameEvents(got))
			}
			awaitAcked(t, rig.consumers, holder, original.Sequence)
			if lateAcceptanceCell(reader, state, phase) {
				// The previous holder's relay recovered the original once back: its forward met the
				// eligible retry's forward, stored late, as its duplicate, so the copy check stored
				// that winner's takeover copy, which the kept walk forwards to target as well.
				got = append(got, framesOf(rig.throughHandover(stand, target, role), message)...)
				requireDeliveries(t, target, got, answer.EventID, 1, 2)
				if copies := arbitrationCopies(t, rig, role, stored[0].item, stored[0].seq); copies != 1 {
					t.Fatalf("role %s's kept lanes hold %d arbitration copies of the late winner at %d on %s's subject, want one", role, copies, stored[0].seq, target)
				}
				return
			}
			copies := 0
			for _, stored := range rig.stored(targetSubject) {
				// throughMarker stores a separate direct message beside the role copy.
				if stored.item.Topic == targetSubject && stored.item.PayloadSummary == "a marker to "+target {
					continue
				}
				copies++
				if stored.item.EventID != answer.EventID {
					t.Fatalf("recovery stored event %s after acknowledgement, want canonical event %s", stored.item.EventID, answer.EventID)
				}
			}
			if copies != 1 {
				t.Fatalf("recovery left %d stored copies after acknowledgement, want canonical event %s once", copies, answer.EventID)
			}
			if got := rig.kept(role); len(got) != 0 {
				t.Fatalf("recovery stored kept copies after acknowledgement: %v", got)
			}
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
		waitFor(t, "the core role forward to end forwarded or be held", func() bool {
			logs := rig.harness.logs.String()
			return strings.Contains(logs, `"msg":"listener role forwarded"`) || len(linesIn(logs, roleHeldLine, map[string]any{"event_id": pending.EventID})) > 0
		})
		if !strings.Contains(rig.harness.logs.String(), `"msg":"listener role forwarded"`) {
			t.Fatal("the healthy core lane forward did not end forwarded")
		}
		if !rig.cfg().roleForwards.wait(ctx) {
			t.Fatal("the core role forward did not finish")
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
			// The record's life has ended on the moved clock: as at the merge base, its pass
			// finishes it without reading a frame, so no fact or absence is read and nothing is
			// copied.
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
		runKeptRoleDrain(ctx, rig.cfg(), role)
	case "own holder relay", "moved holder relay", "edge relay":
		stand := rig.relayed(holder, answerDone)
		got := rig.throughHandover(stand, holder, role)
		if bad {
			if len(framesOf(got, message)) != 0 {
				t.Fatal("unsettled original reached the real recipient")
			}
			if floor := processedAckFloor(t, rig, holder); floor >= original.Sequence {
				t.Fatal("unsettled original advanced the acknowledgement floor")
			}
			return
		}
		if recipient == holder {
			if lateAcceptanceCell(reader, state, phase) {
				requireLateAcceptanceCell(t, rig, reader, role, holder, message, original, framesOf(got, message))
				return
			}
			if frames := framesOf(got, message); len(frames) != 1 || frames[0].item.EventID != storedFrame.EventID {
				t.Fatalf("real relay delivered %v, want original once", frameEvents(frames))
			}
			awaitAcked(t, rig.consumers, holder, original.Sequence)
			return
		}
		rig.idle(rig.cfg(), role)
	}
	if ordinary && reader == "moved holder relay" && phase > roleKeepWindow {
		// The relay's kept copy is past its hour on the moved clock, so the walk ends it, as at
		// the merge base, and the recipient receives nothing.
		stand := rig.relayed(recipient, answerDone)
		if got := framesOf(rig.throughMarker(stand, recipient), message); len(got) != 0 {
			t.Fatalf("an expired kept copy reached the recipient: %v", frameEvents(got))
		}
		return
	}
	if state == "legacy late" && (reader == "HTTP confirmed repeat" || reader == "HTTP cold repeat" || reader == "held role forward" || reader == "kept walk") {
		requireLegacyLateOutcome(t, rig, readerCfg, reader, role, recipient, message, original, storedFrame.EventID, phase)
		return
	}
	stand := rig.relayed(recipient, answerDone)
	if lateAcceptanceCell(reader, state, phase) {
		requireLateAcceptanceCell(t, rig, reader, role, recipient, message, original, framesOf(rig.throughHandover(stand, recipient, role), message))
		return
	}
	got := framesOf(rig.throughMarker(stand, recipient), message)
	if len(got) != 1 || got[0].item.EventID != storedFrame.EventID {
		t.Fatalf("actual recipient got %v, want original %s once", frameEvents(got), storedFrame.EventID)
	}
}

// lateAcceptanceCell reports whether the cell of reader at phase with state is one of the 24 in
// which recovery accepts a replacement the stream stored late, so that its copy check runs: the 59-
// and 61-minute cells with a valid fact at every reader but the cold repeat, whose restarted listener
// stores no late replacement, and takeover copying at 61 minutes, which returns before recovery;
// and those with another role's fact at the three relays and at takeover copying at 59 minutes.
func lateAcceptanceCell(reader, state string, phase time.Duration) bool {
	if phase != 59*time.Minute && phase != 61*time.Minute {
		return false
	}
	switch state {
	case "valid fact":
		return reader != "HTTP cold repeat" && (reader != "takeover copying" || phase == 59*time.Minute)
	case "another requested role":
		switch reader {
		case "own holder relay", "moved holder relay", "edge relay":
			return true
		case "takeover copying":
			return phase == 59*time.Minute
		}
	}
	return false
}

// requireLateAcceptanceCell states a late-acceptance cell's outcome from got, what recipient received
// of message. In a non-edge cell the replacement recovery accepted on recipient's subject has one
// arbitration copy, and recipient receives the message once or twice, each time under that
// replacement's event id; the kept walk's cells keep their own kept copy beside that one. In an edge
// cell, whose recovery stores no copy, recipient receives the replacement once and the original stays
// unacknowledged.
func requireLateAcceptanceCell(t *testing.T, rig *crashRig, reader, role, recipient, message string, original bus.StoredMessage, got []relayedFrame) {
	t.Helper()
	accepted, found := replacementAfter(t, rig, contracts.LegacyAgentSubject(recipient), message, original.Sequence)
	if !found {
		t.Fatalf("%s's subject holds no replacement of the original at %d", recipient, original.Sequence)
	}
	if reader == "edge relay" {
		requireDeliveries(t, recipient, got, accepted.item.EventID, 1, 1)
		if floor := processedAckFloor(t, rig, recipient); floor >= original.Sequence {
			t.Fatalf("an edge recovery of a late replacement acknowledged the original: floor=%d original=%d", floor, original.Sequence)
		}
		return
	}
	requireDeliveries(t, recipient, got, accepted.item.EventID, 1, 2)
	if copies := arbitrationCopies(t, rig, role, accepted.item, accepted.seq); copies != 1 {
		t.Fatalf("role %s's kept lanes hold %d arbitration copies of the late replacement recovery accepted at %d on %s's subject, want one", role, copies, accepted.seq, recipient)
	}
	if reader != "kept walk" {
		return
	}
	keptCopies := countStoredMatching(t, rig.harness.client, bus.KeptRoleSubject(role), func(stored bus.StoredMessage) bool {
		frame, err := readRoleFrame(stored.Data)
		if err != nil {
			return false
		}
		item := frame.envelope()
		return item.EventID == accepted.item.EventID && !isWithdrawnFrame(item.DedupeKey, stored.MsgID, role)
	})
	if keptCopies != 2 {
		t.Fatalf("role %s's kept lane holds %d copies of event %s, want the walk's own and the arbitration copy", role, keptCopies, accepted.item.EventID)
	}
}

// requireLegacyLateOutcome states the outcome at the sites that keep the merge base's late-frame
// arbitration. Each withdraws the late original by keeping a copy of it on the role's kept lane
// (notifications.envoy.kept.role.<role>) and makes no past-withdrawn forward on the holder's agent
// subject: the HTTP confirmed and cold repeats and the role lane's held forward, whose duplicate of
// the late frame the carried lane judges as the publish route does (judgeStoredForward,
// forwardPastLateFrame), keep one copy, and the kept walk keeps one beside the row's own pending
// kept copy. The kept copy reaches the recipient beside the late original, event E twice, unless
// its kept hour has ended on the moved clock; the kept walk judges hours on the wall clock, so its
// copy is always delivered. A change to this outcome fails this row by name, and
// RD4/empty-index-write-parity compares the same writes with the merge base.
func requireLegacyLateOutcome(t *testing.T, rig *crashRig, cfg listenerDeliveryHandlerConfig, reader, role, recipient, message string, original bus.StoredMessage, event string, phase time.Duration) {
	t.Helper()
	rig.idle(cfg, role)
	ofEvent := func(stored bus.StoredMessage) bool {
		frame, err := readRoleFrame(stored.Data)
		return err == nil && frame.envelope().EventID == event
	}
	kept, past := countStoredMatching(t, rig.harness.client, bus.KeptRoleSubject(role), ofEvent), pastForwards(t, rig, original.Subject)
	wantKept := 1
	if reader == "kept walk" {
		wantKept = 2
	}
	if kept != wantKept || past != 0 {
		t.Fatalf("legacy late %s stored %d copies of event %s on %s and %d past-withdrawn copies on %s; the merge base stores %d and none", reader, kept, event, bus.KeptRoleSubject(role), past, original.Subject, wantKept)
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
		t.Fatalf("legacy late %s delivered %v; the merge base delivers event %s %d times, first at the original's sequence %d", reader, frameEvents(got), event, len(want), original.Sequence)
	}
}

// processedAckFloor waits until session's consumer has at most one frame pending, the relay's
// marker, and returns its acknowledgement floor: the floor every frame before the marker left.
func processedAckFloor(t *testing.T, rig *crashRig, session string) uint64 {
	t.Helper()
	return testwait.Until(t, "the relay to process its marker acknowledgement", func() (uint64, bool) {
		info, err := rig.consumers.Info(testwait.Context(t), session)
		if err != nil {
			t.Fatal(err)
		}
		return info.AckFloor.Stream, info.NumAckPending <= 1
	})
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
