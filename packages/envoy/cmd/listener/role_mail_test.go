//go:build testhooks

package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/holdermail"
	"github.com/sjawhar/envoy/internal/holdermail/holdermailtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	mailHolder = "ses_mail_holder"
	mailHeir   = "ses_mail_heir"
	mailRole   = "ACME.reviewer"
)

type holderRig struct {
	*relayRig
	service *holdermailtest.Service
	mail    *holderMail
}

func (r *holderRig) reads(t *testing.T, relays *sessionRelays, projects ...string) *holderMail {
	t.Helper()
	relays.nakDelay = 20 * time.Millisecond
	mail := newRoleMailWith(relays.cfg, r.service, projects, metrics.New())
	relays.cfg.roleMail = mail
	t.Cleanup(mail.reader.Stop)
	return mail
}

func holderRigOver(t *testing.T, relay *relayRig, projects ...string) *holderRig {
	t.Helper()
	rig := &holderRig{relayRig: relay, service: holdermailtest.New(mailHolder, 7)}
	rig.mail = rig.reads(t, rig.relays, projects...)
	rig.subscribe(t, consumerRegistration(mailHolder, "e1"))
	return rig
}

func newIdleHolderRig(t *testing.T) *holderRig {
	t.Helper()
	return holderRigOver(t, newRelayRigUnowned(t, relayPauseFirst, relayPauseMax))
}

func newHolderRig(t *testing.T) *holderRig {
	t.Helper()
	rig := newIdleHolderRig(t)
	rig.relays.setOwned(endlessTerm())
	return rig
}

func newHolderRigToldOfALoss(t *testing.T) *holderRig {
	t.Helper()
	expiry := expiryRigOn(t, expiryRelay(t))
	expiry.join(t, mailHolder)
	lost := expiry.store(t, expiry.inbox())
	expiry.pass(t, walkedAge)
	expiry.ageOut(t, lost)
	expiry.requireLoss(t, "after the loss", expiryReturn{resume: &expiry.resume}, lost)
	rig := &holderRig{relayRig: expiry.relayRig, service: holdermailtest.New(mailHolder, 7)}
	rig.mail = rig.reads(t, rig.relays)
	rig.relays.setOwned(endlessTerm())
	return rig
}

func mailEdge(t *testing.T) *edgeGrant {
	t.Helper()
	grant, err := newEdgeGrant("test-machine", []string{"ACME"}, metrics.New())
	require.NoError(t, err)
	return grant
}

func (r *holderRig) onAnEdge(t *testing.T) {
	t.Helper()
	r.relays.cfg.edge = mailEdge(t)
}

func mailItem(name, payload string) contracts.Envelope {
	return contracts.Envelope{
		EventID: name, Source: "agent", SourceEventID: name, SourceSession: "ses_mail_sender", Topic: contracts.RoleTopicPrefix + mailRole,
		DedupeKey: "key-" + name, IssuedAt: 1, PayloadSummary: name, Payload: payload, TraceID: name,
	}
}

func (r *holderRig) keeps(t *testing.T, seq uint64, name, payload string) contracts.Envelope {
	t.Helper()
	item := mailItem(name, payload)
	r.service.Keeps(seq, "copy-"+name, string(marshalListenerEnvelope(t, item)), item.Topic)
	return item
}

func (r *holderRig) word(epoch uint64) native.RolePassMail {
	return native.RolePassMail{HeldRole: native.HeldRole{Project: "ACME", Role: "reviewer", HolderEpoch: epoch}, Session: mailHolder}
}

func (r *holderRig) receipted() []string {
	var copies []string
	for _, copyID := range r.service.Receipts() {
		if !slices.Contains(copies, copyID) {
			copies = append(copies, copyID)
		}
	}
	return copies
}

func (r *holderRig) awaitReceipts(t *testing.T, want ...string) {
	t.Helper()
	testwait.Until(t, "the role service to hold the receipts "+strings.Join(want, ", "), func() (string, bool) {
		got := strings.Join(r.receipted(), ", ")
		return got, got == strings.Join(want, ", ")
	})
}

func (r *holderRig) attach(t *testing.T, answer func(relayedFrame) []string) *sessionStandIn {
	t.Helper()
	return startSessionStandIn(t, r.url, mailHolder, answer)
}

func TestARoleMessageOfTheServiceReachesItsHolderAndGetsItsReceiptAfterTheAnswer(t *testing.T) {
	t.Parallel()
	rig := newHolderRig(t)
	first, second := rig.keeps(t, 1, "a", ""), rig.keeps(t, 2, "b", "")
	standIn := rig.attach(t, nil)
	rig.mail.reader.Push(rig.word(7))

	frames := standIn.receive(t, 1)
	standIn.reply(frames[0], bus.RelayReplyReceived)
	require.Empty(t, rig.service.Receipts(), "a receipt went out before the client had taken the message")
	stored, err := rig.harness.client.JS().GetMsg(bus.Stream, frames[0].seq)
	require.NoError(t, err)
	require.Equal(t, contracts.LegacyAgentSubject(mailHolder), stored.Subject)
	require.Equal(t, "copy-a", stored.Header.Get(bus.RoleCopyHeader))

	standIn.reply(frames[0], bus.RelayReplyDone)
	rig.awaitReceipts(t, "copy-a")
	frames = append(frames, standIn.receive(t, 1)...)
	requireFrames(t, frames, first, second)
	standIn.reply(frames[1], bus.RelayReplyDone)
	rig.awaitReceipts(t, "copy-a", "copy-b")
	awaitAcked(t, rig.consumers, mailHolder, frames[1].seq)
}

func TestAStoredCopyIsJudgedBeforeItsHolderGetsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		change  func(*holdermailtest.Service)
		settles func(*holdermailtest.Service)
	}{
		{"its copy is gone from the mailbox", func(s *holdermailtest.Service) { s.Copies = nil }, nil},
		{"its copy is gone, on an edge listener", func(s *holdermailtest.Service) { s.Copies = nil }, nil},
		{"another session holds the role", func(s *holdermailtest.Service) { s.Session, s.Epoch = mailHeir, 8 }, nil},
		{"the session holds the role with a later epoch", func(s *holdermailtest.Service) { s.Epoch = 8 }, nil},
		{"a listener serves its role again, and the service says nothing", func(s *holdermailtest.Service) { s.Unsettled = true }, nil},
		{"nobody can say now", func(s *holdermailtest.Service) { s.Unsettled = true }, func(s *holdermailtest.Service) { s.Unsettled = false }},
		{"the service has lost who holds what", func(s *holdermailtest.Service) { s.Epoch = 0 }, func(s *holdermailtest.Service) { s.Epoch = 7 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newIdleHolderRig(t)
			if strings.HasSuffix(row.name, "edge listener") {
				rig.onAnEdge(t)
			}
			sides := newRouterRig(t, onSide(roles.GroupListener, 1), onSide(roles.GroupService, 7))
			sides.lookAll(t)
			back := strings.HasPrefix(row.name, "a listener serves")
			if back {
				rig.relays.cfg.sides = sides.roleSides
				rig.mail = rig.reads(t, rig.relays)
			}
			item := rig.keeps(t, 1, "a", "")
			rig.mail.reader.Push(rig.word(7))
			rig.awaitPending(t, mailHolder, 1)
			rig.service.Does(func() { row.change(rig.service) })
			if back {
				sides.says(bus.RoleGroupRest, onSide(roles.GroupListener, 9))
				sides.lookAll(t)
			}

			standIn := rig.attach(t, answerDone)
			rig.relays.setOwned(endlessTerm())
			marker := rig.noneThroughMarker(t, standIn, mailHolder)
			if row.settles == nil {
				awaitAcked(t, rig.consumers, mailHolder, marker.seq)
				require.Empty(t, rig.service.Receipts())
				return
			}
			rig.service.Does(func() { row.settles(rig.service) })
			require.Equal(t, item.EventID, standIn.receive(t, 1)[0].item.EventID)
			rig.awaitReceipts(t, "copy-a")
		})
	}
}

func TestARolesMessagesOfTheServiceReachItsHolderInTheirOrderWhileTheFirstOneWaits(t *testing.T) {
	t.Parallel()
	rig := newIdleHolderRig(t)
	items := []contracts.Envelope{rig.keeps(t, 1, "a", ""), rig.keeps(t, 2, "b", ""), rig.keeps(t, 3, "c", "")}
	rig.mail.reader.Push(rig.word(7))
	rig.awaitPending(t, mailHolder, 3)
	rig.service.Does(func() { rig.service.Unjudged = "copy-a" })
	standIn := rig.attach(t, answerDone)
	rig.relays.setOwned(endlessTerm())
	rig.noneThroughMarker(t, standIn, mailHolder)

	rig.service.Does(func() { rig.service.Unjudged = "" })
	requireFrames(t, standIn.receive(t, 3), items...)
	rig.awaitReceipts(t, "copy-a", "copy-b", "copy-c")
}

func (r *holderRig) judges(t *testing.T, seq uint64, name string) (result roleFrameResult, waits bool) {
	t.Helper()
	acker := &countingAcker{}
	result = r.relays.judgeRoleCopy(t.Context(), mailHolder, "stream-1", bus.SessionMessage{SessionAcker: acker, StreamSeq: seq, Delivered: 1},
		roleCopy{held: r.word(7).HeldRole, id: "copy-" + name}, nil)
	return result, acker.naks.Load() == 1 && !result.nakUntil.IsZero()
}

func TestACopyWaitsForEachEarlierCopyOfItsRoleAndForNothingElse(t *testing.T) {
	t.Parallel()
	rig := newHolderRig(t)
	for i, name := range []string{"a", "b", "c"} {
		rig.keeps(t, uint64(i+1), name, "")
	}
	rig.relays.waiting.waits(roleLine{session: mailHolder, role: mailRole}, 1, time.Now().Add(time.Hour))
	for _, step := range []struct {
		what   string
		change func()
		seq    uint64
		name   string
		waits  bool
	}{
		{"behind a message of the listener's own", nil, 12, "b", false},
		{"the service cannot say", func() { rig.service.Unjudged = "copy-a" }, 11, "a", true},
		{"behind the first", nil, 12, "b", true},
		{"the first again", func() { rig.service.Unjudged = "" }, 11, "a", false},
		{"behind the second, which is still on its way back", nil, 13, "c", true},
		{"the second again", nil, 12, "b", false},
		{"the third again", nil, 13, "c", false},
	} {
		if step.change != nil {
			rig.service.Does(step.change)
		}
		if result, waits := rig.judges(t, step.seq, step.name); waits != step.waits || !waits && result != (roleFrameResult{}) {
			t.Fatalf("%s: copy %s = %+v, want it to wait: %t", step.what, step.name, result, step.waits)
		}
	}
}

func TestNoCopyOfARoleThatCameBackToTheListenerWaitsForAnEarlierOne(t *testing.T) {
	t.Parallel()
	rig := newHolderRig(t)
	sides := newRouterRig(t, onSide(roles.GroupListener, 1), onSide(roles.GroupService, 7))
	sides.lookAll(t)
	rig.relays.cfg.sides = sides.roleSides
	rig.mail = rig.reads(t, rig.relays)
	rig.keeps(t, 1, "a", "")
	rig.keeps(t, 2, "b", "")
	rig.service.Does(func() { rig.service.Unjudged = "copy-a" })
	for seq, name := range []string{"a", "b"} {
		_, waits := rig.judges(t, uint64(11+seq), name)
		require.True(t, waits, "control: copy %s waits while the service serves its role", name)
	}

	sides.says(bus.RoleGroupRest, onSide(roles.GroupListener, 9))
	sides.lookAll(t)
	for seq, name := range []string{"a", "b"} {
		result, _ := rig.judges(t, uint64(11+seq), name)
		require.Equal(t, roleFrameResult{handled: true, ended: true}, result, name)
	}
}

func TestAMoveMakesNoMessageOfItsRolesWaitLongerThanTheFirstDelay(t *testing.T) {
	t.Parallel()
	const role = "legion-acme-acme-1-reviewer"
	for _, row := range []struct {
		name string
		asks func(t *testing.T, relays *sessionRelays, msg bus.SessionMessage) roleFrameResult
	}{
		{"a message in the log", func(t *testing.T, relays *sessionRelays, msg bus.SessionMessage) roleFrameResult {
			msg.Subject = contracts.LegacyAgentSubject(mailHolder)
			msg.Data = marshalListenerEnvelope(t, passEnvelope(role, "agent", "ses_writer", "a-message", "for the holder"))
			return relays.takeOverCheckedFrame(t.Context(), mailHolder, "stream-1", msg, checkedStoredFrame(t, msg.Subject, msg.Data), nil)
		}},
		{"a copy out of the mailbox", func(t *testing.T, relays *sessionRelays, msg bus.SessionMessage) roleFrameResult {
			claim, err := contracts.RoleClaimOf(role)
			require.NoError(t, err)
			return relays.judgeRoleCopy(t.Context(), mailHolder, "stream-1", msg,
				roleCopy{held: native.HeldRole{Role: claim.Role, Project: claim.Project, HolderEpoch: 1}, id: "copy-a"}, nil)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sides := newRouterRig(t, onSide(roles.GroupListener, 1), movingRecord(roles.GroupListener, 2))
			sides.lookAll(t)
			relays := &sessionRelays{
				logger: logging.NewWithWriter("test", io.Discard), clock: sides.clock, nakDelay: time.Second, term: endlessTerm(),
				cfg: listenerDeliveryHandlerConfig{sides: sides.roleSides, takeoverFaults: &takeoverFaultHooks{}},
			}
			setTakeoverFaults(t, relays.cfg, takeoverFaultSet{relayClaimRead: func(role string) error {
				if err := sides.serves(role); err != nil {
					return err
				}
				return errors.New("the store of the claims gives no answer")
			}})
			comesBack := func(seq, delivered uint64, after time.Duration, spared bool, when string) {
				result := row.asks(t, relays, bus.SessionMessage{SessionAcker: &countingAcker{}, StreamSeq: seq, Delivered: delivered})
				require.Equal(t, roleFrameResult{handled: true, nakUntil: sides.clock.Now().Add(after), spared: spared}, result, when)
			}

			comesBack(1, 6, time.Second, true, "while the role moves")
			comesBack(2, 6, time.Second, true, "behind a message of a role that moves")
			sides.says(bus.RoleGroupRest, onSide(roles.GroupListener, 3))
			sides.lookAll(t)
			for tries, after := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second} {
				comesBack(1, uint64(tries+1), after, false, "once the move is over, and nobody can say who holds the role")
				comesBack(2, 6, after, true, "behind a message that comes back later each time")
			}
		})
	}
}

func TestACopyThatWaitsIsLeftToTheNextRelayOnceThisPodsTermIsOver(t *testing.T) {
	t.Parallel()
	relays := &sessionRelays{logger: logging.NewWithWriter("test", io.Discard), clock: clocktest.New(time.Unix(0, 0)), nakDelay: time.Second}
	acker := &countingAcker{}
	judge := func() roleFrameResult {
		return relays.judgeRoleCopy(t.Context(), mailHolder, "stream-1", bus.SessionMessage{SessionAcker: acker, StreamSeq: 1, Delivered: 1}, roleCopy{id: "copy-a"}, nil)
	}
	require.Equal(t, roleFrameResult{handled: true, left: true}, judge())
	require.Zero(t, acker.naks.Load(), "the server holds the copy back though the next relay is ready for it")
	relays.term = endlessTerm()
	require.False(t, judge().left, "control: in its term the relay gives the copy back itself")
	require.EqualValues(t, 1, acker.naks.Load())
}

func TestAListenerThatKnowsNoCopyGivesOutWhatAnEarlierOneStored(t *testing.T) {
	t.Parallel()
	rig := newHolderRig(t)
	item := rig.keeps(t, 1, "a", "")
	standIn := rig.attach(t, nil)
	rig.mail.reader.Push(rig.word(7))
	requireFrames(t, standIn.receive(t, 1), item)
	rig.relays.stop(testwait.Context(t))

	next := startUnownedRelayRig(t, rig.sessionConsumerRig, rig.url, nil)
	rig.reads(t, next.relays)
	next.relays.setOwned(endlessTerm())
	again := standIn.receive(t, 1)
	requireFrames(t, again, item)
	standIn.reply(again[0], bus.RelayReplyDone)
	rig.awaitReceipts(t, "copy-a")
}

func TestAnUnansweredReceiptIsSentAgainAndTheMessageIsNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		rig  func(*testing.T) *holderRig
	}{
		{"a session", newHolderRig},
		{"a session whose record has to take the answer first", newHolderRigToldOfALoss},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := row.rig(t)
			rig.keeps(t, 1, "a", "")
			standIn := rig.attach(t, func(frame relayedFrame) []string {
				if frame.item.EventID == "a" {
					rig.service.Does(func() { rig.service.Unsettled = true })
				}
				return answerDone(frame)
			})
			rig.mail.reader.Push(rig.word(7))
			standIn.receive(t, 1)
			rig.noneThroughMarker(t, standIn, mailHolder)
			require.Empty(t, rig.service.Receipts())

			rig.service.Does(func() { rig.service.Unsettled = false })
			rig.awaitReceipts(t, "copy-a")
			marker := rig.noneThroughMarker(t, standIn, mailHolder)
			awaitAcked(t, rig.consumers, mailHolder, marker.seq)
		})
	}
}

func TestAWithheldRoleMessageGetsItsReceiptOnlyByTheHostsOwnDone(t *testing.T) {
	t.Parallel()
	rig := holderRigOver(t, newRelayRigUnownedAs(t, relayPauseFirst, relayPauseMax, mailEdge(t)), "ACME")
	rig.relays.setOwned(endlessTerm())
	rig.keeps(t, 1, "a", "")
	standIn := rig.attach(t, nil)
	rig.mail.reader.Push(rig.word(7))
	frame := standIn.receive(t, 1)[0]

	standIn.withhold(frame)
	awaitAcked(t, rig.consumers, mailHolder, frame.seq)
	standIn.reply(frame, bus.RelayReplyReceived)
	rig.noneThroughMarker(t, standIn, mailHolder)
	require.Empty(t, rig.service.Receipts(), "a message that no host has finished got its receipt")

	standIn.reply(frame, bus.RelayReplyDone)
	rig.awaitReceipts(t, "copy-a")
}

func TestTheNextHolderOfARoleGetsWhatTheLastOneDidNotTake(t *testing.T) {
	t.Parallel()
	rig := newHolderRig(t)
	item := rig.keeps(t, 1, "a", "")
	rig.mail.reader.Push(rig.word(7))
	rig.awaitHeld(t, mailHolder, 1)

	rig.subscribe(t, consumerRegistration(mailHeir, "e1"))
	heir := startSessionStandIn(t, rig.url, mailHeir, answerDone)
	rig.service.Does(func() { rig.service.Session, rig.service.Epoch = mailHeir, 8 })
	word := rig.word(8)
	word.Session = mailHeir
	rig.mail.reader.Push(word)
	requireFrames(t, heir.receive(t, 1), item)
	rig.awaitReceipts(t, "copy-a")
	rig.noneThroughMarker(t, rig.attach(t, answerDone), mailHolder)
}

func TestAModeThatTheHolderDoesNotTakeIsRefusedAtTheService(t *testing.T) {
	t.Parallel()
	rig := newHolderRig(t)
	rig.keeps(t, 1, "a", `{"delivery":{"mode":"steer"}}`)
	taken := rig.keeps(t, 2, "b", "")
	standIn := rig.attach(t, answerDone)
	rig.mail.reader.Push(rig.word(7))
	requireFrames(t, standIn.receive(t, 1), taken)
	rig.awaitReceipts(t, "copy-b")
	require.Equal(t, []string{"copy-a host_refused"}, rig.service.Refusals())
}

func TestAGapReachesItsHolderOnceAlsoAfterARestart(t *testing.T) {
	t.Parallel()
	rig := newHolderRig(t)
	rig.service.Does(func() { rig.service.GapAt = uint64(time.Date(2026, 12, 31, 9, 30, 0, 0, time.UTC).UnixMilli()) })
	item := rig.keeps(t, 5, "a", "")
	standIn := rig.attach(t, answerDone)
	rig.mail.reader.Push(rig.word(7))
	frames := standIn.receive(t, 2)
	word := frames[0].item
	require.Equal(t, "Messages to your role reviewer may be missing.", word.PayloadSummary)
	require.Contains(t, word.Payload, "At 2026-12-31T09:30:00Z")
	require.NotContains(t, word.Payload+word.PayloadSummary, "ACME", "the word names the role's project")
	require.Empty(t, word.Role, "the relay takes a word with a role's mark for a message of the role, and asks who holds it")
	require.Equal(t, item.EventID, frames[1].item.EventID)
	stored, err := rig.harness.client.JS().GetMsg(bus.Stream, frames[0].seq)
	require.NoError(t, err)
	require.Empty(t, stored.Header.Get(bus.RoleCopyHeader))

	rig.awaitReceipts(t, "copy-a")
	awaitAcked(t, rig.consumers, mailHolder, frames[1].seq)

	rig.restarts(t)
	rig.relays.setOwned(endlessTerm())
	rig.readsTheMailbox(t)
	later := rig.keeps(t, 6, "b", "")
	rig.mail.reader.Push(rig.word(7))
	require.Equal(t, later.EventID, standIn.receive(t, 1)[0].item.EventID)
}

func TestAnEdgeTellsOfAGapOnlyWhereTheTokenNamesTheRolesProject(t *testing.T) {
	t.Parallel()
	rig := newIdleHolderRig(t)
	host := roleMailHost{cfg: rig.relays.cfg, projects: []string{"INFRA", "PRIV"}}
	subject := contracts.LegacyAgentSubject(mailHolder)
	for _, role := range []string{"reviewer", "legion-priv-priv-1-tester"} {
		require.NoError(t, host.TellGap(testwait.Context(t), mailHolder, native.HeldRole{Project: "PRIV", Role: role, HolderEpoch: 7}, 1))
		stored := rig.lastOn(t, subject)
		require.NotNil(t, stored)
		require.Contains(t, string(stored.Data), "Messages to your role "+role+" may be missing.")
		frame, refusal := copyrules.ReadStoredFrame(stored.Subject, stored.Data)
		require.Empty(t, refusal)
		scope := checkedCopyScope(mailHolder, subject, frame)
		require.Equal(t, frameDrop, edgeFrameVerdict(nil, []string{"INFRA"}, scope).action, "a token that hides PRIV reads the name of the role %s", role)
		require.Equal(t, framePass, edgeFrameVerdict(nil, []string{"INFRA", "PRIV"}, scope).action, "a token that names PRIV hears nothing of the role %s", role)
	}
}

func TestTheWordThatMailWaitsReachesEveryListener(t *testing.T) {
	t.Parallel()
	rig := newHolderRig(t)
	item := rig.keeps(t, 1, "a", "")
	standIn := rig.attach(t, answerDone)
	elsewhere := holdermailtest.New(mailHolder, 7)
	other := newRoleMailWith(rig.relays.cfg, elsewhere, nil, metrics.New())
	t.Cleanup(other.reader.Stop)
	beside := *rig.deps
	beside.client = relayRigClient(t, rig.url)
	for deps, mail := range map[*listenerDeps]*holderMail{rig.deps: rig.mail, &beside: other} {
		pass := newRoleMailPush(deps, mail, newListenerRequests(metrics.New()), rig.harness.config.logger)
		require.NoError(t, pass.subscribe())
		t.Cleanup(func() {
			pass.drain()
			pass.await(testwait.Context(t))
		})
	}
	word, err := native.EncodeRolePassMail(rig.word(7))
	require.NoError(t, err)
	require.NoError(t, testnats.Connect(t, rig.url).Publish(native.RolePassMailSubject, word))
	requireFrames(t, standIn.receive(t, 1), item)
	testwait.Eventually(t, "the other listener to read the mailbox", func() bool { return len(elsewhere.Asked()) > 0 })
	rig.awaitReceipts(t, "copy-a")
}

func TestAnEdgeListenerReadsWithNoWordThatMailWaits(t *testing.T) {
	t.Parallel()
	rig := &holderRig{relayRig: newRelayRigUnowned(t, relayPauseFirst, relayPauseMax), service: holdermailtest.New(mailHolder, 7)}
	fake := clocktest.New(time.Now())
	rig.relays.cfg.clock = fake
	rig.mail = rig.reads(t, rig.relays, "ACME")
	rig.onAnEdge(t)
	rig.subscribe(t, consumerRegistration(mailHolder, "e1"))
	rig.relays.setOwned(endlessTerm())
	standIn := rig.attach(t, answerDone)
	first := rig.keeps(t, 1, "a", "")
	rig.service.Does(func() {
		rig.service.HeldBy = []native.RoleHeldBy{{HeldRole: rig.word(7).HeldRole, Session: mailHolder}}
	})

	rig.mail.start(rig.deps, servicePresented(bus.ServiceTokenFileEnvVar), newListenerRequests(metrics.New()), rig.harness.config.logger)
	requireFrames(t, standIn.receive(t, 1), first)
	require.Nil(t, rig.mail.push, "an edge listener subscribes to a subject that its grant does not hold")
	rig.awaitReceipts(t, "copy-a")
	second := rig.keeps(t, 2, "b", "")
	fake.AwaitArmedWhere(t, "the wait for the next look alone, with the store of the first message answered", func(armed []time.Time) bool { return len(armed) == 1 })
	fake.Advance(edgeRoleMailRead)
	requireFrames(t, standIn.receive(t, 1), second)
	rig.awaitReceipts(t, "copy-a", "copy-b")
	require.Len(t, rig.service.Listed(), 1, "the holders are asked for once a minute")
}

func TestAListenerThatHearsTheWordAsksForNoHoldersAndReadsAgainAfterAReconnect(t *testing.T) {
	t.Parallel()
	rig := newHolderRig(t)
	first := rig.keeps(t, 1, "a", "")
	rig.service.Does(func() {
		rig.service.HeldBy = []native.RoleHeldBy{{HeldRole: rig.word(7).HeldRole, Session: mailHolder}}
	})
	standIn := rig.attach(t, answerDone)
	rig.mail.start(rig.deps, servicePresented(bus.ServiceTokenFileEnvVar), newListenerRequests(metrics.New()), rig.harness.config.logger)
	t.Cleanup(rig.mail.stop)
	require.True(t, rig.mail.stands.Load())
	rig.noneThroughMarker(t, standIn, mailHolder)
	require.Empty(t, rig.service.Listed())

	rig.mail.reader.Push(rig.word(7))
	requireFrames(t, standIn.receive(t, 1), first)
	rig.awaitReceipts(t, "copy-a")
	lost := rig.keeps(t, 2, "b", "")
	require.NoError(t, rig.harness.client.Conn.ForceReconnect())
	require.Equal(t, lost.EventID, standIn.receive(t, 1)[0].item.EventID)
}

func TestAStoredCopyNamesItsRoleAndItsCopy(t *testing.T) {
	t.Parallel()
	rig := newIdleHolderRig(t)
	host := roleMailHost{cfg: rig.relays.cfg}
	for _, held := range []native.HeldRole{
		{Project: "ACME", Role: "reviewer", HolderEpoch: 7},
		{Project: "INFRA", Role: "legion-infra-infra-9-reviewer", HolderEpoch: 8},
	} {
		item := mailItem("item-"+held.Role, "")
		item.Topic = contracts.RoleTopicPrefix + contracts.RoleClaimKey(held.Project, held.Role)
		message := holdermail.Message{Session: mailHolder, Held: held, Item: item, Copy: native.RoleMailCopy{Copy: id.New(), Seq: 1, OriginSubject: item.Topic}}
		before := rig.lastOn(t, contracts.LegacyAgentSubject(mailHolder))
		require.NoError(t, host.Store(testwait.Context(t), message))
		stored := rig.lastOn(t, contracts.LegacyAgentSubject(mailHolder))
		require.NotNil(t, stored)
		require.NoError(t, host.Store(testwait.Context(t), message), "the copy is stored already")
		require.Equal(t, stored.Sequence, rig.lastOn(t, stored.Subject).Sequence, "a copy is stored twice")
		if before != nil {
			require.Greater(t, stored.Sequence, before.Sequence)
		}
		frame, refusal := copyrules.ReadStoredFrame(stored.Subject, stored.Data)
		require.Empty(t, refusal)
		copied, ours := roleCopyOf(bus.SessionMessage{Subject: stored.Subject, Header: stored.Header, Data: stored.Data}, frame)
		require.True(t, ours)
		require.Equal(t, roleCopy{held: held, id: message.Copy.Copy, place: 1}, copied)

		for epoch, want := range map[int64]uint64{native.JSONSequenceMax: native.JSONSequenceMax, native.JSONSequenceMax + 1: 0} {
			made := item
			made.HolderEpoch = &epoch
			frame, refusal := copyrules.ReadStoredFrame(stored.Subject, marshalListenerEnvelope(t, made))
			require.Empty(t, refusal)
			copied, _ := roleCopyOf(bus.SessionMessage{Subject: stored.Subject, Header: stored.Header}, frame)
			require.Equal(t, want, copied.held.HolderEpoch, "a made message keeps the real ones of its role back")
		}

		message.Held.HolderEpoch++
		require.NoError(t, host.Store(testwait.Context(t), message))
		require.Greater(t, rig.lastOn(t, stored.Subject).Sequence, stored.Sequence, "a session that takes the role again gets the copy again")
	}
	item := mailItem("too-large", strings.Repeat("x", int(rig.harness.client.Conn.MaxPayload())))
	err := host.Store(testwait.Context(t), holdermail.Message{Session: mailHolder, Held: native.HeldRole{Project: "ACME", Role: "reviewer", HolderEpoch: 7}, Item: item, Copy: native.RoleMailCopy{Copy: "copy-large", Seq: 3, OriginSubject: item.Topic}})
	require.ErrorIs(t, err, holdermail.ErrTooLarge)
}

func (r *holderRig) lastOn(t *testing.T, subject string) *natsgo.RawStreamMsg {
	t.Helper()
	stored, err := r.harness.client.JS().GetLastMsg(bus.Stream, subject)
	if err != nil {
		require.ErrorIs(t, err, natsgo.ErrMsgNotFound)
		return nil
	}
	return stored
}

func TestAListenerAsksForASessionInTheSessionsOwnRights(t *testing.T) {
	t.Parallel()
	entry := func(projects, refused []string, token bool) session.SessionEntry {
		return session.SessionEntry{ClientInstanceID: "client-1", Projects: projects, RefusedProjects: refused, BrokerToken: token}
	}
	for _, row := range []struct {
		name   string
		entry  session.SessionEntry
		within []string
		want   []string
	}{
		{"its projects", entry([]string{"INFRA", "ACME", "ACME"}, nil, true), nil, []string{"ACME", "INFRA"}},
		{"less those that it was refused", entry([]string{"INFRA", "ACME"}, []string{"INFRA"}, true), nil, []string{"ACME"}},
		{"on an edge only the edge's own", entry([]string{"INFRA", "ACME"}, nil, true), []string{"ACME", "OTHER"}, []string{"ACME"}},
		{"none is left", entry([]string{"INFRA"}, nil, true), []string{"ACME"}, nil},
		{"no broker vouched for them", entry([]string{"INFRA"}, nil, false), nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want := native.CanonicalScope{Scope: native.RoleScopePublic, Projects: []string{}, OnBehalfOf: native.RoleUnverified}
			if row.want != nil {
				want.Scope, want.Projects, want.OnBehalfOf = native.RoleScopeNamed, row.want, "listener:example"
			}
			got := roleCallerOf(mailHolder, row.entry, row.within, "example")
			require.Equal(t, native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: mailHolder, Session: mailHolder, Process: "client-1", Scope: want}, got)
			ceiling, err := natsgrant.RoleListenerScope("example", true, nil)
			require.NoError(t, err)
			_, err = native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Ceiling: &ceiling, Delegated: &got})
			require.NoError(t, err)
		})
	}
}

func TestOnlyTheListenerOfASessionReadsItsRoles(t *testing.T) {
	t.Parallel()
	rig := newIdleHolderRig(t)
	host := roleMailHost{cfg: rig.relays.cfg}
	_, ours := host.Caller(mailHolder)
	require.True(t, ours)
	_, ours = host.Caller("ses_mail_unknown")
	require.False(t, ours, "an unknown session")
	elsewhere := host
	elsewhere.cfg.machineID = "other-machine"
	_, ours = elsewhere.Caller(mailHolder)
	require.False(t, ours, "a session of another listener")
	require.NoError(t, rig.deps.sessions.Put("ses_mail_daemon", session.SessionEntry{MachineID: host.cfg.machineID}))
	_, ours = host.Caller("ses_mail_daemon")
	require.False(t, ours, "a session with no consumer")
}

func roleCopyHeader() natsgo.Header { return natsgo.Header{bus.RoleCopyHeader: {"copy-a"}} }

func TestTheListenerReportsNoRolesCopyThatItCannotPlace(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		header natsgo.Header
		wakes  int
	}{
		"a copy of the role's mailbox":         {roleCopyHeader(), 0},
		"control: the same message of its own": {natsgo.Header{}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			harness := unplaceableHarness(t)
			cfg := harness.config
			cfg.now = func() time.Time { return time.Now().Add(cfg.agentWait()) }
			subject := contracts.LegacyAgentSubject(mailHolder)
			item := roleForward{item: mailItem("a", ""), sessionID: mailHolder, holderEpoch: 7}.forwarded()
			run := startStoredDeliveryThrough(t, harness, jetStreamDeliveryHandler(cfg), mailHolder, subject, item, row.header)
			awaitDurableState(t, harness.client, run.consumer, 0, run.seq)
			require.Len(t, storedWakeCopies(t, harness.client, wakeKindAgent, mailHolder), row.wakes)
			require.NoError(t, harness.client.Conn.FlushWithContext(testwait.Context(t)))
			letters, _, err := run.exceptions.Pending()
			require.NoError(t, err)
			require.Zero(t, letters)
		})
	}
}

func TestTheListenerTellsNoEndOfARolesCopy(t *testing.T) {
	t.Parallel()
	rig := newExpiryRig(t)
	item := roleForward{item: mailItem("a", ""), sessionID: expirySession, holderEpoch: 7}.forwarded()
	_, err := rig.harness.client.JS().PublishMsg(&natsgo.Msg{Subject: rig.inbox(), Data: marshalListenerEnvelope(t, item), Header: roleCopyHeader()})
	require.NoError(t, err)
	ordinary := rig.store(t, rig.inbox())
	rig.pass(t, walkedAge)
	rig.requireOwed(t, "after the walk", ordinary)
}

func TestATakeoverLeavesARolesCopyWithItsHolder(t *testing.T) {
	t.Parallel()
	item := roleForward{item: mailItem("a", ""), sessionID: mailHolder, holderEpoch: 7}.forwarded()
	body, err := json.Marshal(item)
	require.NoError(t, err)
	stored := bus.StoredMessage{Subject: contracts.LegacyAgentSubject(mailHolder), Data: body, Time: time.Now()}
	record := bus.TakeoverRecord{Role: mailRole, Previous: mailHolder}
	_, kind := takenMessage(stored, record, true)
	require.NotEqual(t, takenNone, kind, "control: the same message of the listener is taken over")
	stored.Keep.RoleCopy = "copy-a"
	_, kind = takenMessage(stored, record, true)
	require.Equal(t, takenNone, kind)
}

func TestAListenerAsksTheServiceInItsOwnNameForItsSession(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client := relayRigClient(t, url)
	service, err := newRoleService(client.Connection, "example.host", nil)
	require.NoError(t, err)
	edge, err := newRoleService(client.Connection, "example.host", []string{"ACME"})
	require.NoError(t, err)
	require.NotEqual(t, service.contextID, edge.contextID)
	calls, answering := roleMailCalls{service}, testnats.Connect(t, url)
	asked := make(chan *natsgo.Msg, 8)
	_, err = answering.Subscribe(native.RoleServicePrefix+">", func(msg *natsgo.Msg) {
		asked <- msg
		_ = msg.Respond([]byte(`{}`))
	})
	require.NoError(t, err)
	require.NoError(t, answering.FlushWithContext(testwait.Context(t)))
	by := roleCallerOf(mailHolder, session.SessionEntry{ClientInstanceID: "client-1", BrokerToken: true, Projects: []string{"ACME"}}, nil, calls.identity)
	held := native.HeldRole{Project: "ACME", Role: "reviewer", HolderEpoch: 7}
	ended := native.RoleReceiptRequest{HeldRole: held, Copy: strings.Repeat("ab", 32), Seq: 1}
	ctx := testwait.Context(t)
	asks := map[string]func() error{
		native.RoleHoldersVerb: func() error { _, err := calls.Holders(ctx, native.RoleHoldersRequest{}); return err },
		native.RoleCallVerbCatchup: func() error {
			_, err := calls.Catchup(ctx, by, native.RoleCatchupRequest{HeldRole: held})
			return err
		},
		native.RoleCallVerbReceipt: func() error { _, err := calls.Receipt(ctx, by, ended); return err },
		native.RoleCallVerbRefuse: func() error {
			_, err := calls.Refuse(ctx, by, native.RoleRefuseRequest{RoleReceiptRequest: ended, Reason: native.DeadLetterReason{Kind: native.RefuseKindHostRefused}})
			return err
		},
	}
	require.Len(t, asks, reflect.TypeOf(calls).NumMethod(), "a call to the role service has no row")
	ownName := native.RoleServiceOnBehalfOf(native.RoleCallerListener, calls.identity)
	mayBearIt := []string{native.RoleCallVerbCatchup, native.RoleCallVerbReceipt, native.RoleCallVerbRefuse}
	for verb, ask := range asks {
		refused := ask()
		require.Error(t, refused, "an answer that says nothing")
		require.Len(t, asked, 1, "%s: %v", verb, refused)
		msg := <-asked
		want, err := native.RoleServiceSubject(verb, native.RoleCallerListener, calls.identity, calls.contextID)
		require.NoError(t, err)
		require.Equal(t, want, msg.Subject)
		require.True(t, strings.HasPrefix(msg.Reply, calls.replies+"."), msg.Reply)
		authority, err := native.DecodeRoleRequestAuthority([]byte(msg.Header.Get(native.RoleAuthorityHeader)))
		require.NoError(t, err)
		require.Equal(t, &calls.scope, authority.Ceiling)
		if verb == native.RoleHoldersVerb {
			require.Nil(t, authority.Delegated)
		} else {
			require.Equal(t, &by, authority.Delegated)
		}
		bearsIt := authority.Delegated != nil && authority.Delegated.Scope.OnBehalfOf == ownName
		require.False(t, bearsIt && !slices.Contains(mayBearIt, verb), "%s: the service takes the listener for the holder of a claim or the sender of a message", verb)
	}
}

func TestAClaimThatIsPassedOnBringsTheMailThatWaits(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	mail := newRoleMail(rig.relays.cfg, nil, metrics.New())
	t.Cleanup(mail.reader.Stop)
	rig.deps.delivery.roleMail = mail
	rolestoretest.Private(t, rig.admin, "PRIV")
	sender := rig.register(t, sidesOther, "epoch-1", "PRIV")
	requireStatus(t, rig.publish(t, sender, sidesOther, sidesSecret, "waits"), http.StatusAccepted, "a send to a role that nobody holds")
	signs := func(projects ...string) string {
		return signSidesSession(t, rig.broker, rig.caller.JKT(), sidesHolder, sidesPerson, native.TokenMemberFull, projects...)
	}
	rig.heartbeat(t, signs("INFRA"), sidesHolder, "epoch-1")
	arrived := func() (string, bool) {
		stored, err := rig.harness.client.JS().GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(sidesHolder))
		if err != nil {
			return err.Error(), false
		}
		return string(stored.Data), stored.Header.Get(bus.RoleCopyHeader) != ""
	}
	token := signs("INFRA", "PRIV")

	var writes bus.KeyValue
	swapRegistryInterestHandle(t, rig.deps.registry, func(current bus.KeyValue) bus.KeyValue {
		writes = current
		return current
	})
	failInterestUpdates(t, rig.deps.registry, natsgo.ErrTimeout)
	requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesSecret}),
		http.StatusServiceUnavailable, "a claim that the role service grants and the session's records do not take")
	early := testwait.Holds(time.Second, 10*time.Millisecond, func() bool {
		_, stored := arrived()
		return stored
	})
	require.False(t, early, "the message is on the session's subject before the session's record has the projects of the claim")

	swapRegistryInterestHandle(t, rig.deps.registry, func(bus.KeyValue) bus.KeyValue { return writes })
	rig.takes(t, token, sidesHolder, sidesSecret)
	testwait.Until(t, "the message on the subject of the session whose claim is the first to name the role's project", arrived)
}
