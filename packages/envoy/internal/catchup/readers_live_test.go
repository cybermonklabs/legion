//go:build natslive

package catchup_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contextstate"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// tailUnavailable fails t unless answer is the tail check's unavailable refusal with the one-second
// retry.
func tailUnavailable(t *testing.T, what string, answer listenerwire.CatchupTailAnswer) {
	t.Helper()
	if refusal := answer.Refusal; refusal == nil || refusal.Code != listenerwire.CatchupRefusalUnavailable ||
		refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
		raw, _ := json.Marshal(answer)
		t.Fatalf("%s answered %s, want unavailable with retry_after_ms %d", what, raw, listenerwire.CatchupUnavailableRetryAfterMs)
	}
}

// headRevision is the revision of c's head key, read without decoding its value, 0 for none.
func headRevision(t *testing.T, r *rig, c *contextClient) uint64 {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadKey(t, c.sid, c.ctx))
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the head key of %s: %v", c.ctx, err)
	}
	return msg.Sequence
}

// bindsHead fails t unless challenge binds the head c's key holds now: the context's ckey, the
// bucket's identity, the key's revision and the digest of what it holds as stored.
func bindsHead(t *testing.T, r *rig, c *contextClient, what string, challenge native.ContextChallenge) {
	t.Helper()
	ckey, err := native.ContextCkey(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, revision := challenge.Challenge, headRevision(t, r, c)
	if b.Context != ckey || b.Generation != r.writer.ContextRecordsIdentity() || b.Revision != revision || b.State != headState(t, r, c) {
		t.Errorf("%s bound %+v, want context %s, generation %s, revision %d and state %s", what, b, ckey, r.writer.ContextRecordsIdentity(), revision, headState(t, r, c))
	}
}

// receivedTail waits for a tail check sent off the test's goroutine and returns its answer.
func receivedTail(t *testing.T, what string, answer <-chan asked[listenerwire.CatchupTailAnswer]) listenerwire.CatchupTailAnswer {
	t.Helper()
	got := testwait.Receive(t, what, answer)
	if got.err != nil {
		t.Fatalf("%s: %v", what, got.err)
	}
	return got.answer
}

// inRow sends a reader's request of c to replica a in the resolution case row through start, which
// sends it and returns what waits for its answer, and makes two of the (24h) inputs on a's pinned
// connection while it runs: the partial head-subject read cuts the connection while the scan of c's
// head subject is withheld, and the restore across the reads, recorded under label, lands between
// that scan and the second status read of ENVOY_NOTIFICATIONS. After the cut it waits for the
// replica's next pinned connection, so the next reader's request reaches its own scan.
func inRow[A any](t *testing.T, r *rig, a *replica, c *contextClient, row, label string, start func() func() A) A {
	t.Helper()
	scanOf := `"next_by_subj":"` + c.contextSubject() + `"`
	switch row {
	case "24h partial head-subject read":
		held := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, scanOf)
		defer held.Release()
		answer := start()
		testwait.Receive(t, "the head-subject scan to be withheld", held.Held())
		original := catchup.PinnedClientForTest(a.service)
		a.pinned.Cut()
		got := answer()
		held.Release()
		a.pinned.Restore()
		testwait.Until(t, "the pinned connection that replaces the cut connection", func() (*bus.Client, bool) {
			current := catchup.PinnedClientForTest(a.service)
			return current, current != nil && current != original && current.Connected()
		})
		awaitServing(t, r, a)
		return got
	case "24h restore across the reads":
		scan := a.pinned.Withhold("$JS.API.STREAM.MSG.GET."+bus.Stream, scanOf)
		defer scan.Release()
		answer := start()
		testwait.Receive(t, "the scan before the second status read", scan.Held())
		again := a.pinned.Withhold("$JS.API.STREAM.INFO."+bus.Stream, "")
		defer again.Release()
		scan.Release()
		testwait.Receive(t, "the second status read", again.Held())
		r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-across-the-" + label + "-reads", PreviousStreamID: r.writer.NotificationsIdentity(), StreamID: "across-the-" + label + "-reads", RestoredThrough: r.streamInfo(bus.Stream).State.LastSeq})
		again.Release()
		return answer()
	}
	return start()()
}

// readerTail sends c's tail check to replica a in the resolution case row (inRow).
func readerTail(t *testing.T, r *rig, a *replica, row string, c *contextClient) listenerwire.CatchupTailAnswer {
	t.Helper()
	requestID := newRequestID()
	body := encode(t, listenerwire.CatchupTailRequest{RequestID: requestID})
	return inRow(t, r, a, c, row, "tail", func() func() listenerwire.CatchupTailAnswer {
		answer := askAsync[listenerwire.CatchupTailAnswer](c, listenerwire.CatchupVerbTail, body)
		return func() listenerwire.CatchupTailAnswer {
			got := receivedTail(t, "the tail check of "+row, answer)
			if got.RequestID != requestID {
				t.Fatalf("the tail check %s was answered for request %s", requestID, got.RequestID)
			}
			return got
		}
	})
}

// readerCase is a merged or a stored read of a context by its client: start sends it and returns
// what waits for its answer's refusal, nil for a result; label names it in a test-written record.
// frames, for the merged read alone, is the mailbox sequence of each frame its latest read that was
// served sent, waited for through its result's last_frame_seq.
type readerCase struct {
	name, label string
	start       func() func() *listenerwire.CatchupRefusal
	frames      func() []uint64
}

// readersOf are n's merged read and its stored read (mergedReadOf, storedReadOf).
func readersOf(t *testing.T, r *rig, n *client) []readerCase {
	t.Helper()
	return []readerCase{mergedReadOf(t, r, n), storedReadOf(t, r, n)}
}

// mergedReadOf is n's merged read from read_seq 0 under the mailbox identity the rig's writer reads
// now.
func mergedReadOf(t *testing.T, r *rig, n *client) readerCase {
	var served struct {
		requestID string
		last      uint64
	}
	return readerCase{name: "merged read", label: "merged",
		start: func() func() *listenerwire.CatchupRefusal {
			id := newRequestID()
			r.idle(n.ctx)
			n.send(merged(id, r.writer.MailboxIdentity(), 0))
			return func() *listenerwire.CatchupRefusal {
				answer, _ := n.answerOf(id)
				if answer.Result != nil {
					served.requestID, served.last = id, answer.Result.LastFrameSeq
				}
				return answer.Refusal
			}
		},
		frames: func() []uint64 {
			t.Helper()
			if served.requestID == "" {
				t.Fatal("no merged read was served")
			}
			// The frames come on the live subject and the answer on its reply subject, so the
			// answer can come first.
			return waitFor(t, "the frames of the merged read "+served.requestID, n.log, func([]delivery) ([]uint64, bool) {
				var seqs []uint64
				for _, d := range n.framesOf(served.requestID, -1) {
					seqs = append(seqs, d.frame.Sequence)
				}
				return seqs, served.last == 0 || len(seqs) > 0 && seqs[len(seqs)-1] == served.last
			})
		},
	}
}

// storedReadOf is n's stored read of the project-less alphaTopic from its start under the
// identity the rig's writer reads now.
func storedReadOf(t *testing.T, r *rig, n *client) readerCase {
	return readerCase{name: "stored read", label: "stored", start: func() func() *listenerwire.CatchupRefusal {
		answer := n.storedReadLater(readAfter(alphaTopic, r.writer.NotificationsIdentity(), 0, 10))
		return func() *listenerwire.CatchupRefusal {
			got := testwait.Receive(t, "the stored read's answer", answer)
			if got.err != nil {
				t.Fatal(got.err)
			}
			return got.answer.Refusal
		}
	}}
}

// cutProbe is two copies of alphaTopic in a mailbox of a session whose context's registration
// accepts alphaTopic, each stamped for that mailbox's context alone, whose sources are just below
// pair and at pair under the identity pair's stream names (storeCutProbe).
type cutProbe struct {
	pair      native.ContextRetirementPair
	below, at uint64
}

// storeCutProbe stores c's cutProbe at pair, whose stream is identity's registration_stream, in the
// mailbox of a context that is none of the session's contexts, so its floor is 0.
func storeCutProbe(t *testing.T, r *rig, c *contextClient, identity string, pair native.ContextRetirementPair) cutProbe {
	t.Helper()
	sibling := newContext()
	copyOf := func(seq uint64) uint64 {
		return r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: sibling, OriginSubject: alphaTopic, SourceStreamID: identity, SourceSeq: seq})
	}
	return cutProbe{pair: pair, below: copyOf(pair.Seq - 1), at: copyOf(pair.Seq)}
}

// served fails t unless read was served and, where it is the merged read, sent the copy whose
// source is below p's pair and not the one at it: the merged view's cut is that pair.
func (p cutProbe) served(t *testing.T, what string, read readerCase, refusal *listenerwire.CatchupRefusal) {
	t.Helper()
	readServed(t, what, refusal)
	if refusal != nil || read.frames == nil {
		return
	}
	if frames := read.frames(); !slices.Contains(frames, p.below) || slices.Contains(frames, p.at) {
		t.Errorf("%s sent the frames %v, want the copy %d, whose source is just below %+v, and not the copy %d, whose source is at it: its cut is that pair", what, frames, p.below, p.pair, p.at)
	}
}

// unavailableRead is a read's unavailable refusal with the one-second retry.
func unavailableRead() listenerwire.CatchupRefusal {
	return listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: new(uint64(listenerwire.CatchupUnavailableRetryAfterMs))}
}

// readRefused fails t unless got is the refusal want.
func readRefused(t *testing.T, what string, got *listenerwire.CatchupRefusal, want listenerwire.CatchupRefusal) {
	t.Helper()
	if got == nil || !reflect.DeepEqual(*got, want) {
		raw, _ := json.Marshal(got)
		wanted, _ := json.Marshal(want)
		t.Errorf("%s was answered the refusal %s, want %s", what, raw, wanted)
	}
}

// readServed fails t unless a read was answered no refusal.
func readServed(t *testing.T, what string, got *listenerwire.CatchupRefusal) {
	t.Helper()
	if got != nil {
		raw, _ := json.Marshal(got)
		t.Errorf("%s was refused %s, want its result", what, raw)
	}
}

// syncPut is the bucket's sequence of the newest put of h.sync, 0 for none.
func syncPut(t *testing.T, r *rig) uint64 {
	t.Helper()
	msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, native.ContextSyncKeySubject)
	if errors.Is(err, bus.ErrNoMessage) {
		return 0
	}
	if err != nil {
		t.Fatalf("read the newest put of %s: %v", native.ContextSyncKeySubject, err)
	}
	return msg.Sequence
}

// landSync puts h.sync as a test identity and waits until ENVOY_NOTIFICATIONS stores its record,
// so a reader that proves a head's landing by reads alone finds every earlier bucket write landed.
func landSync(t *testing.T, r *rig) {
	t.Helper()
	before := r.streamInfo(bus.Stream).State.LastSeq
	r.writer.WriteKey(native.ContextSyncKey, encode(t, listenerwire.CatchupContextSync{Nonce: newChangeID()}), syncPut(t, r))
	testwait.Until(t, "the test-written sync's record to land", func() (uint64, bool) {
		msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, native.ContextSyncSubject)
		return msg.Sequence, err == nil && msg.Sequence > before
	})
}

// awaitSyncLanded waits until ENVOY_NOTIFICATIONS holds the record of the newest put of h.sync, as
// a tail check's retry needs after its replica's shared sync over a wildcard with no current-epoch
// record.
func awaitSyncLanded(t *testing.T, r *rig) {
	t.Helper()
	put := syncPut(t, r)
	testwait.Until(t, "the newest sync's record to land", func() (uint64, bool) {
		sourced := sourcedSync(t, r)
		return sourced, sourced >= put
	})
}

// registrationAnswers sends c's registration again under its own change id, as a library retries one
// whose answer was lost, and a registration of the same accepted set under a new change id, and fails
// t unless each answers registration's change at pair, with seq that pair's sequence, and commits
// nothing.
func registrationAnswers(t *testing.T, r *rig, c *contextClient, row string, registration listenerwire.CatchupRegisterRequest, pair native.ContextRetirementPair) {
	t.Helper()
	for _, sent := range []struct {
		what    string
		request listenerwire.CatchupRegisterRequest
	}{
		{"the registration's retry on " + row, retryOf(registration)},
		{"the registration again on " + row, c.registerRequest(registration.Topics...)},
	} {
		revision, before := headRevision(t, r, c), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		answersPair(t, sent.what, admitted(t, sent.what, c.registerWith(sent.request)), registration.Change, pair)
		committedNothing(t, r, c, sent.what, revision, before)
	}
}

// confirmedAt fails t unless c's head, after its readers resolved the registration prior held to
// pair by resolver row row, holds that registration with the confirmation's birth pair, pair where
// prior was unconfirmed and prior's own pair where not, and, for the rows that decide by a witness or
// write one, pair as the witness under the registration's own identity; the other rows keep prior's
// witness.
func confirmedAt(t *testing.T, r *rig, c *contextClient, what string, prior listenerwire.CatchupHeadRegistration, row uint64, pair native.ContextRetirementPair) {
	t.Helper()
	h := r.writer.Head(c.sid, c.ctx).Value
	if h == nil || h.Registration.ID != prior.ID {
		t.Fatalf("%s left the head %+v, want the registration %s in force", what, h, prior.ID)
	}
	got, birth := h.Registration, pair
	if prior.ContextRetirementPair != nil {
		birth = *prior.ContextRetirementPair
	}
	raw, _ := json.Marshal(got)
	if got.ContextRetirementPair == nil || *got.ContextRetirementPair != birth {
		t.Errorf("%s left the registration %s, want the birth pair %+v", what, raw, birth)
	}
	switch row {
	case 1, 3, 4:
		if w := got.Witness; w == nil || w.Seq != pair.Seq || w.Stream != pair.Stream || !sameIdentity(w.Identity, got.Identity) {
			t.Errorf("%s left the registration %s, want the resolved pair %+v as its witness under its own identity", what, raw, pair)
		}
	default:
		if !sameWitness(got.Witness, prior.Witness) {
			was, _ := json.Marshal(prior)
			t.Errorf("%s left the registration %s, want the witness of %s", what, raw, was)
		}
	}
}

// positionValidated checks the tail check's position validation on c's state, whose registration
// resolves to pair, by the oldest-owed age of owed, a data copy of c's own mailbox stored more than a
// second before: a position that names pair keeps its read_seq, which is owed, so c owes nothing; one
// whose registration_stream is another identity's counts from the view's first item, so c owes owed.
func positionValidated(t *testing.T, r *rig, a *replica, c *contextClient, row string, pair native.ContextRetirementPair, owed uint64) {
	t.Helper()
	r.apart(owed)
	for _, position := range []struct {
		stream string
		owes   bool
	}{{pair.Stream, false}, {resolutionStream(t, "another-identity"), true}} {
		r.writer.Position(c.sid, c.ctx, native.NativePosition{MailboxStreamID: r.writer.MailboxIdentity(), RegistrationSeq: pair.Seq, RegistrationStream: position.stream, ReadSeq: owed})
		what := "the tail check of " + row + " under a position of registration_seq " + strconv.FormatUint(pair.Seq, 10) + " and registration_stream " + position.stream
		registeredTail(t, what, c.tailCheck())
		if got := owedAge(t, a.service); (got != 0) != position.owes {
			t.Errorf("%s read the oldest-owed age %d s with read_seq at the own copy %d, want it owed %v: only the resolved pair %+v keeps read_seq", what, got, owed, position.owes, pair)
		}
	}
}

// positionWritten reports whether c's native position key holds a message.
func positionWritten(t *testing.T, r *rig, c *contextClient) bool {
	t.Helper()
	subject, err := native.NativePositionKeySubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), "KV_"+native.PositionsBucket, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return false
	}
	if err != nil {
		t.Fatalf("read the position key %s: %v", subject, err)
	}
	return true
}

func TestEveryReaderAnswersTheResolutionCase24a(t *testing.T) {
	everyReaderAnswers(t, "24a")
}

func TestEveryReaderAnswersTheResolutionCase24b(t *testing.T) {
	everyReaderAnswers(t, "24b")
}

func TestEveryReaderAnswersTheResolutionCase24cFirstRun(t *testing.T) {
	everyReaderAnswers(t, "24c first run")
}

func TestEveryReaderAnswersTheResolutionCase24cSecondRun(t *testing.T) {
	everyReaderAnswers(t, "24c second run")
}

func TestEveryReaderAnswersTheResolutionCase24d(t *testing.T) {
	everyReaderAnswers(t, "24d")
}

func TestEveryReaderAnswersTheResolutionCase24dSecondRun(t *testing.T) {
	everyReaderAnswers(t, "24d second run")
}

func TestEveryReaderAnswersTheResolutionCase24dWitnessAfterExpiry(t *testing.T) {
	everyReaderAnswers(t, "24d witness after expiry")
}

func TestEveryReaderAnswersTheResolutionCase24e1(t *testing.T) {
	everyReaderAnswers(t, "24e1")
}

func TestEveryReaderAnswersTheResolutionCase24e2Rt36(t *testing.T) {
	everyReaderAnswers(t, "24e2 rt36")
}

func TestEveryReaderAnswersTheResolutionCase24e2Rt33(t *testing.T) {
	everyReaderAnswers(t, "24e2 rt33")
}

func TestEveryReaderAnswersTheResolutionCase24hMissingIdentity(t *testing.T) {
	everyReaderAnswers(t, "24h missing identity")
}

func TestEveryReaderAnswersTheResolutionCase24hWitnessOfAnotherIdentity(t *testing.T) {
	everyReaderAnswers(t, "24h witness of another identity")
}

func TestEveryReaderAnswersTheResolutionCase24hWitnessAndBirthPairDiffer(t *testing.T) {
	everyReaderAnswers(t, "24h witness and birth pair differ")
}

func TestEveryReaderAnswersTheResolutionCase24hCorruptRecord(t *testing.T) {
	everyReaderAnswers(t, "24h corrupt record")
}

func TestEveryReaderAnswersTheResolutionCase24hFailedHistoryRead(t *testing.T) {
	everyReaderAnswers(t, "24h failed history read")
}

func TestEveryReaderAnswersTheResolutionCase24hPartialHeadSubjectRead(t *testing.T) {
	everyReaderAnswers(t, "24h partial head-subject read")
}

func TestEveryReaderAnswersTheResolutionCase24hBeforeTheRelandedRecord(t *testing.T) {
	everyReaderAnswers(t, "24h before the re-landed record")
}

func TestEveryReaderAnswersTheResolutionCase24hBeforeTheRelandedRecordUnconfirmed(t *testing.T) {
	everyReaderAnswers(t, "24h before the re-landed record, unconfirmed")
}

func TestEveryReaderAnswersTheResolutionCase24hRestoreAcrossTheReads(t *testing.T) {
	everyReaderAnswers(t, "24h restore across the reads")
}

func TestEveryReaderAnswersTheResolutionCase25iLostHeadWithAFailedHistoryRead(t *testing.T) {
	everyReaderAnswers(t, "25i lost head with a failed history read")
}

func TestEveryReaderAnswersTheResolutionCase24hUnknownExcludedConfirmation(t *testing.T) {
	everyReaderAnswers(t, "24h unknown excluded confirmation")
}

func TestEveryReaderAnswersTheResolutionCase24hUnknownUnreachedConfirmation(t *testing.T) {
	everyReaderAnswers(t, "24h unknown unreached confirmation")
}

func TestEveryReaderAnswersTheResolutionCase24hUnknownExpiredAbove33(t *testing.T) {
	everyReaderAnswers(t, "24h unknown expired above 33")
}

func TestEveryReaderAnswersTheResolutionCase24hUnknownArchiveOfAnEarlierIdentity(t *testing.T) {
	everyReaderAnswers(t, "24h unknown archive of an earlier identity")
}

func TestEveryReaderAnswersTheResolutionCase12FourthWay(t *testing.T) {
	everyReaderAnswers(t, "12 fourth way")
}

func TestEveryReaderAnswersTheResolutionCase28FirstSequenceAboveBPlus1(t *testing.T) {
	everyReaderAnswers(t, "28 first sequence above B + 1")
}

func TestEveryReaderAnswersTheResolutionCase28FourthWay(t *testing.T) {
	everyReaderAnswers(t, "28 fourth way")
}

// everyReaderAnswers fails t unless every reader answers the resolution case name as its class says,
// from the cluster's own state. On each fixture of the resolver's rows, a pair gives the
// tail check its registered result naming that pair, and then the merged read and the stored read
// their result, the merged read's cut at that pair: of two copies of the accepted alphaTopic in a
// sibling's mailbox whose sources are under the pair's identity, it sends the one just below the
// pair and not the one at it. The head then holds the confirmation and the witness record the class
// asks, each of that pair; the registration's retry and a registration of its accepted set under a
// new change id each answer that pair and commit nothing; and the tail check's position validation
// keeps the read_seq of a position of that pair alone. Where the pair came from the head subject's
// records, they all then expire, and a fresh replica's readers and registrations answer the same
// pair from the witness, the merged read's cut at it. Where the first reader writes the
// confirmation or the witness record, a run of its own on a fresh fixture makes the stored read that
// first reader, which leaves both of that pair. Each (24h) input of the first list, and a lost head
// whose history read fails, gives each reader, the registration's retry and the registration again
// unavailable with its retry, writes no confirmation and no witness record, nothing but the landing
// wait's sync, and writes no position. Each of the four unknown histories gives the tail check the
// unknown challenge whose binding names the head as it stands and refuses both reads unknown, with
// no write but that sync and the read fence each unknown answer waits for. The reads come after the
// tail check, since a read proves landing by reads alone. Once every record has expired, the
// restarted replica's first tail check meets a wildcard with no record, answers unavailable and puts
// its replica's sync, and its retry once that sync lands answers the pair.
func everyReaderAnswers(t *testing.T, name string) {
	cases := resolutionCasesOf(name)
	row := cases[0]
	t.Run("followers", func(t *testing.T) {
		followersResolveEach(t, cases)
	})
	firstReaderWrites := false
	t.Run(row.name, func(t *testing.T) {
		r := newRig(t, rigConfig{})
		state := row.build(t, r)
		c := state.c
		paired := state.want.Outcome == listenerwire.CatchupResolutionPair
		var owed uint64
		var prior listenerwire.CatchupHeadRegistration
		var probe cutProbe
		if paired {
			// Stored before owed, so a position whose read_seq is owed has read them.
			probe = storeCutProbe(t, r, c, state.pairIdentity, *state.want.Pair)
			owed = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
			prior = r.writer.Head(c.sid, c.ctx).Value.Registration
			firstReaderWrites = prior.ContextRetirementPair == nil || state.want.Row == 3 || state.want.Row == 4
		}
		config := recoveryReplicaConfig()
		if state.unlanded {
			config = unlandedReplicaConfig()
		}
		a := r.start("reader", 2, config)
		r.cover(a)
		revision, before := headRevision(t, r, c), r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
		observed := *r
		observed.operator = r.cluster.Connect(t, a.member, r.cluster.Operator)
		fences, fenced := publishesOn(t, &observed, fenceSubject(t, c.sid)), 0
		what := "the tail check of " + row.name
		answer := readerTail(t, r, a, row.name, c)
		switch state.want.Outcome {
		case listenerwire.CatchupResolutionPair:
			// No other context of the session, and no head record of c's below the pair, lowers
			// the first watermark below the captured triple.
			answersRegistration(t, what, registeredTail(t, what, answer).Registration, prior, *state.want.Pair, prior.Watermark.Seq, prior.Watermark.At)
		case listenerwire.CatchupResolutionUnavailable:
			tailUnavailable(t, what, answer)
			committedNothing(t, r, c, what, revision, before)
		default:
			bindsHead(t, r, c, what, tailChallenge(t, what, native.ContextChallengeUnknown, answer))
			fenced++
			fencedNothing(t, r, c, what, revision, before, fences, fenced)
		}
		n := r.client(1, c.ctx)
		for _, read := range readersOf(t, r, n) {
			what := "the " + read.name + " of " + row.name
			refusal := inRow(t, r, a, c, row.name, read.label, read.start)
			switch state.want.Outcome {
			case listenerwire.CatchupResolutionPair:
				probe.served(t, what, read, refusal)
			case listenerwire.CatchupResolutionUnavailable:
				readRefused(t, what, refusal, unavailableRead())
				committedNothing(t, r, c, what, revision, before)
			default:
				readRefused(t, what, refusal, listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown})
				fenced++
				fencedNothing(t, r, c, what, revision, before, fences, fenced)
			}
		}
		switch state.want.Outcome {
		case listenerwire.CatchupResolutionPair:
			pair := *state.want.Pair
			confirmedAt(t, r, c, "the readers of "+row.name, prior, state.want.Row, pair)
			registrationAnswers(t, r, c, row.name, state.registration, pair)
			positionValidated(t, r, a, c, row.name, pair, owed)
			if state.want.Row != 3 && state.want.Row != 4 {
				return
			}
			state.expireThrough = r.streamInfo(bus.Stream).State.LastSeq
			state.expireRecords(t, r)
			if err := a.service.Stop(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}
			r.cover(r.start("restarted", 1, recoveryReplicaConfig()))
			what := "the restarted tail check of " + row.name + " after every record expired"
			tailUnavailable(t, what+" before its replica's sync lands", c.tailCheck())
			awaitSyncLanded(t, r)
			wantSeq, wantAt := prior.Watermark.Seq, prior.Watermark.At
			if row.name == "24b" {
				wantSeq, wantAt = 0, time.Time{}
			}
			answersRegistration(t, what, registeredTail(t, what, c.tailCheck()).Registration, prior, pair, wantSeq, wantAt)
			for _, read := range readersOf(t, r, n) {
				what := "the restarted " + read.name + " of " + row.name
				probe.served(t, what, read, read.start()())
			}
			registrationAnswers(t, r, c, row.name+" after every record expired", state.registration, pair)
		case listenerwire.CatchupResolutionUnavailable:
			for _, sent := range []struct {
				what, label string
				request     listenerwire.CatchupRegisterRequest
			}{
				{"the registration's retry on " + row.name, "retry", retryOf(state.registration)},
				{"the registration again on " + row.name, "again", c.registerRequest(state.registration.Topics...)},
			} {
				got := inRow(t, r, a, c, row.name, sent.label, func() func() registrationReply {
					answer := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, sent.request))
					return func() registrationReply {
						got := testwait.Receive(t, sent.what, answer)
						if got.err != nil {
							t.Fatalf("%s: %v", sent.what, got.err)
						}
						return got.answer
					}
				})
				if got.Refusal == nil || got.Refusal.Refused != native.ContextRefusalUnavailable || got.Refusal.RetryAfterMs != listenerwire.CatchupUnavailableRetryAfterMs {
					raw, _ := json.Marshal(got)
					t.Errorf("%s was answered %s, want unavailable with retry_after_ms %d", sent.what, raw, listenerwire.CatchupUnavailableRetryAfterMs)
				}
				committedNothing(t, r, c, sent.what, revision, before)
			}
			if positionWritten(t, r, c) {
				t.Errorf("the readers and registrations of %s wrote a position of the context", row.name)
			}
		}
	})
	if !firstReaderWrites {
		return
	}
	t.Run(row.name+", the stored read first", func(t *testing.T) {
		r := newRig(t, rigConfig{})
		state := row.build(t, r)
		c := state.c
		prior := r.writer.Head(c.sid, c.ctx).Value.Registration
		r.cover(r.start("reader", 2, recoveryReplicaConfig()))
		if row.name == "24d second run" {
			pauseHeadSource(t, r, 2)
		}
		read := storedReadOf(t, r, r.client(1, c.ctx))
		what := "the stored read of " + row.name + ", the first reader"
		readServed(t, what, read.start()())
		confirmedAt(t, r, c, what, prior, state.want.Row, *state.want.Pair)
	})
}

// No reader confirms or writes a witness on a retired or lost head ((24d) and (24j)): on (24d)'s
// state with a retirement written over the re-landed head, on that state with the loss mark, and on
// a restore of the bucket that writes the loss mark on a registration no reader confirmed
// (restoredHeadHistory), the tail check answers a challenge that binds the head, retired naming the
// retirement record's seq and stream or unknown, and the merged read and the stored read are
// refused, retired naming that seq or unknown; none writes anything but the landing wait's sync and,
// for each unknown answer, the read fence over the head it answered from (R7). The restore's loss
// mark lies above the bucket's restored_through and the new epoch's source is paused, so no read
// proves it: the first tail check answers unavailable and puts its replica's sync, and once the
// source resumes and that sync's record lands, the next answers the challenge.
func TestNoReaderConfirmsOrWritesAWitnessOnARetiredOrLostHead(t *testing.T) {
	over24d := func(t *testing.T, state func(v *listenerwire.CatchupContextHead)) (*rig, *contextClient, uint64) {
		r := newRig(t, rigConfig{})
		c := testWrittenResolution(t, r, "24d").c
		h := r.writer.Head(c.sid, c.ctx)
		v := *h.Value
		state(&v)
		return r, c, r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, h.Revision))
	}
	for _, row := range []struct {
		name    string
		retired bool
		paused  bool
		build   func(t *testing.T) (*rig, *contextClient, uint64)
	}{
		{name: "(24d) retired", retired: true, build: func(t *testing.T) (*rig, *contextClient, uint64) {
			return over24d(t, func(v *listenerwire.CatchupContextHead) {
				v.Status, v.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
				v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: v.Registration.Identity.Origin}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
			})
		}},
		{name: "(24d) lost", build: func(t *testing.T) (*rig, *contextClient, uint64) {
			return over24d(t, func(v *listenerwire.CatchupContextHead) { v.Lost = listenerwire.CatchupLostKept })
		}},
		{name: "(24j) a restore of the bucket with its loss mark", paused: true, build: func(t *testing.T) (*rig, *contextClient, uint64) {
			r, c := restoredHeadHistory(t, true)
			return r, c, 0
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, c, landed := row.build(t)
			r.cover(r.start("reader", 2, recoveryReplicaConfig()))
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			fences, fenced := publishesOn(t, r, fenceSubject(t, c.sid)), 0
			what := "the tail check of the " + row.name + " head"
			reason := native.ContextChallengeUnknown
			if row.retired {
				reason = native.ContextChallengeRetired
			}
			if row.paused {
				tailUnavailable(t, what+" while the new epoch's source is paused", c.tailCheck())
				resumed := r.streamInfo(bus.Stream).State.LastSeq
				resumeHeadSource(t, r, 2)
				testwait.Until(t, "the new epoch's record of the tail check's sync", func() (uint64, bool) {
					msg, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), bus.Stream, native.ContextSyncSubject)
					return msg.Sequence, err == nil && msg.Sequence > resumed
				})
			}
			challenge := tailChallenge(t, what, reason, c.tailCheck())
			bindsHead(t, r, c, what, challenge)
			if want := (native.ContextRetirementPair{Seq: landed, Stream: r.writer.RegistrationStream()}); row.retired && (challenge.Challenge.Retirement == nil || *challenge.Challenge.Retirement != want) {
				t.Errorf("%s names the retirement %+v, want its record's pair %+v", what, challenge.Challenge.Retirement, want)
			}
			if !row.retired {
				fenced++
			}
			fencedNothing(t, r, c, what, revision, before, fences, fenced)
			refusal := listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown}
			if row.retired {
				refusal = listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRetired, RetirementSeq: &landed}
			}
			for _, read := range readersOf(t, r, r.client(1, c.ctx)) {
				what := "the " + read.name + " of the " + row.name + " head"
				readRefused(t, what, read.start()(), refusal)
				if !row.retired {
					fenced++
				}
				fencedNothing(t, r, c, what, revision, before, fences, fenced)
			}
		})
	}
}

// A tail check answers unknown and collects nothing after each retirement of (25g): a retirement,
// whose own record the stream still holds, over a registration that resolves unknown, a retirement
// whose own record has left ENVOY_NOTIFICATIONS, and a retired head a collection has deleted. At a
// replica clock past the deletion age, so every key the context holds is old enough for a
// collection, each tail check answers the unknown challenge that binds the head, and leaves the head
// key and the topic's text as they were, with no write but the landing wait's sync and the read
// fence its unknown answer waits for. Where the retirement's own record has left, every record of
// the bucket's source has, so the first tail check answers unavailable and puts its replica's sync,
// and its retry once that sync lands answers.
func TestATailCheckAnswersUnknownAndCollectsNothingAfterEachRetirementOf25g(t *testing.T) {
	for _, row := range []struct {
		name    string
		expired bool
		build   func(t *testing.T, r *rig, c *contextClient)
	}{
		{"a retirement over a registration that resolves unknown", false, retiredOverUnresolved},
		{"a retirement whose own record has left ENVOY_NOTIFICATIONS", true, func(t *testing.T, r *rig, c *contextClient) {
			c.registered(alphaTopic)
			c.retired()
			(resolutionState{c: c, expireThrough: r.streamInfo(bus.Stream).State.LastSeq}).expireRecords(t, r)
		}},
		{"a retired head a collection has deleted", false, func(t *testing.T, r *rig, c *contextClient) {
			c.registered(alphaTopic)
			c.retired()
			forgetContextKey(t, r, catchuptest.HeadKey(t, c.sid, c.ctx))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			clock := &collectionClock{}
			r.start("a", 0, replicaConfig{now: clock.now})
			c := r.contextOf(1, rigSession, 0)
			row.build(t, r, c)
			clock.advance(73 * time.Hour)
			text := collectionTopic(t, c.ctx, alphaTopic)
			textBefore, textHeld := collectionKey(t, r, text)
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			fences := publishesOn(t, r, fenceSubject(t, c.sid))
			what := "the tail check after " + row.name
			if row.expired {
				tailUnavailable(t, what+" before its replica's sync lands", c.tailCheck())
				awaitSyncLanded(t, r)
			}
			bindsHead(t, r, c, what, tailChallenge(t, what, native.ContextChallengeUnknown, c.tailCheck()))
			fencedNothing(t, r, c, what, revision, before, fences, 1)
			if textAfter, held := collectionKey(t, r, text); held != textHeld || textAfter.Sequence != textBefore.Sequence {
				t.Errorf("%s changed the text key %s from %d to %d", what, text, textBefore.Sequence, textAfter.Sequence)
			}
		})
	}
}

// A tail check over an unconfirmed head whose registration resolves unknown writes no confirmation
// ((25m)'s tail half): the head names no position, a witness under an identity no recorded restore
// reaches, and every record of its subject has expired. The tail check classifies before any write:
// the first meets a wildcard with no record, answers unavailable and puts its replica's sync, and
// its retry once that sync lands answers the unknown challenge that binds the head. Neither writes
// anything but that sync and the read fence the unknown answer waits for, so the registration stays
// unconfirmed.
func TestATailCheckOverAnUnconfirmedUnknownHeadWritesNoConfirmation(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	_, revision, seq := unconfirmedRegistration(t, r, c)
	v := *r.writer.Head(c.sid, c.ctx).Value
	v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
	v.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: v.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: seq, Stream: resolutionStream(t, "archive")}}
	revision = r.writer.WriteHead(c.sid, c.ctx, v, revision)
	(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, revision)}).expireRecords(t, r)
	r.start("a", 0, replicaConfig{})
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	fences := publishesOn(t, r, fenceSubject(t, c.sid))
	const what = "the tail check of the unconfirmed head that resolves unknown"
	tailUnavailable(t, what+" before its replica's sync lands", c.tailCheck())
	awaitSyncLanded(t, r)
	bindsHead(t, r, c, what, tailChallenge(t, what, native.ContextChallengeUnknown, c.tailCheck()))
	fencedNothing(t, r, c, what, revision, before, fences, 1)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ContextRetirementPair != nil {
		t.Errorf("%s left the head %+v, want its registration unconfirmed", what, h)
	}
}

// A tail check over a retirement of an expired unconfirmed registration answers unknown (case 12,
// fourth run): a registration commits and is never confirmed, since its replica is lost first, and
// its record expires; a test identity then writes a retirement directly over its head key, which no
// path of the service makes, carrying the registration as a retirement carries it, its accepted
// identity's revision written as the revision it names, and the retirement's record expires too.
// Its registration holds neither a witness nor a birth pair, so it resolves by the fifth row's fourth
// way once the bucket's source holds a current record: the first tail check meets a source that
// holds none, answers unavailable at once and puts its replica's sync, and once that sync lands the
// next answers the unknown challenge once its read fence over the retirement is acknowledged, with no
// write but that sync and that fence, and no confirmation. The registration sent again without
// acknowledges commits nothing, and only the registration sent with acknowledges equal to the tail
// check's binding in every field but at commits.
func TestATailCheckOverARetirementOfAnExpiredUnconfirmedRegistrationAnswersUnknown(t *testing.T) {
	r := newRig(t, rigConfig{})
	c := r.contextOf(1, rigSession, 0)
	request, revision, cut := committedBeforeReplicaLoss(t, r, c)
	expireUnconfirmed(t, r, cut)
	v := *r.writer.Head(c.sid, c.ctx).Value
	v.Status, v.StatusBefore = listenerwire.CatchupStatusRetired, listenerwire.CatchupStatusRegistered
	v.Registration.Identity.Revision = new(revision)
	v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeRetirement, Topics: []listenerwire.CatchupHeadTouch{}}
	retired := r.writer.WriteHead(c.sid, c.ctx, v, revision)
	(resolutionState{c: c, expireThrough: r.writer.Landed(c.sid, c.ctx, retired)}).expireRecords(t, r)
	a := r.start("a", 2, recoveryReplicaConfig())
	before := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	counted := fenceCounts(t, a.service, "unknown")
	const what = "the tail check of the retirement over the expired unconfirmed registration"
	tailUnavailable(t, what+" over a source that holds no record", c.tailCheck())
	if syncPut(t, r) <= before {
		t.Fatalf("%s over a source that holds no record stored no h.sync", what)
	}
	awaitSyncLanded(t, r)
	from := time.Now()
	answer := c.tailCheck()
	challenge := tailChallenge(t, what, native.ContextChallengeUnknown, answer)
	boundBy(t, r, c, answer.RequestID, challenge, bindingWant{reason: native.ContextChallengeUnknown}, from, time.Now())
	onlyReadFences(t, r, a, c, what, retired, before, counted, 1)
	if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Registration.ContextRetirementPair != nil {
		t.Errorf("%s left the head %+v, want the registration unconfirmed", what, h)
	}
	again := retryOf(request)
	again.Acknowledges = nil
	challengeOf(t, r, c, "the registration sent again without acknowledges", again)
	acknowledged := acknowledging(request, challenge.Challenge)
	replacedBy(t, r, c, "the registration acknowledging the tail check's binding", acknowledged, admitted(t, "the acknowledged registration", c.registerWith(acknowledged)))
}

// A merged read and a stored read of a head whose newest value has not landed answer unavailable,
// with no landing wait: with the head source paused, a test identity writes a follow over N's head,
// and each read answers unavailable with the one-second retry, with no landing wait counted under
// any path and no put of h.sync. Once the source resumes and the value lands, both reads are served.
func TestAMergedOrStoredReadOfAnUnlandedHeadAnswersUnavailable(t *testing.T) {
	r := newRig(t, rigConfig{})
	a := r.start("a", 0, replicaConfig{hooks: catchup.Hooks{ClockSkew: new(time.Duration)}, env: []string{catchup.LandingWaitSetting + "=250ms"}})
	r.cover(a)
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	pauseHeadSource(t, r, 1)
	h := r.writer.Head(c.sid, c.ctx)
	v := *h.Value
	v.Change = listenerwire.CatchupHeadChange{ID: newChangeID(), Identity: listenerwire.CatchupHeadIdentity{Origin: r.writer.ContextRecordsIdentity()}, Kind: listenerwire.CatchupChangeFollow, Topics: []listenerwire.CatchupHeadTouch{}}
	revision := r.writer.WriteHead(c.sid, c.ctx, v, h.Revision)
	paths := []string{"step2", "tail_check", "retirement", "collector"}
	waits := map[string]int64{}
	for _, path := range paths {
		waits[path] = landingWaitsOf(t, a, path)
	}
	synced := syncPut(t, r)
	reads := readersOf(t, r, r.client(1, c.ctx))
	for _, read := range reads {
		readRefused(t, "the "+read.name+" of the unlanded head", read.start()(), unavailableRead())
	}
	for _, path := range paths {
		if got := landingWaitsOf(t, a, path) - waits[path]; got != 0 {
			t.Errorf("the reads of the unlanded head counted %d landing waits under %s, want none", got, path)
		}
	}
	if got := syncPut(t, r); got != synced {
		t.Errorf("the reads of the unlanded head put h.sync at %d, want its newest put still %d", got, synced)
	}
	resumeHeadSource(t, r, 1)
	r.writer.Landed(c.sid, c.ctx, revision)
	for _, read := range reads {
		readServed(t, "the "+read.name+" once the head landed", read.start()())
	}
}

// bucketSnapshot is a snapshot of the bucket's stream and the stream's last sequence it ends at.
type bucketSnapshot struct {
	snapshot testnats.StreamSnapshot
	boundary uint64
}

func snapshotBucket(t *testing.T, r *rig) bucketSnapshot {
	t.Helper()
	boundary := r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), r.operator, catchuptest.ContextRecordsStream)
	if err != nil {
		t.Fatal(err)
	}
	return bucketSnapshot{snapshot: snapshot, boundary: boundary}
}

// restoreBucketFrom restores the bucket's stream from s as storage's restore does: with
// ENVOY_NOTIFICATIONS's source taken off, it compares the head that the restored key of c and of
// each of others holds with the newest record of that context's head subject from before the restore
// (contextstate.HeadUnchanged, the restore's sync completed), writes on the restored head the loss
// mark the comparison calls for, or, where the restored bucket holds no head of the context, the
// replaced bucket's head, that newest record, with the loss mark kept, records the restore and
// attaches the next epoch's source from the first write after the snapshot. It answers the revision
// of c's restored key and the expected_revision of its restored head, which a loss mark copies, each
// 0 where the restored bucket holds none.
func restoreBucketFrom(t *testing.T, r *rig, c *contextClient, s bucketSnapshot, others ...*contextClient) (restoredRevision, copiedExpected uint64) {
	t.Helper()
	previous := r.writer.ContextRecordsIdentity()
	contexts := append([]*contextClient{c}, others...)
	newest := make([]catchuptest.HeadRecord, len(contexts))
	replaced := make([]bus.SubjectMessage, len(contexts))
	for i, c := range contexts {
		records := r.writer.Records(c.sid, c.ctx)
		if len(records) == 0 {
			t.Fatalf("the head subject of %s holds no record before the restore", c.ctx)
		}
		newest[i] = records[len(records)-1]
		record, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), bus.Stream, newest[i].Seq)
		if err != nil {
			t.Fatal(err)
		}
		replaced[i] = record
	}
	notifications := r.streamInfo(bus.Stream).Config
	epoch := nextHeadEpoch(t, notifications.Sources)
	notifications.Sources = nil
	if _, err := r.js.UpdateStream(testnats.Context(t), notifications); err != nil {
		t.Fatal(err)
	}
	restoreStreamFrom(t, r, catchuptest.ContextRecordsStream, s.snapshot)
	for i, c := range contexts {
		restored, err := (&bus.Client{Conn: r.operator}).LastBySubject(testnats.Context(t), catchuptest.ContextRecordsStream, catchuptest.HeadKey(t, c.sid, c.ctx))
		if errors.Is(err, bus.ErrNoMessage) {
			if newest[i].Value == nil {
				t.Fatalf("the newest record of %s's head subject before the restore is %+v, want a head", c.ctx, newest[i])
			}
			lost := *newest[i].Value
			contextstate.NameRevisions(&lost, newest[i].Revision)
			lost.Lost = listenerwire.CatchupLostKept
			r.writer.WriteHead(c.sid, c.ctx, lost, 0)
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		unchanged, err := contextstate.HeadUnchanged(restored.Data, restored.Sequence, replaced[i].Data, newest[i].Revision, true)
		if err != nil {
			t.Fatal(err)
		}
		copied := *r.writer.Head(c.sid, c.ctx).Value
		if !unchanged {
			lost := copied
			lost.Lost = listenerwire.CatchupLostKept
			r.writer.WriteHead(c.sid, c.ctx, lost, restored.Sequence)
		}
		if i == 0 {
			restoredRevision, copiedExpected = restored.Sequence, copied.ExpectedRevision
		}
	}
	writeBucketRecovery(t, r, previous, s.boundary, epoch)
	catchuptest.AttachHeadSource(t, r.cluster, epoch, s.boundary+1)
	return restoredRevision, copiedExpected
}

func snapshotTransfers(t *testing.T, r *rig) testnats.StreamSnapshot {
	t.Helper()
	snapshot, err := testnats.SnapshotStream(testnats.Context(t), r.operator, transfersKV)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func restoreTransfersFrom(t *testing.T, r *rig, s testnats.StreamSnapshot) {
	t.Helper()
	restoreStreamFrom(t, r, transfersKV, s)
}

// A restore of the bucket writes the loss mark its comparison calls for ((24e3) and (24i)): the test
// restores the bucket from a snapshot and compares the restored head with the newest record from
// before the restore, as storage's restore does. On (24d)'s state, from a snapshot taken before the
// first reader's witness record of new40, the comparison does not prove the head unchanged, the
// test writes the loss mark, and a fresh replica's tail check answers the unknown challenge that
// binds the lost head. From a snapshot taken after the witness record, the comparison proves the
// head unchanged, no loss mark is written, and the tail check answers registered with new40, which
// the witness decides. A restored head that holds its registration's first physical record, with
// null revisions, whose newest record before the restore is its collection record with those
// revisions written and collect added, is proved unchanged ((24i)): no loss mark is written and the
// tail check answers the registration's own record. The first physical record names the creation
// record's revision as the one its write expected and the collection record names the restored
// head's, which the comparison sets aside. The loss mark copies the restored head and names, as the
// revision its write expected, the restored key's revision it is written over, never the copied
// head's (R7). A loss mark lies above the bucket's restored_through and lands only by the new
// epoch's record of it, so a test-written sync lands before each tail check: the tail check then
// proves every restored write by reads alone.
func TestARestoreOfTheBucketWritesTheLossMarkItsComparisonCallsFor(t *testing.T) {
	witnessed := func(t *testing.T, r *rig, c *contextClient) native.ContextRetirementPair {
		t.Helper()
		a := r.start("first-reader", 0, recoveryReplicaConfig())
		new40 := native.ContextRetirementPair{Seq: 40, Stream: r.writer.RegistrationStream()}
		if got := registeredTail(t, "the first reader's tail check", c.tailCheck()).Registration; got.Seq != new40.Seq || got.Stream != new40.Stream {
			t.Fatalf("the first reader's tail check answered %+v, want new40 %+v", got, new40)
		}
		r.writer.Landed(c.sid, c.ctx, r.writer.Head(c.sid, c.ctx).Revision)
		if err := a.service.Stop(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		return new40
	}
	for _, row := range []struct {
		name  string
		lost  bool
		build func(t *testing.T, r *rig) (*contextClient, bucketSnapshot, native.ContextRetirementPair)
	}{
		{"(24e3) a snapshot before the witness record", true, func(t *testing.T, r *rig) (*contextClient, bucketSnapshot, native.ContextRetirementPair) {
			c := testWrittenResolution(t, r, "24d").c
			s := snapshotBucket(t, r)
			return c, s, witnessed(t, r, c)
		}},
		{"(24e3) a snapshot after the witness record", false, func(t *testing.T, r *rig) (*contextClient, bucketSnapshot, native.ContextRetirementPair) {
			c := testWrittenResolution(t, r, "24d").c
			new40 := witnessed(t, r, c)
			return c, snapshotBucket(t, r), new40
		}},
		{"(24i) a first physical record with null revisions under its collection record", false, func(t *testing.T, r *rig) (*contextClient, bucketSnapshot, native.ContextRetirementPair) {
			c := r.contextOf(1, rigSession, 0)
			_, revision, seq := unconfirmedRegistration(t, r, c)
			s := snapshotBucket(t, r)
			first := *r.writer.Head(c.sid, c.ctx).Value
			if first.ExpectedRevision == 0 || first.ExpectedRevision >= revision {
				t.Fatalf("the first physical record at %d names expected_revision %d, want the creation record's revision below it", revision, first.ExpectedRevision)
			}
			// WriteHead names revision, the restored head's, as the collection record's
			// expected_revision.
			v := first
			v.Registration.Identity.Revision, v.Change.Identity.Revision = new(revision), new(revision)
			v.Collect = &listenerwire.CatchupHeadCollect{Keys: 2}
			r.writer.Landed(c.sid, c.ctx, r.writer.WriteHead(c.sid, c.ctx, v, revision))
			return c, s, native.ContextRetirementPair{Seq: seq, Stream: r.writer.RegistrationStream()}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			c, s, pair := row.build(t, r)
			restoredRevision, copiedExpected := restoreBucketFrom(t, r, c, s)
			if row.lost {
				if copiedExpected == restoredRevision {
					t.Fatalf("the restored head at %d names its own revision as expected_revision, so a mark that copies it names the same", restoredRevision)
				}
				if mark := r.writer.Head(c.sid, c.ctx); mark.Value == nil || mark.Value.Lost != listenerwire.CatchupLostKept || mark.Value.ExpectedRevision != restoredRevision {
					t.Errorf("the loss mark written over the restored key at %d is %+v, want lost %q naming expected_revision %d, not the copied head's %d", restoredRevision, mark, listenerwire.CatchupLostKept, restoredRevision, copiedExpected)
				}
			}
			landSync(t, r)
			r.start("after-restore", 1, recoveryReplicaConfig())
			what := "the tail check after the restore from " + row.name
			answer := c.tailCheck()
			if row.lost {
				bindsHead(t, r, c, what, tailChallenge(t, what, native.ContextChallengeUnknown, answer))
				return
			}
			if got := registeredTail(t, what, answer).Registration; got.Seq != pair.Seq || got.Stream != pair.Stream {
				t.Errorf("%s answered the registration %+v, want %+v", what, got, pair)
			}
			if h := r.writer.Head(c.sid, c.ctx); h.Value == nil || h.Value.Lost != "" {
				t.Errorf("%s left the head %+v, want no loss mark", what, h)
			}
		})
	}
}
