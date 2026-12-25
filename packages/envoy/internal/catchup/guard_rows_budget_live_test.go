//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/senderbudget"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

func init() {
	refusalRows = append(refusalRows,
		budgetRow(), budgetWriteRow(),
		progressRow(), progressWriteRow(),
		deadLetterRow(), deadLetterAgainRow(),
		noticeRow(), noticeAgainRow(),
		witnessRow(), sendWitnessRow(),
		servedRow(),
		byteBudgetFirstRow(), byteBudgetChargeRow(), byteBudgetChargeExpiredRow(), byteBudgetRefundRow(),
	)
}

var (
	senderBudgetStream  = "KV_" + topology.SenderBudgetBucket
	senderBudgetSubject = "$KV." + topology.SenderBudgetBucket + "." + rigSession
	positionsStream     = "KV_" + native.PositionsBucket
)

// storeOn stores data on subject of stream as another writer does, conditional on expected being
// the last sequence of expects (subject where empty), under msgID where it is not empty, and
// answers its sequence.
func storeOn(ctx context.Context, r *rig, stream, subject, expects string, data []byte, expected uint64, msgID string) (uint64, error) {
	header := natsgo.Header{}
	header.Set(jetstream.ExpectedStreamHeader, stream)
	header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(expected, 10))
	if expects != "" {
		header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, expects)
	}
	if msgID != "" {
		header.Set(jetstream.MsgIDHeader, msgID)
	}
	ack, err := r.js.PublishMsg(ctx, &natsgo.Msg{Subject: subject, Header: header, Data: data})
	if err != nil {
		return 0, err
	}
	return ack.Sequence, nil
}

// sentAfter is each write of one of kinds on the refused write's subject that the replica told the
// seam of after the refusal.
func sentAfter(seam *refusalSeam, refused conditionalCall, kinds ...string) []conditionalCall {
	seam.mu.Lock()
	defer seam.mu.Unlock()
	var out []conditionalCall
	for _, call := range seam.calls {
		if slices.Contains(kinds, call.kind) && call.subject == refused.subject && call.at > refused.at {
			out = append(out, call)
		}
	}
	return out
}

// requireSentAgain fails t unless, after the refused write, the replica sent a write of kind on its
// subject conditional on expected.
func requireSentAgain(t *testing.T, seam *refusalSeam, refused conditionalCall, kind string, expected uint64) {
	t.Helper()
	again := sentAfter(seam, refused, kind)
	if !slices.ContainsFunc(again, func(call conditionalCall) bool { return call.expected == expected }) {
		t.Fatalf("after the refused %s write of %s at %d the replica sent %+v, want a %s write at %d", refused.kind, refused.subject, refused.expected, again, kind, expected)
	}
}

// requireNothingSentAfter fails t if, after the refused write, the replica sent a write of one of
// kinds on its subject.
func requireNothingSentAfter(t *testing.T, seam *refusalSeam, refused conditionalCall, kinds ...string) {
	t.Helper()
	if again := sentAfter(seam, refused, kinds...); len(again) != 0 {
		t.Fatalf("after the refused %s write of %s at %d the replica sent %+v, want no write of %v", refused.kind, refused.subject, refused.expected, again, kinds)
	}
}

// againAt is the last sequence a write sent after the refused one rests on: that of the write
// another writer stored before the refusal, or else the refused write's own.
func againAt(seam *refusalSeam, refused conditionalCall) uint64 {
	seam.mu.Lock()
	defer seam.mu.Unlock()
	if seam.changed != 0 {
		return seam.changed
	}
	return refused.expected
}

// requireUnavailable fails t unless a catch-up answer carries refusal unavailable with the usual
// retry.
func requireUnavailable(t *testing.T, what string, refusal *listenerwire.CatchupRefusal) {
	t.Helper()
	if refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(refusal)
		t.Fatalf("%s was answered the refusal %s, want unavailable with a retry of %d ms", what, raw, listenerwire.CatchupUnavailableRetryAfterMs)
	}
}

// requireUnreadableCounted fails t unless the replica counted an unreadable subject of stream.
func requireUnreadableCounted(t *testing.T, a *replica, stream string) {
	t.Helper()
	if n, _ := unreadableSeries(t, a.service, stream); n < 1 {
		t.Fatalf("the replica counted %d unreadable subjects of %s, want at least one", n, stream)
	}
}

// lastOn is the newest message of subject in stream, read at its leader, and whether there is one.
func lastOn(t *testing.T, r *rig, stream, subject string) (bus.SubjectMessage, bool) {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), stream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return bus.SubjectMessage{}, false
	}
	if err != nil {
		t.Fatalf("read the last message of %s in %s: %v", subject, stream, err)
	}
	return msg, true
}

// senderBurst gives a replica a sender rate whose burst leaves room for three reservations at once
// and whose refill time, 50 seconds, outlasts a run, so no entry ages out during it.
func senderBurst(c *catchup.Config) {
	c.Settings.SenderMessagesPerMinute, c.Settings.SenderMessageBurst = 6, 5
}

func reserveOnce(t *testing.T, c *contextClient, publication string) listenerwire.CatchupReserveAnswer {
	t.Helper()
	request := listenerwire.CatchupReserveRequest{RequestID: newRequestID(), PublicationID: publication, Source: senderbudget.AgentSource}
	return ask[listenerwire.CatchupReserveAnswer](c, listenerwire.CatchupVerbReserve, encode(t, request))
}

// senderRecord is the rig session's budget record, read at its stream's leader, with its sequence.
func senderRecord(t *testing.T, r *rig) (listenerwire.CatchupBudgetRecord, uint64, bool) {
	t.Helper()
	msg, held := lastOn(t, r, senderBudgetStream, senderBudgetSubject)
	if !held {
		return listenerwire.CatchupBudgetRecord{}, 0, false
	}
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](msg.Data)
	if err != nil {
		t.Fatalf("the budget record at %d does not decode: %v", msg.Sequence, err)
	}
	return record, msg.Sequence, true
}

func budgetDigest(t *testing.T, publication string) string {
	t.Helper()
	digest, err := listenerwire.CatchupBudgetKeyDigest(rigSession, publication)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func openEntry(digest string) listenerwire.CatchupBudgetEntry {
	made := uint64(time.Now().UnixMicro())
	return listenerwire.CatchupBudgetEntry{KeyDigest: digest, Instance: id.New(), OpenMadeMicros: &made}
}

// requireCounted fails t unless the reservation was counted, and answers its instance.
func requireCounted(t *testing.T, what string, answer listenerwire.CatchupReserveAnswer) string {
	t.Helper()
	if answer.Result == nil || !answer.Result.Counted || answer.Refusal != nil {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s was answered %s, want it counted", what, raw)
	}
	return answer.Result.Instance
}

// requireEntry fails t unless record holds one entry for digest, under instance.
func requireEntry(t *testing.T, what string, record listenerwire.CatchupBudgetRecord, digest, instance string) {
	t.Helper()
	var held []listenerwire.CatchupBudgetEntry
	for _, entry := range record.Entries {
		if entry.KeyDigest == digest {
			held = append(held, entry)
		}
	}
	if len(held) != 1 || held[0].Instance != instance {
		t.Fatalf("%s: the budget record holds %+v for the publication, want one entry under %s", what, held, instance)
	}
}

func budgetRow() refusalRow {
	return refusalRow{kind: "budget", family: familyStore, configure: senderBurst, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		a := start()
		c := r.contextOf(1, rigSession, 0)
		publication := id.New()
		digest := budgetDigest(t, publication)
		other, own := openEntry(budgetDigest(t, id.New())), openEntry(digest)
		holding := func(entry listenerwire.CatchupBudgetEntry) []byte {
			return encode(t, listenerwire.CatchupBudgetRecord{Balance: 4, RefilledMicros: uint64(time.Now().UnixMicro()), Entries: []listenerwire.CatchupBudgetEntry{entry}})
		}
		others, owns := holding(other), holding(own)
		var answer listenerwire.CatchupReserveAnswer
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, senderBudgetStream, subject, "", others, expected, "")
			},
			own: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, senderBudgetStream, subject, "", owns, expected, "")
			},
			act: func(t *testing.T) { answer = reserveOnce(t, c, publication) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				if run.shape == refusedAtZero || run.unready {
					requireUnavailable(t, "the reservation whose first budget record was refused", answer.Refusal)
					if _, seq, held := senderRecord(t, r); held {
						t.Fatalf("the reservation answered unavailable left a budget record at %d, want none", seq)
					}
					requireNothingSentAfter(t, seam, refused, "budget", "budget-write")
					if run.unready {
						requireUnreadableCounted(t, a, senderBudgetStream)
					}
					return
				}
				instance := requireCounted(t, "the reservation", answer)
				record, _, _ := senderRecord(t, r)
				switch {
				case run.own:
					if instance != own.Instance {
						t.Fatalf("the reservation over its own earlier entry was counted under %s, want that entry's %s", instance, own.Instance)
					}
					requireEntry(t, "over its own earlier entry", record, digest, own.Instance)
					requireSentAgain(t, seam, refused, "budget-write", againAt(seam, refused))
				case run.changed:
					requireEntry(t, "over another writer's record", record, digest, instance)
					requireEntry(t, "over another writer's record", record, other.KeyDigest, other.Instance)
					requireSentAgain(t, seam, refused, "budget-write", againAt(seam, refused))
				default:
					requireEntry(t, "with no record found", record, digest, instance)
					requireSentAgain(t, seam, refused, "budget", 0)
				}
			},
		}
	}}
}

func budgetWriteRow() refusalRow {
	return refusalRow{kind: "budget-write", family: familyStore, configure: senderBurst, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		first := id.New()
		firstInstance := requireCounted(t, "the first reservation", reserveOnce(t, c, first))
		publication := id.New()
		other := openEntry(budgetDigest(t, id.New()))
		var answer listenerwire.CatchupReserveAnswer
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(ctx, senderBudgetStream, subject)
				if err != nil {
					return 0, err
				}
				record, err := listenerwire.DecodeCatchup[listenerwire.CatchupBudgetRecord](msg.Data)
				if err != nil {
					return 0, err
				}
				record.Balance--
				record.Entries = append(record.Entries, other)
				data, err := listenerwire.EncodeCatchup(record)
				if err != nil {
					return 0, err
				}
				return storeOn(ctx, r, senderBudgetStream, subject, "", data, expected, "")
			},
			act: func(t *testing.T) { answer = reserveOnce(t, c, publication) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				instance := requireCounted(t, "the reservation whose budget write was refused", answer)
				record, _, _ := senderRecord(t, r)
				requireEntry(t, "after the refused budget write", record, budgetDigest(t, publication), instance)
				requireEntry(t, "after the refused budget write", record, budgetDigest(t, first), firstInstance)
				if run.changed {
					requireEntry(t, "over another writer's record", record, other.KeyDigest, other.Instance)
				}
				requireSentAgain(t, seam, refused, "budget-write", againAt(seam, refused))
			},
		}
	}}
}

// progressChain gives a replica a chain that links rigSession to guardPredecessor, gone.
func progressChain(c *replicaConfig) {
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), guardPredecessor)...)
	c.chain = chains
}

// progressCase is a registered context of rigSession, its tail check's report of guardPredecessor's
// copy, and the subject of its progress key of guardPredecessor.
type progressCase struct {
	c       *client
	cid     string
	report  native.ProgressReport
	subject string
}

func newProgressCase(t *testing.T, r *rig) progressCase {
	t.Helper()
	cid, _ := r.registerContext(rigSession)
	seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: guardPredecessor, ContextID: newContext()})
	subject, err := native.PredecessorProgressKeySubject(rigSession, cid, guardPredecessor)
	if err != nil {
		t.Fatal(err)
	}
	return progressCase{c: r.client(1, cid), cid: cid, report: native.ProgressReport{{Session: guardPredecessor, LastSeq: seq}}, subject: subject}
}

// ownProgress is the value the replica stores for p's report on a key that holds none: the one its
// tail check of a sibling context stores for the same report.
func (p progressCase) ownProgress(t *testing.T, r *rig) []byte {
	t.Helper()
	sibling := r.ownContext()
	if refusal := r.client(1, sibling).tailProgress(p.report).Refusal; refusal != nil {
		t.Fatalf("the sibling's tail check was refused %+v", refusal)
	}
	subject, err := native.PredecessorProgressKeySubject(rigSession, sibling, guardPredecessor)
	if err != nil {
		t.Fatal(err)
	}
	msg, held := lastOn(t, r, positionsStream, subject)
	if !held {
		t.Fatalf("the sibling's tail check stored no progress on %s", subject)
	}
	return msg.Data
}

// anotherProgress is a progress value under another mailbox identity, which the replica takes as
// holding none of its own.
func anotherProgress(t *testing.T) []byte {
	t.Helper()
	return encode(t, listenerwire.CatchupPredecessorProgress{MailboxStreamID: id.New()})
}

func progressRow() refusalRow {
	return refusalRow{kind: "progress", family: familyStore, replica: progressChain, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		a := start()
		p := newProgressCase(t, r)
		own, another := p.ownProgress(t, r), anotherProgress(t)
		var answer listenerwire.CatchupTailAnswer
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, positionsStream, subject, "", another, expected, "")
			},
			own: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, positionsStream, subject, "", own, expected, "")
			},
			act: func(t *testing.T) { answer = p.c.tailProgress(p.report) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				msg, held := lastOn(t, r, positionsStream, p.subject)
				if run.shape == refusedAtZero || run.unready {
					requireUnavailable(t, "the tail check whose first progress was refused", answer.Refusal)
					if held {
						t.Fatalf("the tail check answered unavailable left progress at %d, want none", msg.Sequence)
					}
					requireNothingSentAfter(t, seam, refused, "progress", "progress-write")
					if run.unready {
						requireUnreadableCounted(t, a, positionsStream)
					}
					return
				}
				if answer.Refusal != nil {
					t.Fatalf("the tail check whose first progress was refused was refused %+v, want its progress stored", answer.Refusal)
				}
				switch {
				case run.own:
					requireNothingSentAfter(t, seam, refused, "progress", "progress-write")
					if !held || msg.Sequence != againAt(seam, refused) {
						t.Fatalf("the progress key holds %+v (%v), want its own earlier value at %d standing", msg, held, againAt(seam, refused))
					}
				case run.changed:
					requireSentAgain(t, seam, refused, "progress-write", againAt(seam, refused))
					if !held || msg.Sequence <= againAt(seam, refused) {
						t.Fatalf("the progress key holds %+v (%v), want the replica's write over another writer's value at %d", msg, held, againAt(seam, refused))
					}
				default:
					requireSentAgain(t, seam, refused, "progress", 0)
					if !held {
						t.Fatal("the progress key holds no value, want the replica's write sent again through the guard")
					}
				}
			},
		}
	}}
}

func progressWriteRow() refusalRow {
	return refusalRow{kind: "progress-write", family: familyStore, replica: progressChain, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		p := newProgressCase(t, r)
		if _, err := storeOn(testnats.Context(t), r, positionsStream, p.subject, "", anotherProgress(t), 0, ""); err != nil {
			t.Fatalf("store a progress value under another identity: %v", err)
		}
		another := anotherProgress(t)
		var answer listenerwire.CatchupTailAnswer
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, positionsStream, subject, "", another, expected, "")
			},
			act: func(t *testing.T) { answer = p.c.tailProgress(p.report) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				if answer.Refusal != nil {
					t.Fatalf("the tail check whose progress write was refused was refused %+v, want its progress stored", answer.Refusal)
				}
				at := againAt(seam, refused)
				requireSentAgain(t, seam, refused, "progress-write", at)
				if msg, held := lastOn(t, r, positionsStream, p.subject); !held || msg.Sequence <= at {
					t.Fatalf("the progress key holds %+v (%v), want the replica's write stored over the value at %d", msg, held, at)
				}
			},
		}
	}}
}

// deadLetterRacer is another replica's dead letter of the refused copy at seq of c's mailbox, with
// publication digest digest, under a nonce of its own.
func deadLetterRacer(t *testing.T, r *rig, c *contextClient, seq uint64, digest string) []byte {
	t.Helper()
	mailbox, err := native.SessionMailboxSubject(rigSession, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return encode(t, listenerwire.CatchupDeadLetterRecord{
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
}

// requireOneLetter fails t unless c's dead-letter subject holds one dead letter of the copy of
// digest, at the sequence the answer named, and the sender's lane one notice of it.
func requireOneLetter(t *testing.T, c *contextClient, what string, answer listenerwire.CatchupDeadLetterAnswer, digest string) storedLetter {
	t.Helper()
	seq := stored(t, what, answer.Result, answer.Refusal)
	letters := lettersOf(c.deadLetters(), digest)
	if len(letters) != 1 || letters[0].seq != seq {
		t.Fatalf("%s was answered the record at %d and the dead letters of the copy are at %v, want that one alone", what, seq, letterSeqs(letters))
	}
	c.oneNotice(what, letterNotice, letters[0])
	return letters[0]
}

func deadLetterRow() refusalRow {
	return refusalRow{kind: "dead-letter", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		a := start()
		c := r.contextOf(1, rigSession, 0)
		seq, digest := r.letterCopy(c.ctx, "", "a refused message")
		racer, own := deadLetterRacer(t, r, c, seq, digest), deadLetterRacer(t, r, c, seq, digest)
		var answer listenerwire.CatchupDeadLetterAnswer
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, bus.Stream, subject, "", racer, expected, "")
			},
			own: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, bus.Stream, subject, "", own, expected, "")
			},
			act: func(t *testing.T) { answer = c.deadLetter(refusal(seq)) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				if run.shape == refusedAtZero || run.unready {
					requireUnavailable(t, "the dead letter whose record was refused", answer.Refusal)
					if letters := lettersOf(c.deadLetters(), digest); len(letters) != 0 {
						t.Fatalf("the dead letter answered unavailable left records at %v, want none", letterSeqs(letters))
					}
					requireNothingSentAfter(t, seam, refused, "dead-letter", "dead-letter-again")
					if run.unready {
						requireUnreadableCounted(t, a, bus.Stream)
					}
					return
				}
				letter := requireOneLetter(t, c, "the dead letter whose record was refused", answer, digest)
				if run.changed || run.own {
					if letter.seq != againAt(seam, refused) {
						t.Fatalf("the dead letter was answered the record at %d, want the one found at %d", letter.seq, againAt(seam, refused))
					}
					requireNothingSentAfter(t, seam, refused, "dead-letter", "dead-letter-again")
					return
				}
				requireSentAgain(t, seam, refused, "dead-letter", 0)
			},
		}
	}}
}

func deadLetterAgainRow() refusalRow {
	return refusalRow{kind: "dead-letter-again", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		earlier, _ := r.letterCopy(c.ctx, "", "an earlier refused message")
		c.deadLettered(refusal(earlier))
		seq, digest := r.letterCopy(c.ctx, "", "a refused message")
		racer := deadLetterRacer(t, r, c, seq, digest)
		var answer listenerwire.CatchupDeadLetterAnswer
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, bus.Stream, subject, "", racer, expected, "")
			},
			act: func(t *testing.T) { answer = c.deadLetter(refusal(seq)) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				letter := requireOneLetter(t, c, "the dead letter whose record was refused", answer, digest)
				if run.changed {
					if letter.seq != againAt(seam, refused) {
						t.Fatalf("the dead letter was answered the record at %d, want another replica's record of the copy at %d", letter.seq, againAt(seam, refused))
					}
					requireNothingSentAfter(t, seam, refused, "dead-letter-again")
					return
				}
				requireSentAgain(t, seam, refused, "dead-letter-again", refused.expected)
			},
		}
	}}
}

// ownNotice is the notice of the dead letter subject holds, as the replica's own lost publish of
// it stored it: its envelope under catch-up's notice id of the record's nonce.
func ownNotice(ctx context.Context, r *rig, subject string) ([]byte, string, error) {
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(ctx, bus.Stream, subject)
	if err != nil {
		return nil, "", err
	}
	record, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRecord](msg.Data)
	if err != nil {
		return nil, "", err
	}
	letter, err := catchup.NoticeEnvelope(record, "", time.Now())
	if err != nil {
		return nil, "", err
	}
	data, err := json.Marshal(letter)
	if err != nil {
		return nil, "", err
	}
	msgID, err := native.NoticeCatchupMessageID(record.NoticeNonce)
	return data, msgID, err
}

func noticeRow() refusalRow {
	return refusalRow{kind: "notice", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		a := start()
		c := r.contextOf(1, rigSession, 0)
		seq, digest := r.letterCopy(c.ctx, "", "a refused message")
		var pending <-chan asked[listenerwire.CatchupDeadLetterAnswer]
		var got *asked[listenerwire.CatchupDeadLetterAnswer]
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, bus.Stream, subject, "", []byte(`{"raced":"another message on the lane"}`), expected, "")
			},
			own: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				data, msgID, err := ownNotice(ctx, r, c.deadLetterSubject())
				if err != nil {
					return 0, err
				}
				return storeOn(ctx, r, bus.Stream, subject, "", data, expected, msgID)
			},
			act: func(t *testing.T) {
				before, _ := unreadableSeries(t, a.service, bus.Stream)
				pending = askAsync[listenerwire.CatchupDeadLetterAnswer](c, listenerwire.CatchupVerbDeadLetter, encode(t, refusal(seq)))
				testwait.Eventually(t, "the dead letter's answer, or its notice's subject read as unreadable", func() bool {
					select {
					case answer := <-pending:
						got = &answer
						return true
					default:
					}
					n, _ := unreadableSeries(t, a.service, bus.Stream)
					return n > before
				})
			},
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				if run.unready {
					if notices := r.notices(letterNotice, c.letterKey(digest)); len(notices) != 0 || got != nil {
						t.Fatalf("while its subject read as unreadable the notice was stored %d times and the dead letter answered %+v, want neither", len(notices), got)
					}
					seam.guard.release()
				}
				if got == nil {
					answer := testwait.Receive(t, "the dead letter's answer", pending)
					got = &answer
				}
				if got.err != nil {
					t.Fatalf("the dead letter's answer: %v", got.err)
				}
				requireOneLetter(t, c, "the dead letter whose notice was refused", got.answer, digest)
				if len(sentAfter(seam, refused, "notice", "notice-again")) == 0 {
					t.Fatal("after its refusal the notice was sent no more, want it sent again until it lands")
				}
			},
		}
	}}
}

func noticeAgainRow() refusalRow {
	return refusalRow{kind: "notice-again", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		c := r.contextOf(1, rigSession, 0)
		if _, err := storeOn(testnats.Context(t), r, bus.Stream, letterNotice, "", []byte(`{"raced":"an earlier message on the lane"}`), 0, ""); err != nil {
			t.Fatalf("store an earlier message on the notice lane: %v", err)
		}
		seq, digest := r.letterCopy(c.ctx, "", "a refused message")
		var answer listenerwire.CatchupDeadLetterAnswer
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, bus.Stream, subject, "", []byte(`{"raced":"another message on the lane"}`), expected, "")
			},
			act: func(t *testing.T) { answer = c.deadLetter(refusal(seq)) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				requireOneLetter(t, c, "the dead letter whose notice was refused", answer, digest)
				requireSentAgain(t, seam, refused, "notice-again", againAt(seam, refused))
			},
		}
	}}
}

// passCopy stores a pass's leading copy on ENVOY_CONTROL's pass subject, as fan-out does.
func passCopy(r *rig) uint64 {
	return r.writer.PassCopy(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{line(closingP, native.ProjectVisibilityPublic, 10)}})
}

// awaitSendingWitness returns once the witness of the replica's own sending connection, which it
// dials as it starts to serve, is stored, so the seam's refusal meets the test's attempt.
func awaitSendingWitness(t *testing.T, r *rig) {
	t.Helper()
	testwait.Until(t, "the witness of the replica's sending connection", func() (bus.SubjectMessage, bool) {
		return lastOn(t, r, native.ControlStream, native.CatchupWitnessSubject)
	})
}

// witnessesOf is each witness ENVOY_CONTROL holds of connection's attempt.
func witnessesOf(t *testing.T, r *rig, connection string, attempt uint64) []listenerwire.CatchupWitness {
	t.Helper()
	var out []listenerwire.CatchupWitness
	for next := uint64(1); ; {
		msg, err := (&bus.Client{Conn: r.operator}).NextBySubject(testnats.Context(t), native.ControlStream, native.CatchupWitnessSubject, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return out
		}
		if err != nil {
			t.Fatalf("read the witnesses from %d: %v", next, err)
		}
		next = msg.Sequence + 1
		witness, err := listenerwire.DecodeCatchup[listenerwire.CatchupWitness](msg.Data)
		if err != nil {
			t.Fatalf("the witness at %d does not decode: %v", msg.Sequence, err)
		}
		if witness.Connection == connection && witness.Attempt == attempt {
			out = append(out, witness)
		}
	}
}

// requireWitnessedAgain fails t unless the refused attempt reported no witness and stored none, and
// the next attempt, which reads the pass subject afresh, stores one witness expecting pass.
func requireWitnessedAgain(t *testing.T, r *rig, a *replica, connection string, refusedErr error, stored int, pass uint64) {
	t.Helper()
	if refusedErr == nil {
		t.Fatal("the witness attempt whose write was refused reported its witness stored")
	}
	if got := witnessesOf(t, r, connection, 1); len(got) != stored {
		t.Fatalf("the refused attempt left %d witnesses of its own, want %d", len(got), stored)
	}
	if err := catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, connection, 2); err != nil {
		t.Fatalf("the next witness attempt: %v", err)
	}
	if got := witnessesOf(t, r, connection, 2); len(got) != 1 || got[0].PassSeq != pass {
		t.Fatalf("the next attempt stored the witnesses %+v, want one expecting the pass subject at %d", got, pass)
	}
}

func witnessRow() refusalRow {
	return refusalRow{kind: "witness", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		a := start()
		awaitSendingWitness(t, r)
		connection, identity := id.New(), r.writer.ControlIdentity()
		lost := encode(t, listenerwire.CatchupWitness{StreamID: identity, Connection: connection, Attempt: 1})
		var refusedErr error
		return refusalCase{
			guarded: native.ControlPassSubject,
			change: func(context.Context, string, uint64) (uint64, error) {
				return passCopy(r), nil
			},
			own: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, native.ControlStream, subject, native.ControlPassSubject, lost, expected, "catchup-witness:"+identity+":0:"+connection+":1")
			},
			act: func(t *testing.T) {
				refusedErr = catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, connection, 1)
			},
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				if run.unready {
					requireUnreadableCounted(t, a, native.ControlStream)
					seam.guard.release()
				}
				stored, pass := 0, uint64(0)
				switch {
				case run.own:
					stored = 1
				case run.changed:
					pass = againAt(seam, refused)
				}
				requireWitnessedAgain(t, r, a, connection, refusedErr, stored, pass)
			},
		}
	}}
}

func sendWitnessRow() refusalRow {
	return refusalRow{kind: "send-witness", family: familyStore, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		pass := passCopy(r)
		a := start()
		awaitSendingWitness(t, r)
		connection := id.New()
		var refusedErr error
		return refusalCase{
			change: func(context.Context, string, uint64) (uint64, error) {
				return passCopy(r), nil
			},
			act: func(t *testing.T) {
				refusedErr = catchup.WitnessSendingAttemptForTest(testnats.Context(t), a.service, connection, 1)
			},
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				if refused.expected != pass {
					t.Fatalf("the refused witness expected the pass subject at %d, want the copy at %d", refused.expected, pass)
				}
				requireWitnessedAgain(t, r, a, connection, refusedErr, 0, againAt(seam, refused))
			},
		}
	}}
}

// servedFailedLine is the line a due's store of the served marker logs when it fails.
const servedFailedLine = "catch-up's store of its served marker failed; it reads the key again at the next due"

func servedRow() refusalRow {
	var logs *logtest.Buffer
	var dues chan chan time.Time
	return refusalRow{
		kind:   "served",
		family: familyStore,
		replica: func(c *replicaConfig) {
			asked := dues
			c.logger = slog.New(slog.NewJSONHandler(logs, nil))
			c.hooks.ServedTimer = func(ctx context.Context, _ time.Duration) <-chan time.Time {
				fire := make(chan time.Time, 1)
				select {
				case asked <- fire:
				case <-ctx.Done():
				}
				return fire
			}
		},
		prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
			logs, dues = &logtest.Buffer{}, make(chan chan time.Time, 4)
			a, asked := start(), dues
			due := testwait.Receive(t, "the replica's first served-key timer", asked)
			kv, err := r.js.KeyValue(testnats.Context(t), native.ContextRecordsBucket)
			if err != nil {
				t.Fatal(err)
			}
			if err := kv.Delete(testnats.Context(t), listenerwire.CatchupServedKey); err != nil {
				t.Fatalf("delete the served key: %v", err)
			}
			deleted := servedRecord(t, r).Sequence
			mark := 0
			failed := func(t *testing.T) bool {
				t.Helper()
				_, ok := logtest.LineWhere(logtest.JSONLines(t, logs.String()[mark:]), func(line map[string]any) bool { return line["msg"] == servedFailedLine })
				return ok
			}
			return refusalCase{
				change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
					return storeOn(ctx, r, catchuptest.ContextRecordsStream, subject, "", []byte(`{"owner":"someone else"}`), expected, "")
				},
				own: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
					body, err := listenerwire.EncodeCatchupServedMarker(listenerwire.CatchupServedMarker{ServedAt: time.Now().UTC()})
					if err != nil {
						return 0, err
					}
					return storeOn(ctx, r, catchuptest.ContextRecordsStream, subject, "", body, expected, "")
				},
				act: func(t *testing.T) {
					mark = logs.Len()
					due <- time.Now()
					due = testwait.Receive(t, "the replica's served-key timer once its due has ended", asked)
				},
				check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
					switch {
					case run.own:
						requireNothingSentAfter(t, seam, refused, "served")
						if msg := servedRecord(t, r); msg == nil || msg.Sequence != againAt(seam, refused) {
							t.Fatalf("the served key holds %+v, want catch-up's marker found at %d standing", msg, againAt(seam, refused))
						}
						if failed(t) {
							t.Fatal("the due logged its store failed over catch-up's marker, which stands")
						}
						return
					case run.changed:
						requireMarker(t, "the store over another writer's value", servedRecord(t, r), againAt(seam, refused))
						if failed(t) {
							t.Fatal("the due logged its store failed, want the marker stored over another writer's value")
						}
						return
					}
					if msg := servedRecord(t, r); msg == nil || msg.Sequence != deleted {
						t.Fatalf("after the refused store the served key holds %+v, want the delete marker at %d alone", msg, deleted)
					}
					requireNothingSentAfter(t, seam, refused, "served")
					if !failed(t) {
						t.Fatalf("the due whose store was refused logged no failure:\n%s", logs.String()[mark:])
					}
					if run.unready {
						requireUnreadableCounted(t, a, catchuptest.ContextRecordsStream)
						seam.guard.release()
					}
					due <- time.Now()
					testwait.Receive(t, "the replica's served-key timer once its next due has ended", asked)
					requireMarker(t, "the next due's store", servedRecord(t, r), deleted)
				},
			}
		},
	}
}

// frozenBudget gives a replica a byte-budget clock that stands still, so a balance refills by
// nothing between a test's reads.
func frozenBudget(c *replicaConfig) {
	clock := &testClock{}
	clock.set(time.Now())
	c.hooks.BudgetClock = clock.now
}

// byteBudgetCase is a registered context of rigSession, its byte budget's subject, its budget as
// the registration left it, a change of one topic and that topic's charge.
type byteBudgetCase struct {
	c       *contextClient
	subject string
	before  listenerwire.CatchupContextByteBudget
	change  string
	cost    int64
}

func newByteBudgetCase(t *testing.T, r *rig) byteBudgetCase {
	t.Helper()
	c := r.contextOf(1, rigSession, 0)
	c.registered()
	return byteBudgetCase{
		c:       c,
		subject: "$KV." + native.ContextRecordsBucket + "." + budgetKey(t, c),
		before:  budgetValue(t, r, c),
		change:  newChangeID(),
		cost:    expectedTopicCost(t, c, alphaTopic),
	}
}

// budgetOf is a byte-budget record of balance, at the registration's refill time.
func (b byteBudgetCase) budgetOf(t *testing.T, balance int64) []byte {
	t.Helper()
	return encode(t, listenerwire.CatchupContextByteBudget{Balance: balance, AtMs: b.before.AtMs, Nonce: "0123456789abcdef"})
}

func (b byteBudgetCase) purge(ctx context.Context, r *rig) error {
	stream, err := r.js.Stream(ctx, catchuptest.ContextRecordsStream)
	if err != nil {
		return err
	}
	return stream.Purge(ctx, jetstream.WithPurgeSubject(b.subject))
}

// requireCharged fails t unless the follow stored its topic and left the balance at balance.
func (b byteBudgetCase) requireCharged(t *testing.T, r *rig, what string, result *native.ContextCommitAnswer, refusal *native.ContextRefusal, balance int64) {
	t.Helper()
	stored(t, what, result, refusal)
	if got := budgetValue(t, r, b.c).Balance; got != balance {
		t.Fatalf("%s left the balance at %d, want %d", what, got, balance)
	}
}

func byteBudgetFirstRow() refusalRow {
	return refusalRow{kind: "byte-budget-first", family: familyStore, replica: frozenBudget, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		a := start()
		b := newByteBudgetCase(t, r)
		if err := b.purge(testnats.Context(t), r); err != nil {
			t.Fatalf("purge the byte budget: %v", err)
		}
		others, owns := b.budgetOf(t, contextBudgetFull-5000), b.budgetOf(t, contextBudgetFull-b.cost)
		var result *native.ContextCommitAnswer
		var refusal *native.ContextRefusal
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, catchuptest.ContextRecordsStream, subject, "", others, expected, "")
			},
			own: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, catchuptest.ContextRecordsStream, subject, "", owns, expected, "")
			},
			act: func(t *testing.T) { result, refusal = b.c.followAs(b.change, alphaTopic) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				const what = "the follow whose charge at 0 was refused"
				if run.shape == refusedAtZero || run.unready {
					got := contextRefusedAs(t, what, native.ContextRefusalUnavailable, result, refusal)
					if got.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
						t.Fatalf("%s was refused unavailable with a retry of %d ms, want %d", what, got.RetryAfterMs, listenerwire.CatchupUnavailableRetryAfterMs)
					}
					if msg, held := collectionKey(t, r, collectionTopic(t, b.c.ctx, alphaTopic)); held {
						t.Fatalf("%s stored its topic at %d, want nothing stored", what, msg.Sequence)
					}
					requireNothingSentAfter(t, seam, refused, "byte-budget-first", "byte-budget-charge")
					if run.unready {
						requireUnreadableCounted(t, a, catchuptest.ContextRecordsStream)
					}
					return
				}
				switch {
				case run.own:
					b.requireCharged(t, r, what, result, refusal, contextBudgetFull-2*b.cost)
					requireSentAgain(t, seam, refused, "byte-budget-charge", againAt(seam, refused))
				case run.changed:
					b.requireCharged(t, r, what, result, refusal, contextBudgetFull-5000-b.cost)
					requireSentAgain(t, seam, refused, "byte-budget-charge", againAt(seam, refused))
				default:
					b.requireCharged(t, r, what, result, refusal, contextBudgetFull-b.cost)
					requireSentAgain(t, seam, refused, "byte-budget-first", 0)
				}
			},
		}
	}}
}

// contextBudgetFull is B, the balance a context's byte budget that holds no record reads as.
const contextBudgetFull = 20157440

func byteBudgetChargeRow() refusalRow {
	return refusalRow{kind: "byte-budget-charge", family: familyStore, replica: frozenBudget, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		b := newByteBudgetCase(t, r)
		others := b.budgetOf(t, b.before.Balance-1000)
		var result *native.ContextCommitAnswer
		var refusal *native.ContextRefusal
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, catchuptest.ContextRecordsStream, subject, "", others, expected, "")
			},
			act: func(t *testing.T) { result, refusal = b.c.followAs(b.change, alphaTopic) },
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				balance := b.before.Balance - b.cost
				if run.changed {
					balance -= 1000
				}
				b.requireCharged(t, r, "the follow whose charge was refused", result, refusal, balance)
				requireSentAgain(t, seam, refused, "byte-budget-charge", againAt(seam, refused))
			},
		}
	}}
}

func byteBudgetChargeExpiredRow() refusalRow {
	return refusalRow{kind: "byte-budget-charge", name: "byte-budget-charge-expired", family: familyStore, changeEvery: true, replica: frozenBudget, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		start()
		b := newByteBudgetCase(t, r)
		var result *native.ContextCommitAnswer
		var refusal *native.ContextRefusal
		return refusalCase{
			change: func(ctx context.Context, _ string, expected uint64) (uint64, error) {
				return expected + 1, b.purge(ctx, r)
			},
			act: func(t *testing.T) { result, refusal = b.c.followAs(b.change, alphaTopic) },
			check: func(t *testing.T, _ refusalRun, refused conditionalCall, seam *refusalSeam) {
				b.requireCharged(t, r, "the follow whose charge was refused over a record that expired", result, refusal, contextBudgetFull-b.cost)
				requireSentAgain(t, seam, refused, "byte-budget-first", 0)
			},
		}
	}}
}

func byteBudgetRefundRow() refusalRow {
	return refusalRow{kind: "byte-budget-refund", family: familyStore, replica: frozenBudget, prepare: func(t *testing.T, r *rig, start func() *replica) refusalCase {
		a := start()
		b := newByteBudgetCase(t, r)
		setBudget(t, r, b.c, 100, time.UnixMilli(int64(b.before.AtMs)))
		others := b.budgetOf(t, 300)
		return refusalCase{
			change: func(ctx context.Context, subject string, expected uint64) (uint64, error) {
				return storeOn(ctx, r, catchuptest.ContextRecordsStream, subject, "", others, expected, "")
			},
			act: func(t *testing.T) {
				catchup.StartContextRefundForTest(a.service, b.c.sid, b.c.ctx, 50, time.Now())
				testwait.Until(t, "the refund to end", func() (int, bool) {
					n := catchup.PendingContextRefundsForTest(a.service)
					return n, n == 0
				})
			},
			check: func(t *testing.T, run refusalRun, refused conditionalCall, seam *refusalSeam) {
				if n := counter(t, a.service, `envoy_catchup_budget_faults_total{kind="refunded"}`); n != 1 {
					t.Fatalf("the refund whose write was refused counted %d refunds, want one", n)
				}
				if n := counter(t, a.service, `envoy_catchup_budget_faults_total{kind="refund_unknown"}`); n != 0 {
					t.Fatalf("the refund whose write was refused counted %d unknown refunds, want none", n)
				}
				balance := int64(100 + 50)
				if run.changed {
					balance = 300 + 50
				}
				if got := budgetValue(t, r, b.c).Balance; got != balance {
					t.Fatalf("the refund whose write was refused left the balance at %d, want %d", got, balance)
				}
				requireSentAgain(t, seam, refused, "byte-budget-refund", againAt(seam, refused))
			},
		}
	}}
}

// A sender's first budget record, written through the guard where the key holds no value, takes a
// refusal, 10164 or 10071 above 0, as unknown: it reads the key again through the guard and decides
// again on what it finds, so the reservation is counted on another writer's record with an entry
// beside that writer's, is counted once under its own earlier entry, and over a key still empty is
// written at 0 again; a record the leader cannot read, and a refusal 10071 at 0, answer the
// reservation unavailable with nothing stored.
func TestEveryConditionalWriteTakesEachRefusalShapeOnASendersFirstBudgetRecord(t *testing.T) {
	runRefusalRows(t, "budget")
}

// A budget write conditional on the record's sequence takes a refusal, 10164, 10071 above 0 or
// 10071 at 0, as a refusal: it reads the record again and writes again on what it read, so the
// reservation is counted with its entry beside every entry the record held then.
func TestEveryConditionalWriteTakesEachRefusalShapeOnASendersBudgetWrite(t *testing.T) {
	runRefusalRows(t, "budget-write")
}

// A predecessor's first progress, written through the guard, takes a refusal, 10164 or 10071 above
// 0, as unknown: it reads the key again and stores again only over a value not its own, so its own
// earlier value stands, another writer's is written over at its revision, and a key still empty is
// written at 0 again; a record the leader cannot read, and a refusal 10071 at 0, answer the tail
// check unavailable with nothing stored.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAPredecessorsFirstProgress(t *testing.T) {
	runRefusalRows(t, "progress")
}

// A predecessor's progress written over a value takes a refusal, 10164, 10071 above 0 or 10071 at
// 0, as a refusal and never as an acknowledgement: it reads the key again and stores again at the
// revision it read.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAPredecessorsProgressWrite(t *testing.T) {
	runRefusalRows(t, "progress-write")
}

// A dead letter on a subject that holds none takes a refusal, 10164 or 10071 above 0, as unknown:
// it reads the subject again, answers with a record of the same refused copy found there, another
// replica's or its own earlier one, and over a subject still empty stores its record through the
// guard; a record the leader cannot read, and a refusal 10071 at 0, answer unavailable with nothing
// stored.
func TestEveryConditionalWriteTakesEachRefusalShapeOnADeadLetter(t *testing.T) {
	runRefusalRows(t, "dead-letter")
}

// A dead letter on a subject that holds another takes a refusal, 10164, 10071 above 0 or 10071 at
// 0, as a refusal: it reads the subject for a record of the same refused copy before it stores
// again, so the copy keeps one record and its sender one notice.
func TestEveryConditionalWriteTakesEachRefusalShapeOnADeadLetterOverAnother(t *testing.T) {
	runRefusalRows(t, "dead-letter-again")
}

// A sender's notice on a lane that holds no message is sent again under its record's nonce after
// each refusal, 10164, 10071 above 0 or 10071 at 0, through the guard while the lane holds nothing
// and conditional on the message it reads otherwise, until it lands: the lane ends with one notice
// of the record, its own earlier publish among them, and a lane the leader cannot read holds the
// notice back until it reads.
func TestEveryConditionalWriteTakesEachRefusalShapeOnANoticeOnAnEmptyLane(t *testing.T) {
	runRefusalRows(t, "notice")
}

// A sender's notice on a lane that holds a message takes a refusal, 10164, 10071 above 0 or 10071
// at 0, as a refusal: it reads the lane again and is sent again under its record's nonce,
// conditional on the message it then reads, so the lane holds one notice of the record.
func TestEveryConditionalWriteTakesEachRefusalShapeOnANoticeOverAMessage(t *testing.T) {
	runRefusalRows(t, "notice-again")
}

// A sending connection's witness that expects ENVOY_CONTROL's pass subject at 0, on a replica that
// has applied no copy of ENVOY_CONTROL's identity, takes a refusal, 10164, 10071 above 0 or 10071
// at 0, by ending its attempt with no witness reported or stored; the next attempt reads the pass
// subject afresh and witnesses the copy it finds there, or the empty subject, under its own id.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAWitnessAtZero(t *testing.T) {
	runRefusalRows(t, "witness")
}

// A sending connection's witness that expects a pass copy takes a refusal, 10164, 10071 above 0 or
// 10071 at 0, by ending its attempt with no witness reported or stored; the next attempt reads the
// pass subject afresh and witnesses the newest copy, a later one stored before the refusal among
// them.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAWitnessOfAPassCopy(t *testing.T) {
	runRefusalRows(t, "send-witness")
}

// The served marker's store at a minute's due over a deleted key takes a refusal, 10164 or 10071
// above 0, as unknown: it reads the key again, lets catch-up's marker found there stand and writes
// over another writer's value at its revision; a record the leader cannot read, a key still empty
// and a refusal 10071 at 0 store nothing, log the failure, and the next due stores the marker.
func TestEveryConditionalWriteTakesEachRefusalShapeOnTheServedMarker(t *testing.T) {
	runRefusalRows(t, "served")
}

// A charge of a context's byte budget at 0, where its record expired, takes a refusal, 10164 or
// 10071 above 0, as a charge that did not land: it reads the record again through the guard and
// charges again on what it read, another writer's record or its own earlier one, or at 0 where
// none is found; a record the leader cannot read, and a refusal 10071 at 0, answer the follow
// unavailable at once with nothing stored.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAByteBudgetChargeAtZero(t *testing.T) {
	runRefusalRows(t, "byte-budget-first")
}

// A charge of a context's byte budget above 0 takes a refusal, 10164, 10071 above 0 or 10071 at 0,
// as a charge that did not land: it reads the record again and charges again on what it read, so
// the follow is stored and the balance carries its charge once.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAByteBudgetCharge(t *testing.T) {
	runRefusalRows(t, "byte-budget-charge")
}

// A charge of a context's byte budget above 0 refused, 10164, 10071 above 0 or 10071 at 0, after
// its record expired, reads the record again, finds none and charges at 0 through the guard.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAByteBudgetChargeOverAnExpiredRecord(t *testing.T) {
	runRefusalRows(t, "byte-budget-charge-expired")
}

// A refund of a context's byte budget takes a refusal, 10164, 10071 above 0 or 10071 at 0, as a
// refusal: it reads the record again and tries again from that read, so the refund lands once on
// the record then held and counts refunded.
func TestEveryConditionalWriteTakesEachRefusalShapeOnAByteBudgetRefund(t *testing.T) {
	runRefusalRows(t, "byte-budget-refund")
}
