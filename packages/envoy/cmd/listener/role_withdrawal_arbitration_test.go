package main

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWithdrawalIndexAndTakeoverCopyArbitrateOneStoredOutcome(t *testing.T) {
	t.Parallel()
	runForeignWithdrawalReceipt(t)
	for _, first := range []string{"mark first", "copy first", "lost acknowledgement then restart", "another listener retries"} {
		t.Run(first, func(t *testing.T) {
			rig := newCrashRig(t)
			const role, holder = "index-arbitration", "ses_index_arbitration"
			item, original := indexOriginal(t, rig.harness.client, holder, role)
			cfg := rig.cfg()
			mark := func() bus.StoredAck { return indexFixture(t, rig.harness.client, cfg.takeoverFaults, original, nil) }
			copy := func() bus.StoredAck {
				ack, err := keepTakenRoleFrame(testwait.Context(t), cfg, role, item, original.Sequence, original.Keep)
				if err != nil {
					t.Fatal(err)
				}
				return ack
			}
			var winner, loser bus.StoredAck
			if first == "lost acknowledgement then restart" {
				proxy := testnats.StartProxy(t, rig.url)
				sender, err := bus.Connect([]string{proxy.URL()}, heldClient(t)...)
				if err != nil {
					t.Fatal(err)
				}
				defer sender.Close()
				fact, err := withdrawalFactOf(item, role, original.Sequence, original.Time)
				if err != nil {
					t.Fatal(err)
				}
				data, err := json.Marshal(fact)
				if err != nil {
					t.Fatal(err)
				}
				subject, _ := withdrawalIndexSubject(role, original.Sequence)
				proxy.FreezeServerReplies()
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				returned := make(chan error, 1)
				go func() {
					_, err := sender.PublishRetained(ctx, subject, data, withdrawalFactMsgID(fact))
					returned <- err
				}()
				testwait.Until(t, "the actual fact to store while its acknowledgement is withheld", func() (uint64, bool) {
					stored, found, err := rig.harness.client.ExactStoredMessage(testwait.Context(t), subject)
					if err != nil {
						t.Fatal(err)
					}
					winner.Sequence = stored.Sequence
					return stored.Sequence, found
				})
				cancel()
				if err := testwait.Receive(t, "the mark sender to end without its acknowledgement", returned); err == nil {
					t.Fatal("the lost-ack fixture delivered the acknowledgement")
				}
				proxy.Cut()
				loser = copy()
			} else if first == "copy first" {
				winner, loser = copy(), mark()
			} else {
				winner, loser = mark(), copy()
			}
			if winner.Duplicate || !loser.Duplicate || loser.Sequence != winner.Sequence {
				t.Fatalf("arbitration stored two outcomes: winner=%+v loser=%+v", winner, loser)
			}
			if first == "lost acknowledgement then restart" || first == "another listener retries" {
				other, err := bus.Connect([]string{rig.url}, heldClient(t)...)
				if err != nil {
					t.Fatal(err)
				}
				defer other.Close()
				cfg.client = other
				cfg.keepPublish = other.PublishStoredAckKeptFor
				if again := copy(); !again.Duplicate || again.Sequence != winner.Sequence {
					t.Fatalf("restart changed the winning outcome: %+v", again)
				}
			}
			outcome := takenRoleFrameOutcome(testwait.Context(t), cfg, role, roleStoredFrame{frame: item, stored: original}, loser)
			if first == "copy first" && outcome != nil {
				t.Fatalf("copied frame became withdrawal: %v", outcome)
			}
			if first != "copy first" && outcome == nil {
				t.Fatal("index-winning acknowledgement was accepted as replacement delivery")
			}
			info, err := cfg.client.JS().StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			if info.Config.MaxAge < info.Config.Duplicates || info.Config.Duplicates != contracts.DeliveryDuplicateWindow || info.Config.Discard != nats.DiscardNew || info.Config.AllowMsgTTL {
				t.Fatalf("actual server retention cannot preserve arbitration: %+v", info.Config)
			}
			stored, err := cfg.client.JS().GetMsg(bus.Stream, winner.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			if ttl := stored.Header.Get("Nats-TTL"); ttl != "" {
				t.Fatalf("arbitration record has shorter TTL %q", ttl)
			}
			walk, err := walkKeptCopies(testwait.Context(t), cfg.client, 1, info.State.LastSeq)
			if err != nil {
				t.Fatal(err)
			}
			if first != "copy first" && walk.copies != 0 {
				t.Fatalf("one-hour copy walk selected %d index records", walk.copies)
			}
			// Run the purge's actual subject classifier, not a duplicate Go predicate.
			query := exec.CommandContext(testwait.Context(t), "jq", "-n", "--arg", "subject", withdrawalIndexPrefix+role+".1", "include \"legacy-subjects-gate-forms\"; $subject | old_form", "-L", "../../scripts/lib")
			out, err := query.CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != "false" {
				t.Fatalf("legacy purge selects the index subtree: %s %v", out, err)
			}
		})
	}
	// A 2-hour original's copy goes to its role's 2-hour lane (keepTakenRoleFrame, by the frame's
	// keep). In both write orders one stored outcome stands: the fact, which withdraws the
	// original, or the copy on the 2-hour lane, which is the copy of this original that settles
	// it. A copy of it on the default lane, as a listener that copied every frame there stored
	// one, contradicts the original's keep and settles nothing, not even as an expired copy.
	t.Run("2-hour original", func(t *testing.T) {
		rig := newCrashRig(t)
		const role, holder = "index-arbitration-timed", "ses_index_arbitration_timed"
		timed := keptLane{role: role, keepFor: 2 * time.Hour}
		cfg := rig.cfg()
		for _, first := range []string{"mark first", "copy first", "copy on the default lane"} {
			t.Run(first, func(t *testing.T) {
				ctx := testwait.Context(t)
				item, original := indexOriginalKeptFor(t, rig.harness.client, holder, role, timed.keepFor)
				mark := func() bus.StoredAck { return indexFixture(t, rig.harness.client, cfg.takeoverFaults, original, nil) }
				copyFor := func(keep bus.Keep) bus.StoredAck {
					ack, err := keepTakenRoleFrame(ctx, cfg, role, item, original.Sequence, keep)
					if err != nil {
						t.Fatal(err)
					}
					return ack
				}
				var winner, loser bus.StoredAck
				switch first {
				case "mark first":
					winner, loser = mark(), copyFor(original.Keep)
				case "copy first":
					winner, loser = copyFor(original.Keep), mark()
				default:
					winner, loser = copyFor(bus.Keep{}), mark()
				}
				if winner.Duplicate || !loser.Duplicate || loser.Sequence != winner.Sequence {
					t.Fatalf("arbitration stored two outcomes: winner=%+v loser=%+v", winner, loser)
				}
				outcome := takenRoleFrameOutcome(ctx, cfg, role, roleStoredFrame{frame: item, stored: original}, loser)
				switch first {
				case "mark first":
					if outcome == nil {
						t.Fatal("index-winning acknowledgement was accepted as replacement delivery")
					}
				case "copy first":
					if _, err := readStoredAt(ctx, cfg.client, timed.subject(), winner.Sequence); err != nil {
						t.Fatalf("the copy of the 2-hour original is not on %s: %v", timed.subject(), err)
					}
					if outcome != nil {
						t.Fatalf("the copy on %s is not the one consistent winner: %v", timed.subject(), outcome)
					}
				default:
					if !errors.Is(outcome, errLateFrameUnsettled) {
						t.Fatalf("a copy of the 2-hour original on %s did not stay unsettled: %v", bus.KeptRoleSubject(role), outcome)
					}
				}
			})
		}
	})
	t.Run("storage pressure preserves an existing fact", func(t *testing.T) {
		client := setupPublishTestClient(t, bus.WithStreamMaxBytes(32<<10))
		_, original := indexOriginal(t, client, "ses_index_pressure", "index-pressure")
		ack := indexFixture(t, client, nil, original, nil)
		bustest.FillStream(t, client)
		subject, _ := withdrawalIndexSubject("index-pressure", original.Sequence)
		stored, err := readStoredAt(testwait.Context(t), client, subject, ack.Sequence)
		if err != nil {
			t.Fatalf("pressure discarded the retained fact: %v", err)
		}
		var fact withdrawalFact
		if err := json.Unmarshal(stored.Data, &fact); err != nil || fact.FrameSequence != original.Sequence {
			t.Fatalf("pressure changed the fact: %+v %v", fact, err)
		}
	})
}
