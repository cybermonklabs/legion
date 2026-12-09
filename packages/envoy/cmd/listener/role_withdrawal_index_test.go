package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// indexFixture writes metadata as a fixture, never through a production withdrawal writer. hooks
// are the listener's own store-time seam where a rig instruments it (takeoverFaultHooks.storedAt),
// so the fact records the store time the reader under that rig actually reads; production sets no
// seam, where this is the stream's own time.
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
	item.DedupeKey = contracts.RoleForwardDedupePrefix + item.DedupeKey
	subject := contracts.LegacyAgentSubject(holder)
	ack, err := client.PublishStoredAck(testwait.Context(t), subject, item, bus.ForwardMsgID(item.DedupeKey, subject))
	if err != nil {
		t.Fatal(err)
	}
	stored, err := readStoredAt(testwait.Context(t), client, subject, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	return item, stored
}

func TestEveryRoleFrameReaderHonorsTheWithdrawalIndex(t *testing.T) {
	for _, reader := range []string{"HTTP confirmed repeat", "HTTP cold repeat", "HTTP held echo", "held role forward", "kept walk", "own holder relay", "moved holder relay", "takeover copying", "Dispatch marked send", "edge relay"} {
		t.Run(reader, func(t *testing.T) {
			for _, state := range []string{"absence", "valid fact", "unrelated exact subject", "conflicting role", "conflicting sequence", "conflicting key", "conflicting event", "conflicting meaning", "malformed fact", "read failure"} {
				t.Run(state, func(t *testing.T) {
					rig := newCrashRig(t)
					const holder = "ses_index_reader"
					role := "index-" + id.New()
					rig.gone(holder)
					setTakeoverFaults(t, rig.cfg(), takeoverFaultSet{skipClaimHandover: func(string) bool { return true }})
					rig.claim(rig.away, holder, role)
					item, original := indexOriginal(t, rig.harness.client, holder, role)
					if reader == "Dispatch marked send" {
						item.Role, item.Topic = role, original.Subject
						item.DedupeKey += "-marked"
						ack, err := rig.harness.client.PublishStoredAck(testwait.Context(t), original.Subject, item, bus.ForwardMsgID(item.DedupeKey, original.Subject))
						if err != nil {
							t.Fatal(err)
						}
						original, err = readStoredAt(testwait.Context(t), rig.harness.client, original.Subject, ack.Sequence)
						if err != nil {
							t.Fatal(err)
						}
					}
					prepareIndexState(t, rig, original, state)
					ordinary := state == "absence" || state == "unrelated exact subject"
					ctx := testwait.Context(t)
					cfg := rig.cfg()
					subject := original.Subject
					switch reader {
					case "HTTP confirmed repeat", "HTTP cold repeat", "HTTP held echo":
						asked := item
						asked.DedupeKey = strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
						asked.EventID = id.New()
						recorder := httptest.NewRecorder()
						record := &requestRecord{logger: cfg.logger, line: "listener publish", laneKey: "topic", item: &asked}
						send := &roleSend{w: recorder, record: record, d: rig.deps, ctx: ctx, item: asked, role: role, holder: holder, arrived: cfg.now()}
						if reader == "HTTP held echo" {
							send.holder = "ses_index_explicit_recipient_differs"
							rig.gone(send.holder)
							rig.claim(rig.away, send.holder, role)
							send.deliveredHeld(ctx, holder, original.Sequence, sendSkipped)
							if ordinary && recorder.Code != http.StatusOK {
								t.Fatalf("ordinary held echo answered %d: %s", recorder.Code, recorder.Body.String())
							}
							if state == "valid fact" && len(rig.stored(contracts.LegacyAgentSubject(send.holder))) != 1 {
								t.Fatal("held echo did not recover to the explicit current recipient")
							}
						} else if reader == "HTTP confirmed repeat" {
							rig.deps.confirmed.RecordStored(asked.DedupeKey, holder, original.Sequence)
							entry, err := rig.harness.sessions.Refresh(ctx, holder)
							if err != nil {
								t.Fatal(err)
							}
							answered := send.settledBeforeForward(ctx, entry)
							if ordinary && !answered {
								t.Fatal("confirmed ordinary repeat was not answered")
							}
							if state == "valid fact" && answered {
								t.Fatal("withdrawn confirmed repeat was accepted without recovery")
							}
						} else {
							ack, err := cfg.forwardAndWait(subject, item, bus.ForwardMsgID(item.DedupeKey, subject), roleForwardBound())
							if err != nil || !ack.Duplicate {
								t.Fatalf("cold repeat did not meet the original: %+v %v", ack, err)
							}
							_, withdrawn, answered := send.standing(ctx, ack.Sequence)
							if ordinary && (withdrawn || answered) {
								t.Fatal("ordinary cold duplicate did not stand")
							}
							if state == "valid fact" && (!withdrawn || answered) {
								t.Fatal("withdrawn cold duplicate was accepted without recovery")
							}
						}
						if !ordinary && state != "valid fact" {
							requireIndexUnavailable(t, recorder)
						}
					case "held role forward":
						forward := roleForward{item: item, sessionID: holder}
						forward.item.DedupeKey = strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)
						err := acknowledgedRoleForward(ctx, cfg, forward, bus.StoredAck{Sequence: original.Sequence, Duplicate: true})
						if ordinary && err != nil {
							t.Fatal(err)
						}
						if state == "valid fact" {
							if err != nil {
								t.Fatal(err)
							}
							if got := pastForwards(t, rig, subject); got != 1 {
								t.Fatalf("withdrawn held forward stored %d replacement forwards, want 1", got)
							}
						} else if !ordinary && err == nil {
							t.Fatal("unsettled held forward was accepted")
						}
					case "kept walk":
						err := forwardPastLateFrame(ctx, cfg, role, subject, item, bus.ForwardMsgID(item.DedupeKey, subject), original.Sequence)
						if ordinary && err != nil {
							t.Fatal(err)
						}
						if state == "valid fact" {
							if err != nil {
								t.Fatal(err)
							}
							if got := pastForwards(t, rig, subject); got != 1 {
								t.Fatalf("withdrawn kept forward stored %d replacement forwards, want 1", got)
							}
						} else if !ordinary && err == nil {
							t.Fatal("unsettled kept forward advanced as delivered")
						}
					case "own holder relay", "moved holder relay", "edge relay":
						relays := &sessionRelays{cfg: cfg, logger: cfg.logger}
						if reader == "edge relay" {
							relays.cfg.edge = &edgeGrant{}
						}
						if reader == "moved holder relay" {
							if _, err := rig.harness.registry.Remove(ctx, holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}); err != nil {
								t.Fatal(err)
							}
						}
						pull, err := rig.consumers.Pull(ctx, holder)
						if err != nil {
							t.Fatal(err)
						}
						defer pull.Release()
						msg, err := pull.Next(ctx)
						if err != nil {
							t.Fatal(err)
						}
						if msg.StreamSeq != original.Sequence {
							t.Fatalf("consumer delivered %d, want original %d", msg.StreamSeq, original.Sequence)
						}
						taken := relays.takeOverFrame(ctx, holder, msg)
						if ordinary && reader != "moved holder relay" && taken {
							t.Fatal("ordinary own-holder frame was withheld")
						}
						if !ordinary {
							if !taken {
								t.Fatal("withdrawn or unsettled original passed the relay shortcut")
							}
							info, err := rig.consumers.Info(ctx, holder)
							if err != nil {
								t.Fatal(err)
							}
							if info.AckFloor.Stream >= original.Sequence {
								t.Fatalf("index fact alone advanced the consumer floor through %d", original.Sequence)
							}
						}
					case "takeover copying":
						if _, err := rig.harness.registry.Remove(ctx, holder, []string{contracts.RoleTopicPrefix + role}, store.RoleReleaseAuthority{Force: true}); err != nil {
							t.Fatal(err)
						}
						if err := publishTakeover(ctx, cfg, role, holder); err != nil {
							t.Fatal(err)
						}
						records, err := cfg.client.TakeoverRecords(ctx, role)
						if err != nil || len(records) != 1 {
							t.Fatalf("takeover records: %+v %v", records, err)
						}
						result, err := runTakeoverPass(ctx, cfg, records[0])
						if ordinary && err != nil {
							t.Fatal(err)
						}
						if !ordinary && (err == nil || result.record.Record.Next > original.Sequence) {
							t.Fatalf("index fact alone advanced takeover: next=%d err=%v", result.record.Record.Next, err)
						}
					case "Dispatch marked send":
						// This uses publishHeld's actual marked-send acceptance hook, with the
						// stored frame's explicit role rather than a pending request's role.
						pending := item
						pending.EventID = id.New()
						pending.Topic = original.Subject
						_, err := publishHeld(ctx, cfg.client, func(context.Context, contracts.Envelope) (bus.StoredAck, error) {
							return bus.StoredAck{Sequence: original.Sequence, Duplicate: true}, nil
						}, &requestRecord{}, requestSender{}, &pending, func(held contracts.Envelope, seq uint64, at time.Time) error {
							return settleRoleStoredCopy(ctx, cfg, held, seq, at, role, original.Subject, holder)
						})
						if ordinary && err != nil {
							t.Fatal(err)
						}
						if state == "valid fact" {
							if err != nil {
								t.Fatal(err)
							}
							if got := pastForwards(t, rig, subject); got != 1 {
								t.Fatalf("marked HTTP recovery stored %d replacement frames, want 1", got)
							}
						} else if !ordinary && err == nil {
							t.Fatal("marked HTTP send accepted an unsettled stored frame")
						}
					}
				})
			}
		})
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
		other.Data, _ = json.Marshal(item)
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

func requireIndexUnavailable(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	var body listenerwire.APIError
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || response.Code != http.StatusServiceUnavailable || body.Code != listenerwire.CodeMaybeStored {
		t.Fatalf("unsettled withdrawal answered %d %s, want 503 maybe_stored", response.Code, response.Body.String())
	}
}

func TestAnIndexedPromptRetryRecoversTheOriginalEventOnAnotherListener(t *testing.T) {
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
	if got := pastForwards(t, rig, original.Subject); got != 1 {
		t.Fatalf("recovery stored %d replacements, want 1", got)
	}
	stand := startSessionStandIn(t, rig.url, holder, answerDone)
	rig.register(rig.mux, holder, "epoch-2")
	got := rig.throughMarker(stand, holder)
	if frames := framesOf(got, "the retained original"); len(frames) != 1 || frames[0].item.EventID != first.EventID {
		t.Fatalf("recipient got events %v, want original once", frameEvents(frames))
	}
	rig.idle(*other.delivery, role)
}
