//go:build natslive

package catchup_test

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The retention table's shortened TTL, clock skew S and read bound D, given to the service by test
// configuration (the RetentionTTL and ClockSkew hooks and ENVOY_CATCHUP_READ_BOUND). A
// read reports a retention gap when its service time is TTL - 2S - D = 6 seconds or more past its
// watermark's accounted_at, so each row reads either well inside or well past that.
const (
	retentionTTL     = 14 * time.Second
	retentionSkew    = time.Second
	retentionBound   = 6 * time.Second
	retentionCopyTTL = "14s"
	// watermarkRefresh is how often the quiet context of row (a) reads and takes a watermark from a
	// tail check, far inside the 6 seconds.
	watermarkRefresh = 1500 * time.Millisecond
)

// retentionRow is what one row of the retention table runs on: the rig on the row's own test or
// subtest, a context of the rig's session connected as a client, and the copies the row writes.
type retentionRow struct {
	t   *testing.T
	r   *rig
	ctx string
	c   *client
	// holdUntilGone holds the read of a request id at its capture until the copy at the sequence
	// it maps to has expired, for row (f).
	holdUntilGone *sync.Map
}

// mark takes a watermark as the library does from a tail check, which is such a read: it writes
// the context's position with accounted_seq the answered tail and accounted_at the answered time,
// under the answered identity, with the cursor mailboxSeq, and returns the tail answer.
func (row retentionRow) mark(mailboxSeq uint64) listenerwire.CatchupTailResult {
	row.t.Helper()
	tail := row.c.tail()
	row.r.writer.Position(rigSession, row.ctx, native.NativePosition{
		MailboxStreamID: tail.MailboxStreamID,
		MailboxSeq:      mailboxSeq,
		AccountedSeq:    tail.TailSeq,
		AccountedAt:     tail.TailAt,
	})
	return tail
}

// copy writes a session copy of the row's context with the table's TTL.
func (row retentionRow) copy() uint64 {
	row.t.Helper()
	return row.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: row.ctx, TTL: retentionCopyTTL})
}

// read reads the context's mailbox from cursor under a fresh request id, and returns the answer's
// result and the frames that came before it.
func (row retentionRow) read(cursor uint64) (listenerwire.CatchupFramesResult, []native.Frame) {
	row.t.Helper()
	return row.readAs(newRequestID(), cursor)
}

func (row retentionRow) readAs(id string, cursor uint64) (listenerwire.CatchupFramesResult, []native.Frame) {
	row.t.Helper()
	row.r.idle(row.ctx)
	row.c.send(own(id, cursor))
	answer, at := row.c.answerOf(id)
	result := resultOf(row.t, "a read", id, answer)
	var frames []native.Frame
	for _, f := range row.c.framesOf(id, at) {
		frames = append(frames, f.frame)
	}
	return result, frames
}

// gone waits until no member of r's cluster holds ENVOY_MAILBOXES' message seq: its TTL has
// expired it in every member's store (expired).
func (r *rig) gone(seq uint64) {
	r.t.Helper()
	testwait.Until(r.t, "the copy to expire on every member", func() (error, bool) {
		err := r.expired(testnats.Context(r.t), seq)
		return err, err == nil
	})
}

// expired reports why a member of r's cluster may still hold ENVOY_MAILBOXES' message seq, or nil
// once none does. A read's reader is placed on any member that hosts the stream and reads that
// member's own store, which expires the copy at its own moment, so the leader's answer alone does
// not keep the copy out of the read (testnats.Cluster.MessageExpired).
func (r *rig) expired(ctx context.Context, seq uint64) error {
	return r.cluster.MessageExpired(ctx, r.js, testnats.CatchupStoreAccount, native.MailboxStream, seq)
}

// sequences is the mailbox sequence of each frame.
func sequences(frames []native.Frame) []uint64 {
	var seqs []uint64
	for _, f := range frames {
		seqs = append(seqs, f.Sequence)
	}
	return seqs
}

// gapFrames is the sequence of each frame that carries a retention gap before its copy
// (native.Frame.GapBefore), which the contracts' frame decoder takes only with first_seq the
// frame's own sequence.
func gapFrames(frames []native.Frame) []uint64 {
	var seqs []uint64
	for _, f := range frames {
		if f.GapBefore != nil && f.GapBefore.Kind == native.GapKindRetention && f.GapBefore.FirstSeq != nil && *f.GapBefore.FirstSeq == f.Sequence {
			seqs = append(seqs, f.Sequence)
		}
	}
	return seqs
}

// noGap fails the row unless the read reports no gap: none in its answer and none on a frame.
func (row retentionRow) noGap(what string, result listenerwire.CatchupFramesResult, frames []native.Frame) {
	row.t.Helper()
	if result.Gap != nil {
		row.t.Errorf("%s reported the gap %+v, want none", what, *result.Gap)
	}
	if carried := gapFrames(frames); len(carried) != 0 {
		row.t.Errorf("%s carried a retention gap on the frames %v, want none", what, carried)
	}
}

// retentionGap fails the row unless the read reports one retention gap before the first copy it
// returns above accountedSeq: on that copy's frame alone, with first_seq the copy's own sequence,
// and not in its answer; or, where it returns no copy above accountedSeq, in its answer alone,
// with first_seq the tail L + 1.
func (row retentionRow) retentionGap(what string, result listenerwire.CatchupFramesResult, frames []native.Frame, accountedSeq uint64) {
	row.t.Helper()
	if result.BoundEnded {
		row.t.Errorf("%s ended at its read bound, so it decides nothing", what)
	}
	var first uint64
	for _, f := range frames {
		if f.Sequence > accountedSeq && f.Item.Type == native.ItemTypeCopy {
			first = f.Sequence
			break
		}
	}
	carried := gapFrames(frames)
	if first == 0 {
		tail := row.r.writer.MailboxTail()
		if len(carried) != 0 || result.Gap == nil || result.Gap.Kind != native.GapKindRetention || result.Gap.FirstSeq != tail+1 {
			row.t.Errorf("%s returned no copy above accounted_seq %d (frames %v) and reported the gap %+v in its answer and a retention gap on the frames %v, want retention from the captured stream tail's next %d in its answer alone",
				what, accountedSeq, sequences(frames), result.Gap, carried, tail+1)
		}
		return
	}
	if result.Gap != nil || !slices.Equal(carried, []uint64{first}) {
		row.t.Errorf("%s reported the gap %+v in its answer and a retention gap on the frames %v, want it on the frame of its first copy above accounted_seq alone, %d (frames %v, tail %d, accounted_seq %d)",
			what, result.Gap, carried, first, sequences(frames), result.TailSeq, accountedSeq)
	}
}

type retentionRig struct {
	r             *rig
	offset        *atomic.Int64
	roleSeq       uint64
	holdUntilGone *sync.Map
}

func newRetentionRig(t *testing.T, offset time.Duration) retentionRig {
	t.Helper()
	r := newRig(t, rigConfig{})
	rr := retentionRig{r: r, offset: &atomic.Int64{}, roleSeq: r.writer.RoleCopy(catchuptest.CopyProject, "reviewer", 0), holdUntilGone: &sync.Map{}}
	rr.offset.Store(int64(offset))
	r.start("a", 0, replicaConfig{
		now: func() time.Time { return time.Now().Add(time.Duration(rr.offset.Load())) },
		hooks: catchup.Hooks{
			RetentionTTL: retentionTTL,
			ClockSkew:    new(retentionSkew),
			Captured: func(ctx context.Context, request listenerwire.CatchupQueuedRequest, _ uint64) {
				seq, ok := rr.holdUntilGone.Load(request.Request.RequestID)
				if !ok {
					return
				}
				for r.expired(ctx, seq.(uint64)) != nil {
					pause := time.NewTimer(50 * time.Millisecond)
					select {
					case <-pause.C:
					case <-ctx.Done():
						pause.Stop()
						return
					}
				}
			},
		},
		env: []string{catchup.ReadBoundSetting + "=" + retentionBound.String()},
	})
	return rr
}

func (rr retentionRig) row(t *testing.T, member int) retentionRow {
	t.Helper()
	on := rr.r.on(t)
	ctx := on.ownContext()
	return retentionRow{t: t, r: on, ctx: ctx, c: on.client(member, ctx), holdUntilGone: rr.holdUntilGone}
}

func runRetentionCase(t *testing.T, offset time.Duration, member int, run func(row retentionRow)) {
	t.Helper()
	t.Parallel()
	run(newRetentionRig(t, offset).row(t, member))
}

func retentionQuiet(row retentionRow) {
	row.mark(0)
	copied := row.copy()
	storedAt := time.Now()
	cursor := uint64(0)
	for time.Since(storedAt) < retentionTTL+2*time.Second {
		result, frames := row.read(cursor)
		row.noGap("a read of the quiet context", result, frames)
		if len(frames) > 0 {
			cursor = frames[len(frames)-1].Sequence
		}
		row.mark(cursor)
		testwait.Span(row.t, watermarkRefresh, "the quiet context reads at its own pace, as a library's heartbeat does")
	}
	row.r.gone(copied)
	result, frames := row.read(cursor)
	row.noGap("the quiet context's read after its last copy expired", result, frames)
}

func retentionInterleaved(row retentionRow) {
	row.mark(0)
	other := newContext()
	var own []uint64
	for range 3 {
		own = append(own, row.copy())
		row.r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: other, TTL: retentionCopyTTL})
	}
	result, frames := row.read(0)
	if !slices.Equal(sequences(frames), own) {
		row.t.Errorf("the read sent %v, want the context's own copies %v", sequences(frames), own)
	}
	row.noGap("a read among other mailboxes' sequences", result, frames)
}

func retentionRisenFloor(row retentionRow) {
	row.mark(0)
	var copies []uint64
	for range 3 {
		copies = append(copies, row.copy())
	}
	result, frames := row.read(copies[1])
	if !slices.Equal(sequences(frames), copies[2:]) {
		row.t.Errorf("the read from the risen floor %d sent %v, want %v", copies[1], sequences(frames), copies[2:])
	}
	row.noGap("a read whose floor excluded copies above its watermark", result, frames)
}

func retentionAway(row retentionRow) {
	mark := row.mark(0)
	testwait.Span(row.t, retentionTTL+time.Second, "the context stays away longer than the TTL: its absence is the case")
	copied := []uint64{row.copy(), row.copy()}
	result, frames := row.read(0)
	if !slices.Equal(sequences(frames), copied) {
		row.t.Errorf("the read sent %v, want the copies written on the return %v", sequences(frames), copied)
	}
	row.retentionGap("the read of a context away longer than the TTL", result, frames, mark.TailSeq)
}

func retentionAllExpired(row retentionRow) {
	mark := row.mark(0)
	var copies []uint64
	for range 2 {
		copies = append(copies, row.copy())
	}
	for _, seq := range copies {
		row.r.gone(seq)
	}
	result, frames := row.read(0)
	if len(frames) != 0 {
		row.t.Errorf("the read sent %v, want none", sequences(frames))
	}
	row.retentionGap("the read of a mailbox whose unread copies all expired", result, frames, mark.TailSeq)
}

func retentionExpiresInTheRead(row retentionRow) {
	mark := row.mark(0)
	copied := row.copy()
	// The read starts 11 seconds after the watermark, past the 6 the rule allows and before
	// the copy's 14-second TTL ends, and is held at its capture until the copy has expired.
	id := newRequestID()
	row.holdUntilGone.Store(id, copied)
	testwait.Span(row.t, 11*time.Second, "the read must start while the copy is still stored and past the watermark's bound: the time is the case")
	result, frames := row.readAs(id, 0)
	row.retentionGap("the read during which its copy expired", result, frames, mark.TailSeq)
}

// The retention watermark decides each case of the parent design's rule, on a stream with no age
// limit and per-message TTLs, with the copies' TTL, S and D shortened by test configuration, the
// watermark taken from a test-written position key, and a role copy with Nats-TTL never kept at the
// lowest sequence, so the stream's first sequence never moves past a session copy's expiry. Each
// case runs on a rig of its own, each of (a) to (f) on the servers' clock and, as (g), with the
// catch-up clock S ahead of and S behind the NATS servers, with the same answer. Each gap comes
// before the first copy the read returns above accounted_seq, on that copy's frame with first_seq
// the copy's sequence, or in the answer with L + 1 when the read returns none.
//
// (a) A quiet context that keeps reading past the TTL reads no gap.
func TestAQuietContextReadingPastTheTTLHasNoRetentionGap(t *testing.T) {
	runRetentionCase(t, 0, 0, retentionQuiet)
}

// (a) with the catch-up clock S ahead of the servers (g): no gap.
func TestAQuietContextReadingPastTheTTLHasNoRetentionGapWithTheClockSAhead(t *testing.T) {
	runRetentionCase(t, retentionSkew, 0, retentionQuiet)
}

// (a) with the catch-up clock S behind the servers (g): no gap.
func TestAQuietContextReadingPastTheTTLHasNoRetentionGapWithTheClockSBehind(t *testing.T) {
	runRetentionCase(t, -retentionSkew, 0, retentionQuiet)
}

// (b) Sequences of other mailboxes interleaved with the context's own, and (c) a copy that a rising
// floor excluded from the view, leave no gap, on the servers' clock and with the catch-up clock S
// ahead of and S behind them (g), on one rig whose replica's clock moves between the runs.
func TestOtherMailboxesSequencesAndARisenFloorLeaveNoRetentionGap(t *testing.T) {
	t.Parallel()
	rr := newRetentionRig(t, 0)
	for _, clock := range []struct {
		name   string
		offset time.Duration
	}{
		{"on the servers' clock", 0},
		{"(g) the catch-up clock S ahead of the servers", retentionSkew},
		{"(g) the catch-up clock S behind the servers", -retentionSkew},
	} {
		rr.offset.Store(int64(clock.offset))
		t.Run(clock.name, func(t *testing.T) {
			t.Run("(b) sequences of other mailboxes interleaved with its own", func(t *testing.T) {
				retentionInterleaved(rr.row(t, 1))
			})
			t.Run("(c) a copy that a rising floor excluded from the view", func(t *testing.T) {
				retentionRisenFloor(rr.row(t, 2))
			})
		})
	}
}

// (d) A context away longer than the TTL reads a gap.
func TestAContextAwayLongerThanTheTTLHasARetentionGap(t *testing.T) {
	runRetentionCase(t, 0, 0, retentionAway)
}

// (d) with the catch-up clock S ahead of the servers (g): a gap.
func TestAContextAwayLongerThanTheTTLHasARetentionGapWithTheClockSAhead(t *testing.T) {
	runRetentionCase(t, retentionSkew, 0, retentionAway)
}

// (d) with the catch-up clock S behind the servers (g): a gap.
func TestAContextAwayLongerThanTheTTLHasARetentionGapWithTheClockSBehind(t *testing.T) {
	runRetentionCase(t, -retentionSkew, 0, retentionAway)
}

// (e) A mailbox whose unread copies all expired reads a gap.
func TestAMailboxWhoseUnreadCopiesAllExpiredHasARetentionGap(t *testing.T) {
	runRetentionCase(t, 0, 1, retentionAllExpired)
}

// (e) with the catch-up clock S ahead of the servers (g): a gap.
func TestAMailboxWhoseUnreadCopiesAllExpiredHasARetentionGapWithTheClockSAhead(t *testing.T) {
	runRetentionCase(t, retentionSkew, 1, retentionAllExpired)
}

// (e) with the catch-up clock S behind the servers (g): a gap.
func TestAMailboxWhoseUnreadCopiesAllExpiredHasARetentionGapWithTheClockSBehind(t *testing.T) {
	runRetentionCase(t, -retentionSkew, 1, retentionAllExpired)
}

// (f) A copy that expires during the read leaves a gap.
func TestACopyThatExpiresDuringTheReadLeavesARetentionGap(t *testing.T) {
	runRetentionCase(t, 0, 2, retentionExpiresInTheRead)
}

// (f) with the catch-up clock S ahead of the servers (g): a gap.
func TestACopyThatExpiresDuringTheReadLeavesARetentionGapWithTheClockSAhead(t *testing.T) {
	runRetentionCase(t, retentionSkew, 2, retentionExpiresInTheRead)
}

// (f) with the catch-up clock S behind the servers (g): a gap.
func TestACopyThatExpiresDuringTheReadLeavesARetentionGapWithTheClockSBehind(t *testing.T) {
	runRetentionCase(t, -retentionSkew, 2, retentionExpiresInTheRead)
}

// The role copy kept at the stream's lowest sequence, below session copies that expired, leaves a
// gap before the later copy.
func TestAKeptRoleCopyBelowExpiredSessionCopiesLeavesARetentionGap(t *testing.T) {
	t.Parallel()
	rr := newRetentionRig(t, 0)
	row := rr.row(t, 1)
	mark := row.mark(0)
	var copies []uint64
	for range 2 {
		copies = append(copies, row.copy())
	}
	for _, seq := range copies {
		row.r.gone(seq)
	}
	later := row.copy()
	if first := row.r.streamInfo(native.MailboxStream).State.FirstSeq; first != rr.roleSeq {
		t.Fatalf("the stream's first sequence is %d, want the kept role copy's %d below the expired session copies", first, rr.roleSeq)
	}
	result, frames := row.read(0)
	if !slices.Equal(sequences(frames), []uint64{later}) {
		t.Errorf("the read sent %v, want the later copy %d", sequences(frames), later)
	}
	row.retentionGap("the read after the session copies above the role copy expired", result, frames, mark.TailSeq)
}

// (h) A restore between two reads answers stream_replaced first, then makes no numeric retention
// decision under the old identity.
func TestARestoreBetweenTwoReadsAnswersStreamReplacedAndNoRetentionDecision(t *testing.T) {
	t.Parallel()
	row := newRetentionRig(t, 0).row(t, 1)
	row.mark(0)
	restoredCopy := row.copy()
	result, frames := row.read(0)
	row.noGap("the read before the restore", result, frames)
	cursor := frames[len(frames)-1].Sequence
	before := row.mark(cursor)
	// A watermark the rule reads as long expired, under the identity before the restore: a
	// numeric decision under it would report retention.
	row.r.writer.Position(rigSession, row.ctx, native.NativePosition{
		MailboxStreamID: before.MailboxStreamID,
		MailboxSeq:      cursor,
		AccountedSeq:    before.TailSeq,
		AccountedAt:     before.TailAt.Add(-time.Hour),
	})
	row.r.writer.SetMailboxIdentity("identity-after-the-restore")
	later := row.copy()
	result, frames = row.read(cursor)
	if result.MailboxStreamID != "identity-after-the-restore" {
		t.Errorf("the read after the restore names the identity %q, want the restored stream's", result.MailboxStreamID)
	}
	if result.Gap == nil || result.Gap.Kind != native.GapKindStreamReplaced || result.Gap.FirstSeq != restoredCopy {
		t.Errorf("the read after the restore reported the gap %+v, want stream_replaced from the first copy %d", result.Gap, restoredCopy)
	}
	if !slices.Equal(sequences(frames), []uint64{restoredCopy, later}) {
		t.Errorf("the read after the restore sent %v, want every copy from the stream's first, %v", sequences(frames), []uint64{restoredCopy, later})
	}
	if carried := gapFrames(frames); len(carried) != 0 {
		t.Errorf("the read after the restore carried a retention gap on the frames %v, want none under the old identity's watermark", carried)
	}
	for _, f := range frames {
		if f.MailboxStreamID != "identity-after-the-restore" {
			t.Errorf("the frame of %d names the identity %q, want the restored stream's", f.Sequence, f.MailboxStreamID)
		}
	}
}

// A read that reports a retention gap carries it on the frame of the first copy it returns above
// accounted_seq. When the network loses that frame, the library's chain breaks at the next frame
// and it asks again from its durable cursor; the read it then gets carries the gap again on the
// frame of its own first copy above accounted_seq, so the library takes the gap before that copy.
// No other frame and no answer of the catch-up carries the gap, and each copy is taken once.
func TestARetentionGapWhoseFrameIsLostComesAgainOnTheNextRead(t *testing.T) {
	r := newRig(t, rigConfig{})
	r.start("a", 0, replicaConfig{})
	ctx := r.ownContext()
	c := r.client(1, ctx)
	tail := c.tail()
	// A watermark the rule reads as long expired, so each read reports a retention gap before the
	// first copy it returns above accounted_seq.
	r.writer.Position(rigSession, ctx, native.NativePosition{
		MailboxStreamID: tail.MailboxStreamID,
		AccountedSeq:    tail.TailSeq,
		AccountedAt:     tail.TailAt.Add(-73 * time.Hour),
	})
	var copies []uint64
	for range 3 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	var lost *native.Frame
	c.lose = func(d delivery) bool {
		if lost != nil || !d.isFrame() {
			return false
		}
		lost = &d.frame
		return true
	}
	got := c.catchUp(tail.TailSeq)
	if lost == nil || lost.Sequence != copies[0] || !slices.Equal(gapFrames([]native.Frame{*lost}), copies[:1]) {
		t.Fatalf("the network lost the frame %+v, want the first read's frame of its first copy %d, which carries the retention gap", lost, copies[0])
	}
	if !slices.Equal(got.handled, copies) {
		t.Errorf("the library took %v, want each copy once, %v", got.handled, copies)
	}
	reads := 0
	for _, attempt := range got.attempts {
		var frames []native.Frame
		for _, f := range c.framesOf(attempt, -1) {
			frames = append(frames, f.frame)
		}
		answer, _ := c.answerOf(attempt)
		if len(frames) == 0 {
			// An attempt the endpoint answered unavailable while the read before it still held the
			// context's subject sends no frame.
			continue
		}
		reads++
		if carried := gapFrames(frames); frames[0].Sequence != copies[0] || !slices.Equal(carried, copies[:1]) {
			t.Errorf("attempt %s sent %v with a retention gap on the frames %v, want it on the frame of its first copy %d alone", attempt, sequences(frames), carried, copies[0])
		}
		switch {
		case answer.Result == nil:
			t.Errorf("attempt %s, which sent frames, was refused %+v, want a result", attempt, answer.Refusal)
		case answer.Result.Gap != nil:
			t.Errorf("attempt %s was answered the gap %+v beside the frame that carried it, want none in its answer", attempt, *answer.Result.Gap)
		}
	}
	if reads != 2 {
		t.Errorf("the catch-up took %d reads that sent frames, want the read whose frame was lost and the one after it", reads)
	}
}

// A read that reaches its bound D ends: its answer says the read ended at its bound, names the
// last frame it sent and its captured tail, and its reader is deleted; the library's next read goes
// on from that last frame.
func TestAReadThatReachesItsBoundEndsAndSaysSo(t *testing.T) {
	r := newRig(t, rigConfig{})
	id := newRequestID()
	var once sync.Once
	r.start("a", 0, replicaConfig{
		hooks: catchup.Hooks{Framed: func(ctx context.Context, request listenerwire.CatchupQueuedRequest, _ uint64) {
			if request.Request.RequestID != id {
				return
			}
			once.Do(func() { <-ctx.Done() })
		}},
		env: []string{catchup.ReadBoundSetting + "=1s"},
	})
	ctx := r.ownContext()
	var copies []uint64
	for range 2 {
		copies = append(copies, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: rigSession, ContextID: ctx}))
	}
	c := r.client(1, ctx)
	c.send(own(id, 0))
	answer, at := c.answerOf(id)
	result := resultOf(t, "the read held past its bound", id, answer)
	var sent []uint64
	for _, f := range c.framesOf(id, at) {
		sent = append(sent, f.frame.Sequence)
	}
	if !result.BoundEnded || result.LastFrameSeq != copies[0] || result.TailSeq != copies[1] || !slices.Equal(sent, copies[:1]) {
		t.Errorf("the read held past its bound answered %+v after the frames %v, want bound_ended, the last frame %d and the tail %d after the first frame alone", result, sent, copies[0], copies[1])
	}
	if readers := r.readers(); len(readers) != 0 {
		t.Errorf("ENVOY_MAILBOXES still holds the consumers %v after the read ended at its bound", readers)
	}
	next := c.catchUp(result.LastFrameSeq)
	if !slices.Equal(next.handled, copies[1:]) {
		t.Errorf("the next read handled %v, want %v", next.handled, copies[1:])
	}
}
