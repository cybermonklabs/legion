//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// watermarkRow is what one row of the registration watermark table runs on: the rig on the row's
// own subtest and the row's own session, whose contexts are the row's alone.
type watermarkRow struct {
	t   *testing.T
	r   *rig
	sid string
}

// copyIn stores a session copy of the row's session in ctx's mailbox, a direct message of the
// session, with the copy TTL ttl, empty for fan-out's.
func (row watermarkRow) copyIn(ctx, ttl string) uint64 {
	row.t.Helper()
	return row.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: row.sid, ContextID: ctx, TTL: ttl})
}

// mark takes a watermark for the context c as the library does from a tail check: it writes the
// context's position with accounted_seq the answered tail and accounted_at the answered time, under
// the answered identity, with the cursor 0.
func (row watermarkRow) mark(c *contextClient) listenerwire.CatchupTailResult {
	row.t.Helper()
	tail := c.tailCheck()
	if tail.Result == nil {
		row.t.Fatalf("the tail check of %s answered %+v, want its tail", c.ctx, tail)
	}
	row.r.writer.Position(row.sid, c.ctx, native.NativePosition{MailboxStreamID: tail.Result.MailboxStreamID, AccountedSeq: tail.Result.TailSeq, AccountedAt: tail.Result.TailAt})
	return *tail.Result
}

// adopt writes the context's position as the library does from its registration's answer: the
// first watermark under the answered identity, the registration's sequence and registration_stream
// from its commit answer, and cursors at 0.
func (row watermarkRow) adopt(c *contextClient, result listenerwire.CatchupRegisterResult) {
	row.t.Helper()
	row.r.writer.Position(row.sid, c.ctx, native.NativePosition{
		MailboxStreamID:    result.MailboxStreamID,
		RegistrationSeq:    result.Commit.RegistrationSeq,
		RegistrationStream: result.Commit.RegistrationStream,
		AccountedSeq:       result.AccountedSeq,
		AccountedAt:        result.AccountedAt,
	})
}

// firstRead reads the context's merged view from read_seq 0 through a client of its own, and
// returns the answer's result and the frames that came before it.
func (row watermarkRow) firstRead(c *contextClient) (listenerwire.CatchupFramesResult, []native.Frame) {
	row.t.Helper()
	reader := row.r.clientOf(2, row.sid, c.ctx)
	id := newRequestID()
	reader.send(merged(id, row.r.writer.MailboxIdentity(), 0))
	answer, at := reader.answerOf(id)
	result := resultOf(row.t, "the first read", id, answer)
	var frames []native.Frame
	for _, f := range reader.framesOf(id, at) {
		frames = append(frames, f.frame)
	}
	return result, frames
}

// retentionGap fails the row unless result reports a retention gap before the first frame above
// accountedSeq, with first_seq that frame's sequence, or the tail L + 1 when no frame is above it.
func (row watermarkRow) retentionGap(what string, result listenerwire.CatchupFramesResult, frames []native.Frame, accountedSeq uint64) {
	row.t.Helper()
	retentionRow{t: row.t, r: row.r}.retentionGap(what, result, frames, accountedSeq)
}

func (row watermarkRow) registeredAfterUnknown(c *contextClient) listenerwire.CatchupRegisterResult {
	row.t.Helper()
	collectHead(row.t, row.r, c, "72h")
	if head := row.r.writer.Head(c.sid, c.ctx); !head.Marker {
		row.t.Fatalf("the head key holds %+v, want only its delete marker", head)
	}
	host := &gapHost{contextClient: c}
	request := host.registerRequest(alphaTopic)
	challenge := challenged(row.t, "the registration over the delete marker", host.registerWith(request))
	bindsHead(row.t, row.r, c, "the registration over the delete marker", challenge)
	host.report(challenge)
	if want := []contextGap{{kind: native.GapKindContextUnknown}}; !slices.Equal(host.gaps, want) {
		row.t.Fatalf("the host reported %+v before the context registered again, want one %s with no position", host.gaps, native.GapKindContextUnknown)
	}
	answer, request := host.admit(acknowledging(request, challenge.Challenge))
	for range unavailableRetries {
		if answer.Refusal == nil || answer.Refusal.Refused != native.ContextRefusalUnavailable {
			break
		}
		answer, request = host.admit(request)
	}
	return admitted(row.t, "the registration after the host's report", answer)
}

// The registration's first watermark decides each of rows (i) to (l) of the merged view's
// watermark cases, with the copies' TTL, S and D shortened by test configuration as the retention
// table's are, each row on a session of its own:
//
//   - (i) a registration whose answer was lost, with unread copies stored after it and retried
//     after their TTL: the retry returns the registration's first pair, and the first read reports
//     a gap;
//   - (j) a registration again after retired, whose own mailbox and an earlier context's mailbox
//     hold unread copies: the first watermark is the lowest accounted_seq and the oldest
//     accounted_at of its sources, and when one of those sources has no watermark under the
//     current mailbox_stream_id, the first read reports a gap before its first returned copy;
//   - (k) a new context whose merged view reads an earlier context's mailbox whose unread copies
//     have all expired while the session stayed present through another context: the earlier
//     context's watermark is a source, and the first read reports a gap;
//   - (l) a registration again, after the host reported context_unknown, of a context whose head key
//     holds only its delete marker: a position saved under the current mailbox_stream_id is the
//     first watermark, and with an old accounted_at the first read reports a gap; with no saved
//     position, in a session with no other context, the first watermark is the pair this
//     registration captured, and the first read reports no gap.
func TestTheRegistrationWatermarkDecidesEachCase(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name string
		run  func(row watermarkRow)
	}{
		{"(i) a retried registration whose answer was lost", func(row watermarkRow) {
			n := row.r.contextOf(1, row.sid, 0)
			answer, request := n.admit(n.registerRequest(alphaTopic))
			first := admitted(row.t, "the registration", answer)
			var unread []uint64
			for range 2 {
				unread = append(unread, row.copyIn(n.ctx, retentionCopyTTL))
			}
			for _, seq := range unread {
				row.r.gone(seq)
			}
			retry := admitted(row.t, "the retried registration", n.registerWith(retryOf(request)))
			if retry.MailboxStreamID != first.MailboxStreamID || !sameCommit(retry.Commit, first.Commit) {
				row.t.Fatalf("the retry answered the commit answer %+v, want the registration's first %+v", retry.Commit, first.Commit)
			}
			if pair := first.Commit.Watermark; retry.AccountedSeq != pair.Seq || !retry.AccountedAt.Equal(pair.At) {
				row.t.Errorf("the retry's first watermark is %d at %s, want the first pair %d at %s, its one source", retry.AccountedSeq, retry.AccountedAt, pair.Seq, pair.At)
			}
			row.adopt(n, retry)
			later := row.copyIn(n.ctx, "")
			result, frames := row.firstRead(n)
			if !slices.Equal(sequences(frames), []uint64{later}) {
				row.t.Errorf("the first read sent %v, want the copy stored after the retry %d", sequences(frames), later)
			}
			row.retentionGap("the first read after the retried registration", result, frames, retry.AccountedSeq)
		}},
		{"(j) a registration again takes the lowest and oldest of its sources", func(row watermarkRow) {
			n, e := row.r.contextOf(1, row.sid, 0), row.r.contextOf(1, row.sid, 1)
			e.registered(alphaTopic)
			n.registered(alphaTopic)
			own := row.copyIn(n.ctx, "")
			earlier := row.copyIn(e.ctx, "")
			identity := row.r.writer.MailboxIdentity()
			now := time.Now()
			// N's own watermark holds the lower sequence and the newer time, E's the higher
			// sequence and the older time.
			row.r.writer.Position(row.sid, n.ctx, native.NativePosition{MailboxStreamID: identity, AccountedSeq: own, AccountedAt: now})
			row.r.writer.Position(row.sid, e.ctx, native.NativePosition{MailboxStreamID: identity, AccountedSeq: earlier, AccountedAt: now.Add(-time.Second)})
			n.retired()
			again := n.registered(alphaTopic)
			if again.AccountedSeq != own || !again.AccountedAt.Equal(now.Add(-time.Second)) {
				row.t.Errorf("the registration again took the first watermark %d at %s, want the lowest accounted_seq %d, N's own, and the oldest accounted_at %s, E's",
					again.AccountedSeq, again.AccountedAt, own, now.Add(-time.Second))
			}
		}},
		{"(j) a source with no watermark under the current identity", func(row watermarkRow) {
			n, e := row.r.contextOf(1, row.sid, 0), row.r.contextOf(1, row.sid, 1)
			e.registered(alphaTopic)
			n.registered(alphaTopic)
			own := row.copyIn(n.ctx, "")
			earlier := row.copyIn(e.ctx, "")
			identity := row.r.writer.MailboxIdentity()
			row.r.writer.Position(row.sid, n.ctx, native.NativePosition{MailboxStreamID: identity, AccountedSeq: own, AccountedAt: time.Now()})
			row.r.writer.Position(row.sid, e.ctx, native.NativePosition{MailboxStreamID: "an-identity-before-a-restore", AccountedSeq: earlier, AccountedAt: time.Now()})
			n.retired()
			again := n.registered(alphaTopic)
			if again.AccountedSeq != 0 || !again.AccountedAt.IsZero() {
				row.t.Fatalf("the registration again took the first watermark %d at %s, want accounted_seq 0 and no accounted_at: E has no watermark under the current identity", again.AccountedSeq, again.AccountedAt)
			}
			row.adopt(n, again)
			result, frames := row.firstRead(n)
			if !slices.Equal(sequences(frames), []uint64{own, earlier}) {
				row.t.Errorf("the first read sent %v, want N's own unread copy and E's %v", sequences(frames), []uint64{own, earlier})
			}
			row.retentionGap("the first read after the registration again", result, frames, again.AccountedSeq)
		}},
		{"(k) an earlier context whose unread copies all expired", func(row watermarkRow) {
			e, o, n := row.r.contextOf(1, row.sid, 0), row.r.contextOf(1, row.sid, 1), row.r.contextOf(1, row.sid, 2)
			e.registered(alphaTopic)
			o.registered(alphaTopic)
			mark := row.mark(e)
			var unread []uint64
			for range 2 {
				unread = append(unread, row.copyIn(e.ctx, retentionCopyTTL))
			}
			for _, seq := range unread {
				row.r.gone(seq)
			}
			// The session stays present through O, whose watermark is fresh and whose mailbox
			// holds a copy it has not handled.
			present := row.copyIn(o.ctx, "")
			row.mark(o)
			result := n.registered(alphaTopic)
			if result.AccountedSeq != mark.TailSeq || !result.AccountedAt.Equal(mark.TailAt) {
				row.t.Errorf("N's first watermark is %d at %s, want E's %d at %s: E's watermark is a source though its mailbox holds no copy", result.AccountedSeq, result.AccountedAt, mark.TailSeq, mark.TailAt)
			}
			row.adopt(n, result)
			read, frames := row.firstRead(n)
			if !slices.Equal(sequences(frames), []uint64{present}) {
				row.t.Errorf("the first read sent %v, want O's copy %d", sequences(frames), present)
			}
			row.retentionGap("N's first read", read, frames, result.AccountedSeq)
		}},
		{"(l) a deleted head whose saved position remains", func(row watermarkRow) {
			n := row.r.contextOf(1, row.sid, 0)
			n.registered(alphaTopic)
			handled := row.copyIn(n.ctx, "")
			saved := native.NativePosition{MailboxStreamID: row.r.writer.MailboxIdentity(), AccountedSeq: handled, AccountedAt: time.Now().Add(-retentionTTL)}
			row.r.writer.Position(row.sid, n.ctx, saved)
			unread := row.copyIn(n.ctx, "")
			n.retired()
			again := row.registeredAfterUnknown(n)
			if again.AccountedSeq != saved.AccountedSeq || !again.AccountedAt.Equal(saved.AccountedAt) {
				row.t.Errorf("the registration again took the first watermark %d at %s, want the saved position's %d at %s", again.AccountedSeq, again.AccountedAt, saved.AccountedSeq, saved.AccountedAt)
			}
			row.adopt(n, again)
			result, frames := row.firstRead(n)
			if !slices.Equal(sequences(frames), []uint64{handled, unread}) {
				row.t.Errorf("the first read sent %v, want N's copies %v", sequences(frames), []uint64{handled, unread})
			}
			row.retentionGap("the first read over the saved position", result, frames, saved.AccountedSeq)
		}},
		{"(l) a deleted head with no saved position", func(row watermarkRow) {
			n := row.r.contextOf(1, row.sid, 0)
			n.registered(alphaTopic)
			unread := row.copyIn(n.ctx, "")
			n.retired()
			again := row.registeredAfterUnknown(n)
			pair := again.Commit.Watermark
			if pair.Seq < unread {
				row.t.Errorf("the registration again captured the tail %d, want one at or past N's copy %d, which was stored after N's first registration", pair.Seq, unread)
			}
			if again.AccountedSeq != pair.Seq || !again.AccountedAt.Equal(pair.At) {
				row.t.Errorf("the registration again took the first watermark %d at %s, want the pair it captured, %d at %s", again.AccountedSeq, again.AccountedAt, pair.Seq, pair.At)
			}
			row.adopt(n, again)
			result, frames := row.firstRead(n)
			if !slices.Equal(sequences(frames), []uint64{unread}) {
				row.t.Errorf("the first read sent %v, want N's copy %d", sequences(frames), unread)
			}
			if result.BoundEnded {
				row.t.Error("the first read ended at its read bound, so it decides nothing")
			}
			retentionRow{t: row.t, r: row.r}.noGap("the first read with no saved position", result, frames)
		}},
	}
	var sessions []string
	for i := range rows {
		sessions = append(sessions, "ses_watermark_"+string(rune('a'+i)))
	}
	r := newRig(t, rigConfig{sessions: sessions})
	r.start("a", 0, replicaConfig{
		hooks: catchup.Hooks{RetentionTTL: retentionTTL, ClockSkew: new(retentionSkew)},
		env:   []string{catchup.ReadBoundSetting + "=" + retentionBound.String()},
	})
	for i, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(watermarkRow{t: t, r: r.on(t), sid: sessions[i]})
		})
	}
}

// A registration's answer carries the pair it captured before its record, which the record keeps:
// the service's clock is read just before the tail is captured, and the tail is captured before
// the record's write, so a copy stored at the record's write lies past the answered tail, and the
// copy the clock reading stored lies at or before it.
func TestTheRegistrationAnswerCarriesThePairCapturedBeforeItsRecord(t *testing.T) {
	r := newRig(t, rigConfig{})
	js, err := jetstream.New(r.cluster.Connect(t, 0, r.cluster.Writer), testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the clock's JetStream: %v", err)
	}
	stamped, err := native.SessionMailboxSubject(rigSession, newContext())
	if err != nil {
		t.Fatalf("the clock's mailbox: %v", err)
	}
	var mu sync.Mutex
	var readings []clockReading
	var armed atomic.Bool
	now := func() time.Time {
		at := time.Now()
		if armed.Load() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			reading := clockReading{at: at}
			ack, err := js.Publish(ctx, stamped, []byte("clock"))
			if err == nil {
				reading.seq = ack.Sequence
			}
			reading.err = err
			mu.Lock()
			readings = append(readings, reading)
			mu.Unlock()
		}
		return at
	}
	var target atomic.Value
	target.Store("")
	arrived := make(chan struct{})
	proceed := make(chan struct{})
	var once sync.Once
	r.start("a", 0, replicaConfig{now: now, hooks: catchup.Hooks{RecordWriting: func(ctx context.Context, subject string) {
		if subject != target.Load().(string) {
			return
		}
		once.Do(func() {
			close(arrived)
			select {
			case <-proceed:
			case <-ctx.Done():
			}
		})
	}}})
	c := r.contextOf(1, rigSession, 0)
	request := c.registerRequest(alphaTopic)
	challenge := challenged(t, "the registration of a new context", c.registerWith(request))
	target.Store(c.contextSubject())
	armed.Store(true)
	answers := askContextAsync[listenerwire.CatchupRegisterResult](c, listenerwire.CatchupVerbRegister, encode(t, acknowledging(request, challenge.Challenge)))
	testwait.Receive(t, "the registration to reach its record's write", arrived)
	atWrite := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: c.ctx, OriginSubject: contracts.AgentSubject(catchuptest.CopyProject, rigSession)})
	close(proceed)
	got := testwait.Receive(t, "the registration's answer", answers)
	if got.err != nil {
		t.Fatalf("the registration's answer: %v", got.err)
	}
	result := admitted(t, "the registration", got.answer)
	armed.Store(false)
	pair := result.Commit.Watermark
	if pair.Seq >= atWrite {
		t.Errorf("the registration answered the tail %d, at or past the copy %d stored at its record's write: the pair was not captured before the record", pair.Seq, atWrite)
	}
	mu.Lock()
	found := false
	for _, reading := range readings {
		if reading.err != nil {
			t.Fatalf("the clock could not store its copy: %v", reading.err)
		}
		if reading.at.Equal(pair.At) {
			found = true
			if reading.seq > pair.Seq {
				t.Errorf("the registration names the time %s and the tail %d, but the copy its clock reading stored is at %d: the tail was captured before the clock was read", pair.At, pair.Seq, reading.seq)
			}
		}
	}
	mu.Unlock()
	if !found {
		t.Errorf("the registration names the time %s, which no reading of the service's clock returned", pair.At)
	}
	head := r.writer.Head(c.sid, c.ctx).Value
	if head == nil || head.Registration.Watermark.Seq != pair.Seq || !head.Registration.Watermark.At.Equal(pair.At) {
		t.Errorf("the registration head keeps %+v, want the answered pair %+v", head, pair)
	}
}

// A retried registration answers its saved pair and captured triple ((24g) third run): a
// registration captures its pair less than S after ENVOY_MAILBOXES was created, its answer is lost,
// mail is stored, and the library retries it under its change id. The retry answers the pair and
// the triple its descriptor holds, the mailbox_stream_id included, and the same first watermark,
// not today's tail or clock, and writes nothing; so does a retry after a restore of ENVOY_MAILBOXES
// has given that stream a new identity.
func TestARetriedRegistrationAnswersItsSavedPairAndCapturedTriple(t *testing.T) {
	for _, restore := range []bool{false, true} {
		name := "captured less than S after the mailbox stream was created"
		if restore {
			name = "after a restore of the mailbox stream"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			r.start("a", 0, replicaConfig{})
			c := r.contextOf(1, rigSession, 0)
			answer, request := c.admit(c.registerRequest(alphaTopic))
			first := admitted(t, "the registration", answer)
			if restore {
				r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{
					RecoveryID: "mailbox-pair-proof", PreviousStreamID: first.MailboxStreamID,
					StreamID: "mailboxes-after-pair", RestoredThrough: r.writer.MailboxTail(),
				})
			}
			r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx})
			revision, before := r.writer.Head(c.sid, c.ctx).Revision, r.streamInfo(catchuptest.ContextRecordsStream).State.LastSeq
			retry := admitted(t, "the retried registration", c.registerWith(retryOf(request)))
			if !sameCommit(retry.Commit, first.Commit) || retry.MailboxStreamID != first.MailboxStreamID ||
				retry.AccountedSeq != first.AccountedSeq || !retry.AccountedAt.Equal(first.AccountedAt) {
				t.Errorf("the retry answered %+v under %s with the first watermark %d at %s, want the saved %+v under %s with %d at %s",
					retry.Commit, retry.MailboxStreamID, retry.AccountedSeq, retry.AccountedAt, first.Commit, first.MailboxStreamID, first.AccountedSeq, first.AccountedAt)
			}
			committedNothing(t, r, c, "the retried registration", revision, before)
		})
	}
}

// A changed pair computes the first watermark from the original captures ((24g) first run): a
// registration R captures the triple (A, N, T) and is confirmed at old35; ENVOY_NOTIFICATIONS is
// restored through 33 and ENVOY_MAILBOXES under a new identity; the new epoch then lands R's head
// again. The registration again of R is answered with the changed resolved pair and R's own
// captured triple. In the first run a later context L registers with the same numeric tail N under
// the new mailbox identity and takes it as its watermark before R's head lands again, and since L's
// watermark is under another mailbox identity, whose tails are not comparable with R's, the first
// watermark is accounted_seq 0 with no accounted_at: the old watermark suppresses no retention gap.
// In the second run no other context is registered and mail is stored after the restore, so today's
// tail is past N, and the first watermark is R's captured N and T: nothing of today's clock or tail
// takes part.
func TestAChangedPairComputesTheFirstWatermarkFromTheOriginalCaptures(t *testing.T) {
	for _, earlier := range []bool{true, false} {
		name := "an earlier context's watermark under another mailbox identity"
		if !earlier {
			name = "no earlier context, with mail stored since the capture"
		}
		t.Run(name, func(t *testing.T) {
			r := newRig(t, rigConfig{})
			fillResolutionThrough(t, r, 33)
			c := r.contextOf(1, rigSession, 0)
			_, accepted, seq := unconfirmedRegistration(t, r, c)
			h := *r.writer.Head(c.sid, c.ctx).Value
			captured := h.Registration.Watermark
			original := r.writer.NotificationsIdentity()
			old := resolutionStream(t, original)
			h.Registration.Identity.Revision, h.Change.Identity.Revision = new(accepted), new(accepted)
			h.Registration.ContextRetirementPair = &native.ContextRetirementPair{Seq: seq, Stream: old}
			h.Registration.Witness = &listenerwire.CatchupHeadWitness{Identity: h.Registration.Identity, ContextRetirementPair: native.ContextRetirementPair{Seq: seq, Stream: old}}
			revision := r.writer.WriteHead(c.sid, c.ctx, h, accepted)
			confirmed := r.writer.Landed(c.sid, c.ctx, revision)
			stream, err := r.js.Stream(testnats.Context(t), bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			for n := uint64(34); n <= confirmed; n++ {
				if err := stream.DeleteMsg(testnats.Context(t), n); err != nil {
					t.Fatal(err)
				}
			}
			r.writer.RestoreNotifications(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-changed-pair", PreviousStreamID: original, StreamID: "changed-pair-restored", RestoredThrough: 33})
			r.writer.RestoreMailboxes(listenerwire.CatchupRecoveryRecord{RecoveryID: "test-written-mailboxes", PreviousStreamID: captured.MailboxStreamID, StreamID: "mailboxes-after-restore", RestoredThrough: r.writer.MailboxTail()})
			r.start("a", 0, replicaConfig{})
			var later listenerwire.CatchupRegisterResult
			if earlier {
				l := r.contextOf(1, rigSession, 1)
				later = l.registered(alphaTopic)
				if later.Commit.Watermark.Seq != captured.Seq || later.MailboxStreamID == captured.MailboxStreamID {
					t.Fatalf("L captured the tail %d under %s, want R's numeric tail %d under another identity than %s", later.Commit.Watermark.Seq, later.MailboxStreamID, captured.Seq, captured.MailboxStreamID)
				}
				r.writer.Position(rigSession, l.ctx, native.NativePosition{
					MailboxStreamID: later.MailboxStreamID, RegistrationSeq: later.Commit.RegistrationSeq, RegistrationStream: later.Commit.RegistrationStream,
					AccountedSeq: later.Commit.Watermark.Seq, AccountedAt: later.Commit.Watermark.At,
				})
			} else if mail := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: c.sid, ContextID: c.ctx}); mail <= captured.Seq {
				t.Fatalf("the mail stored since the capture took %d, want a tail past the captured %d", mail, captured.Seq)
			}
			last := r.streamInfo(bus.Stream).State.LastSeq
			catchuptest.AttachHeadSource(t, r.cluster, 2, revision)
			relanded := testwait.Until(t, "the new epoch to land R's head again", func() (uint64, bool) {
				for _, record := range r.writer.Records(c.sid, c.ctx) {
					if record.Revision == revision && record.Seq > last {
						return record.Seq, true
					}
				}
				return 0, false
			})
			result := admitted(t, "R's registration again", c.registerWith(listenerwire.CatchupRegisterRequest{RequestID: newRequestID(), Change: newChangeID(), Scope: c.scope, Projects: c.projects, Topics: []string{}}))
			if result.Commit.RegistrationSeq != relanded || result.Commit.RegistrationSeq <= later.Commit.RegistrationSeq {
				t.Errorf("R's registration again answered the pair %d, want the changed pair %d after L's record %d", result.Commit.RegistrationSeq, relanded, later.Commit.RegistrationSeq)
			}
			if result.MailboxStreamID != captured.MailboxStreamID || result.Commit.Watermark.Seq != captured.Seq || !result.Commit.Watermark.At.Equal(captured.At) {
				t.Errorf("R's registration again answered the triple %s/%+v, want its original capture %+v", result.MailboxStreamID, result.Commit.Watermark, captured)
			}
			switch {
			case earlier && (result.AccountedSeq != 0 || !result.AccountedAt.IsZero()):
				t.Errorf("R's first watermark is %d at %s, want accounted_seq 0 and no accounted_at: L's watermark of the same numeric tail is under another mailbox identity", result.AccountedSeq, result.AccountedAt)
			case !earlier && (result.AccountedSeq != captured.Seq || !result.AccountedAt.Equal(captured.At)):
				t.Errorf("R's first watermark is %d at %s, want its captured %d at %s: no earlier context lowers it, and today's tail %d is past it", result.AccountedSeq, result.AccountedAt, captured.Seq, captured.At, r.writer.MailboxTail())
			}
		})
	}
}

// A watermark with no mailbox_stream_id hides no retention gap ((24g) second run): an earlier
// context's position holds a watermark with no mailbox_stream_id, so a later registration's first
// watermark, which reads that context's, is accounted_seq 0 with no accounted_at, and the
// registration advances no position.
func TestAWatermarkWithNoMailboxStreamIdHidesNoRetentionGap(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	o := r.contextOf(1, rigSession, 0)
	o.registered(alphaTopic)
	tail := r.writer.MailboxTail()
	raw, err := native.EncodeNativePosition(native.NativePosition{
		MailboxStreamID: r.writer.MailboxIdentity(), MailboxSubject: mailboxOf(t, o), RegistrationStream: r.writer.RegistrationStream(),
		AccountedSeq: tail, AccountedAt: time.Now(), Outcome: native.OutcomeHandled,
	})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "mailbox_stream_id")
	if raw, err = json.Marshal(fields); err != nil {
		t.Fatal(err)
	}
	positions, err := r.js.KeyValue(testnats.Context(t), native.PositionsBucket)
	if err != nil {
		t.Fatal(err)
	}
	key, err := native.NativePositionKey(rigSession, o.ctx)
	if err != nil {
		t.Fatal(err)
	}
	written, err := positions.Put(testnats.Context(t), key, raw)
	if err != nil {
		t.Fatal(err)
	}
	n := r.contextOf(1, rigSession, 1)
	result := n.registered(alphaTopic)
	if result.AccountedSeq != 0 || !result.AccountedAt.IsZero() {
		t.Errorf("the registration's first watermark is %d at %s, want accounted_seq 0 and no accounted_at: an earlier context's watermark names no mailbox identity", result.AccountedSeq, result.AccountedAt)
	}
	if entry, err := positions.Get(testnats.Context(t), key); err != nil || entry.Revision() != written {
		t.Errorf("the earlier context's position moved: %v, %v", entry, err)
	}
	nKey, err := native.NativePositionKey(rigSession, n.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if entry, err := positions.Get(testnats.Context(t), nKey); err == nil {
		t.Errorf("the registration wrote a position %s at %d", nKey, entry.Revision())
	}
}

// mailboxOf is c's own mailbox subject.
func mailboxOf(t *testing.T, c *contextClient) string {
	t.Helper()
	subject, err := native.SessionMailboxSubject(c.sid, c.ctx)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}
