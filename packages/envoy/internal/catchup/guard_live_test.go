//go:build natslive

package catchup_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// guardPredecessor is the predecessor of rigSession in the guard rows' chain, whose progress the
// progress row's tail check stores.
const guardPredecessor = "ses_guard_predecessor"

// guardRequests is the request-reply a guard read goes through (bus.JetStreamAPI.Requests).
type guardRequests = interface {
	RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error)
}

// guardStep is one scripted answer of the leader to a guard read of the armed subject: answer, or
// where it is empty the leader's own answer, after before runs.
type guardStep struct {
	answer string
	before func()
}

// guardRead is one request a guard sent: its API subject and the subject it reads.
type guardRead struct{ api, subject string }

// guardedWrite is one expect-empty write the replica guarded: its kind and the subject it reads.
type guardedWrite struct{ kind, subject string }

// guardSeam is the JetStream API of a replica's guard reads (catchup.Hooks.GuardReads): it records
// each request a guard sends with the subject the request reads, and each guarded write's kind
// (catchup.Hooks.GuardWriting). While a subject is armed, it answers the reads of that subject from
// its script, in order, and sends every other request, and each read past the script's end, to
// the leader. While a subject is held, every read of it answers as a record the leader cannot
// read: each listing lists it and each get finds no message. firstRead, where set, runs before the
// first read of the armed subject is answered.
type guardSeam struct {
	mu        sync.Mutex
	subject   string
	script    []guardStep
	holding   bool
	reads     []guardRead
	kinds     []guardedWrite
	firstRead func()
}

func (s *guardSeam) arm(subject string, script ...guardStep) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subject, s.script = subject, script
}

func (s *guardSeam) hold(subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subject, s.script, s.holding = subject, nil, true
}

func (s *guardSeam) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holding = false
}

// forget drops every read and guarded write the seam recorded so far.
func (s *guardSeam) forget() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads, s.kinds = nil, nil
}

func (s *guardSeam) guardWriting(_ context.Context, kind, subject string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kinds = append(s.kinds, guardedWrite{kind: kind, subject: subject})
}

func (s *guardSeam) api(api bus.JetStreamAPI) bus.JetStreamAPI {
	api.Requests = seamRequests{seam: s, next: api.Requests}
	return api
}

// step records a request to api that reads subject and answers its scripted step, if it has one.
func (s *guardSeam) step(api, subject string) (guardStep, func(), bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads = append(s.reads, guardRead{api: api, subject: subject})
	if subject == "" || subject != s.subject {
		return guardStep{}, nil, false
	}
	first := s.firstRead
	s.firstRead = nil
	switch {
	case s.holding && strings.HasPrefix(api, "$JS.API.STREAM.INFO."):
		return listedAnswer(subject), first, true
	case s.holding:
		return noMessageAnswer, first, true
	case len(s.script) == 0:
		return guardStep{}, first, false
	}
	step := s.script[0]
	s.script = s.script[1:]
	return step, first, true
}

// readsOf is every request a guard sent that reads subject, and the guarded writes of kind on it.
func (s *guardSeam) readsOf(kind, subject string) (reads []guardRead, guarded int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, read := range s.reads {
		if read.subject == subject {
			reads = append(reads, read)
		}
	}
	for _, written := range s.kinds {
		if written == (guardedWrite{kind: kind, subject: subject}) {
			guarded++
		}
	}
	return reads, guarded
}

func (s *guardSeam) allReads() []guardRead {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.reads)
}

type seamRequests struct {
	seam *guardSeam
	next guardRequests
}

func (r seamRequests) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	var read struct {
		SubjectsFilter string `json:"subjects_filter"`
		LastFor        string `json:"last_by_subj"`
	}
	_ = json.Unmarshal(data, &read)
	step, first, scripted := r.seam.step(subject, read.SubjectsFilter+read.LastFor)
	if first != nil {
		first()
	}
	if step.before != nil {
		step.before()
	}
	if scripted && step.answer != "" {
		return &natsgo.Msg{Subject: subject, Data: []byte(step.answer)}, nil
	}
	return r.next.RequestWithContext(ctx, subject, data)
}

// The leader's answers a script gives: a filtered STREAM.INFO that lists subject, one that lists
// nothing, and a STREAM.MSG.GET that finds no message.
func listedAnswer(subject string) guardStep {
	return guardStep{answer: fmt.Sprintf(`{"total":1,"state":{"messages":1,"subjects":{%q:1}},"cluster":{"leader":"seam"}}`, subject)}
}

var (
	notListedAnswer = guardStep{answer: `{"total":0,"state":{"messages":0},"cluster":{"leader":"seam"}}`}
	noMessageAnswer = guardStep{answer: `{"error":{"code":404,"err_code":10037,"description":"no message found"}}`}
)

// guardOutcome is what a row's caller was answered: refused is the refusal's word, "" for an
// answer that is no refusal, with its retry interval.
type guardOutcome struct {
	refused string
	retryMs uint64
}

// guardCase is one row's expect-empty write, ready to make: its key's subject in the row's stream,
// stored, where it is not that subject, the subject the write stores its value on with an
// expectation of that subject's last sequence, act, which makes the write once, through the row's
// caller or a collection pass, and answers its caller's answer, racer, the value another writer
// stores on the subject, the head key of a due context the pass kinds' pass collects ("" for none),
// and published, every message published on the stored subject since the case was ready, with its
// headers, which a key's later write cannot replace. A write that its own sender sends again apart
// from its caller, the notice, also has send, which sends the caller's request and answers the
// channel its answer comes on, and answered, which reads that answer and checks what the write
// stored; its act is the two in turn.
type guardCase struct {
	subject   string
	stored    string
	act       func(t *testing.T) guardOutcome
	racer     []byte
	due       string
	published func() []*natsgo.Msg
	send      func(t *testing.T) <-chan asked[listenerwire.CatchupDeadLetterAnswer]
	answered  func(t *testing.T, got asked[listenerwire.CatchupDeadLetterAnswer]) guardOutcome
}

// storedOn is the subject c's write stores its value on.
func (c guardCase) storedOn() string {
	return cmp.Or(c.stored, c.subject)
}

// guardRow is one expect-empty kind of catch-up: its kind, the name of its subtests where two rows
// share that kind (the kind where empty), the stream its subject is in, whether it answers a caller,
// whether its guard is the bus's own (senderbudget's call of bus.CreateIfAbsent, which no hook of
// catch-up's guard sees) or the guard's own reads of the subject before the write decides on it
// (the byte budget's guarded read, which an unreadable record ends before any write), whether the
// guard covers its write only over a subject that holds no message, as the read fence's, which over
// a delete marker expects the marker's revision with no guard, replica, where not nil, which changes
// the replica's config before it starts, and prepare, which readies a fresh rig and its replica a
// for one write.
type guardRow struct {
	kind        string
	name        string
	stream      string
	caller      bool
	busGuard    bool
	guardedRead bool
	absentOnly  bool
	replica     func(t *testing.T, config *replicaConfig)
	prepare     func(t *testing.T, r *rig, a *replica, clock *collectionClock) guardCase
}

// guardRig is a fresh rig with one replica whose guard reads go through seam, on clock, with
// rigSession's chain naming guardPredecessor and a sender budget.
func guardRig(t *testing.T, seam *guardSeam) (*rig, *replica, *collectionClock) {
	t.Helper()
	return guardRigWith(t, seam, nil)
}

// guardRigWith is guardRig whose replica's config configure, where not nil, changes before it
// starts.
func guardRigWith(t *testing.T, seam *guardSeam, configure func(t *testing.T, config *replicaConfig)) (*rig, *replica, *collectionClock) {
	t.Helper()
	r := newRig(t, rigConfig{})
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), guardPredecessor)...)
	clock := &collectionClock{}
	config := replicaConfig{
		now:   clock.now,
		chain: chains,
		env:   []string{bus.SenderMessagesPerMinuteEnvVar + "=60", bus.SenderMessageBurstEnvVar + "=2"},
		hooks: catchup.Hooks{GuardWriting: seam.guardWriting, GuardReads: seam.api},
	}
	if configure != nil {
		configure(t, &config)
	}
	a := r.start("a", 0, config)
	return r, a, clock
}

// guardTransfer is the transfer that moved rigSession for a row whose replica reads the session's
// history as movedByGuardTransfer sets it.
var guardTransfer = id.New()

// movedByGuardTransfer has the replica read rigSession's history as moved to native by
// guardTransfer, so the session's first registration under that transfer's open key activates it.
func movedByGuardTransfer(t *testing.T, config *replicaConfig) {
	histories := catchuptest.NewHistories()
	histories.Set(rigSession, moved(t, guardTransfer))
	config.histories = histories
}

// passOutcome runs one collection pass of a, which answers no caller.
func passOutcome(a *replica) func(t *testing.T) guardOutcome {
	return func(t *testing.T) guardOutcome {
		t.Helper()
		collectionPass(t, catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}))
		return guardOutcome{}
	}
}

// dueContext registers and retires a context of rigSession other than the rows' own and moves the
// clock past the retirement's age, so the next pass collects it, and answers its head key.
func dueContext(t *testing.T, r *rig, clock *collectionClock) string {
	t.Helper()
	c := r.contextOf(1, rigSession, 1)
	c.registered()
	c.retired()
	clock.advance(73 * time.Hour)
	head, err := native.ContextHeadKey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return head
}

// fallbackSyncCase readies the fallback sync's row over the due head that head writes and answers
// the key of: the clock moves past the head's 72 hours, and the pass's act drops the head subjects'
// and the sync subject's records first, as their age does, so only the pass's fallback sync proves
// that head.
func fallbackSyncCase(head func(t *testing.T, r *rig) string) func(t *testing.T, r *rig, a *replica, clock *collectionClock) guardCase {
	return func(t *testing.T, r *rig, a *replica, clock *collectionClock) guardCase {
		due := head(t, r)
		clock.advance(73 * time.Hour)
		purgeSubject(t, r, catchuptest.ContextRecordsStream, native.ContextSyncKeySubject)
		racer := encode(t, listenerwire.CatchupContextSync{Nonce: id.New()})
		pass := passOutcome(a)
		return guardCase{subject: native.ContextSyncKeySubject, racer: racer, due: due, act: func(t *testing.T) guardOutcome {
			dropContextRecords(t, r)
			return pass(t)
		}}
	}
}

var guardRows = []guardRow{
	{kind: "creation", stream: catchuptest.ContextRecordsStream, caller: true, prepare: func(t *testing.T, r *rig, _ *replica, _ *collectionClock) guardCase {
		c := r.contextOf(1, rigSession, 0)
		subject, err := native.ContextHeadKeySubject(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		request := c.registerRequest("notifications.test.guard.creation")
		challenge := challenged(t, "the registration over the absent head", c.registerWith(request))
		return guardCase{subject: subject, racer: encode(t, listenerwire.CatchupContextCreation{Create: true}), act: func(t *testing.T) guardOutcome {
			answer, _ := c.admit(acknowledging(request, challenge.Challenge))
			if answer.Refusal != nil {
				return guardOutcome{refused: answer.Refusal.Refused, retryMs: answer.Refusal.RetryAfterMs}
			}
			return guardOutcome{}
		}}
	}},
	{kind: "read-fence", stream: catchuptest.ContextRecordsStream, caller: true, absentOnly: true, prepare: func(t *testing.T, r *rig, _ *replica, _ *collectionClock) guardCase {
		c := r.contextOf(1, rigSession, 0)
		subject, err := native.ContextHeadKeySubject(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return guardCase{subject: subject, stored: fenceSubject(t, c.sid), racer: encode(t, listenerwire.CatchupContextCreation{Create: true}), act: func(t *testing.T) guardOutcome {
			answer := c.registerWith(c.registerRequest("notifications.test.guard.read-fence"))
			if answer.Refusal != nil {
				return guardOutcome{refused: answer.Refusal.Refused, retryMs: answer.Refusal.RetryAfterMs}
			}
			challenged(t, "the registration over the absent head", answer)
			return guardOutcome{}
		}}
	}},
	{kind: "slot-first", stream: catchuptest.ContextRecordsStream, caller: true, prepare: func(t *testing.T, r *rig, _ *replica, _ *collectionClock) guardCase {
		c := r.contextOf(1, rigSession, 0)
		request := c.registerRequest("notifications.test.guard.slot-first")
		challenge := challenged(t, "the registration over the absent head", c.registerWith(request))
		racer := encode(t, listenerwire.CatchupSlotRecord{Slots: []listenerwire.CatchupSlot{}})
		return guardCase{subject: slotSubject(t, c.sid), racer: racer, act: func(t *testing.T) guardOutcome {
			answer, _ := c.admit(acknowledging(request, challenge.Challenge))
			if answer.Refusal != nil {
				return guardOutcome{refused: answer.Refusal.Refused, retryMs: answer.Refusal.RetryAfterMs}
			}
			return guardOutcome{}
		}}
	}},
	{kind: "slot-first", name: "slot-first-latch", stream: catchuptest.ContextRecordsStream, caller: true, replica: movedByGuardTransfer, prepare: func(t *testing.T, r *rig, a *replica, _ *collectionClock) guardCase {
		g := &gate{t: t, r: r, a: a, sid: rigSession, keyState: native.TransferOpen}
		key := g.put(g.key(native.TransferOpen, guardTransfer, ""))
		latch := &listenerwire.CatchupSlotLatch{Transfer: guardTransfer, Place: moved(t, guardTransfer).NewestMove.Place}
		c := r.contextOf(1, rigSession, 0)
		request := c.registerRequest(betaTopic)
		challenge := challenged(t, "the activation over the absent head", c.registerWith(request))
		racer := encode(t, listenerwire.CatchupSlotRecord{Slots: []listenerwire.CatchupSlot{}})
		return guardCase{subject: slotSubject(t, c.sid), racer: racer, act: func(t *testing.T) guardOutcome {
			answer, _ := c.admit(acknowledging(request, challenge.Challenge))
			if answer.Refusal != nil {
				return guardOutcome{refused: answer.Refusal.Refused, retryMs: answer.Refusal.RetryAfterMs}
			}
			g.activation(c, answer, key)
			latchIs(t, r, "the activation's slot record", rigSession, latch)
			return guardOutcome{}
		}}
	}},
	{kind: "byte-budget-first", stream: catchuptest.ContextRecordsStream, caller: true, guardedRead: true, prepare: func(t *testing.T, r *rig, _ *replica, _ *collectionClock) guardCase {
		c := r.contextOf(1, rigSession, 0)
		request := c.registerRequest("notifications.test.guard.byte-budget-first")
		challenge := challenged(t, "the registration over the absent head", c.registerWith(request))
		racer := encode(t, listenerwire.CatchupContextByteBudget{Balance: 20157440, AtMs: uint64(time.Now().UnixMilli()), Nonce: "0123456789abcdef"})
		return guardCase{subject: "$KV." + native.ContextRecordsBucket + "." + budgetKey(t, c), racer: racer, act: func(t *testing.T) guardOutcome {
			answer, _ := c.admit(acknowledging(request, challenge.Challenge))
			if answer.Refusal != nil {
				return guardOutcome{refused: answer.Refusal.Refused, retryMs: answer.Refusal.RetryAfterMs}
			}
			return guardOutcome{}
		}}
	}},
	{kind: "witness", stream: native.ControlStream, absentOnly: true, prepare: func(t *testing.T, _ *rig, a *replica, _ *collectionClock) guardCase {
		var attempt uint64
		return guardCase{subject: native.ControlPassSubject, stored: native.CatchupWitnessSubject, racer: []byte(`{"raced":"the pass subject"}`), act: func(t *testing.T) guardOutcome {
			attempt++
			if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, id.New(), attempt); err != nil && !errors.Is(err, bus.ErrUnreadableSubject) && !errors.Is(err, bus.ErrSubjectExists) {
				t.Fatalf("the witness attempt answered %v, want it stored, unreadable or over a value", err)
			}
			return guardOutcome{}
		}}
	}},
	{kind: "staged-part", stream: catchuptest.ContextRecordsStream, caller: true, prepare: func(t *testing.T, r *rig, _ *replica, _ *collectionClock) guardCase {
		c := r.contextOf(1, rigSession, 0)
		parts, err := listenerwire.EncodeCatchupAuthorityParts(c.sid, c.scope, false, c.projects)
		if err != nil {
			t.Fatal(err)
		}
		change := newChangeID()
		key, err := native.ContextStagedKey(c.sid, c.ctx, change, 0)
		if err != nil {
			t.Fatal(err)
		}
		return guardCase{subject: "$KV." + native.ContextRecordsBucket + "." + key, racer: parts[0], act: func(t *testing.T) guardOutcome {
			body, err := native.EncodeContextPartRequest(native.ContextPartRequest{Change: change, Items: []native.ContextPartItem{{Kind: native.ContextPartStagedAuthorityPart, Bytes: parts[0]}}})
			if err != nil {
				t.Fatal(err)
			}
			msg, err := c.conn.RequestWithContext(testnats.Context(t), c.subject(listenerwire.CatchupVerbRegister), body)
			if err != nil {
				t.Fatal(err)
			}
			if refusal, err := native.DecodeContextRefusal(msg.Data); err == nil {
				return guardOutcome{refused: refusal.Refused, retryMs: refusal.RetryAfterMs}
			}
			if answer, err := native.DecodeContextPartAnswer(msg.Data); err != nil || answer.Stored != 1 {
				t.Fatalf("the staged part's request was answered %q (%v), want its part stored or a refusal", msg.Data, err)
			}
			return guardOutcome{}
		}}
	}},
	{kind: "progress", stream: "KV_" + native.PositionsBucket, caller: true, prepare: func(t *testing.T, r *rig, _ *replica, _ *collectionClock) guardCase {
		cid, _ := r.registerContext(rigSession)
		c := r.client(1, cid)
		seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: guardPredecessor, ContextID: newContext()})
		subject, err := native.PredecessorProgressKeySubject(rigSession, cid, guardPredecessor)
		if err != nil {
			t.Fatal(err)
		}
		racer := encode(t, listenerwire.CatchupPredecessorProgress{MailboxStreamID: r.writer.MailboxIdentity()})
		return guardCase{subject: subject, racer: racer, act: func(t *testing.T) guardOutcome {
			return catchupOutcome(c.tailProgress(native.ProgressReport{{Session: guardPredecessor, LastSeq: seq}}).Refusal)
		}}
	}},
	{kind: "budget", stream: "KV_" + topology.SenderBudgetBucket, caller: true, busGuard: true, prepare: func(t *testing.T, r *rig, _ *replica, _ *collectionClock) guardCase {
		c := r.contextOf(1, rigSession, 0)
		racer := encode(t, listenerwire.CatchupBudgetRecord{Balance: 2, RefilledMicros: uint64(time.Now().UnixMicro()), Entries: []listenerwire.CatchupBudgetEntry{}})
		return guardCase{subject: "$KV." + topology.SenderBudgetBucket + "." + rigSession, racer: racer, act: func(t *testing.T) guardOutcome {
			request := listenerwire.CatchupReserveRequest{RequestID: newRequestID(), PublicationID: id.New(), Source: senderbudget.AgentSource}
			answer := ask[listenerwire.CatchupReserveAnswer](c, listenerwire.CatchupVerbReserve, encode(t, request))
			if answer.Refusal == nil && (answer.Result == nil || !answer.Result.Counted) {
				t.Fatalf("the reservation was answered %+v, want it counted or refused", answer)
			}
			return catchupOutcome(answer.Refusal)
		}}
	}},
	{kind: "generation", stream: catchuptest.ContextRecordsStream, prepare: func(t *testing.T, r *rig, a *replica, clock *collectionClock) guardCase {
		key, err := listenerwire.CatchupGenerationKey(r.writer.ContextRecordsIdentity())
		if err != nil {
			t.Fatal(err)
		}
		return guardCase{subject: "$KV." + native.ContextRecordsBucket + "." + key, racer: []byte{}, due: dueContext(t, r, clock), act: passOutcome(a)}
	}},
	// The pass collects the due head by its kind's rule, a creation head by its own revision's age
	// and a retired head by its retirement's dating, so the fallback sync proves a head of each kind.
	{kind: "fallback-sync", stream: catchuptest.ContextRecordsStream, prepare: fallbackSyncCase(func(t *testing.T, r *rig) string {
		cid, _ := abandonedCreation(t, r, 1)
		r.writer.Landed(rigSession, cid, r.writer.Head(rigSession, cid).Revision)
		head, err := native.ContextHeadKey(rigSession, cid)
		if err != nil {
			t.Fatal(err)
		}
		return head
	})},
	{kind: "fallback-sync", name: "fallback-sync-retired", stream: catchuptest.ContextRecordsStream, prepare: fallbackSyncCase(func(t *testing.T, r *rig) string {
		c := r.contextOf(1, rigSession, 1)
		c.registered()
		c.retired()
		landedHead(t, r, c)
		head, err := native.ContextHeadKey(c.sid, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		return head
	})},
	{kind: "dead-letter", stream: bus.Stream, caller: true, prepare: func(t *testing.T, r *rig, _ *replica, _ *collectionClock) guardCase {
		c := r.contextOf(1, rigSession, 0)
		seq, digest := r.letterCopy(c.ctx, "", "a refused message")
		mailbox, err := native.SessionMailboxSubject(rigSession, c.ctx)
		if err != nil {
			t.Fatal(err)
		}
		// Another replica's record of the same refusal.
		racer := encode(t, listenerwire.CatchupDeadLetterRecord{
			RecipientSessionID: rigSession,
			RecipientContextID: c.ctx,
			MailboxStreamID:    r.writer.MailboxIdentity(),
			MailboxSubject:     mailbox,
			MailboxSeq:         seq,
			PublicationDigest:  digest,
			OriginSubject:      contracts.AgentSubject(catchuptest.CopyProject, rigSession),
			OriginProject:      catchuptest.CopyProject,
			Reason:             letterReason,
			NoticeSubject:      letterNotice,
			NoticeNonce:        id.New(),
		})
		return guardCase{subject: c.deadLetterSubject(), racer: racer, act: func(t *testing.T) guardOutcome {
			return catchupOutcome(c.deadLetter(refusal(seq)).Refusal)
		}}
	}},
	{kind: "notice", stream: bus.Stream, prepare: func(t *testing.T, r *rig, _ *replica, _ *collectionClock) guardCase {
		c := r.contextOf(1, rigSession, 0)
		seq, digest := r.letterCopy(c.ctx, "", "a refused message")
		send := func(t *testing.T) <-chan asked[listenerwire.CatchupDeadLetterAnswer] {
			return askAsync[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, encode(t, refusal(seq)))
		}
		// The notice answers no caller, but its dead letter's request waits for it: a request
		// answered with no refusal leaves the sender's subject holding the notice once, under the
		// nonce of the copy's one record.
		answered := func(t *testing.T, got asked[listenerwire.CatchupDeadLetterAnswer]) guardOutcome {
			t.Helper()
			if got.err != nil {
				t.Fatalf("the dead letter's answer: %v", got.err)
			}
			if got.answer.Refusal == nil {
				letters := lettersOf(c.deadLetters(), digest)
				if len(letters) != 1 {
					t.Fatalf("the dead letters of the copy are at %v, want one", letterSeqs(letters))
				}
				c.oneNotice("the notice", letterNotice, letters[0])
			}
			return catchupOutcome(got.answer.Refusal)
		}
		return guardCase{subject: letterNotice, racer: []byte(`{"raced":"the notice"}`), send: send, answered: answered, act: func(t *testing.T) guardOutcome {
			return answered(t, testwait.Receive(t, "the dead letter's answer", send(t)))
		}}
	}},
}

// catchupOutcome is the outcome of a catch-up answer that carries refusal, nil for none.
func catchupOutcome(refusal *listenerwire.CatchupRefusal) guardOutcome {
	if refusal == nil {
		return guardOutcome{}
	}
	out := guardOutcome{refused: string(refusal.Code)}
	if refusal.RetryAfterMs != nil {
		out.retryMs = *refusal.RetryAfterMs
	}
	return out
}

// eachGuardRow runs test once for each row whose caller is caller, as a subtest named by the row's
// name or else its kind, each on a fresh rig and seam, which records only what follows the row's
// prepare. A test that writes a delete marker on the subject first, marked, leaves out each row whose
// guard covers its write only over a subject that holds no message.
func eachGuardRow(t *testing.T, caller, marked bool, test func(t *testing.T, row guardRow, r *rig, a *replica, seam *guardSeam, c guardCase)) {
	for _, row := range guardRows {
		if row.caller != caller || marked && row.absentOnly {
			continue
		}
		t.Run(cmp.Or(row.name, row.kind), func(t *testing.T) {
			seam := &guardSeam{}
			r, a, clock := guardRigWith(t, seam, row.replica)
			c := row.prepare(t, r, a, clock)
			seam.forget()
			c.published = publishedOn(t, r, c.storedOn())
			test(t, row, r, a, seam, c)
		})
	}
}

// streamLast is stream's last sequence, read at its leader.
func streamLast(t *testing.T, r *rig, stream string) uint64 {
	t.Helper()
	status, err := (&bus.Client{Conn: r.operator}).StreamStatus(testnats.Context(t), stream, "")
	if err != nil {
		t.Fatal(err)
	}
	return status.LastSequence
}

// storedAfter is the first message stream stores on subject after sequence after, and whether one
// is stored.
func storedAfter(t *testing.T, r *rig, stream, subject string, after uint64) (bus.SubjectMessage, bool) {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).NextBySubject(testnats.Context(t), stream, subject, after+1)
	if errors.Is(err, bus.ErrNoMessage) {
		return bus.SubjectMessage{}, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return msg, true
}

// publishedOn records every message published on subject from now on, on the operator's
// connection, and answers the function that reads them.
func publishedOn(t *testing.T, r *rig, subject string) func() []*natsgo.Msg {
	t.Helper()
	var mu sync.Mutex
	var published []*natsgo.Msg
	sub, err := r.operator.Subscribe(subject, func(msg *natsgo.Msg) {
		mu.Lock()
		defer mu.Unlock()
		published = append(published, msg)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := r.operator.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return func() []*natsgo.Msg {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(published)
	}
}

// requireWrittenAt fails t unless the first value published on c's stored subject since the case
// was ready was written expecting c's subject's last sequence to be expected, and the stream stores a
// message on the stored subject after sequence after.
func requireWrittenAt(t *testing.T, r *rig, row guardRow, c guardCase, after, expected uint64) {
	t.Helper()
	if msg, held := storedAfter(t, r, row.stream, c.storedOn(), after); !held {
		t.Fatalf("after %d %s holds %+v, want the guarded write's value", after, c.storedOn(), msg)
	}
	for _, msg := range c.published() {
		if msg.Header.Get(kvOperation) != "" {
			continue
		}
		if got := msg.Header.Get(jetstream.ExpectedLastSubjSeqHeader); got != strconv.FormatUint(expected, 10) {
			t.Fatalf("the first write of %s expected the subject's last sequence %q (headers %v), want %d", c.storedOn(), got, msg.Header, expected)
		}
		if named := msg.Header.Get(jetstream.ExpectedLastSubjSeqSubjHeader); c.stored != "" && named != c.subject {
			t.Fatalf("the first write of %s expected the last sequence of %q (headers %v), want %s", c.stored, named, msg.Header, c.subject)
		}
		return
	}
	t.Fatalf("nothing but markers was published on %s, want the guarded write", c.storedOn())
}

const kvOperation = "KV-Operation"

// markSubject stores a delete marker on subject of stream, as a key's delete does, and answers its
// sequence.
func markSubject(t *testing.T, r *rig, stream, subject string) uint64 {
	t.Helper()
	header := natsgo.Header{}
	header.Set(kvOperation, "DEL")
	header.Set(jetstream.ExpectedStreamHeader, stream)
	ack, err := r.js.PublishMsg(testnats.Context(t), &natsgo.Msg{Subject: subject, Header: header})
	if err != nil {
		t.Fatalf("delete %s: %v", subject, err)
	}
	return ack.Sequence
}

// createOn stores value on subject of stream as another writer's create, expecting the subject to
// hold no message, and answers its sequence.
func createOn(r *rig, stream, subject string, value []byte) (uint64, error) {
	header := natsgo.Header{}
	header.Set(jetstream.ExpectedStreamHeader, stream)
	header.Set(jetstream.ExpectedLastSubjSeqHeader, "0")
	ack, err := r.js.PublishMsg(testnats.Context(r.t), &natsgo.Msg{Subject: subject, Header: header, Data: value})
	if err != nil {
		return 0, fmt.Errorf("create %s: %w", subject, err)
	}
	return ack.Sequence, nil
}

// purgeSubject removes every message of subject from stream.
func purgeSubject(t *testing.T, r *rig, stream, subject string) {
	t.Helper()
	s, err := r.js.Stream(testnats.Context(t), stream)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Purge(testnats.Context(t), jetstream.WithPurgeSubject(subject)); err != nil {
		t.Fatalf("purge %s: %v", subject, err)
	}
}

// unreadableSeries is the value of envoy_unreadable_subject_total{stream=stream,writer="catchup"}
// that service serves, and whether it serves that series.
func unreadableSeries(t *testing.T, service *catchup.Service, stream string) (int64, bool) {
	t.Helper()
	recorder := httptest.NewRecorder()
	service.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	series := fmt.Sprintf("envoy_unreadable_subject_total{stream=%q,writer=%q} ", stream, "catchup")
	for line := range strings.Lines(recorder.Body.String()) {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line)+" ", series); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err != nil {
				t.Fatalf("read %q: %v", line, err)
			}
			return n, true
		}
	}
	return 0, false
}

// requireGuarded fails t unless the replica guarded a write of row's kind on c's subject, reading
// the subject before any write of it.
func requireGuarded(t *testing.T, seam *guardSeam, row guardRow, c guardCase) {
	t.Helper()
	if reads, guarded := guardedReads(seam, row, c); guarded == 0 || len(reads) == 0 {
		t.Fatalf("the replica guarded %d writes of kind %s on %s and read the subject %d times, want a guarded write after its reads", guarded, row.kind, c.subject, len(reads))
	}
}

// guardedReads is every guard read of c's subject and how many writes of row's kind the replica
// guarded on it: for a row whose guard is the bus's own or its guarded read, one where it read the
// subject.
func guardedReads(seam *guardSeam, row guardRow, c guardCase) ([]guardRead, int) {
	reads, guarded := seam.readsOf(row.kind, c.subject)
	if (row.busGuard || row.guardedRead) && len(reads) > 0 {
		guarded = 1
	}
	return reads, guarded
}

// resentByItsSender sends the caller's request of c, a write that its own sender sends again apart
// from its caller, with script armed on c's subject and the next attempt after it held at its first
// read of the subject. It returns once that attempt is held there, or once the request is answered,
// and answers the function that lets the attempt go on and reads the request's answer.
func resentByItsSender(t *testing.T, seam *guardSeam, c guardCase, script []guardStep) func(t *testing.T) guardOutcome {
	t.Helper()
	held, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	seam.arm(c.subject, append(script, guardStep{before: func() { close(held); <-release }})...)
	answers := c.send(t)
	var answered *asked[listenerwire.CatchupDeadLetterAnswer]
	testwait.Until(t, "the write's next attempt to read its subject, or its caller's answer", func() (string, bool) {
		select {
		case <-held:
			return "the next attempt reads its subject", true
		case got := <-answers:
			answered = &got
			return "the caller is answered", true
		default:
			return "neither", false
		}
	})
	return func(t *testing.T) guardOutcome {
		t.Helper()
		let()
		if answered == nil {
			got := testwait.Receive(t, "the caller's answer", answers)
			answered = &got
		}
		return c.answered(t, *answered)
	}
}

func TestEveryExpectEmptyWriteOfARequestStoresNothingOnAnUnreadableSubject(t *testing.T) {
	storesNothingOnAnUnreadableSubject(t, true)
}

func TestEveryExpectEmptyWriteOfAPassOrANoticeStoresNothingOnAnUnreadableSubject(t *testing.T) {
	storesNothingOnAnUnreadableSubject(t, false)
}

// Each expect-empty write of catch-up reads its subject at the stream's leader before it writes. On
// a subject the leader lists at both listings and whose last message it finds at neither of its
// two reads, a record it cannot read, the write stores nothing, and the replica counts the subject
// once on envoy_unreadable_subject_total under its stream. Each kind that answers a caller answers
// unavailable with the one-second retry. The generation key and the fallback sync, which only a
// collection pass writes, are stored by the next pass once the leader reads the subject; while the
// generation key's subject is unreadable, the pass still takes each step its order puts after that
// read, so a due context it meets after it is collected. The notice, whose record is durable, is
// sent again by its own sender through the guard, and lands once the leader reads the subject.
func storesNothingOnAnUnreadableSubject(t *testing.T, caller bool) {
	eachGuardRow(t, caller, false, func(t *testing.T, row guardRow, r *rig, a *replica, seam *guardSeam, c guardCase) {
		counted, _ := unreadableSeries(t, a.service, row.stream)
		before := streamLast(t, r, row.stream)
		script := []guardStep{listedAnswer(c.subject), noMessageAnswer, listedAnswer(c.subject), noMessageAnswer}
		var outcome guardOutcome
		again := c.act
		if c.send != nil {
			again = resentByItsSender(t, seam, c, script)
		} else {
			seam.arm(c.subject, script...)
			outcome = c.act(t)
		}
		if msg, held := storedAfter(t, r, row.stream, c.storedOn(), before); held {
			t.Fatalf("the write of kind %s stored %+v on %s, whose record its leader cannot read", row.kind, msg, c.storedOn())
		}
		if now, _ := unreadableSeries(t, a.service, row.stream); now != counted+1 {
			t.Fatalf("envoy_unreadable_subject_total{stream=%q,writer=\"catchup\"} went from %d to %d, want one more", row.stream, counted, now)
		}
		if row.caller {
			requireGuarded(t, seam, row, c)
			if outcome.refused != native.ContextRefusalUnavailable || outcome.retryMs != listenerwire.CatchupUnavailableRetryAfterMs {
				t.Fatalf("the caller of kind %s was answered %+v, want unavailable with a retry of %d ms", row.kind, outcome, listenerwire.CatchupUnavailableRetryAfterMs)
			}
			return
		}
		if c.due != "" && row.kind == "generation" {
			collectionDeleted(t, r, c.due, "72h")
		}
		requireGuarded(t, seam, row, c)
		again(t)
		requireWrittenAt(t, r, row, c, before, 0)
		if c.due != "" {
			collectionDeleted(t, r, c.due, "72h")
		}
	})
}

func TestEveryExpectEmptyWriteOfARequestWritesAtZeroOnAnUnlistedSubject(t *testing.T) {
	writesAtZeroOnAnUnlistedSubject(t, true)
}

func TestEveryExpectEmptyWriteOfAPassOrANoticeWritesAtZeroOnAnUnlistedSubject(t *testing.T) {
	writesAtZeroOnAnUnlistedSubject(t, false)
}

// On a subject the leader does not list, each expect-empty write writes once, expecting the
// subject's last sequence to be 0, and counts nothing.
func writesAtZeroOnAnUnlistedSubject(t *testing.T, caller bool) {
	eachGuardRow(t, caller, false, func(t *testing.T, row guardRow, r *rig, a *replica, seam *guardSeam, c guardCase) {
		before := streamLast(t, r, row.stream)
		if outcome := c.act(t); outcome.refused != "" {
			t.Fatalf("the caller of kind %s was answered %+v, want its write done", row.kind, outcome)
		}
		requireGuarded(t, seam, row, c)
		requireWrittenAt(t, r, row, c, before, 0)
		if counted, _ := unreadableSeries(t, a.service, row.stream); counted != 0 {
			t.Fatalf("a write on an unlisted subject counted %d unreadable, want 0", counted)
		}
	})
}

func TestEveryExpectEmptyWriteOfARequestWritesAtTheMarkersRevision(t *testing.T) {
	writesAtTheMarkersRevision(t, true)
}

func TestEveryExpectEmptyWriteOfAPassOrANoticeWritesAtTheMarkersRevision(t *testing.T) {
	writesAtTheMarkersRevision(t, false)
}

// On a subject whose last message is a delete marker, each expect-empty write writes once,
// expecting the subject's last sequence to be the marker's: every row but the read fence's, which
// over a marker writes with no guard.
func writesAtTheMarkersRevision(t *testing.T, caller bool) {
	eachGuardRow(t, caller, true, func(t *testing.T, row guardRow, r *rig, a *replica, seam *guardSeam, c guardCase) {
		marker := markSubject(t, r, row.stream, c.subject)
		if outcome := c.act(t); outcome.refused != "" {
			t.Fatalf("the caller of kind %s was answered %+v, want its write done", row.kind, outcome)
		}
		requireGuarded(t, seam, row, c)
		requireWrittenAt(t, r, row, c, marker, marker)
	})
}

func TestEveryExpectEmptyWriteOfARequestWritesAtZeroWhenTheLastMessageLeftBetweenReads(t *testing.T) {
	writesAtZeroWhenTheLastMessageLeftBetweenReads(t, true)
}

func TestEveryExpectEmptyWriteOfAPassOrANoticeWritesAtZeroWhenTheLastMessageLeftBetweenReads(t *testing.T) {
	writesAtZeroWhenTheLastMessageLeftBetweenReads(t, false)
}

// A subject whose last message leaves between the guard's first listing and its read of the
// message, as one that ages out does, leaves the leader's index: the guard's second listing finds
// it no more, and the write writes at 0, counting nothing.
func writesAtZeroWhenTheLastMessageLeftBetweenReads(t *testing.T, caller bool) {
	eachGuardRow(t, caller, false, func(t *testing.T, row guardRow, r *rig, a *replica, seam *guardSeam, c guardCase) {
		before := streamLast(t, r, row.stream)
		seam.arm(c.subject, listedAnswer(c.subject), noMessageAnswer, notListedAnswer)
		if outcome := c.act(t); outcome.refused != "" {
			t.Fatalf("the caller of kind %s was answered %+v, want its write done", row.kind, outcome)
		}
		requireGuarded(t, seam, row, c)
		requireWrittenAt(t, r, row, c, before, 0)
		if counted, _ := unreadableSeries(t, a.service, row.stream); counted != 0 {
			t.Fatalf("a subject that left between the guard's reads counted %d unreadable, want 0", counted)
		}
	})
}

func TestEveryExpectEmptyWriteOfARequestAnswersExistsWhenACreateRacesTheFourthRead(t *testing.T) {
	answersExistsWhenACreateRacesTheFourthRead(t, true)
}

func TestEveryExpectEmptyWriteOfAPassOrANoticeAnswersExistsWhenACreateRacesTheFourthRead(t *testing.T) {
	answersExistsWhenACreateRacesTheFourthRead(t, false)
}

// Another writer's create that lands after the guard's third read is found by its fourth: the
// write writes nothing over it and counts nothing, and its caller takes the key as stored. Each
// kind that answers a caller goes on from the value it found. The pass takes the generation key as
// stored and stores nothing more for it, and its fallback sync waits for the sync it found and puts
// none of its own, so the due head written before that sync is collected in the pass. The notice
// is sent again conditional on the value's sequence, and lands once.
func answersExistsWhenACreateRacesTheFourthRead(t *testing.T, caller bool) {
	eachGuardRow(t, caller, false, func(t *testing.T, row guardRow, r *rig, a *replica, seam *guardSeam, c guardCase) {
		var raced uint64
		var raceErr error
		race := guardStep{before: func() { raced, raceErr = createOn(r, row.stream, c.subject, c.racer) }}
		seam.arm(c.subject, listedAnswer(c.subject), noMessageAnswer, listedAnswer(c.subject), race)
		outcome := c.act(t)
		if raceErr != nil || raced == 0 {
			t.Fatalf("the racing create was not stored before the guard's fourth read: %v", raceErr)
		}
		if counted, _ := unreadableSeries(t, a.service, row.stream); counted != 0 {
			t.Fatalf("a create that raced the guard's fourth read counted %d unreadable, want 0", counted)
		}
		if row.caller {
			if outcome.refused != "" {
				t.Fatalf("the caller of kind %s was answered %+v over the racing create, want it to go on from the value found", row.kind, outcome)
			}
			return
		}
		if row.kind == "notice" {
			msg, held := storedAfter(t, r, row.stream, c.subject, raced)
			if expected := natsgo.Header(msg.Header).Get(jetstream.ExpectedLastSubjSeqHeader); !held || expected != strconv.FormatUint(raced, 10) {
				t.Fatalf("after the racing create at %d %s holds %+v, want the notice written expecting the subject's last sequence %d", raced, c.subject, msg, raced)
			}
			return
		}
		if msg, held := storedAfter(t, r, row.stream, c.subject, raced); held {
			t.Fatalf("the pass stored %+v on %s after the racing create at %d, want nothing more", msg, c.subject, raced)
		}
		if c.due != "" && row.kind == "fallback-sync" {
			collectionDeleted(t, r, c.due, "72h")
		}
	})
}

// A fallback sync whose create the guard leaves unknown, refused by a sync another replica stored
// after the guard's first read while the guard's read again finds the subject unlisted, stores
// nothing more in its pass, which leaves the due head to a later pass (case 40). The next pass,
// with the guard reading the leader's answers, finds the other replica's sync, puts none of its own
// and collects the head, on each fallback-sync row's head.
func TestAFallbackSyncWhoseCreateTheGuardLeavesUnknownStoresNothingMoreInItsPass(t *testing.T) {
	for _, row := range guardRows {
		if row.kind != "fallback-sync" {
			continue
		}
		t.Run(cmp.Or(row.name, row.kind), func(t *testing.T) {
			seam := &guardSeam{}
			r, a, clock := guardRig(t, seam)
			c := row.prepare(t, r, a, clock)
			var raced uint64
			var raceErr error
			race := guardStep{answer: notListedAnswer.answer, before: func() { raced, raceErr = createOn(r, row.stream, c.subject, c.racer) }}
			seam.arm(c.subject, race, notListedAnswer)
			c.act(t)
			if raceErr != nil || raced == 0 {
				t.Fatalf("the other replica's sync was not stored at the guard's first read: %v", raceErr)
			}
			if msg, held := storedAfter(t, r, row.stream, c.subject, raced); held {
				t.Fatalf("the pass stored %+v on %s after the other replica's sync at %d, want nothing more", msg, c.subject, raced)
			}
			if msg, held := collectionKey(t, r, c.due); !held || len(msg.Header[kvOperation]) != 0 {
				t.Fatalf("the pass whose fallback sync was left unknown left the due head %s as %+v (held %t), want it standing for a later pass", c.due, msg, held)
			}
			passOutcome(a)(t)
			if msg, held := storedAfter(t, r, row.stream, c.subject, raced); held {
				t.Fatalf("the next pass stored %+v on %s after the other replica's sync at %d, want that sync taken", msg, c.subject, raced)
			}
			collectionDeleted(t, r, c.due, "72h")
		})
	}
}

func TestNoExpectEmptyWriteOfARequestMakesMoreThanFourLeaderRequestsOrADirectGet(t *testing.T) {
	makesNoMoreThanFourLeaderRequestsOrADirectGet(t, true)
}

func TestNoExpectEmptyWriteOfAPassOrANoticeMakesMoreThanFourLeaderRequestsOrADirectGet(t *testing.T) {
	makesNoMoreThanFourLeaderRequestsOrADirectGet(t, false)
}

// A guard sends at most four requests, each answered by the stream's leader, before its write, and
// none before it: no direct get, which any copy answers. A write over a marker whose first read of
// the message finds nothing sends all four, and the subject holds only the marker when the guard
// first reads it; the read fence, which over a marker writes with no guard, has no row here.
func makesNoMoreThanFourLeaderRequestsOrADirectGet(t *testing.T, caller bool) {
	eachGuardRow(t, caller, true, func(t *testing.T, row guardRow, r *rig, a *replica, seam *guardSeam, c guardCase) {
		marker := markSubject(t, r, row.stream, c.subject)
		var early string
		seam.mu.Lock()
		seam.firstRead = func() {
			msg, err := (&bus.Client{Conn: r.operator}).NextBySubject(testnats.Context(t), row.stream, c.subject, marker+1)
			switch {
			case err == nil:
				early = fmt.Sprintf("%+v", msg)
			case !errors.Is(err, bus.ErrNoMessage):
				early = err.Error()
			}
		}
		seam.mu.Unlock()
		seam.arm(c.subject, listedAnswer(c.subject), noMessageAnswer, listedAnswer(c.subject))
		if outcome := c.act(t); outcome.refused != "" {
			t.Fatalf("the caller of kind %s was answered %+v, want its write done", row.kind, outcome)
		}
		if early != "" {
			t.Fatalf("%s held %s when the guard first read it, want the write after the guard's reads", c.subject, early)
		}
		requireWrittenAt(t, r, row, c, marker, marker)
		reads, guarded := guardedReads(seam, row, c)
		if guarded == 0 || len(reads) == 0 || len(reads) > 4*guarded {
			t.Fatalf("the replica guarded %d writes of kind %s on %s with %d reads %v, want at most 4 reads for each", guarded, row.kind, c.subject, len(reads), reads)
		}
		for _, read := range seam.allReads() {
			if !strings.HasPrefix(read.api, "$JS.API.STREAM.INFO.") && !strings.HasPrefix(read.api, "$JS.API.STREAM.MSG.GET.") {
				t.Errorf("a guard sent %s, want only STREAM.INFO and STREAM.MSG.GET requests", read.api)
			}
		}
		for _, sent := range slices.Concat(a.subjects(t), a.pinnedSubjects(t)) {
			if strings.HasPrefix(sent, "$JS.API.DIRECT.GET.") {
				t.Errorf("the replica sent the direct get %s", sent)
			}
		}
	})
}

// A replica exports the series of envoy_unreadable_subject_total of each stream its guard or a
// claim's check reads, writer catchup, at 0 from its start, so an alert on a series' increase sees
// its first unreadable record.
func TestCatchupExportsItsUnreadableSeriesAtZero(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{})
	for _, stream := range []string{catchuptest.ContextRecordsStream, "KV_" + topology.SenderBudgetBucket, "KV_" + native.PositionsBucket, bus.Stream, native.MailboxStream, native.ControlStream} {
		if value, served := unreadableSeries(t, a.service, stream); !served || value != 0 {
			t.Errorf("after the start the replica serves envoy_unreadable_subject_total{stream=%q,writer=\"catchup\"} = %d (served %v), want the series at 0", stream, value, served)
		}
	}
}

// A replica that has applied copy a of ENVOY_CONTROL's pass subject witnesses nothing from a read
// that answers that subject holding no message, or holding as its newest record a copy below a: the
// attempt stops at the applied copy, before the guard, with no guard read of the pass subject and no
// witness write, and the next attempt reads the subject again. Once the leader answers, the witness
// lands expecting a (R9).
func TestAWitnessOfAReplicaThatAppliedACopyStopsBeforeTheGuard(t *testing.T) {
	for _, run := range []string{"not listed", "below the applied copy"} {
		t.Run(strings.ReplaceAll(run, " ", "_"), func(t *testing.T) {
			r := newRig(t, rigConfig{})
			r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 10)}})
			below, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), native.ControlStream, r.writer.LastCopy())
			if err != nil {
				t.Fatal(err)
			}
			applied := r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPrivate, 20)}})
			seam := &guardSeam{}
			hooks := catchup.Hooks{GuardWriting: seam.guardWriting, GuardReads: seam.api}
			parked := parkFollower(t, &hooks)
			a := r.launch("witness", 0, replicaConfig{hooks: hooks, step: &witnessStartStep{}})
			parked()
			pinned, err := catchup.PinnedForTest(a.service)
			if err != nil {
				t.Fatal(err)
			}
			var stale atomic.Bool
			var reads, writes atomic.Int64
			pinned.AnswerStreamReadsForTest(func(read bus.StreamRead, leader func() (bus.SubjectMessage, error)) (bus.SubjectMessage, error) {
				if !stale.Load() || read.Stream != native.ControlStream || read.Subject != native.ControlPassSubject || read.Seq != 0 {
					return leader()
				}
				reads.Add(1)
				if run == "not listed" {
					return bus.SubjectMessage{}, bus.ErrNoMessage
				}
				return below, nil
			})
			pinned.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if witnessStore(write) {
					writes.Add(1)
					requireWitnessWrite(t, write, applied)
				}
				return store()
			})
			if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, id.New(), 1); err != nil {
				t.Fatalf("the first witness attempt answered %v, want it stored", err)
			}
			if got := catchup.AppliedForTest(a.service); got.Seq != applied {
				t.Fatalf("after the first witness the applied copy is %d, want %d", got.Seq, applied)
			}
			seam.forget()
			writes.Store(0)
			stale.Store(true)
			for attempt := range uint64(2) {
				err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, id.New(), attempt+2)
				if err == nil || !strings.Contains(err.Error(), "below the applied copy") {
					t.Fatalf("the witness attempt over a pass subject %s answered %v, want it stopped below the applied copy %d", run, err, applied)
				}
				if n := reads.Load(); n < int64(attempt+1) {
					t.Fatalf("%d witness attempts read the pass subject %d times, want each to read it again", attempt+1, n)
				}
			}
			if n := writes.Load(); n != 0 {
				t.Fatalf("the attempts over a pass subject %s stored %d witnesses, want none", run, n)
			}
			if guardReads, guarded := seam.readsOf("witness", native.ControlPassSubject); len(guardReads) != 0 || guarded != 0 {
				t.Fatalf("the attempts over a pass subject %s guarded %d witnesses with the reads %v, want them stopped before the guard", run, guarded, guardReads)
			}
			if got := catchup.AppliedForTest(a.service); got.Seq != applied {
				t.Fatalf("after the stopped attempts the applied copy is %d, want %d", got.Seq, applied)
			}
			stale.Store(false)
			if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, id.New(), 4); err != nil {
				t.Fatalf("the witness once the leader answers: %v", err)
			}
			if n := writes.Load(); n != 1 {
				t.Fatalf("the witness once the leader answers stored %d witnesses, want one", n)
			}
		})
	}
}

// guardedSlots has a lease run's replica count only itself and send its guard reads through seam.
func guardedSlots(seam *guardSeam) func(*slotSeam, *replicaConfig) {
	return func(s *slotSeam, config *replicaConfig) {
		s.onlySelf = true
		config.hooks.GuardReads = seam.api
		config.hooks.GuardWriting = seam.guardWriting
	}
}

// A rate slot's first create goes through the guard. Over a slot subject its leader lists and
// cannot read, the create stores nothing and counts the subject, the replica covers nothing of
// that slot and creates it again at a later take round, and once the leader reads the subject the
// replica takes the slot.
func TestARateSlotsFirstCreateOverAnUnreadableSubjectCoversNothing(t *testing.T) {
	l := newLeaseRig(t)
	seam := &guardSeam{}
	subject := slotSubjects[0]
	before := streamLast(t, l.rig, catchuptest.ContextRecordsStream)
	seam.hold(subject)
	p := l.start("a", 1, guardedSlots(seam))
	l.until("a covering every slot but slot 0", 2*time.Minute, func() bool { return len(p.covering()) >= catchup.RateSlotCount-1 })
	l.until("a creating slot 0 again", 2*time.Minute, func() bool {
		return len(p.seam.seenWrites(func(w seenWrite) bool { return w.slot == 0 && w.kind == "create" })) >= 2
	})
	if p.first[0] >= 0 {
		t.Fatalf("a covered slot 0 at run %s while its subject was unreadable", p.first[0])
	}
	if msg, held := storedAfter(t, l.rig, catchuptest.ContextRecordsStream, subject, before); held {
		t.Fatalf("a create of slot 0 stored %+v on %s, whose record its leader cannot read", msg, subject)
	}
	if _, guarded := seam.readsOf("rate-slot", subject); guarded < 2 {
		t.Fatalf("a guarded %d creates of slot 0, want one at each take round", guarded)
	}
	if n, _ := unreadableSeries(t, p.service, catchuptest.ContextRecordsStream); n < 2 {
		t.Fatalf("the creates of slot 0 counted %d unreadable, want one for each", n)
	}
	seam.release()
	l.until("a covering slot 0 once its leader reads it", 2*time.Minute, func() bool { return p.covered[0] })
	l.end()
}

// A value that the guard's fourth read of a rate slot's subject finds, another replica's or the
// replica's own lost attempt's, leaves the create unwritten and counts nothing: the replica takes
// the slot as a written one and covers it only after a write of its own conditional on the value's
// revision, at least 20 seconds on its clock from that read (R3).
func TestARateSlotsFirstCreateOverAValueFoundAtTheFourthReadTakesItAsAWrittenOne(t *testing.T) {
	for _, run := range []string{"another replica's value", "its own lost attempt's value"} {
		t.Run(strings.ReplaceAll(run, " ", "_"), func(t *testing.T) {
			l := newLeaseRig(t)
			seam := &guardSeam{}
			subject := slotSubjects[0]
			var mu sync.Mutex
			var p *slotReplica
			var raced uint64
			var racedAt time.Duration
			var raceErr error
			race := guardStep{before: func() {
				mu.Lock()
				defer mu.Unlock()
				value := []byte("another-instance")
				if run == "its own lost attempt's value" {
					value = []byte(p.instance())
				}
				racedAt = p.seam.clock.Now()
				raced, raceErr = createOn(l.rig, catchuptest.ContextRecordsStream, subject, value)
			}}
			seam.arm(subject, listedAnswer(subject), noMessageAnswer, listedAnswer(subject), race)
			mu.Lock()
			p = l.start("a", 1, guardedSlots(seam))
			mu.Unlock()
			l.until("a covering slot 0", 2*time.Minute, func() bool { return p.covered[0] })
			mu.Lock()
			defer mu.Unlock()
			if raceErr != nil || raced == 0 {
				t.Fatalf("the value was not stored at the guard's fourth read: %v", raceErr)
			}
			if own := p.seam.clock.At(p.first[0]); own < racedAt+catchup.SlotTakeWait {
				t.Fatalf("a first covered slot 0 at %s on its clock, before %s after the value found at %s", own, catchup.SlotTakeWait, racedAt)
			}
			msg, held := storedAfter(t, l.rig, catchuptest.ContextRecordsStream, subject, raced)
			if expected := natsgo.Header(msg.Header).Get(jetstream.ExpectedLastSubjSeqHeader); !held || expected != strconv.FormatUint(raced, 10) {
				t.Fatalf("after the value at %d %s holds %+v, want a's write expecting the value's revision", raced, subject, msg)
			}
			if n, _ := unreadableSeries(t, p.service, catchuptest.ContextRecordsStream); n != 0 {
				t.Fatalf("a value found at the guard's fourth read counted %d unreadable, want 0", n)
			}
			l.end()
		})
	}
}

// A collection pass's first put of a context's hold goes through the guard. Over a hold subject its
// leader lists and cannot read, the put stores nothing and counts the subject once: the pass sets
// the context aside and goes on with every later context, whose collection record it writes while
// the context is set aside, and reads the hold again once the read-again wait has passed, which,
// with the leader reading the subject, takes the hold at 0, and the held collection lands.
func TestAHoldsFirstPutOverAnUnreadableSubjectSetsTheContextAside(t *testing.T) {
	r := newRig(t, rigConfig{})
	clock := &collectionClock{}
	seam := &guardSeam{}
	var c *contextClient
	var head, laterHead string
	laterRecorded := make(chan struct{}, 1)
	var tries atomic.Int64
	setAside, proceed := make(chan string, 1), make(chan struct{})
	let := sync.OnceFunc(func() { close(proceed) })
	t.Cleanup(let)
	a := r.start("a", 0, replicaConfig{now: clock.now, hooks: catchup.Hooks{
		GuardWriting: seam.guardWriting,
		GuardReads:   seam.api,
		CollectionRecordWriting: func(_ context.Context, subject string) error {
			if subject == head && tries.Add(1) == 1 {
				c.followed(gammaTopic)
			}
			if subject == laterHead {
				select {
				case laterRecorded <- struct{}{}:
				default:
				}
			}
			return nil
		},
		ContextSetAside: func(ctx context.Context, _, cid string) {
			select {
			case setAside <- cid:
			default:
			}
			select {
			case <-ctx.Done():
			case <-proceed:
			}
		},
	}, configure: func(config *catchup.Config) { catchup.SetCollectionAttemptTimes(config, 0, 100*time.Millisecond, 0) }})
	c = r.contextOf(1, rigSession, 0)
	later := r.contextOf(1, rigSession, 1)
	for _, each := range []*contextClient{c, later} {
		each.registered()
		each.followed(alphaTopic)
		each.unfollowed(alphaTopic)
	}
	var err error
	if head, err = native.ContextHeadKeySubject(c.sid, c.ctx); err != nil {
		t.Fatal(err)
	}
	if laterHead, err = native.ContextHeadKeySubject(later.sid, later.ctx); err != nil {
		t.Fatal(err)
	}
	clock.advance(73 * time.Hour)
	hold := "$KV." + native.ContextRecordsBucket + "." + holdKey(t, c)
	seam.hold(hold)
	before := streamLast(t, r, catchuptest.ContextRecordsStream)
	published := publishedOn(t, r, hold)
	done := make(chan error, 1)
	go func() {
		done <- catchup.NewCollectorForTest(a.service, catchup.CollectionAges{}).Pass(testnats.Context(t))
	}()
	testwait.Until(t, "the context set aside, or the pass's end", func() (string, bool) {
		select {
		case cid := <-setAside:
			if cid != c.ctx {
				t.Fatalf("the pass set aside the context %s, want %s", cid, c.ctx)
			}
			return "set aside", true
		case err := <-done:
			t.Fatalf("the pass ended (%v) without setting aside the context whose hold subject its leader cannot read", err)
			return "", false
		default:
			return "neither", false
		}
	})
	if msg, held := storedAfter(t, r, catchuptest.ContextRecordsStream, hold, before); held {
		t.Fatalf("the pass stored %+v on %s, whose record its leader cannot read", msg, hold)
	}
	if n, _ := unreadableSeries(t, a.service, catchuptest.ContextRecordsStream); n != 1 {
		t.Fatalf("the hold's first put counted %d unreadable, want one", n)
	}
	if _, guarded := seam.readsOf("hold-first", hold); guarded != 1 {
		t.Fatalf("the pass guarded %d first puts of the hold, want one", guarded)
	}
	testwait.Receive(t, "the later context's collection record while the context is set aside", laterRecorded)
	seam.release()
	let()
	if err := testwait.Receive(t, "the pass to end", done); err != nil {
		t.Fatalf("the pass after the hold's read again: %v", err)
	}
	var put *natsgo.Msg
	for _, msg := range published() {
		if msg.Header.Get(kvOperation) == "" {
			put = msg
			break
		}
	}
	if put == nil || put.Header.Get(jetstream.ExpectedLastSubjSeqHeader) != "0" {
		t.Fatalf("the hold's read again put %+v, want the hold written expecting the subject's last sequence 0", put)
	}
	collectionDeleted(t, r, holdKey(t, c), "30s")
}

type refusalShape string

const (
	refusedInFlight refusalShape = "10164"
	refusedAbove    refusalShape = "10071-above-0"
	refusedAtZero   refusalShape = "10071-at-0"
)

type refusalFamily int

const (
	familyStore refusalFamily = iota
	familySubjectKey
	familyBatch
)

func refusalError(family refusalFamily, shape refusalShape, last uint64) error {
	code := jetstream.JSErrCodeStreamWrongLastSequence
	if shape == refusedInFlight {
		code = jetstream.JSErrCodeStreamWrongLastSequenceConstant
	}
	if shape == refusedAtZero {
		last = 0
	}
	refusal := &jetstream.APIError{Code: 400, ErrorCode: code, Description: fmt.Sprintf("wrong last sequence: %d", last)}
	switch {
	case family == familyBatch && shape == refusedInFlight:
		return fmt.Errorf("%w: %w", bus.ErrBatchBusy, refusal)
	case family == familyBatch:
		return fmt.Errorf("%w: %w", bus.ErrBatchConflict, refusal)
	case shape == refusedAtZero:
		return fmt.Errorf("%w: %w: %w", bus.ErrWrongLastSequence, bus.ErrLastSequenceZero, refusal)
	case family == familySubjectKey && shape == refusedInFlight:
		return fmt.Errorf("%w: %w: %w", bus.ErrSubjectInFlight, bus.ErrWrongLastSequence, refusal)
	}
	return fmt.Errorf("%w: %w", bus.ErrWrongLastSequence, refusal)
}

type refusalRun struct {
	name                  string
	shape                 refusalShape
	changed, own, unready bool
}

var refusalRuns = []refusalRun{
	{name: string(refusedInFlight), shape: refusedInFlight},
	{name: string(refusedAbove), shape: refusedAbove},
	{name: string(refusedAtZero), shape: refusedAtZero},
	{name: "changed", shape: refusedAbove, changed: true},
}

var expectEmptyRuns = []refusalRun{
	{name: string(refusedInFlight) + "/another-writers", shape: refusedInFlight, changed: true},
	{name: string(refusedInFlight) + "/own", shape: refusedInFlight, own: true},
	{name: string(refusedInFlight) + "/unreadable", shape: refusedInFlight, unready: true},
	{name: string(refusedInFlight) + "/nothing", shape: refusedInFlight},
	{name: string(refusedAbove) + "/another-writers", shape: refusedAbove, changed: true},
	{name: string(refusedAbove) + "/own", shape: refusedAbove, own: true},
	{name: string(refusedAbove) + "/unreadable", shape: refusedAbove, unready: true},
	{name: string(refusedAbove) + "/nothing", shape: refusedAbove},
	{name: string(refusedAtZero), shape: refusedAtZero},
}

type conditionalCall struct {
	kind, subject string
	expected      uint64
	at            int
	sent          time.Time
}

type refusalClassified struct {
	sid, cid string
	revision uint64
	at       int
}

type refusalSeam struct {
	mu         sync.Mutex
	guard      guardSeam
	kind       string
	family     refusalFamily
	shape      refusalShape
	left       int
	change     func(ctx context.Context, subject string, expected uint64) (uint64, error)
	unready    bool
	guarded    string
	events     int
	calls      []conditionalCall
	refused    []conditionalCall
	changed    uint64
	changeErr  error
	sends      []bus.ConditionalSend
	classified []refusalClassified
}

func (s *refusalSeam) replicaConfig() replicaConfig {
	return replicaConfig{hooks: catchup.Hooks{
		ConditionalWrite: s.write,
		GuardWriting:     s.guard.guardWriting,
		GuardReads:       s.guard.api,
		Classified: func(_ context.Context, sid, cid string, revision uint64, _ catchup.Class) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.events++
			s.classified = append(s.classified, refusalClassified{sid: sid, cid: cid, revision: revision, at: s.events})
		},
		ClientDialed: func(client *bus.Client) {
			client.RecordConditionalSendsForTest(func(send bus.ConditionalSend) {
				s.mu.Lock()
				defer s.mu.Unlock()
				s.sends = append(s.sends, send)
			})
		},
	}}
}

func (s *refusalSeam) arm(row refusalRow, run refusalRun, c refusalCase) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kind, s.family, s.shape, s.left = row.kind, row.family, run.shape, cmp.Or(row.refusals, 1)
	if row.exhausts {
		s.left = -1
	}
	switch {
	case run.changed || row.changeEvery:
		s.change = c.change
	case run.own:
		s.change = c.own
	case run.unready:
		s.unready, s.guarded = true, c.guarded
	}
}

func (s *refusalSeam) write(ctx context.Context, kind, subject string, expected uint64) error {
	s.mu.Lock()
	s.events++
	call := conditionalCall{kind: kind, subject: subject, expected: expected, at: s.events, sent: time.Now()}
	s.calls = append(s.calls, call)
	if kind != s.kind || s.left == 0 {
		s.mu.Unlock()
		return nil
	}
	s.left--
	family, shape, change, unready, guarded := s.family, s.shape, s.change, s.left == 0 && s.unready, cmp.Or(s.guarded, subject)
	if s.left > 0 {
		change = nil
	}
	s.mu.Unlock()
	last := expected + 1
	var changed uint64
	var changeErr error
	if change != nil {
		changed, changeErr = change(ctx, subject, expected)
		last = changed
	}
	if unready {
		s.guard.hold(guarded)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if change != nil {
		s.changed, s.changeErr = changed, changeErr
	}
	s.events++
	call.at = s.events
	s.refused = append(s.refused, call)
	return refusalError(family, shape, last)
}

func (s *refusalSeam) requireRefused(t *testing.T, row refusalRow, run refusalRun) conditionalCall {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if want := cmp.Or(row.refusals, 1); row.exhausts && len(s.refused) < 2 || !row.exhausts && len(s.refused) != want {
		t.Fatalf("the seam refused %d writes of kind %s with %s, want %d: the replica sent %+v", len(s.refused), row.kind, run.shape, want, s.calls)
	}
	last := s.refused[len(s.refused)-1]
	if (run.changed || run.own || row.changeEvery) && (s.changeErr != nil || s.changed == 0) {
		t.Fatalf("another writer's write of %s at %d before the last refusal: %v", last.subject, last.expected, s.changeErr)
	}
	return last
}

func (s *refusalSeam) requireListed(t *testing.T) {
	t.Helper()
	listed := map[string]bool{}
	for _, kind := range slices.Concat(catchup.ExpectEmptyKinds(), catchup.ConditionalKinds()) {
		listed[kind] = true
	}
	type written struct {
		subject  string
		expected uint64
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	told := map[written]int{}
	for _, call := range s.calls {
		if !listed[call.kind] {
			t.Errorf("the replica wrote %s at %d as kind %q, which neither list holds", call.subject, call.expected, call.kind)
		}
		told[written{call.subject, call.expected}]++
	}
	for _, send := range s.sends {
		key := written{send.Subject, send.Expected}
		if told[key] == 0 {
			t.Errorf("the replica sent a write of %s conditional on %s at %d under no kind of either list", send.Subject, send.Expects, send.Expected)
			continue
		}
		told[key]--
	}
}

func (s *refusalSeam) requireReadAgain(t *testing.T, sid, cid string, run refusalRun, refused conditionalCall) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	revision := refused.expected
	if run.changed {
		revision = s.changed
	}
	classified := slices.ContainsFunc(s.classified, func(c refusalClassified) bool {
		return c.sid == sid && c.cid == cid && c.revision == revision && c.at > refused.at
	})
	if !classified {
		t.Errorf("after the refused write of %s at %d the replica classified %+v, want the head at %d classified again", refused.subject, refused.expected, s.classified, revision)
	}
	if run.changed {
		return
	}
	sent := slices.ContainsFunc(s.calls, func(c conditionalCall) bool {
		return c.kind == refused.kind && c.subject == refused.subject && c.expected == refused.expected && c.at > refused.at
	})
	if !sent {
		t.Errorf("after the refused write of %s at %d over an unchanged head the replica sent %+v, want the write sent again", refused.subject, refused.expected, s.calls)
	}
}

func lostMark(r *rig, head string) func(ctx context.Context, subject string, expected uint64) (uint64, error) {
	return func(ctx context.Context, subject string, expected uint64) (uint64, error) {
		subject = cmp.Or(head, subject)
		msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(ctx, catchuptest.ContextRecordsStream, subject)
		if err != nil {
			return 0, err
		}
		if msg.Sequence != expected {
			return 0, fmt.Errorf("%s is at %d, not at the %d the refused write expects", subject, msg.Sequence, expected)
		}
		value, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](msg.Data)
		if err != nil {
			return 0, err
		}
		value.Lost, value.ExpectedRevision = listenerwire.CatchupLostKept, expected
		data, err := listenerwire.EncodeCatchup(value)
		if err != nil {
			return 0, err
		}
		header := natsgo.Header{}
		header.Set(jetstream.ExpectedStreamHeader, catchuptest.ContextRecordsStream)
		header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(expected, 10))
		ack, err := r.js.PublishMsg(ctx, &natsgo.Msg{Subject: subject, Header: header, Data: data})
		if err != nil {
			return 0, err
		}
		return ack.Sequence, nil
	}
}

func confirmedOnAnswer(t *testing.T, r *rig, c *contextClient, change string, pair native.ContextRetirementPair) {
	t.Helper()
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Lost != "" || h.Value.Registration.ID != change || h.Value.Registration.ContextRetirementPair == nil || *h.Value.Registration.ContextRetirementPair != pair {
		raw, _ := json.Marshal(h)
		t.Fatalf("once the answer named %s at %+v the head of %s holds %s, want that registration confirmed at that pair", change, pair, c.ctx, raw)
	}
}

func witnessedOnAnswer(t *testing.T, r *rig, c *contextClient, change string, pair native.ContextRetirementPair) {
	t.Helper()
	h := r.writer.Head(c.sid, c.ctx)
	if h.Value == nil || h.Value.Lost != "" || h.Value.Registration.ID != change || h.Value.Registration.Witness == nil || h.Value.Registration.Witness.ContextRetirementPair != pair {
		raw, _ := json.Marshal(h)
		t.Fatalf("once the answer named %s at %+v the head of %s holds %s, want that registration's witness at that pair", change, pair, c.ctx, raw)
	}
}

func unknownTail(t *testing.T, what string, answer listenerwire.CatchupTailAnswer) {
	t.Helper()
	if answer.Challenge == nil || answer.Challenge.Challenge.Reason != native.ContextRefusalUnknown {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s answered %s, want the unknown challenge", what, raw)
	}
}

func challengedUnknown(t *testing.T, what string, answer registrationReply) {
	t.Helper()
	if challenge := challenged(t, what, answer); challenge.Challenge.Reason != native.ContextRefusalUnknown {
		t.Fatalf("%s was challenged %+v, want reason %s", what, challenge.Challenge, native.ContextRefusalUnknown)
	}
}

type refusalCase struct {
	act     func(t *testing.T)
	change  func(ctx context.Context, subject string, expected uint64) (uint64, error)
	own     func(ctx context.Context, subject string, expected uint64) (uint64, error)
	guarded string
	check   func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam)
}

type refusalRow struct {
	kind        string
	name        string
	family      refusalFamily
	refusals    int
	exhausts    bool
	changeEvery bool
	rig         rigConfig
	configure   func(*catchup.Config)
	replica     func(*replicaConfig)
	prepare     func(t *testing.T, r *rig, start func() *replica) refusalCase
}

func headRefusalCheck(c *contextClient, settled func(t *testing.T, run refusalRun)) func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
	return func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
		t.Helper()
		seam.requireReadAgain(t, c.sid, c.ctx, run, refused)
		settled(t, run)
	}
}

func changeRefusalCheck(c *contextClient, settled func(t *testing.T, run refusalRun)) func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
	return func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
		t.Helper()
		if !run.changed {
			seam.requireReadAgain(t, c.sid, c.ctx, run, refused)
		}
		settled(t, run)
	}
}

var refusalRows = []refusalRow{
	{kind: "head-confirmation", family: familyStore, refusals: 2, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		var answer registrationReply
		return refusalCase{
			change: lostMark(r, ""),
			act: func(t *testing.T) {
				answer, _ = c.admit(c.registerRequest("notifications.test.refusal.confirmation"))
			},
			check: headRefusalCheck(c, func(t *testing.T, _ refusalRun) {
				result := admitted(t, "the registration", answer)
				confirmedOnAnswer(t, r, c, result.Commit.Change, native.ContextRetirementPair{Seq: result.Commit.RegistrationSeq, Stream: result.Commit.RegistrationStream})
			}),
		}
	}},
	{kind: "head-confirmation", name: "head-confirmation-tail", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		c := r.contextOf(1, rigSession, 0)
		request, _, seq := acceptingRegistration(t, r, c, "notifications.test.refusal.tail")
		start()
		var answer listenerwire.CatchupTailAnswer
		return refusalCase{
			change: lostMark(r, ""),
			act:    func(t *testing.T) { answer = c.tailCheck() },
			check: headRefusalCheck(c, func(t *testing.T, run refusalRun) {
				if run.changed {
					unknownTail(t, "the tail check over the head marked lost", answer)
					return
				}
				pair := native.ContextRetirementPair{Seq: seq, Stream: r.writer.RegistrationStream()}
				if got := registeredTail(t, "the tail check", answer).Registration; got.Change != request.Change || got.ContextRetirementPair != pair {
					t.Fatalf("the tail check answered %s at %+v, want %s at %+v", got.Change, got.ContextRetirementPair, request.Change, pair)
				}
				confirmedOnAnswer(t, r, c, request.Change, pair)
			}),
		}
	}},
	{kind: "head-witness-record", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		state := testWrittenResolution(t, r, "24d", betaTopic)
		start()
		new40 := native.ContextRetirementPair{Seq: 40, Stream: r.writer.RegistrationStream()}
		var answer registrationReply
		return refusalCase{
			change: lostMark(r, ""),
			act:    func(t *testing.T) { answer = state.c.registerWith(retryOf(state.registration)) },
			check: headRefusalCheck(state.c, func(t *testing.T, run refusalRun) {
				if run.changed {
					challengedUnknown(t, "the registration's retry over the head marked lost", answer)
					return
				}
				answersPair(t, "the registration's retry", admitted(t, "the registration's retry", answer), state.registration.Change, new40)
				witnessedOnAnswer(t, r, state.c, state.registration.Change, new40)
			}),
		}
	}},
	{kind: "head-witness-record", name: "head-witness-record-tail", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		state := testWrittenResolution(t, r, "24d", betaTopic)
		start()
		new40 := native.ContextRetirementPair{Seq: 40, Stream: r.writer.RegistrationStream()}
		var answer listenerwire.CatchupTailAnswer
		return refusalCase{
			change: lostMark(r, ""),
			act:    func(t *testing.T) { answer = state.c.tailCheck() },
			check: headRefusalCheck(state.c, func(t *testing.T, run refusalRun) {
				if run.changed {
					unknownTail(t, "the tail check over the head marked lost", answer)
					return
				}
				if got := registeredTail(t, "the tail check", answer).Registration; got.Change != state.registration.Change || got.ContextRetirementPair != new40 {
					t.Fatalf("the tail check answered %s at %+v, want %s at new40 %+v", got.Change, got.ContextRetirementPair, state.registration.Change, new40)
				}
				witnessedOnAnswer(t, r, state.c, state.registration.Change, new40)
			}),
		}
	}},
	{kind: "read-fence-above", family: familySubjectKey, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		c := r.contextOf(1, rigSession, 0)
		acceptingRegistration(t, r, c, "notifications.test.refusal.fence")
		h := r.writer.Head(c.sid, c.ctx)
		lost := *h.Value
		lost.Lost = listenerwire.CatchupLostKept
		r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, lost, h.Revision))
		start()
		fence, before := fenceSubject(t, c.sid), streamLast(t, r, catchuptest.ContextRecordsStream)
		var answer listenerwire.CatchupTailAnswer
		return refusalCase{
			change: lostMark(r, catchuptest.HeadKey(t, c.sid, c.ctx)),
			act:    func(t *testing.T) { answer = c.tailCheck() },
			check: headRefusalCheck(c, func(t *testing.T, _ refusalRun) {
				unknownTail(t, "the tail check over the head marked lost", answer)
				if msg, held := storedAfter(t, r, catchuptest.ContextRecordsStream, fence, before); !held {
					t.Fatalf("the tail check answered with %s holding %+v, want its read fence stored", fence, msg)
				}
			}),
		}
	}},
	{kind: "head-retirement", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		c.registered("notifications.test.refusal.retirement")
		change := newChangeID()
		var result *native.ContextCommitAnswer
		var refusal *native.ContextRefusal
		return refusalCase{
			change: lostMark(r, ""),
			act:    func(t *testing.T) { result, refusal = c.retireAs(change) },
			check: changeRefusalCheck(c, func(t *testing.T, run refusalRun) {
				stored(t, "the retirement", result, refusal)
				h := r.writer.Head(c.sid, c.ctx)
				if h.Value == nil || h.Value.Status != listenerwire.CatchupStatusRetired || h.Value.Change.ID != change || (h.Value.Lost != "") != run.changed {
					raw, _ := json.Marshal(h)
					t.Fatalf("once the retirement %s was answered stored the head of %s holds %s, want that retirement, carrying lost only where the head was marked lost", change, c.ctx, raw)
				}
			}),
		}
	}},
	{kind: "head-commit", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		c.registered()
		change := newChangeID()
		var result *native.ContextCommitAnswer
		var refusal *native.ContextRefusal
		return refusalCase{
			change: lostMark(r, ""),
			act:    func(t *testing.T) { result, refusal = c.followAs(change, "notifications.test.refusal.follow") },
			check: changeRefusalCheck(c, func(t *testing.T, run refusalRun) {
				if run.changed {
					contextRefusedAs(t, "the follow over the head marked lost", native.ContextRefusalUnknown, result, refusal)
					return
				}
				stored(t, "the follow", result, refusal)
				if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Change.ID != change || h.Value.Lost != "" {
					raw, _ := json.Marshal(h)
					t.Fatalf("once the follow %s was answered stored the head of %s holds %s, want its commit", change, c.ctx, raw)
				}
			}),
		}
	}},
	{kind: "head-commit", name: "head-commit-exhausted", family: familyStore, exhausts: true, configure: shortRequestTimes, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		c.registered()
		change := newChangeID()
		var result *native.ContextCommitAnswer
		var refusal *native.ContextRefusal
		var began, answered time.Time
		return refusalCase{
			act: func(t *testing.T) {
				began = time.Now()
				result, refusal = c.followAs(change, "notifications.test.refusal.exhausted")
				answered = time.Now()
			},
			check: func(t *testing.T, _ refusalRun, refused conditionalCall, seam *refusalSeam) {
				contextRefusedAs(t, "the follow whose every commit is refused", native.ContextRefusalUnavailable, result, refusal)
				if took := answered.Sub(began); took < shortRequestTime {
					t.Fatalf("the follow whose every commit is refused was answered unavailable after %s, before its request_time of %s was spent", took, shortRequestTime)
				}
				seam.mu.Lock()
				defer seam.mu.Unlock()
				for _, call := range seam.calls {
					if call.kind == refused.kind && call.sent.After(began.Add(shortRequestTime+250*time.Millisecond)) {
						t.Errorf("the follow sent its commit at %s, past its request_time of %s from %s", call.sent, shortRequestTime, began)
					}
				}
			},
		}
	}},
	{kind: "budget-write", name: "budget-write-expired", family: familyStore, changeEvery: true, configure: senderRate, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		reserve := func(t *testing.T) listenerwire.CatchupReserveAnswer {
			request := listenerwire.CatchupReserveRequest{RequestID: newRequestID(), PublicationID: id.New(), Source: senderbudget.AgentSource}
			return ask[listenerwire.CatchupReserveAnswer](c, listenerwire.CatchupVerbReserve, encode(t, request))
		}
		if first := reserve(t); first.Result == nil || !first.Result.Counted {
			t.Fatalf("the first reservation was answered %+v, want it counted", first)
		}
		var answer listenerwire.CatchupReserveAnswer
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				stream, err := r.js.Stream(ctx, "KV_"+topology.SenderBudgetBucket)
				if err != nil {
					return 0, err
				}
				return expected + 1, stream.Purge(ctx, jetstream.WithPurgeSubject(subject))
			},
			act: func(t *testing.T) { answer = reserve(t) },
			check: func(t *testing.T, _ refusalRun, refused conditionalCall, seam *refusalSeam) {
				if answer.Result == nil || !answer.Result.Counted {
					t.Fatalf("the reservation whose budget write was refused over a record that expired was answered %+v, want it counted", answer)
				}
				seam.mu.Lock()
				defer seam.mu.Unlock()
				rewritten := slices.ContainsFunc(seam.calls, func(call conditionalCall) bool {
					return call.kind == "budget" && call.subject == refused.subject && call.expected == 0 && call.at > refused.at
				})
				if !rewritten {
					t.Fatalf("after the refused budget write of %s at %d over a record that expired the replica sent %+v, want the record written at 0 through the guard", refused.subject, refused.expected, seam.calls)
				}
			},
		}
	}},
}

func senderRate(c *catchup.Config) {
	c.Settings.SenderMessagesPerMinute, c.Settings.SenderMessageBurst = 60, 2
}

func runRefusalRows(t *testing.T, names ...string) {
	for _, row := range refusalRows {
		name := cmp.Or(row.name, row.kind)
		if !slices.Contains(names, name) {
			continue
		}
		runs := refusalRuns
		if slices.Contains(catchup.ExpectEmptyKinds(), row.kind) {
			runs = expectEmptyRuns
		}
		if row.exhausts {
			runs = refusalRuns[:3]
		}
		t.Run(name, func(t *testing.T) {
			for _, run := range runs {
				t.Run(run.name, func(t *testing.T) {
					seam := &refusalSeam{}
					r := newRig(t, row.rig)
					c := row.prepare(t, r, func() *replica {
						config := seam.replicaConfig()
						config.configure = row.configure
						if row.replica != nil {
							row.replica(&config)
						}
						return r.start("a", 0, config)
					})
					seam.arm(row, run, c)
					c.act(t)
					refused := seam.requireRefused(t, row, run)
					seam.requireListed(t)
					c.check(t, run, refused, seam)
				})
			}
		})
	}
}

// The refusal table keeps both of R1's lists by kind: each expect-empty kind and each kind of write
// conditional on a sequence above 0 has a row, which the seam refuses with 10164, with 10071 above
// 0 and with 10071 at 0, and once more with the subject changed before the refusal, and no row
// names a kind outside the lists.
func TestTheRefusalTableHoldsEveryConditionalKind(t *testing.T) {
	listed := slices.Concat(catchup.ExpectEmptyKinds(), catchup.ConditionalKinds())
	rows := map[string]bool{}
	for _, row := range refusalRows {
		rows[row.kind] = true
		if !slices.Contains(listed, row.kind) {
			t.Errorf("the refusal row %s runs kind %s, which neither list holds", cmp.Or(row.name, row.kind), row.kind)
		}
	}
	for _, kind := range listed {
		if !rows[kind] {
			t.Errorf("no refusal row runs kind %s", kind)
		}
	}
}

// A registration's confirmation and witness record, and a tail check's, each a write of the head
// key conditional on its revision, take a refusal, 10164, 10071 above 0 or 10071 at 0, as a
// refusal: the attempt ends, the next attempt classifies the head again and, the head unchanged,
// writes the record again before it answers, so the answer names a pair the head then holds. With
// the head marked lost by another write before the refusal, the next attempt classifies the lost
// head: the tail check and the registration's retry answer the unknown challenge, and the new
// registration, challenged again, commits anew and confirms its own pair. Every conditional write
// the replica sends is of a kind of R1's lists.
func TestEveryConditionalWriteTakesEachRefusalShapeOnARegistrationsConfirmation(t *testing.T) {
	runRefusalRows(t, "head-confirmation")
}

func TestEveryConditionalWriteTakesEachRefusalShapeOnATailChecksConfirmation(t *testing.T) {
	runRefusalRows(t, "head-confirmation-tail")
}

func TestEveryConditionalWriteTakesEachRefusalShapeOnARegistrationsWitnessRecord(t *testing.T) {
	runRefusalRows(t, "head-witness-record")
}

func TestEveryConditionalWriteTakesEachRefusalShapeOnATailChecksWitnessRecord(t *testing.T) {
	runRefusalRows(t, "head-witness-record-tail")
}

// A read fence over a head read at a revision above 0, the tail check's over a head marked lost,
// takes a refusal, 10164, 10071 above 0 or 10071 at 0, as a refusal and never as an
// acknowledgement: the reader reads the head again and decides again, so the fence is sent again
// over the head it then reads, unchanged or written by another since, and the tail check answers
// the unknown challenge only once a fence is stored.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAReadFenceAboveZero(t *testing.T) {
	runRefusalRows(t, "read-fence-above")
}

// A retirement's commit, a settling write of the head key conditional on its revision, takes a
// refusal, 10164, 10071 above 0 or 10071 at 0, as a refusal: the attempt ends and the next one
// reads the head again, so over the head unchanged the retirement is committed again and answered
// stored only once it is, and over the head marked lost by another write before the refusal it
// commits a retirement that keeps lost.
func TestEveryConditionalWriteTakesEachRefusalShapeOnARetirementsCommit(t *testing.T) {
	runRefusalRows(t, "head-retirement")
}

// A follow's commit, an ordinary write of the head key conditional on its revision, takes a
// refusal, 10164, 10071 above 0 or 10071 at 0, as a refusal: the follow reads the head again,
// sends its commit again over the head unchanged and is answered stored only once it lands, and
// over the head marked lost by another write before the refusal it is refused unknown.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAFollowsCommit(t *testing.T) {
	runRefusalRows(t, "head-commit")
}

// A change's commit refused again at each send over a head that stays unchanged, 10164, 10071
// above 0 or 10071 at 0, is sent again within the request's request_time, and the follow answers
// unavailable only once that time is spent, sending nothing past it.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAChangeWhoseEveryResendIsRefused(t *testing.T) {
	runRefusalRows(t, "head-commit-exhausted")
}

// A budget write refused, 10164, 10071 above 0 or 10071 at 0, over a record that expired before the
// refusal reads the record again and, finding none, writes it at 0 through the guard, so the
// reservation is counted and never answered unreadable (R4).
func TestEveryConditionalWriteTakesEachRefusalShapeOnABudgetWriteOverAnExpiredRecord(t *testing.T) {
	runRefusalRows(t, "budget-write-expired")
}
