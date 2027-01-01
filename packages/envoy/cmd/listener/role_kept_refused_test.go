package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type plantedCopy struct {
	name, subject string
	data          func(t *testing.T, forward contracts.Envelope) []byte
}

func undecodableCopy(*testing.T, contracts.Envelope) []byte { return []byte("no envelope") }

func (r *passRig) plants(t *testing.T, subject string, data []byte, msgID string) uint64 {
	t.Helper()
	message := &natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: {msgID}}}
	ack, err := r.harness.client.JS().PublishMsg(message, natsgo.Context(testwait.Context(t)))
	if err != nil || ack.Duplicate {
		t.Fatalf("UNKNOWN: plant a copy on %s: %+v, %v; want it stored", subject, ack, err)
	}
	return ack.Sequence
}

func TestAKeptMessagePassesACopyThatCannotBeItsOwn(t *testing.T) {
	t.Parallel()
	const ordinary, minted, daemon, older, post = "own-key-", bus.PublishDedupePrefix, "legion-outbox:", "older-", "dispatch-post-"
	agent := contracts.LegacyAgentSubject(passHolder)
	undecodable := plantedCopy{"a copy that nobody can decode", agent, undecodableCopy}
	elsewhere := plantedCopy{"a copy on another subject", contracts.AgentSubject("INFRA", passHolder), marshalListenerEnvelope}
	another := plantedCopy{"another message", agent, func(t *testing.T, forward contracts.Envelope) []byte {
		forward.DedupeKey += "-other"
		return marshalListenerEnvelope(t, forward)
	}}
	forged := plantedCopy{"a copy with a forged source", agent, func(t *testing.T, forward contracts.Envelope) []byte {
		forward.Source = "github"
		return marshalListenerEnvelope(t, forward)
	}}
	otherWords := plantedCopy{"its own key with other words", agent, marshalListenerEnvelope}
	const gone = "a copy that left the stream"
	left := plantedCopy{gone, agent, marshalListenerEnvelope}
	type keptRow struct {
		name, key string
		planted   []plantedCopy
		conflict  bool
		checked   bool
	}
	rows := []keptRow{
		{"an ordinary key", ordinary, []plantedCopy{undecodable}, false, false},
		{"an ordinary key", ordinary, []plantedCopy{elsewhere}, false, false},
		{"an ordinary key", ordinary, []plantedCopy{another}, false, false},
		{"an ordinary key, twice", ordinary, []plantedCopy{undecodable, elsewhere}, false, false},
		{"the daemon's key", daemon, []plantedCopy{undecodable}, false, false},
		{"the daemon's key", daemon, []plantedCopy{elsewhere}, false, false},
		{"a copy that an older listener kept", older, []plantedCopy{undecodable}, false, false},
		{"a copy that an older listener kept", older, []plantedCopy{elsewhere}, false, false},
		{"Dispatch's post", post, []plantedCopy{undecodable}, false, false},
		{"Dispatch's post", post, []plantedCopy{elsewhere}, false, false},
		{"a minted key", minted, []plantedCopy{another}, false, false},
		{"a minted key", minted, []plantedCopy{undecodable}, true, false},
		{"a minted key", minted, []plantedCopy{elsewhere}, true, false},
		{"a minted key", minted, []plantedCopy{forged, undecodable}, false, true},
	}
	for _, checked := range []bool{false, true} {
		rows = append(rows, keptRow{"a minted key", minted, []plantedCopy{otherWords}, true, checked},
			keptRow{"a minted key", minted, []plantedCopy{left}, true, checked})
	}
	for _, other := range []plantedCopy{forged, undecodable, another, elsewhere} {
		rows = append(rows, keptRow{"a minted key", minted, []plantedCopy{other}, false, true})
	}
	for _, row := range rows {
		t.Run(fmt.Sprintf("%s, %s, source check %t", row.name, row.planted[len(row.planted)-1].name, row.checked), func(t *testing.T) {
			t.Parallel()
			rig := newSourceRulePassRig(t, row.checked)
			if row.checked {
				addStreamSubject(t, rig.harness.client.JS(), "notifications.envoy.notice.>")
			}
			item := passEnvelope(passRole, "agent", passSender, row.key+id.New(), "the kept message")
			keep := func() string {
				return rig.route(t, rig.token, item, nil).require(t, "the message for a silent holder", http.StatusAccepted).taken.EventID
			}
			forwardID, origin := bus.KeyedMsgID, item.Topic
			switch row.key {
			case daemon:
				rig.broker.Says("daemon", daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
				item.SourceSession = passDaemonSession
				keep = func() string {
					return rig.route(t, "daemon", item, nil).require(t, "the daemon's message for a silent holder", http.StatusAccepted).taken.EventID
				}
			case older:
				forwardID = func(forward contracts.Envelope, subject string) string {
					return bus.ForwardMsgID(forward.EventID, subject)
				}
				keep = func() string {
					if _, err := keepRoleMessage(*rig.deps.delivery, passRole, item, bus.ForwardKeep(item.Topic, bus.Keep{})); err != nil {
						t.Fatalf("keep the message as an older listener does: %v", err)
					}
					return item.EventID
				}
			case post:
				item, origin = passPost(passRole), passDispatchSends
				keep = func() string {
					return rig.send(t, passOf(t, passDispatch(), item)).require(t, "Dispatch's post for a silent holder", http.StatusAccepted).taken.EventID
				}
			}
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.goesSilent()
			forward := item
			forward.DedupeKey = roleForwardDedupePrefix + item.DedupeKey
			msgID := forwardID(forward, agent)
			forward.PayloadSummary = "words of the planted copy"
			planted := 0
			first := msgID
			for _, other := range row.planted {
				seq := rig.plants(t, other.subject, other.data(t, forward), msgID)
				msgID = pastOtherMsgID(first, seq)
				if other.name == gone {
					if err := rig.harness.client.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err != nil {
						t.Fatalf("take the planted copy out of the stream: %v", err)
					}
				} else if other.subject == agent {
					planted++
				}
			}
			item.EventID = keep()
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			rig.comesBack(t)
			rig.requireDrained(t, *rig.deps.delivery)
			sent := rig.stored(t, agent)[planted:]
			if row.conflict {
				if len(sent) != 0 {
					t.Fatalf("the holder was sent %d messages past the planted copy, want none under a key that its host may remember", len(sent))
				}
				rig.requireDeadLetters(t, item, 1)
				return
			}
			if len(sent) != 1 || sent[0].MsgID != msgID || sent[0].Keep.Origin != origin {
				t.Fatalf("the holder was sent %+v past the planted copy, want one message under %s with the origin %s", sent, msgID, origin)
			}
			var got contracts.Envelope
			if err := json.Unmarshal(sent[0].Data, &got); err != nil {
				t.Fatal(err)
			}
			if got.EventID != item.EventID || got.PayloadSummary != item.PayloadSummary {
				t.Fatalf("the holder was sent %+v, want the kept message's own words and event %s", got, item.EventID)
			}
			if item.SourceSession != "" {
				rig.requireDeadLetters(t, item, 0)
			}
		})
	}
}

func TestAKeptRepeatIsNotHeldUpByARecordOfACopyThatCannotBeItsOwn(t *testing.T) {
	t.Parallel()
	agent := contracts.LegacyAgentSubject(passHolder)
	for _, other := range []plantedCopy{
		{"a copy that nobody can decode", agent, undecodableCopy},
		{"a copy on another subject", contracts.AgentSubject("INFRA", passHolder), marshalListenerEnvelope},
	} {
		t.Run(other.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.claimed(t, passHolder, passRole, "INFRA")
			first := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message that comes twice")
			rig.sendsItsOwn(t, &first, http.StatusOK)
			planted := rig.plants(t, other.subject, other.data(t, first), "planted-"+id.New())
			before := len(rig.stored(t, agent))
			rig.goesSilent()
			again := first
			rig.sendsItsOwn(t, &again, http.StatusAccepted)
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			rig.deps.delivery.dedupeCache.RecordForward(forwardDigest(passHolder, first.SourceSession, first.DedupeKey, first), passHolder, planted)
			rig.comesBack(t)
			rig.requireDrained(t, *rig.deps.delivery)
			if after := rig.stored(t, agent); len(after) != before {
				t.Fatalf("the holder's subject holds %d messages, want the %d from before: the message came once already", len(after), before)
			}
			rig.requireDeadLetters(t, again, 0)
		})
	}
}

func TestAKeptSendIsHeldToTheFormThatItsHolderGets(t *testing.T) {
	t.Parallel()
	for name, key := range map[string]string{
		"an ordinary key": "own-key-" + id.New(),
		"a key in the form of a send to the holder": contracts.AgentSendDedupeKey(passHolder, id.New()),
		"a minted key": bus.PublishDedupePrefix + id.New(),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t)
			rig.deps.finishedBodyLimit, rig.deps.finishedBodyRefused = true, newFinishedBodyRefusedCounter(metrics.New())
			rig.claimed(t, passHolder, passRole, "INFRA")
			rig.goesSilent()
			send := func(key, text string) passedAs {
				return rig.route(t, rig.token, passEnvelope(passRole, "agent", passSender, key, text), nil)
			}
			send("calibration-"+id.New(), "a short message").require(t, "a short message", http.StatusAccepted)
			kept := rig.one(t, bus.KeptRoleSubject(passRole))
			size := func(item contracts.Envelope) int {
				widest := int64(math.MinInt64)
				item.HolderEpoch, item.KeptAt = &widest, &widest
				return readersFormSize(t, marshalListenerEnvelope(t, item))
			}
			text := bandText(t, func(text string) int {
				built := contracts.MessageEnvelope(listenerMessage(listenerwire.MessageBody{Source: "agent", SourceSession: passSender, Message: text}, contracts.ExpectsReplyUnset), kept.Topic, key)
				item := kept
				item.DedupeKey, item.PayloadSummary, item.Payload = roleForwardDedupePrefix+key, built.PayloadSummary, built.Payload
				return size(item)
			}, copyrules.MaxFinishedBody)
			send(key, text+"m").require(t, "a message one byte past the limit", http.StatusRequestEntityTooLarge)
			accepted := send(key, text).require(t, "a message at the limit", http.StatusAccepted).taken
			if lane := rig.keptCopies(t, passRole); len(lane) != 2 {
				t.Fatalf("the lane holds %d messages, want the short one and the one at the limit", len(lane))
			}
			awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
			rig.comesBack(t)
			rig.requireDrained(t, *rig.deps.delivery)
			forwards := rig.forwards(t, passHolder)
			if len(forwards) != 2 || forwards[1].EventID != accepted.EventID || forwards[1].DedupeKey != roleForwardDedupePrefix+key {
				t.Fatalf("the holder was sent %d messages, want two and the one at the limit under %s", len(forwards), roleForwardDedupePrefix+key)
			}
			if got := size(forwards[1]); got != copyrules.MaxFinishedBody {
				t.Fatalf("the message that the holder got takes at most %d bytes in a reader's form, want the %d it was measured at", got, copyrules.MaxFinishedBody)
			}
		})
	}
}

const (
	chainUndecodable = "a copy that nobody can decode"
	chainElsewhere   = "a copy on another subject"
	chainOtherKey    = "a copy under another key"
	chainGone        = "the message deleted"
	chainOwn         = "the message"
	chainWithdrawn   = "the message withdrawn"
)

const chainsOnOneRig = 12

func eachKindEachPairAndEachRunThatMovesTheID() [][]string {
	refused := []string{chainUndecodable, chainElsewhere, chainGone}
	var chains [][]string
	add := func(classes ...string) {
		chain := slices.Clone(classes)
		for at, class := range chain {
			if class == "" {
				chain[at] = refused[(len(chains)+at)%len(refused)]
			}
		}
		chains = append(chains, chain)
	}
	add()
	for _, kind := range slices.Concat(refused, []string{chainOtherKey, chainOwn, chainWithdrawn}) {
		add(kind)
	}
	for _, first := range []string{"", chainOtherKey, chainOwn, chainWithdrawn} {
		for _, second := range []string{"", chainOtherKey, chainOwn, chainWithdrawn} {
			add(first, second)
		}
	}
	for _, first := range []string{"", chainWithdrawn} {
		for _, second := range []string{"", chainWithdrawn} {
			add(first, second, "")
			add(first, second, chainWithdrawn)
		}
	}
	return chains
}

func endsAMintedKeyBeforeItsLast(chain []string) bool {
	return len(chain) > 1 && slices.ContainsFunc(chain[:len(chain)-1], func(kind string) bool { return kind != chainOtherKey && kind != chainWithdrawn })
}

func plantLateFrame(t *testing.T, client *bus.Client, holder string, frame contracts.Envelope, msgID string, keep bus.Keep) (contracts.Envelope, uint64) {
	t.Helper()
	frame.IssuedAt = time.Now().Add(-2 * lateFrameAge).UnixMilli()
	ack, err := client.PublishStoredAckKeptFor(testwait.Context(t), contracts.LegacyAgentSubject(holder), frame, msgID, keep)
	if err != nil || ack.Duplicate {
		t.Fatalf("UNKNOWN: plant a frame stored late: %+v, %v; want it stored", ack, err)
	}
	return frame, ack.Sequence
}

func plantWithdrawn(t *testing.T, client *bus.Client, role, holder string, frame contracts.Envelope, msgID string, receipt bus.KeptReceipt) uint64 {
	t.Helper()
	keep := bus.ForwardKeep(frame.Topic, bus.Keep{Receipt: receipt})
	frame, late := plantLateFrame(t, client, holder, frame, msgID, keep)
	key := strings.TrimPrefix(frame.DedupeKey, contracts.RoleForwardDedupePrefix)
	keep.Receipt, keep.WriterCopy = bus.KeptReceipt{}, takenCopyIdentity(role, key, late)
	mark, err := client.PublishStoredAckKeptFor(testwait.Context(t), bus.KeptRoleSubject(role), withdrawnFrame(frame, key, late), keep.WriterCopy.LogicalID(), keep)
	if err != nil || mark.Duplicate {
		t.Fatalf("UNKNOWN: mark the copy at %d withdrawn: %+v, %v; want the mark stored", late, mark, err)
	}
	return late
}

func plantedID(t *testing.T, client *bus.Client, logical string) string {
	t.Helper()
	if !client.UsesKeyedMessageIDs() {
		return logical
	}
	named, err := json.Marshal([2]string{"envelope", logical})
	if err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, bytes.Repeat([]byte{0x19}, sha256.Size))
	mac.Write(named)
	return "envoy.storage.v1." + hex.EncodeToString(mac.Sum(nil))
}

func keepUnderCallersKey(t *testing.T, client *bus.Client, role string, item contracts.Envelope, keep bus.Keep) {
	t.Helper()
	keep.Keyed = true
	keepAsItIs(t, client, role, item, keep)
}

func keepAsItIs(t *testing.T, client *bus.Client, role string, item contracts.Envelope, keep bus.Keep) {
	t.Helper()
	lane := bus.KeptRoleSubject(role)
	msgID := bus.ForwardMsgID(item.EventID, lane)
	if client.UsesKeyedMessageIDs() {
		info, err := client.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("UNKNOWN: read the stream's last sequence: %v", err)
		}
		identity := keptRoleIdentity(role, item)
		identity.After = info.State.LastSeq
		keep.WriterCopy, msgID = &identity, identity.LogicalID()
	}
	ack, err := client.PublishStoredAckKeptFor(testwait.Context(t), lane, item, msgID, bus.ForwardKeep(item.Topic, keep))
	if err != nil || ack.Duplicate {
		t.Fatalf("UNKNOWN: keep %q: %+v, %v; want it stored", item.PayloadSummary, ack, err)
	}
}

type keyedSends struct {
	key, from, other string
	minted           bool
	keep             bus.Keep
}

var (
	ordinarySends = keyedSends{key: "own-key-", from: "ses_chain_sender_", other: "ses_chain_other_"}
	mintedSends   = keyedSends{key: bus.PublishDedupePrefix, from: "ses_chain_sender_", other: "ses_chain_other_", minted: true}
	daemonSends   = keyedSends{key: "legion-notice:", from: ciphertoken.LegionDaemonSessionPrefix + "CHAIN", other: ciphertoken.LegionDaemonSessionPrefix + "OTHER", keep: bus.Keep{Receipts: true}}
)

func chainsThatBegin(withItsOwn bool) [][]string {
	return slices.DeleteFunc(eachKindEachPairAndEachRunThatMovesTheID(), func(chain []string) bool {
		return (len(chain) > 0 && (chain[0] == chainOwn || chain[0] == chainWithdrawn)) != withItsOwn
	})
}

func chainsPastAMintedKey() [][]string {
	return slices.DeleteFunc(eachKindEachPairAndEachRunThatMovesTheID(), endsAMintedKeyBeforeItsLast)
}

func TestEachMessageUnderAnOrdinaryKeyArrivesOnceBehindOtherCopies(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, ordinarySends, chainsThatBegin(false), false)
}

func TestEachMessageUnderAnOrdinaryKeyArrivesOnceBehindItsOwnCopy(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, ordinarySends, chainsThatBegin(true), false)
}

func TestEachMessageUnderAMintedKeyArrivesOnce(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, mintedSends, chainsPastAMintedKey(), false)
}

func TestEachNoticeOfADaemonUnderOneKeyArrivesOnceBehindOtherCopies(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, daemonSends, chainsThatBegin(false), false)
}

func TestEachNoticeOfADaemonUnderOneKeyArrivesOnceBehindItsOwnCopy(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, daemonSends, chainsThatBegin(true), false)
}

func TestEachMessageUnderAnOrdinaryKeyArrivesOnceBehindOtherCopiesWithItsRecordsForgotten(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, ordinarySends, chainsThatBegin(false), true)
}

func TestEachMessageUnderAnOrdinaryKeyArrivesOnceBehindItsOwnCopyWithItsRecordsForgotten(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, ordinarySends, chainsThatBegin(true), true)
}

func TestEachMessageUnderAMintedKeyArrivesOnceWithItsRecordsForgotten(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, mintedSends, chainsPastAMintedKey(), true)
}

func TestEachNoticeOfADaemonUnderOneKeyArrivesOnceBehindOtherCopiesWithItsRecordsForgotten(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, daemonSends, chainsThatBegin(false), true)
}

func TestEachNoticeOfADaemonUnderOneKeyArrivesOnceBehindItsOwnCopyWithItsRecordsForgotten(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, daemonSends, chainsThatBegin(true), true)
}

func TestEachMessageUnderAnOrdinaryKeyArrivesOnceBehindOtherCopiesWithAMessageIDKey(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, ordinarySends, chainsThatBegin(false), false, bus.WithEnvironment(keyedProofEnvironment(t)))
}

func TestEachMessageUnderAnOrdinaryKeyArrivesOnceBehindItsOwnCopyWithAMessageIDKey(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, ordinarySends, chainsThatBegin(true), false, bus.WithEnvironment(keyedProofEnvironment(t)))
}

func TestEachMessageUnderAMintedKeyArrivesOnceWithAMessageIDKey(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, mintedSends, chainsPastAMintedKey(), false, bus.WithEnvironment(keyedProofEnvironment(t)))
}

func TestEachNoticeOfADaemonUnderOneKeyArrivesOnceBehindOtherCopiesWithAMessageIDKey(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, daemonSends, chainsThatBegin(false), false, bus.WithEnvironment(keyedProofEnvironment(t)))
}

func TestEachNoticeOfADaemonUnderOneKeyArrivesOnceBehindItsOwnCopyWithAMessageIDKey(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, daemonSends, chainsThatBegin(true), false, bus.WithEnvironment(keyedProofEnvironment(t)))
}

func TestEachMessageUnderAnOrdinaryKeyArrivesOnceBehindOtherCopiesWithAMessageIDKeyAndItsRecordsForgotten(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, ordinarySends, chainsThatBegin(false), true, bus.WithEnvironment(keyedProofEnvironment(t)))
}

func TestEachMessageUnderAnOrdinaryKeyArrivesOnceBehindItsOwnCopyWithAMessageIDKeyAndItsRecordsForgotten(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, ordinarySends, chainsThatBegin(true), true, bus.WithEnvironment(keyedProofEnvironment(t)))
}

func TestEachMessageUnderAMintedKeyArrivesOnceWithAMessageIDKeyAndItsRecordsForgotten(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, mintedSends, chainsPastAMintedKey(), true, bus.WithEnvironment(keyedProofEnvironment(t)))
}

func TestEachNoticeOfADaemonUnderOneKeyArrivesOnceBehindOtherCopiesWithAMessageIDKeyAndItsRecordsForgotten(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, daemonSends, chainsThatBegin(false), true, bus.WithEnvironment(keyedProofEnvironment(t)))
}

func TestEachNoticeOfADaemonUnderOneKeyArrivesOnceBehindItsOwnCopyWithAMessageIDKeyAndItsRecordsForgotten(t *testing.T) {
	t.Parallel()
	eachMessageArrivesOncePastEachChain(t, daemonSends, chainsThatBegin(true), true, bus.WithEnvironment(keyedProofEnvironment(t)))
}

func eachMessageArrivesOncePastEachChain(t *testing.T, sends keyedSends, chains [][]string, forgets bool, options ...bus.ConnectOption) {
	t.Helper()
	for part := range slices.Chunk(chains, chainsOnOneRig) {
		t.Run("one server", func(t *testing.T) {
			t.Parallel()
			rig := newSizedRig(t, options...)
			startWalksThatOnlyClaimsWake(t, rig.cfg)
			for n, chain := range part {
				t.Run(strings.Join(append([]string{"behind"}, chain...), ", "), func(t *testing.T) {
					t.Parallel()
					cfg, client := rig.cfg, rig.harness.client
					name := fmt.Sprintf("chain-%d", n)
					role, second, holder := name+"-first", name+"-second", "ses_"+name
					for _, held := range []string{role, second} {
						claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, held, nil)
					}
					from, other := sends.from, sends.other
					if sends.keep.Receipts == false {
						from, other = from+name, other+name
					}
					key, agent := sends.key+id.New(), contracts.LegacyAgentSubject(holder)
					message := func(role, sender, words string) contracts.Envelope {
						item := listenerCopy(role, sender, words)
						item.DedupeKey, item.Payload = key, `{"text":"`+words+` in full"}`
						return item
					}
					planted := func(words string) contracts.Envelope {
						frame := roleForward{item: message(role, from, words), sessionID: holder}.forwarded()
						frame.DedupeKey = callersForwardKey(contracts.Envelope{DedupeKey: key})
						return frame
					}
					first := bus.KeyedMsgID(planted("a"), agent)
					msgID, last := first, uint64(0)
					arrives, conflict, settled := true, false, false
					for _, kind := range chain {
						frame, subject := planted("words of a planted copy"), agent
						var data []byte
						switch kind {
						case chainUndecodable:
							data = undecodableCopy(t, frame)
						case chainElsewhere:
							subject, data = contracts.LegacyAgentSubject(holder+"_elsewhere"), marshalListenerEnvelope(t, frame)
						case chainOtherKey:
							frame.DedupeKey += "-other"
							data = marshalListenerEnvelope(t, frame)
						case chainOwn, chainGone:
							data = marshalListenerEnvelope(t, planted("the first message"))
						case chainWithdrawn:
							last = plantWithdrawn(t, rig.writer, role, holder, planted("the first message"), msgID, owedReceipt(role, msgID, key, message(role, from, "the first message"), sends.keep))
							msgID = withdrawnForwardMsgID(msgID, last)
							continue
						}
						stored, err := client.JS().PublishMsg(&natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: {plantedID(t, client, msgID)}}}, natsgo.Context(testwait.Context(t)))
						if err != nil || stored.Duplicate {
							t.Fatalf("UNKNOWN: plant %s: %+v, %v; want it stored", kind, stored, err)
						}
						if kind == chainGone {
							if err := client.JS().DeleteMsg(bus.Stream, stored.Sequence, natsgo.Context(testwait.Context(t))); err != nil {
								t.Fatalf("UNKNOWN: delete %s: %v", kind, err)
							}
						}
						last = stored.Sequence
						msgID = pastOtherMsgID(first, last)
						if !settled && kind != chainOtherKey {
							conflict = sends.minted && kind != chainOwn
							arrives, settled = kind != chainOwn && !conflict, kind == chainOwn || conflict
						}
					}
					hand := func(role string, item contracts.Envelope) contracts.Envelope {
						if forgets {
							cfg.dedupeCache = dedupe.New[bus.MsgKey](time.Minute)
							t.Cleanup(cfg.dedupeCache.Stop)
						}
						keepUnderCallersKey(t, rig.writer, role, item, sends.keep)
						if err := drainKeptRole(testwait.Context(t), cfg, role, time.Now); err != nil {
							t.Fatalf("drain the lane of %q: %v", item.PayloadSummary, err)
						}
						return item
					}
					sent := []contracts.Envelope{
						hand(role, message(role, from, "the first message")),
						hand(second, message(second, from, "the second message")),
						hand(role, message(role, other, "the second message")),
						hand(role, message(role, from, "the first message")),
						hand(second, message(second, from, "the second message")),
					}
					for _, role := range []string{role, second} {
						following := message(role, from, "the message behind them for "+role)
						following.DedupeKey = "following-" + id.New()
						hand(role, following)
					}
					stored, err := readStoredFrom(testwait.Context(t), client, agent, last+1)
					if err != nil {
						t.Fatal(err)
					}
					got, receipts := map[string]int{}, map[string]string{}
					for _, one := range stored {
						var item contracts.Envelope
						if err := json.Unmarshal(one.Data, &item); err != nil {
							t.Fatal(err)
						}
						if item.Payload != `{"text":"`+item.PayloadSummary+` in full"}` {
							t.Errorf("the holder got %q with the payload %s, want it whole", item.PayloadSummary, item.Payload)
						}
						got[item.PayloadSummary+" from "+item.SourceSession]++
						if receipt := one.Keep.Receipt.ID; sends.keep.Receipts && (receipt == "" || receipts[receipt] != "") {
							t.Errorf("%q asks for the receipt %q, which %q asks for too", item.PayloadSummary, receipt, receipts[receipt])
						} else {
							receipts[receipt] = item.PayloadSummary
						}
					}
					want := map[string]int{"the message behind them for " + role + " from " + from: 1, "the message behind them for " + second + " from " + from: 1}
					if arrives {
						want["the first message from "+from] = 1
					}
					if !sends.minted {
						want["the second message from "+from], want["the second message from "+other] = 1, 1
					}
					if !maps.Equal(got, want) {
						t.Errorf("the holder got %v, want %v", got, want)
					}
					if sends.keep.Receipts {
						return
					}
					for at, item := range sent {
						letters, wantLetters := 0, 0
						if sends.minted && (item.PayloadSummary != "the first message" || conflict) {
							wantLetters = 1
						}
						for _, letter := range sentTo(t, client, item.SourceSession) {
							if letter.Source != "envoy" || letter.SourceEventID != item.EventID {
								continue
							}
							letters++
							if !strings.Contains(letter.PayloadSummary, "its key is already in use") {
								t.Errorf("message %d, %q, ended with the letter %q, want one of a key in use", at+1, item.PayloadSummary, letter.PayloadSummary)
							}
						}
						if letters != wantLetters {
							t.Errorf("message %d, %q, has %d letters, want %d", at+1, item.PayloadSummary, letters, wantLetters)
						}
					}
				})
			}
		})
	}
}

func TestARecordOfAnotherSessionsCopyIsNoDelivery(t *testing.T) {
	t.Parallel()
	rig := newPassRig(t)
	rig.claimed(t, passHolder, passRole, "INFRA")
	rig.goesSilent()
	item := passEnvelope(passRole, "agent", passSender, "own-key-"+id.New(), "a message that the holder never got")
	rig.sendsItsOwn(t, &item, http.StatusAccepted)
	awaitKeptHandoversIdle(t, rig.deps.delivery, passRole)
	elsewhere := roleForward{item: item, sessionID: passHolder}.forwarded()
	elsewhere.DedupeKey = callersForwardKey(item)
	planted := rig.plants(t, contracts.LegacyAgentSubject(passOther), marshalListenerEnvelope(t, elsewhere), "planted-"+id.New())
	rig.deps.delivery.dedupeCache.Record(bus.MsgIDKey(item), passHolder)
	rig.deps.delivery.dedupeCache.RecordForward(forwardDigest(passHolder, item.SourceSession, item.DedupeKey, item), passHolder, planted)
	rig.comesBack(t)
	rig.requireDrained(t, *rig.deps.delivery)
	if got := rig.forwards(t, passHolder); len(got) != 1 || got[0].EventID != item.EventID {
		t.Fatalf("the holder's subject holds %+v, want the kept message", got)
	}
}

func TestTheLastOfManyMessagesUnderOneKeyArrivesInOneDrain(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testTheLastOfManyMessagesUnderOneKeyArrivesInOneDrain)
}

func testTheLastOfManyMessagesUnderOneKeyArrivesInOneDrain(t *testing.T, options ...bus.ConnectOption) {
	const role, holder, messages = "many-under-one-key", "ses_many_under_one_key", 40
	rig := newSizedRig(t, options...)
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
	key := "own-key-" + id.New()
	for n := range messages {
		item := listenerCopy(role, sizedSender, fmt.Sprintf("message %d", n+1))
		item.DedupeKey = key
		keepUnderCallersKey(t, rig.writer, role, item, bus.Keep{})
		if err := drainKeptRole(testwait.Context(t), rig.cfg, role, time.Now); err != nil {
			t.Fatalf("drain message %d: %v", n+1, err)
		}
	}
	stored, err := readStored(testwait.Context(t), rig.harness.client, contracts.LegacyAgentSubject(holder))
	if err != nil || len(stored) != messages {
		t.Fatalf("the holder has %d messages (%v), want %d", len(stored), err, messages)
	}
	first := bus.KeyedMsgID(contracts.Envelope{DedupeKey: roleForwardDedupePrefix + key}, contracts.LegacyAgentSubject(holder))
	for n, msgID := 0, first; n < messages; n++ {
		if want := plantedID(t, rig.harness.client, msgID); stored[n].MsgID != want {
			t.Fatalf("message %d stands under %s, want %s, of %s", n+1, stored[n].MsgID, want, msgID)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(stored[n].Data, &item); err != nil || item.PayloadSummary != fmt.Sprintf("message %d", n+1) {
			t.Fatalf("copy %d says %q (%v), want message %d", n+1, item.PayloadSummary, err, n+1)
		}
		msgID = fmt.Sprintf("%s:past-other:%d", first, stored[n].Sequence)
	}
}

func TestAMessageNearTheSizeLimitArrivesPastOtherCopies(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testAMessageNearTheSizeLimitArrivesPastOtherCopies)
}

func testAMessageNearTheSizeLimitArrivesPastOtherCopies(t *testing.T, options ...bus.ConnectOption) {
	const calibration = 300
	rig := newSizedRig(t, options...)
	for n, planted := range []int{0, 1, 2, 3} {
		role, holder := fmt.Sprintf("near-limit-%d", n), fmt.Sprintf("ses_near_limit_%d", n)
		claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
		agent := contracts.LegacyAgentSubject(holder)
		sized := func(length int, keep bus.Keep) (contracts.Envelope, []bus.StoredMessage) {
			item := listenerCopy(role, sizedSender, "a message near the limit")
			item.DedupeKey, item.Payload = "own-key-"+id.New(), sizedPayload(length)
			first := bus.KeyedMsgID(contracts.Envelope{DedupeKey: roleForwardDedupePrefix + item.DedupeKey, Topic: item.Topic}, agent)
			msgID := first
			for range planted {
				ack, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: agent, Data: []byte("no envelope"), Header: natsgo.Header{natsgo.MsgIdHdr: {plantedID(t, rig.harness.client, msgID)}}}, natsgo.Context(testwait.Context(t)))
				if err != nil || ack.Duplicate {
					t.Fatalf("UNKNOWN: plant a copy: %+v, %v; want it stored", ack, err)
				}
				msgID = pastOtherMsgID(first, ack.Sequence)
			}
			keepAsItIs(t, rig.writer, role, item, keep)
			if err := drainKeptRole(testwait.Context(t), rig.cfg, role, time.Now); err != nil {
				t.Fatalf("drain a message with a payload of %d bytes: %v", length, err)
			}
			stored, err := readStored(testwait.Context(t), rig.harness.client, agent)
			if err != nil {
				t.Fatal(err)
			}
			return item, slices.DeleteFunc(stored, func(one bus.StoredMessage) bool { return !strings.Contains(string(one.Data), item.EventID) })
		}
		_, unmarked := sized(calibration, bus.Keep{})
		if len(unmarked) != 1 {
			t.Fatalf("UNKNOWN: a copy that an older listener kept came %d times, want once", len(unmarked))
		}
		raw, err := rig.harness.client.JS().GetMsg(bus.Stream, unmarked[0].Sequence)
		if err != nil {
			t.Fatal(err)
		}
		raw.Header.Del(native.HeaderOriginSubject)
		most := calibration + sizedCap - storedBytes(raw.Header, raw.Data)
		for spare := 0; spare <= 120; spare += 8 {
			item, got := sized(most-spare, bus.Keep{Keyed: true})
			if len(got) != 1 {
				t.Errorf("behind %d other copies a message %d bytes under the limit came %d times, want once", planted, spare, len(got))
			}
			for _, letter := range sentTo(t, rig.harness.client, sizedSender) {
				if letter.SourceEventID == item.EventID {
					t.Errorf("behind %d other copies a message %d bytes under the limit ended with the letter %q", planted, spare, letter.PayloadSummary)
				}
			}
		}
	}
}

func TestAMintedKeyThatFitsNoLongerIDPastAnotherMessage(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testAMintedKeyThatFitsNoLongerIDPastAnotherMessage)
}

func testAMintedKeyThatFitsNoLongerIDPastAnotherMessage(t *testing.T, options ...bus.ConnectOption) {
	const role, holder, calibration = "minted-near-limit", "ses_minted_near_limit", 300
	for name, row := range map[string]struct {
		key     func() string
		arrives bool
	}{
		"with no shorter form, which arrives only where every id has one length": {key: func() string { return bus.PublishDedupePrefix + id.New() }},
		"for this holder, which has a shorter form":                              {key: func() string { return contracts.AgentSendDedupeKey(holder, uuid.NewString()) }, arrives: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSizedRig(t, options...)
			claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
			agent := contracts.LegacyAgentSubject(holder)
			kept := func(length int, before func(contracts.Envelope)) (contracts.Envelope, []bus.StoredMessage) {
				item := listenerCopy(role, sizedSender, "a message near the limit")
				item.DedupeKey, item.Payload = row.key(), sizedPayload(length)
				before(item)
				keepUnderCallersKey(t, rig.writer, role, item, bus.Keep{})
				if err := drainKeptRole(testwait.Context(t), rig.cfg, role, time.Now); err != nil {
					t.Fatalf("drain a message with a payload of %d bytes: %v", length, err)
				}
				stored, err := readStored(testwait.Context(t), rig.harness.client, agent)
				if err != nil {
					t.Fatal(err)
				}
				return item, slices.DeleteFunc(stored, func(one bus.StoredMessage) bool {
					return !strings.Contains(string(one.Data), item.EventID) || strings.Contains(string(one.Data), item.DedupeKey+"-other")
				})
			}
			_, measured := kept(calibration, func(contracts.Envelope) {})
			if len(measured) != 1 {
				t.Fatalf("UNKNOWN: the measured message came %d times, want once", len(measured))
			}
			raw, err := rig.harness.client.JS().GetMsg(bus.Stream, measured[0].Sequence)
			if err != nil {
				t.Fatal(err)
			}
			raw.Header.Del(native.HeaderOriginSubject)
			item, got := kept(calibration+sizedCap-storedBytes(raw.Header, raw.Data), func(item contracts.Envelope) {
				item.DedupeKey = callersForwardKey(item)
				msgID := bus.KeyedMsgID(item, agent)
				item.DedupeKey += "-other"
				rig.store(t, agent, item, msgID, "")
			})
			letters := slices.DeleteFunc(sentTo(t, rig.harness.client, sizedSender), func(letter contracts.Envelope) bool { return letter.SourceEventID != item.EventID })
			if row.arrives || rig.harness.client.UsesKeyedMessageIDs() {
				if len(got) != 1 || len(letters) != 0 {
					t.Fatalf("the message came %d times with %d letters, want once with none", len(got), len(letters))
				}
				return
			}
			if len(got) != 0 || len(letters) != 1 {
				t.Fatalf("the message came %d times with %d letters, want one letter alone", len(got), len(letters))
			}
			if text := letters[0].PayloadSummary + " " + letters[0].Payload; !strings.Contains(text, "too large for the message bus") || strings.Contains(text, "may have reached") {
				t.Fatalf("the letter says %q, want a message that is too large and that nobody can have got", text)
			}
		})
	}
}

func TestTheRouteAndTheDrainFindOneMessagePastWithdrawnCopies(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testTheRouteAndTheDrainFindOneMessagePastWithdrawnCopies)
}

func testTheRouteAndTheDrainFindOneMessagePastWithdrawnCopies(t *testing.T, options ...bus.ConnectOption) {
	for _, row := range []struct {
		name      string
		withdrawn int
		steps     []string
		want      map[string]int
	}{
		{"another message by the drain, then the message by the route", 1, []string{"kept other", "route own"}, map[string]int{"own": 1, "other": 1}},
		{"the message by the route, then another one by the drain", 1, []string{"route own", "kept other"}, map[string]int{"own": 1, "other": 1}},
		{"past two copies, the message by the route and then kept", 2, []string{"route own", "kept own"}, map[string]int{"own": 1}},
		{"past two copies, the message kept and then by the route", 2, []string{"kept own", "route own"}, map[string]int{"own": 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPassRig(t, options...)
			rig.claimed(t, passHolder, passRole, "INFRA")
			key, agent := "own-key-"+id.New(), contracts.LegacyAgentSubject(passHolder)
			message := func(words string) contracts.Envelope {
				return passEnvelope(passRole, "agent", passSender, key, words)
			}
			frame := message("own")
			frame.DedupeKey = callersForwardKey(frame)
			msgID, last := bus.KeyedMsgID(frame, agent), uint64(0)
			for range row.withdrawn {
				frame.EventID = id.New()
				last = plantWithdrawn(t, rig.harness.client, passRole, passHolder, frame, msgID, bus.KeptReceipt{})
				msgID = withdrawnForwardMsgID(msgID, last)
			}
			for _, step := range row.steps {
				by, words, _ := strings.Cut(step, " ")
				if by == "route" {
					rig.route(t, rig.token, message(words), nil).require(t, "the message by the route", http.StatusOK)
					continue
				}
				keepUnderCallersKey(t, rig.harness.client, passRole, message(words), bus.Keep{})
				rig.requireDrained(t, *rig.deps.delivery)
			}
			stored, err := readStoredFrom(testwait.Context(t), rig.harness.client, agent, last+1)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string]int{}
			for _, one := range stored {
				var item contracts.Envelope
				if err := json.Unmarshal(one.Data, &item); err != nil {
					t.Fatal(err)
				}
				got[item.PayloadSummary]++
			}
			if !maps.Equal(got, row.want) {
				t.Fatalf("the holder got %v, want %v", got, row.want)
			}
		})
	}
}

func TestADaemonsNoticeIsKnownPastItsWithdrawnCopyThatNamesNoSender(t *testing.T) {
	t.Parallel()
	const role, holder = "daemon-past-nameless", "ses_daemon_past_nameless"
	rig := newSizedRig(t)
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
	agent, keep := contracts.LegacyAgentSubject(holder), bus.Keep{Receipts: true}
	item := listenerCopy(role, ciphertoken.LegionDaemonSessionPrefix+"CHAIN", "a daemon's notice")
	item.DedupeKey = "legion-notice:" + id.New()
	standing := roleForward{item: item, sessionID: holder}.forwarded()
	standing.DedupeKey = callersForwardKey(item)
	first := bus.KeyedMsgID(standing, agent)
	nameless := standing
	nameless.SourceSession = ""
	withdrawn := plantWithdrawn(t, rig.writer, role, holder, nameless, first, owedReceipt(role, first, item.DedupeKey, item, keep))
	rig.store(t, agent, standing, withdrawnForwardMsgID(first, withdrawn), item.Topic)
	repeat := item
	repeat.EventID = id.New()
	keepUnderCallersKey(t, rig.writer, role, repeat, keep)
	if err := drainKeptRole(testwait.Context(t), rig.cfg, role, time.Now); err != nil {
		t.Fatalf("drain the notice: %v", err)
	}
	if head, err := readKeptLaneHead(testwait.Context(t), rig.harness.client, keptLane{role: role}); err != nil || head.left {
		t.Fatalf("the drain left the lane %+v (%v), want it drained", head, err)
	}
	if stored, err := readStored(testwait.Context(t), rig.harness.client, agent); err != nil || len(stored) != 2 {
		t.Fatalf("the holder has %d copies (%v), want the withdrawn one and the one that stands", len(stored), err)
	}
}

func TestTheNoticesOfTwoDaemonsUnderOneKeyBothArrive(t *testing.T) {
	t.Parallel()
	withAndWithoutAMessageIDKey(t, testTheNoticesOfTwoDaemonsUnderOneKeyBothArrive)
}

func testTheNoticesOfTwoDaemonsUnderOneKeyBothArrive(t *testing.T, options ...bus.ConnectOption) {
	const second, words = "legion-infra-infra-11-reviewer", "one text of two daemons"
	otherDaemon := ciphertoken.LegionDaemonSessionPrefix + "OTHER"
	rig := newPassRig(t, options...)
	rig.broker.Says("other-daemon", daemonAnswer("OTHER", "ada@example.com", rig.caller.JKT()))
	rig.claimed(t, passHolder, passRole, "INFRA")
	rig.claimed(t, passHolder, second, "INFRA")
	key := "legion-notice:" + id.New()
	first := rig.send(t, passOf(t, passDaemon("INFRA"), passEnvelope(passRole, "agent", "", key, words))).require(t, "the first daemon's notice", http.StatusOK)
	notice := passEnvelope(second, "agent", otherDaemon, key, words)
	keepUnderCallersKey(t, rig.harness.client, second, notice, bus.Keep{Receipts: true})
	if err := drainKeptRole(testwait.Context(t), *rig.deps.delivery, second, time.Now); err != nil {
		t.Fatalf("drain the other daemon's notice: %v", err)
	}
	if got := rig.stored(t, contracts.LegacyAgentSubject(passHolder)); len(got) != 2 {
		t.Fatalf("the holder has %d notices, want one of each daemon", len(got))
	}
	routed := rig.route(t, "other-daemon", passEnvelope(passRole, "agent", otherDaemon, key, words), map[string]any{"keep": false, "handoff": false}).require(t, "the other daemon's notice by the route", http.StatusOK)
	if !routed.taken.Duplicate || routed.taken.EventID == "" || routed.taken.EventID == first.taken.EventID {
		t.Fatalf("the route answered the other daemon with %+v, want a duplicate with an event of its own, not the first daemon's message %s", routed.taken, first.taken.EventID)
	}
}
