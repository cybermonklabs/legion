//go:build natslive

package catchup_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// transferStart is the start of every test-written transfer key's commit, transferDigest the link
// digest of its transition, and movedPlace the place in the chain of the move moved's history holds.
const (
	transferStart  = 40
	transferDigest = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	movedPlace     = 7
)

// The verified transition histories the gate's rows read: test-written from the transition
// contract's current-profile result (point 2 of the contract, with the newest move from legacy to
// native under the same head), since no reader of the chain serves one yet.

// transition is a transition to profile at place in the chain, with reason.
func transition(profile string, place uint64, reason string) *catchup.Transition {
	return &catchup.Transition{Target: catchup.Profile{Name: profile, Version: "1"}, Reason: reason, Place: place, Digest: transferDigest, CommittedAt: time.Now()}
}

// moveReason is the reason of the move that appends transferID's transition.
func moveReason(t *testing.T, transferID string) string {
	t.Helper()
	reason, err := native.TransitionReason(transferID)
	if err != nil {
		t.Fatalf("the reason of transfer %s: %v", transferID, err)
	}
	return reason
}

// moved is the history of a session moved from legacy to native once, by transferID.
func moved(t *testing.T, transferID string) catchup.ProfileReading {
	move := transition(catchup.ProfileNative, movedPlace, moveReason(t, transferID))
	return catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}, Newest: move, NewestMove: move}
}

// movedBack is the history of a session moved from legacy to native by transferID, then back to
// legacy.
func movedBack(t *testing.T, transferID string) catchup.ProfileReading {
	return catchup.ProfileReading{
		Head:       catchuptest.HistoryHead,
		Baseline:   catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"},
		Newest:     transition(catchup.ProfileLegacy, movedPlace+1, "a move back"),
		NewestMove: transition(catchup.ProfileNative, movedPlace, moveReason(t, transferID)),
	}
}

// roundTrip is the history of a session created native, moved back to legacy, then moved to
// native again by transferID.
func roundTrip(t *testing.T, transferID string) catchup.ProfileReading {
	again := transition(catchup.ProfileNative, 9, moveReason(t, transferID))
	return catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileNative, Version: "1"}, Newest: again, NewestMove: again}
}

// emptyHistory is the history of a session no transition holds, under the baseline profile.
func emptyHistory(profile string) catchup.ProfileReading {
	return catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: profile, Version: "1"}}
}

type moveChain struct {
	t         *testing.T
	histories *catchuptest.Histories
	sid       string
}

func chainOf(t *testing.T, histories *catchuptest.Histories, sid string) moveChain {
	c := moveChain{t: t, histories: histories, sid: sid}
	c.set(nil, nil)
	return c
}

func (c moveChain) set(newest, newestMove *catchup.Transition) {
	c.histories.Set(c.sid, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}, Newest: newest, NewestMove: newestMove})
}

func (c moveChain) toNative(transferID string, place uint64) {
	c.t.Helper()
	move := transition(catchup.ProfileNative, place, moveReason(c.t, transferID))
	c.set(move, move)
}

func (c moveChain) toLegacy(place uint64) {
	c.set(transition(catchup.ProfileLegacy, place, "a move back"), c.histories.Reading(c.sid).NewestMove)
}

// gate is one row of the transfer gate: the rig, its replica and the replica's history reader and
// log, and the row's own session and transfer key state. cut is ENVOY_MAILBOXES' tail before and
// after the registration register sent last, between which that registration captured its own cut,
// and bucket the last sequence of envoy_context_records' stream before it.
type gate struct {
	t         *testing.T
	r         *rig
	a         *replica
	histories *catchuptest.Histories
	logs      *logLines
	sid       string
	keyState  native.TransferState
	cut       [2]uint64
	bucket    uint64
}

// logLines is a replica's log, each line as slog's JSON handler writes it.
type logLines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// errorsNaming counts the error lines that name session sid.
func (l *logLines) errorsNaming(sid string) int {
	return len(l.naming("ERROR", sid))
}

func (l *logLines) naming(level, sid string) []map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var lines []map[string]any
	for line := range strings.Lines(l.buf.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil && fields["level"] == level && fields["session"] == sid {
			lines = append(lines, fields)
		}
	}
	return lines
}

// startGate starts the replica of a gate's rig, with a history reader and a log of its own.
func startGate(r *rig) (*replica, *catchuptest.Histories, *logLines) {
	histories := catchuptest.NewHistories()
	logs := &logLines{}
	a := r.start("a", 0, replicaConfig{histories: histories, logger: slog.New(slog.NewJSONHandler(logs, nil))})
	return a, histories, logs
}

// transferFollowed are the followed subjects of every committed transfer key a row writes, each
// under a topic key of its transfer.
var transferFollowed = []string{gammaTopic, alphaTopic}

// digestOf is value's digest as a transfer state names a source stream or a profile version
// (native.TransferDigest).
func digestOf(t *testing.T, value string) string {
	t.Helper()
	digest, err := native.TransferDigest(value)
	if err != nil {
		t.Fatalf("the digest of %q: %v", value, err)
	}
	return digest
}

// topicDigests is the topic digest of each of subjects (native.TopicDigest).
func topicDigests(t *testing.T, subjects []string) []string {
	t.Helper()
	digests := make([]string, len(subjects))
	for i, subject := range subjects {
		digest, err := native.TopicDigest(subject)
		if err != nil {
			t.Fatalf("the topic digest of %s: %v", subject, err)
		}
		digests[i] = digest
	}
	return digests
}

func (g *gate) movePlace() uint64 {
	if g.histories != nil {
		if move := g.histories.Reading(g.sid).NewestMove; move != nil {
			return move.Place
		}
	}
	return movedPlace
}

// key is a transfer key of the row's session in state, for transferID, whose source stream is
// ENVOY_NOTIFICATIONS by its digest: its commit's start is transferStart, its topics the digests of
// transferFollowed, its transition at the place of the session's newest move in the history the
// row's replica reads, movedPlace where it holds none, and floorUnknown, when not empty, the reason
// no record supports its floor.
func (g *gate) key(state native.TransferState, transferID string, floorUnknown native.FloorUnknownReason) native.Transfer {
	g.t.Helper()
	key := native.Transfer{
		State:        state,
		TransferID:   transferID,
		SessionID:    g.sid,
		SourceStream: digestOf(g.t, g.r.writer.NotificationsIdentity()),
		Profile:      native.TransferProfile{Name: native.TransferProfileNative, Version: digestOf(g.t, "1")},
	}
	switch state {
	case native.TransferCommitted, native.TransferOpen, native.TransferActivated:
		key.Commit = &native.TransferCommit{
			Start:      transferStart,
			Reason:     floorUnknown,
			Topics:     topicDigests(g.t, transferFollowed),
			Transition: native.TransitionIdentity{Place: g.movePlace(), Link: transferDigest, At: time.Now().UTC().Truncate(time.Millisecond)},
		}
	}
	if state == native.TransferOpen || state == native.TransferActivated {
		key.RoleCut = "role-cut." + catchuptest.CopyProject + ".1"
	}
	return key
}

// put writes key as the session's transfer key, which must be in the state the row declares, and
// for a committed key the topic key of each of transferFollowed.
func (g *gate) put(key native.Transfer) native.Transfer {
	g.t.Helper()
	var followed []string
	if key.Commit != nil {
		followed = transferFollowed
	}
	return g.putFollowing(key, followed)
}

// putFollowing is put with the topic key of each of followed, whatever key's topics name.
func (g *gate) putFollowing(key native.Transfer, followed []string) native.Transfer {
	g.t.Helper()
	if key.State != g.keyState {
		g.t.Fatalf("the row writes a %s transfer key, but declares %q", key.State, g.keyState)
	}
	g.r.writer.Transfer(key, followed...)
	return key
}

// register registers the context of index index of the row's session, accepting betaTopic and
// asking start when it is not nil, as a library does (contextClient.admit): a new context's
// challenge is acknowledged before its registration commits. It returns the context and the last
// answer, and keeps the gate's cut and bucket for the checks of that answer. A request that asks a
// start goes once ENVOY_MAILBOXES' tail is past it, since a cut equal to that start would not show
// which of the two a commit took.
func (g *gate) register(index int, start *uint64) (*contextClient, registrationReply) {
	g.t.Helper()
	c := g.r.contextOf(1, g.sid, index)
	request := c.registerRequest(betaTopic)
	request.Start = start
	for start != nil && g.r.writer.MailboxTail() <= *start {
		g.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: g.sid, ContextID: newContext()})
	}
	g.cut[0], g.bucket = g.r.writer.MailboxTail(), g.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	answer, _ := c.admit(request)
	g.cut[1] = g.r.writer.MailboxTail()
	return c, answer
}

func at(place *uint64, want uint64) bool { return place != nil && *place == want }

func jsonText(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// ordinary fails the row unless answer admits an ordinary registration: no transfer and no place in
// the answer or the record, whose accepted set is the topic the request asked, and whose start is
// its own cut, whatever start the request asked: the watermark of the answer and the record is
// ENVOY_MAILBOXES' tail under its identity as the registration captured them.
func (g *gate) ordinary(c *contextClient, answer registrationReply) {
	g.t.Helper()
	result := admitted(g.t, "the registration", answer)
	record := c.recordAt(result.Commit.Seq).record
	topics := g.r.headTopics(c.sid, c.ctx, record.Follows)
	if result.Transfer != nil || result.Place != nil || record.Registration.Transfer != nil || record.Registration.Place != nil || record.Change.Kind != listenerwire.CatchupChangeRegistration || !slices.Equal(topics, []string{betaTopic}) {
		g.t.Errorf("the registration answered transfer %+v and stored %+v with topics %v, want ordinary beta registration", result.Transfer, record, topics)
	}
	identity, watermark := g.r.writer.MailboxIdentity(), record.Registration.Watermark
	if watermark.MailboxStreamID != identity || watermark.Seq < g.cut[0] || watermark.Seq > g.cut[1] || result.Commit.Watermark.Seq != watermark.Seq {
		g.t.Errorf("the registration stored the watermark %+v and answered the watermark %+v, want its own cut: the tail of %s under %s, from %d to %d",
			watermark, result.Commit.Watermark, native.MailboxStream, identity, g.cut[0], g.cut[1])
	}
}

// activation fails the row unless answer admits the activation of key: the answer and the record
// carry the head's activation member, the key's transfer id, start and floor_unknown, whatever the
// request asked, and beside it the place of key's transition, which the session's latch names with
// the transfer; and the record follows the subjects of the transfer's topic keys, transferFollowed.
func (g *gate) activation(c *contextClient, answer registrationReply, key native.Transfer) listenerwire.CatchupRegisterResult {
	g.t.Helper()
	result := admitted(g.t, "the activation", answer)
	want := listenerwire.CatchupHeadTransfer{ID: key.TransferID, Start: key.Commit.Start, FloorUnknown: key.Commit.FloorUnknown()}
	record := c.recordAt(result.Commit.Seq).record
	if !reflect.DeepEqual(result.Transfer, &want) || !reflect.DeepEqual(record.Registration.Transfer, &want) {
		g.t.Errorf("the activation answered the transfer %+v and stored %+v, want the key's %+v", result.Transfer, record.Registration.Transfer, want)
	}
	place := key.Commit.Transition.Place
	if !at(result.Place, place) || !at(record.Registration.Place, place) {
		g.t.Errorf("the activation answered place %s and stored %s, want the transfer's place %d in both", jsonText(g.t, result.Place), jsonText(g.t, record.Registration.Place), place)
	}
	latchIs(g.t, g.r, "the activation", c.sid, &listenerwire.CatchupSlotLatch{Transfer: key.TransferID, Place: place})
	if followed, actual := slices.Sorted(slices.Values(transferFollowed)), g.r.headTopics(c.sid, c.ctx, record.Follows); !slices.Equal(actual, followed) {
		g.t.Errorf("the activation follows %v, want the subjects of the transfer's topic keys %v", actual, followed)
	}
	return result
}

// refused fails the row unless answer is code with its retry, and the registration wrote nothing
// (wroteNothing).
func (g *gate) refused(c *contextClient, answer registrationReply, code listenerwire.CatchupRefusalCode) {
	g.t.Helper()
	if answer.Refusal == nil || answer.Refusal.Refused != string(code) || answer.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(answer)
		g.t.Errorf("the registration was answered %s, want %s with retry_after_ms %d", raw, code, listenerwire.CatchupUnavailableRetryAfterMs)
	}
	g.wroteNothing(c, "the refused registration")
}

// wroteNothing fails the row unless the registration register sent last wrote nothing to
// envoy_context_records: the context's head key holds no creation record and no head, no key under
// the context's ckey holds a topic text, an authority part or a staged part, its subject holds no
// record, and the bucket stream's last sequence is the one before the registration.
func (g *gate) wroteNothing(c *contextClient, what string) {
	g.t.Helper()
	c.noRecords(what)
	if head := g.r.writer.Head(c.sid, c.ctx); head.Revision != 0 {
		g.t.Errorf("%s left the head key at revision %d holding the creation record %+v and the head %+v, want nothing", what, head.Revision, head.Creation, head.Value)
	}
	ckey, err := native.ContextCkey(c.sid, c.ctx)
	if err != nil {
		g.t.Fatal(err)
	}
	keys, err := (&bus.Client{Conn: g.r.operator}).StreamStatus(testnats.Context(g.t), catchuptest.ContextRecordsStream, "$KV."+native.ContextRecordsBucket+"."+ckey+".>")
	if err != nil {
		g.t.Fatalf("read the context's keys in %s: %v", catchuptest.ContextRecordsStream, err)
	}
	if len(keys.Subjects) != 0 {
		g.t.Errorf("%s stored the keys %v, want no topic text and no authority part", what, keys.Subjects)
	}
	if last := g.r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq; last != g.bucket {
		g.t.Errorf("%s moved the last sequence of %s from %d to %d, want no write", what, catchuptest.ContextRecordsStream, g.bucket, last)
	}
}

// gateRow is one row of "The transfer gate's states": the state of the transfer key it writes,
// empty for none, and its run.
type gateRow struct {
	name string
	key  native.TransferState
	// alert is whether the row raises the transfer gate's alert.
	alert      bool
	writesBack bool
	run        func(g *gate)
	then       func(g *gate, reads *sightingReads)
}

// lower is a start below every transfer key's, which a backdated registration asks.
var lower = uint64(1)

// gateRows are the rows of "The transfer gate's states".
var gateRows = []gateRow{
	{name: "history read fails", run: func(g *gate) {
		g.histories.Fail(g.sid, errors.New("the chain's store did not answer"))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalUnavailable)
	}},
	{name: "history unverifiable", run: func(g *gate) {
		g.histories.Fail(g.sid, fmt.Errorf("%w: a link digest does not match its predecessor", catchup.ErrProfileHistoryUnverified))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalUnavailable)
	}},
	{name: "a reading that does not hold together", run: func(g *gate) {
		reading := moved(g.t, id.New())
		reading.Newest = nil
		g.histories.Set(g.sid, reading)
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalUnavailable)
	}},
	{name: "created native, no key", run: func(g *gate) {
		reading := emptyHistory(catchup.ProfileNative)
		reading.Newest = transition(catchup.ProfileNative, 3, "a native profile's next version")
		g.histories.Set(g.sid, reading)
		c, answer := g.register(0, nil)
		g.ordinary(c, answer)
	}},
	{name: "moved, no key", alert: true, run: func(g *gate) {
		g.histories.Set(g.sid, moved(g.t, id.New()))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "prepared", key: native.TransferPrepared, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		g.put(g.key(native.TransferPrepared, transferID, ""))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "committed", key: native.TransferCommitted, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		g.put(g.key(native.TransferCommitted, transferID, ""))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "backdated registration of a committed transfer", key: native.TransferCommitted, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		g.put(g.key(native.TransferCommitted, transferID, ""))
		c, answer := g.register(0, &lower)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "open unactivated", key: native.TransferOpen, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		key := g.put(g.key(native.TransferOpen, transferID, ""))
		c, answer := g.register(0, nil)
		g.activation(c, answer, key)
	}},
	{name: "open while the client asks a lower start", key: native.TransferOpen, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		key := g.put(g.key(native.TransferOpen, transferID, ""))
		c, answer := g.register(0, &lower)
		g.activation(c, answer, key)
	}},
	{name: "open whose topic keys name 257 subjects", key: native.TransferOpen, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		subjects := make([]string, listenerwire.CatchupTopicsMax+1)
		for i := range subjects {
			subjects[i] = fmt.Sprintf("notifications.team.t%03d", i)
		}
		key := g.key(native.TransferOpen, transferID, "")
		key.Commit.Topics = topicDigests(g.t, subjects[:native.TransferMaxTopics])
		g.putFollowing(key, subjects)
		c, answer := g.register(0, nil)
		if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalTooManyTopics || answer.Refusal.RetryAfterMs != 0 {
			raw, _ := json.Marshal(answer)
			g.t.Errorf("the activation of a transfer whose topic keys name %d subjects was answered %s, want too_many_topics", len(subjects), raw)
		}
		g.wroteNothing(c, "the activation past the topic limit")
	}},
	{name: "open floor_unknown", key: native.TransferOpen, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		key := g.put(g.key(native.TransferOpen, transferID, native.FloorUnknownConsumerMissing))
		c, answer := g.register(0, nil)
		result := g.activation(c, answer, key)
		if result.AccountedSeq != 0 || !result.AccountedAt.IsZero() {
			g.t.Fatalf("the activation under floor_unknown took the first watermark %d at %s, want none", result.AccountedSeq, result.AccountedAt)
		}
		g.r.writer.Position(g.sid, c.ctx, native.NativePosition{MailboxStreamID: result.MailboxStreamID, RegistrationSeq: result.Commit.RegistrationSeq, RegistrationStream: result.Commit.RegistrationStream})
		first := g.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: g.sid, ContextID: c.ctx})
		reader := g.r.clientOf(2, g.sid, c.ctx)
		read := func(cursor uint64) (listenerwire.CatchupFramesResult, []native.Frame) {
			requestID := newRequestID()
			g.r.idleOf(g.sid, c.ctx)
			reader.send(own(requestID, cursor))
			answer, at := reader.answerOf(requestID)
			var frames []native.Frame
			for _, f := range reader.framesOf(requestID, at) {
				frames = append(frames, f.frame)
			}
			return resultOf(g.t, "a read of the activated context", requestID, answer), frames
		}
		firstRead, frames := read(0)
		if carried := gapFrames(frames); firstRead.Gap != nil || firstRead.LastFrameSeq != first || !slices.Equal(carried, []uint64{first}) {
			g.t.Errorf("the first read under floor_unknown answered %+v and carried a retention gap on the frames %v, want one retention gap on the frame of its first copy %d and none in its answer", firstRead, carried, first)
		}
		g.r.writer.Position(g.sid, c.ctx, native.NativePosition{MailboxStreamID: firstRead.MailboxStreamID, MailboxSeq: first, RegistrationSeq: result.Commit.RegistrationSeq, RegistrationStream: result.Commit.RegistrationStream, AccountedSeq: firstRead.TailSeq, AccountedAt: firstRead.TailAt})
		later := g.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: g.sid, ContextID: c.ctx})
		if next, frames := read(first); next.Gap != nil || next.LastFrameSeq != later || len(gapFrames(frames)) != 0 {
			g.t.Errorf("the next read answered %+v and carried a retention gap on the frames %v, want the later copy %d and no second gap", next, gapFrames(frames), later)
		}
	}},
	{name: "second registration after the activation", key: native.TransferOpen, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		key := g.put(g.key(native.TransferOpen, transferID, ""))
		c, answer := g.register(0, nil)
		g.activation(c, answer, key)
		second, answer := g.register(1, &lower)
		g.ordinary(second, answer)
	}},
	{name: "open other source", key: native.TransferOpen, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		key := g.key(native.TransferOpen, transferID, "")
		key.SourceStream = digestOf(g.t, "a-source-stream-before-a-restore")
		g.put(key)
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "activated", key: native.TransferActivated, writesBack: true, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		g.put(g.key(native.TransferActivated, transferID, ""))
		c, answer := g.register(0, nil)
		g.ordinary(c, answer)
	}},
	{name: "activated after every record expired", key: native.TransferActivated, writesBack: true, run: func(g *gate) {
		// A rig of its own, whose ENVOY_NOTIFICATIONS ages records out within seconds.
		const age = 6 * time.Second
		g.r = newRig(g.t, rigConfig{sessions: []string{g.sid}, store: func(store *topology.Store) {
			if store.Stream != nil && store.Stream.Name == bus.Stream {
				store.Stream.MaxAge = age
			}
		}})
		g.a, g.histories, g.logs = startGate(g.r)
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		key := g.put(g.key(native.TransferActivated, transferID, ""))
		// The record of the registration that activated the transfer while its key was open,
		// test-written as the service writes one, and a registration after it.
		activated := g.r.contextOf(1, g.sid, 0)
		activation := listenerwire.CatchupContextRecord{
			SessionID:       g.sid,
			ContextID:       activated.ctx,
			Kind:            listenerwire.CatchupContextRegistration,
			Change:          newChangeID(),
			Scope:           activated.scope,
			Projects:        activated.projects,
			Topics:          []string{alphaTopic, gammaTopic},
			MailboxStreamID: g.r.writer.MailboxIdentity(),
			TailSeq:         g.r.writer.MailboxTail(),
			TailAt:          time.Now(),
			Transfer:        &listenerwire.CatchupHeadTransfer{ID: key.TransferID, Start: key.Commit.Start},
		}
		g.r.writer.ContextRecordAt(activation, key.Commit.Transition.Place)
		before, answer := g.register(1, nil)
		g.ordinary(before, answer)
		testwait.Until(g.t, "every context record of the session to expire", func() (int, bool) {
			n := len(activated.records()) + len(before.records())
			return n, n == 0
		})
		c, answer := g.register(2, nil)
		g.ordinary(c, answer)
	}},
	{name: "moved, older transfer id", key: native.TransferOpen, alert: true, run: func(g *gate) {
		g.histories.Set(g.sid, moved(g.t, id.New()))
		g.put(g.key(native.TransferOpen, id.New(), ""))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "open at another place than the move, then at its place", key: native.TransferOpen, alert: true, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		key := g.key(native.TransferOpen, transferID, "")
		key.Commit.Transition.Place = movedPlace + 1
		g.put(key)
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
		latchIs(g.t, g.r, "the registration under a key at another place", g.sid, nil)
	}, then: func(g *gate, reads *sightingReads) {
		transferID, _ := native.ParseTransitionReason(g.histories.Reading(g.sid).NewestMove.Reason)
		key := g.put(g.key(native.TransferOpen, transferID, ""))
		c, answer := g.register(0, nil)
		g.activation(c, answer, key)
		reads.next(g.t, g.sid, catchup.KeySightingCleared, 3*sightingWindow, catchup.KeySightingKept)
	}},
	{name: "open at the latch's place, below the newest move's", key: native.TransferOpen, alert: true, run: func(g *gate) {
		latched, newest := id.New(), id.New()
		chain := chainOf(g.t, g.histories, g.sid)
		chain.toNative(latched, 10)
		open := g.put(g.key(native.TransferOpen, latched, ""))
		activated, answer := g.register(0, nil)
		g.activation(activated, answer, open)
		chain.toLegacy(15)
		chain.toNative(newest, 20)
		key := g.key(native.TransferOpen, newest, "")
		key.Commit.Transition.Place = 10
		g.put(key)
		c, answer := g.register(1, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
		latchIs(g.t, g.r, "the registration under a key at the latch's place", g.sid, &listenerwire.CatchupSlotLatch{Transfer: latched, Place: 10})
	}},
	{name: "round trip, missing key", alert: true, run: func(g *gate) {
		g.histories.Set(g.sid, roundTrip(g.t, id.New()))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "round trip, older id", key: native.TransferOpen, alert: true, run: func(g *gate) {
		g.histories.Set(g.sid, roundTrip(g.t, id.New()))
		g.put(g.key(native.TransferOpen, id.New(), ""))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "round trip, moved again under an open key", key: native.TransferOpen, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, roundTrip(g.t, transferID))
		key := g.put(g.key(native.TransferOpen, transferID, ""))
		c, answer := g.register(0, nil)
		g.activation(c, answer, key)
	}},
	{name: "moved again after an earlier transfer's activation", key: native.TransferOpen, run: func(g *gate) {
		earlier := id.New()
		g.histories.Set(g.sid, moved(g.t, earlier))
		first := g.put(g.key(native.TransferOpen, earlier, ""))
		c, answer := g.register(0, nil)
		g.activation(c, answer, first)
		again := id.New()
		move := transition(catchup.ProfileNative, 9, moveReason(g.t, again))
		g.histories.Set(g.sid, catchup.ProfileReading{Head: catchuptest.HistoryHead, Baseline: catchup.Profile{Name: catchup.ProfileLegacy, Version: "1"}, Newest: move, NewestMove: move})
		newest := g.put(g.key(native.TransferOpen, again, ""))
		c, answer = g.register(1, nil)
		g.activation(c, answer, newest)
	}},
	{name: "aborted", key: native.TransferAborted, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, movedBack(g.t, transferID))
		g.put(g.key(native.TransferAborted, transferID, ""))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "aborted under the newest move", key: native.TransferAborted, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, moved(g.t, transferID))
		g.put(g.key(native.TransferAborted, transferID, ""))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "legacy current profile", key: native.TransferActivated, run: func(g *gate) {
		transferID := id.New()
		g.histories.Set(g.sid, movedBack(g.t, transferID))
		g.put(g.key(native.TransferActivated, transferID, ""))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "empty history with a legacy baseline", run: func(g *gate) {
		g.histories.Set(g.sid, emptyHistory(catchup.ProfileLegacy))
		c, answer := g.register(0, nil)
		g.refused(c, answer, listenerwire.CatchupRefusalTransferPending)
	}},
	{name: "empty history with a native baseline", run: func(g *gate) {
		g.histories.Set(g.sid, emptyHistory(catchup.ProfileNative))
		c, answer := g.register(0, nil)
		g.ordinary(c, answer)
	}},
	{name: "backdated registration of an unmoved session", run: func(g *gate) {
		g.histories.Set(g.sid, emptyHistory(catchup.ProfileNative))
		c, answer := g.register(0, &lower)
		g.ordinary(c, answer)
	}},
}

// The transfer gate answers each row of "The transfer gate's states": each row registers a context
// of a session of its own, under the verified history and the transfer key the row writes, and
// checks the answer, the record the registration stores or that it stores none, and the alert. A
// missing key, or one that holds another transfer id than the newest move's, moves neither the
// counter envoy_catchup_transfer_key_missing_total nor the gauge
// envoy_catchup_transfer_key_missing_held at the registration, which records a sighting and logs no
// error; the confirming read, no earlier than the replica's two-second window after it, raises each
// by one and logs one error that names the session, the newest move's transfer id and place, what
// the key holds and the latch it read, and no other row moves either. An open key of the newest
// move's transfer whose transition stands at another place than that move's is refused and counted
// alike, and once the key stands at the move's place the same registration is the activation, which
// clears the sighting. A row whose first registration under an activated key finds the session's
// slot record without the latch writes the latch back, which moves
// catchup.TransferLatchWrittenBackSeries by one and logs one error naming the session too.
func TestTheTransferGateAnswersEachState(t *testing.T) {
	var sessions []string
	for i := range gateRows {
		sessions = append(sessions, fmt.Sprintf("ses_gate_%02d", i))
	}
	r := newRig(t, rigConfig{sessions: sessions})
	started, reads := startSightings(t, r, 0)
	for i, row := range gateRows {
		t.Run(row.name, func(t *testing.T) {
			g := &gate{t: t, r: r.on(t), a: started.a, histories: started.histories, logs: started.logs, sid: sessions[i], keyState: row.key}
			before := g.missing()
			writtenBack := counter(t, g.a.service, catchup.TransferLatchWrittenBackSeries)
			began := time.Now()
			row.run(g)
			if g.a != started.a {
				before, writtenBack = [3]int64{}, 0
			}
			wantWrites := 0
			if row.writesBack {
				wantWrites = 1
			}
			if writes := counter(t, g.a.service, catchup.TransferLatchWrittenBackSeries) - writtenBack; writes != int64(wantWrites) {
				t.Errorf("the row moved the latch write-back counter by %d, want %d", writes, wantWrites)
			}
			if now, logged := g.missing(), g.logs.errorsNaming(g.sid); now != before || logged != wantWrites {
				t.Errorf("the row's registration moved the missing-key counter, gauge and latch-place counter from %v to %v and logged %d errors naming %s, want no rise and %d", before, now, logged, g.sid, wantWrites)
			}
			if row.alert {
				g.counted(reads, began, [3]int64{before[0] + 1, before[1] + 1, before[2]}, wantWrites)
			}
			if row.then != nil {
				row.then(g, reads)
			}
		})
	}
}

// Every state of native.TransferState, listenerwire/native's closed list of transfer states, has a
// row of the gate that registers under a key in it. The list is read from the shared transfer
// vectors, whose valid rows hold every state (listenerwire/native's TestTransferVectors holds them
// to the five).
func TestEveryTransferStateHasAnAdmissionRow(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "envoy-native", "transfer.json"))
	if err != nil {
		t.Fatalf("read the shared transfer vectors: %v", err)
	}
	var vectors struct {
		Valid []struct {
			Value string `json:"value"`
		} `json:"valid"`
	}
	if err := json.Unmarshal(raw, &vectors); err != nil {
		t.Fatalf("decode the shared transfer vectors: %v", err)
	}
	states := map[native.TransferState]bool{}
	for _, vector := range vectors.Valid {
		key, err := native.DecodeTransfer([]byte(vector.Value))
		if err != nil {
			t.Fatalf("a valid transfer vector does not decode: %v", err)
		}
		states[key.State] = true
	}
	if len(states) < 5 {
		t.Fatalf("the shared transfer vectors hold %d states, want every one of the closed list", len(states))
	}
	for state := range states {
		if !slices.ContainsFunc(gateRows, func(row gateRow) bool { return row.key == state }) {
			t.Errorf("the transfer state %s has no row of the transfer gate", state)
		}
	}
}

// A charge reads the session's cohort record through the test profile reader, as context admission
// does, before it takes a message, and gets the refusal admission gives that session's
// registration, with no fallback: a session whose verified profile is legacy is answered
// transfer_pending with its retry, and one whose history read fails, or answers a reading that does
// not hold together, is answered unavailable with its retry and no reason. None of them writes the
// sender's budget record, nor sends a write of it. A session created native, under the same rate
// and burst, is charged and counted, and its record is written.
func TestAChargeReadsTheSessionsCohortRecordAsAdmissionDoes(t *testing.T) {
	const (
		legacySession     = "ses_charge_legacy"
		unreadSession     = "ses_charge_unread"
		mismatchedSession = "ses_charge_mismatched"
		nativeSession     = "ses_charge_native"
	)
	r := newRig(t, rigConfig{sessions: []string{legacySession, unreadSession, mismatchedSession, nativeSession}})
	histories := catchuptest.NewHistories()
	histories.Set(legacySession, emptyHistory(catchup.ProfileLegacy))
	histories.Fail(unreadSession, errors.New("the chain's store did not answer"))
	mismatched := moved(t, id.New())
	mismatched.Newest = nil
	histories.Set(mismatchedSession, mismatched)
	a := r.start("a", 0, replicaConfig{histories: histories, env: []string{bus.SenderMessagesPerMinuteEnvVar + "=60", bus.SenderMessageBurstEnvVar + "=2"}})
	charge := func(sid string) listenerwire.CatchupChargeAnswer {
		t.Helper()
		request := listenerwire.CatchupChargeRequest{RequestID: newRequestID(), Source: senderbudget.AgentSource}
		answer := ask[listenerwire.CatchupChargeAnswer](r.contextOf(1, sid, 0), listenerwire.CatchupVerbCharge, encode(t, request))
		if answer.RequestID != request.RequestID {
			t.Fatalf("the charge %s of %s was answered for request %s", request.RequestID, sid, answer.RequestID)
		}
		return answer
	}
	budgetKey := func(sid string) string { return "$KV." + topology.SenderBudgetBucket + "." + sid }
	recorded := func(sid string) bool {
		t.Helper()
		_, err := catchup.LastBySubject(testwait.Context(t), r.js, "KV_"+topology.SenderBudgetBucket, budgetKey(sid))
		if errors.Is(err, bus.ErrNoMessage) {
			return false
		}
		if err != nil {
			t.Fatalf("read the budget record of %s: %v", sid, err)
		}
		return true
	}
	retry := uint64(listenerwire.CatchupUnavailableRetryAfterMs)
	for _, row := range []struct {
		what, sid string
		want      listenerwire.CatchupRefusalCode
	}{
		{"a session whose verified profile is legacy", legacySession, listenerwire.CatchupRefusalTransferPending},
		{"a session whose history read fails", unreadSession, listenerwire.CatchupRefusalUnavailable},
		{"a session whose history does not hold together", mismatchedSession, listenerwire.CatchupRefusalUnavailable},
	} {
		answer := charge(row.sid)
		if want := (listenerwire.CatchupRefusal{Code: row.want, RetryAfterMs: &retry}); answer.Refusal == nil || !reflect.DeepEqual(*answer.Refusal, want) {
			raw, _ := json.Marshal(answer)
			t.Errorf("the charge of %s was answered %s, want %s with retry_after_ms %d and nothing else", row.what, raw, row.want, retry)
		}
		if recorded(row.sid) || a.count(t, budgetKey(row.sid)) != 0 {
			t.Errorf("the charge of %s wrote its sender's budget record, want no write", row.what)
		}
	}
	requireCounted(t, "the charge of a session created native", charge(nativeSession))
	if !recorded(nativeSession) {
		t.Errorf("the counted charge of a session created native left no budget record of it")
	}
}
