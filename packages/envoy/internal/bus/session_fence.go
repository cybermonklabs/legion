// The fence a session's relay sets on its consumer before it restarts it or gives a lost pull's
// messages back (SessionConsumers.Fence), and the hand-over's RESET after it
// (SessionConsumers.ResetHandedOver).

package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
)

const (
	// SessionConsumerCallBound is D, the bound of one session consumer call that no client waits
	// for: cmd/listener bounds each such call by it (sessionConsumerCallTimeout), a fence's pause
	// lasts D past the time the server reports plus L, so the fence step's second read seldom has to
	// pause again (Fence), and a repair claim's delete lands within D and a margin of its send
	// (repairDeleteLands). It is a length, which a test build's bound on those calls does not
	// change.
	SessionConsumerCallBound = 5 * time.Second
	// sessionFenceReadAgain is how long the fence call of a restart that follows no lost pull waits,
	// holding nothing, before it reads the consumer again (Fence): a healthy old relay detaches its
	// pull when it hands the session over, which ends its request at the server.
	sessionFenceReadAgain = time.Second
	// sessionFenceLimit is how many fence calls of one SessionConsumers run at once (Fence); the
	// others wait their turn, as cmd/listener's relayRestartLimit holds restarts. A reconnect of a
	// listener's session-consumer connection starts one for every session it relays. On a
	// three-server embedded cluster, 5,000 calls started at once took up to 18.8 s each with no
	// bound, and up to 1.2, 1.9 and 3.3 s under 64, 256 and 1,000 at once, the last call starting
	// 80, 20 and 11 s after the first: 256 leaves the slowest call about 3 s under D and fences
	// 5,000 sessions within about 20 s.
	sessionFenceLimit = 256
	// sessionFencePoll is the first wait between the reads that wait for a pause to apply; each
	// later wait doubles, up to sessionFencePollMax.
	sessionFencePoll    = 10 * time.Millisecond
	sessionFencePollMax = 250 * time.Millisecond
)

// SessionFence is what a fence call (Fence) read of a session's consumer, which the calls the relay
// makes after it take: its restart (RestartAtFloor) and the hand-over's RESET
// (ResetHandedOver). The zero SessionFence is no fence call.
type SessionFence struct {
	sessionID string
	// name is the consumer the call read; "" where the session had none.
	name string
	// last is the call's last read of the consumer: its first, its second where it read again, or
	// the fence step's last; nil where the session had no consumer.
	last *jetstream.ConsumerInfo
	// until is the pause end the fence step last confirmed; zero where no fence step ran.
	until time.Time
}

// Fenced reports whether the call paused the consumer: a fence step ran and the server confirmed
// its pause.
func (f SessionFence) Fenced() bool { return !f.until.IsZero() }

// CallBound bounds one stage of a call that runs several, each under a deadline of its own: the
// caller's bound of one consumer call, armed on its own clock.
type CallBound func(context.Context) (context.Context, context.CancelFunc)

// Fence is the fence call of sessionID's consumer, which a relay makes before it takes the
// session's lock and a restart turn, and a hand-over of a lost pull before its RESET: it holds off
// every pull request that waits on the consumer when its pause applies, so no message goes to a
// request a lost connection left at the server, while nothing is deleted and no live request of
// another relay is ended. A pull request carries an expiry no longer than L (MaxRequestExpires,
// applySettings), and a paused consumer selects no new delivery, so a pause that lasts L past its
// application ends every such request with no message selected after it applied. A delivery the
// consumer selected before the pause applied can still leave after the read that reports paused;
// that read counts it as awaiting an ack, and the RESET that follows it gives it back
// (RestartAtFloor, ResetHandedOver). The relay never resumes a consumer: the server ends the
// pause.
//
// The call reads the consumer's info first; listed, when not nil, is that read where it names the
// consumer (a burst's listing, ListSessionConsumers), and costs no call. Where the read reports no
// waiting pull request the call ends there. Where readAgain is set, as on each restart that does
// not follow a lost pull, it waits sessionFenceReadAgain, holding nothing, reads again, and ends
// there where no request still waits. It then runs the fence step under a bound of its own:
//
//  1. Its last read, ts its server time.
//  2. A pause until the later of the pause end the read reports and ts + L + D
//     (SessionConsumerCallBound): ts is the server's clock, which the server compares the pause with.
//  3. Reads until the info reports paused with an end no earlier than that time. Only the
//     consumer's leader answers such a read, and the server answers a pause before it applies it
//     in a cluster.
//  4. A read after that, which covers a request that arrived between the first read and the
//     pause. Where its ts + L is later than the pause end it reports, a pause until then,
//     confirmed as in step 3.
//
// A step runs even where a fence stands, and only extends it. bound arms each stage's deadline: the
// first read, the second, and the whole fence step. A session with no consumer is no error: the
// call answers a SessionFence that read none, and the restart after it says so. The call returns
// the error of a read, a pause or a wait that failed, a pause the server refused or did not
// confirm within its bound among them, which writes gap 4's line (fenceGapOf); a refusal under the
// grant is ErrConsumerNotGranted, as every consumer call's is.
//
// At most sessionFenceLimit calls run at once; a call waits its turn under ctx, holding nothing.
func (s *SessionConsumers) Fence(ctx context.Context, sessionID string, listed *jetstream.ConsumerInfo, readAgain bool, bound CallBound) (SessionFence, error) {
	select {
	case s.fences <- struct{}{}:
	case <-ctx.Done():
		return SessionFence{}, fmt.Errorf("bus: the fence call of session %s waited for its turn: %w", sessionID, context.Cause(ctx))
	}
	defer func() { <-s.fences }()
	fence := SessionFence{sessionID: sessionID}
	readCtx, cancel := bound(ctx)
	name, first, err := s.fenceTarget(readCtx, sessionID, listed)
	cancel()
	if errors.Is(err, ErrSessionConsumerNotFound) {
		return fence, nil
	}
	if err != nil {
		return fence, err
	}
	fence.name, fence.last = name, first
	if first.NumWaiting == 0 {
		return fence, nil
	}
	if readAgain {
		if err := fenceWait(ctx, sessionFenceReadAgain); err != nil {
			return fence, err
		}
		readCtx, cancel := bound(ctx)
		again, err := s.info(readCtx, name)
		cancel()
		if errors.Is(err, ErrSessionConsumerNotFound) {
			return SessionFence{sessionID: sessionID}, nil
		}
		if err != nil {
			return fence, err
		}
		fence.last = again
		if again.NumWaiting == 0 {
			return fence, nil
		}
	}
	stepCtx, cancel := bound(ctx)
	defer cancel()
	return s.fenceStep(stepCtx, fence)
}

// fenceTarget is the consumer a fence call of sessionID reads, and its first read of it: listed
// where it names that consumer, else a read of its own. In the fresh mode the consumer is the
// session's current as its record names it, resolved with no consumer read (Names.Resolve), and a
// current that is not the session's own is refused (fenceOwns). A session with no consumer is
// ErrSessionConsumerNotFound.
func (s *SessionConsumers) fenceTarget(ctx context.Context, sessionID string, listed *jetstream.ConsumerInfo) (string, *jetstream.ConsumerInfo, error) {
	var name string
	if s.fresh != nil {
		if err := consumernames.CheckKey(sessionID); err != nil {
			return "", nil, s.freshAnswer(sessionID, err)
		}
		sel, err := s.fresh.names.Resolve(ctx, sessionID)
		if err := s.freshAnswer(sessionID, err); err != nil {
			return "", nil, err
		}
		if sel.Record.Current == "" {
			return "", nil, fmt.Errorf("%w: session %s", ErrSessionConsumerNotFound, sessionID)
		}
		name = sel.Record.Current
	} else {
		var err error
		if name, err = sessionConsumerNameOf(sessionID); err != nil {
			return "", nil, err
		}
	}
	if listed != nil && listed.Name == name {
		return name, listed, s.fenceOwns(sessionID, listed)
	}
	info, err := s.info(ctx, name)
	if err == nil {
		err = s.fenceOwns(sessionID, info)
	}
	return name, info, err
}

// fenceOwns refuses, in the fresh mode, info, the consumer the session's record names, unless it
// is the session's own (consumernames.OwnsFamily), and logs its name. The refusal goes through
// freshAnswer, so SelectionHealth names the session's key until a fence call finds its record
// naming its own consumer again. The record is the only source of that name, the record fence
// judges only its prefix, which every session shares, and the grant reaches every consumer of the
// stream, so a record naming another session's consumer, or one of no session's, would have the
// fence pause it and the hand-over reset it.
func (s *SessionConsumers) fenceOwns(sessionID string, info *jetstream.ConsumerInfo) error {
	if s.fresh == nil {
		return nil
	}
	if err := consumernames.OwnsFamily(consumernames.SessionFamily, sessionID, info); err != nil {
		s.logger.Warn("bus: the fence of a session refused a consumer its record names that is not the session's own; nothing is sent to it",
			slog.String("session_id", sessionID), slog.String("consumer", info.Name), slog.String("error", err.Error()))
		return s.freshAnswer(sessionID, err)
	}
	return nil
}

// fenceStep is the fence step of Fence on fence's last read: the pause, its confirmation, the read
// after it, and the pause that read may need.
func (s *SessionConsumers) fenceStep(ctx context.Context, fence SessionFence) (SessionFence, error) {
	first := fence.last
	until := later(pauseEnd(first), first.TimeStamp.Add(s.pullExpires+SessionConsumerCallBound))
	confirmed, err := s.pauseConfirmed(ctx, fence, until)
	if err != nil {
		return fence, err
	}
	fence.until, fence.last = until, confirmed
	again, err := s.info(ctx, fence.name)
	if err != nil {
		return fence, err
	}
	s.noteShortened(fence, again)
	fence.last = again
	if end := again.TimeStamp.Add(s.pullExpires); end.After(pauseEnd(again)) {
		confirmed, err := s.pauseConfirmed(ctx, fence, end)
		if err != nil {
			return fence, err
		}
		fence.until, fence.last = end, confirmed
	}
	return fence, nil
}

// pauseConfirmed pauses fence's consumer until until, and reads its info until it reports paused
// with an end no earlier than until, which it returns. A pause the server refused, and one ctx
// ended before a read confirmed it, return the error and write gap 4's line (fenceGapOf).
func (s *SessionConsumers) pauseConfirmed(ctx context.Context, fence SessionFence, until time.Time) (*jetstream.ConsumerInfo, error) {
	if err := s.pause(ctx, fence.name, until); err != nil {
		s.fenceGapOf(fence.sessionID, fence.name, "pause", err)
		return nil, err
	}
	for wait := sessionFencePoll; ; wait = min(2*wait, sessionFencePollMax) {
		info, err := s.info(ctx, fence.name)
		if err != nil {
			s.fenceGapOf(fence.sessionID, fence.name, "confirm the pause", err)
			return nil, err
		}
		if info.Paused && !pauseEnd(info).Before(until) {
			return info, nil
		}
		if err := fenceWait(ctx, wait); err != nil {
			err = fmt.Errorf("bus: the pause of session consumer %s until %s was not confirmed: %w", fence.name, until.UTC().Format(time.RFC3339Nano), err)
			s.fenceGapOf(fence.sessionID, fence.name, "confirm the pause", err)
			return nil, err
		}
	}
}

// ResetHandedOver gives back by a RESET what a hand-over's lost pull held, once its fence call
// (Fence) read the consumer, and reports whether it sent one. It decides on that call's last read:
// a RESET with no sequence where the read reports messages awaiting an ack, which sends again from
// the server's ack floor plus one, in stream order, each message with a delivery count of 1: the
// frames the relay published, what the pull held unread, what the lost request took, and a
// delivery the consumer selected before the fence's pause applied. A read that reports none, or a
// session with no consumer, sends nothing. It takes the place of the hand-over's naks, which find
// nothing awaiting an ack after it; behind a fence, nothing it gives back reaches a request that
// waited when the pause applied.
//
// The RESET's answer carries the consumer's info, which decides two of the listener's lines at no
// extra call: gap 1's, when it reports more waiting requests than the fence call's last read did,
// and gap 2's, when it reports a pause end earlier than the one the fence step confirmed. A RESET
// that fails writes gap 4's line and returns its error, and the hand-over then naks what it held.
func (s *SessionConsumers) ResetHandedOver(ctx context.Context, fence SessionFence) (bool, error) {
	if fence.last == nil || fence.last.NumAckPending == 0 {
		return false, nil
	}
	info, _, err := s.reset(ctx, fence.sessionID, fence.name)
	if err != nil {
		return false, err
	}
	if info.NumWaiting > fence.last.NumWaiting {
		s.noteGap1(fence, gapStepHandOver, info)
	}
	s.noteShortened(fence, info)
	return true, nil
}

// noteAfterFence writes, for a restart's read under the session's lock of consumer name, info, the
// lines fence decides (RestartAtFloor): gap 1's, when info reports more waiting requests than
// the fence call's last read did, or a delivered stream sequence past that read's; and gap 2's
// (noteShortened). A zero fence, or one of another consumer, decides neither.
func (s *SessionConsumers) noteAfterFence(fence SessionFence, name string, info *jetstream.ConsumerInfo) {
	if fence.last == nil || fence.name != name {
		return
	}
	if info.NumWaiting > fence.last.NumWaiting || info.Delivered.Stream > fence.last.Delivered.Stream {
		s.noteGap1(fence, gapStepRestart, info)
	}
	s.noteShortened(fence, info)
}

// The steps after a fence call that write gap 1's line (noteGap1).
const (
	gapStepHandOver = "hand-over"
	gapStepRestart  = "restart"
)

// noteGap1 writes gap 1's line: info, the read step made after fence's last read, reports a pull
// request that reached the consumer after that read, so no fence step held it off. A restart's
// line also names both reads' delivered stream sequences, which its check compares.
func (s *SessionConsumers) noteGap1(fence SessionFence, step string, info *jetstream.ConsumerInfo) {
	attributes := []any{slog.String("session_id", fence.sessionID), slog.String("consumer", fence.name), slog.Int("gap", 1),
		slog.String("step", step), slog.Int("fence_num_waiting", fence.last.NumWaiting), slog.Int("num_waiting", info.NumWaiting)}
	if step == gapStepRestart {
		attributes = append(attributes, slog.Uint64("fence_delivered_stream", fence.last.Delivered.Stream), slog.Uint64("delivered_stream", info.Delivered.Stream))
	}
	s.logger.Warn("session consumer fence gap 1: a pull request reached the consumer after the fence call's last read, so no fence step held it off", attributes...)
}

// noteShortened writes gap 2's line when info, a read after fence's confirmed pause, reports a
// pause end earlier than the one the step confirmed: the server answers a pause before it applies
// it, so two relays that pause one consumer within one proposal's time can shorten each other's
// fence.
func (s *SessionConsumers) noteShortened(fence SessionFence, info *jetstream.ConsumerInfo) {
	if fence.until.IsZero() || !pauseEnd(info).Before(fence.until) {
		return
	}
	s.logger.Warn("session consumer fence gap 2: a read after a confirmed pause reports an earlier pause end",
		slog.String("session_id", fence.sessionID), slog.String("consumer", fence.name), slog.Int("gap", 2),
		slog.Time("confirmed_until", fence.until), slog.Time("pause_until", pauseEnd(info)))
}

// fenceGapOf writes gap 4's line: a pause or a RESET of consumer name of sessionID refused or not
// confirmed in time, which step names, with err.
func (s *SessionConsumers) fenceGapOf(sessionID, name, step string, err error) {
	s.logger.Warn("session consumer fence gap 4: a pause or a reset of the consumer was refused or not confirmed in time",
		slog.String("session_id", sessionID), slog.String("consumer", name), slog.Int("gap", 4),
		slog.String("step", step), slog.String("error", err.Error()))
}

// SetPauseHold makes every pause a fence sends answer at once, as the server answers it, and
// reach the server only once hold(consumer name) returns, as a cluster's meta leader answers a
// pause before the proposal that applies it; nil removes it. It is a seam for tests, which hold the
// apply of a pause while the fence goes on; nothing else sets it.
func (s *SessionConsumers) SetPauseHold(hold func(consumer string)) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.pauseHold = hold
}

// pause pauses consumer name until until ($JS.API.CONSUMER.PAUSE). The server's refusal is its
// error, naming the consumer.
func (s *SessionConsumers) pause(ctx context.Context, name string, until time.Time) error {
	s.pendingMu.Lock()
	hold := s.pauseHold
	s.pendingMu.Unlock()
	if hold != nil {
		go func() {
			hold(name)
			_ = s.client.pauseConsumer(context.WithoutCancel(ctx), name, until)
		}()
		return nil
	}
	return s.client.pauseConsumer(ctx, name, until)
}

// pauseConsumer sends the pause of consumer name until until.
func (c *Client) pauseConsumer(ctx context.Context, name string, until time.Time) error {
	request := struct {
		PauseUntil time.Time `json:"pause_until"`
	}{until.UTC()}
	var response struct {
		Error *jetstream.APIError `json:"error"`
	}
	if err := c.consumerRequest(ctx, consumerAPI("PAUSE", name), request, &response); err != nil {
		return err
	}
	if response.Error != nil {
		return fmt.Errorf("bus: pause session consumer %s: %w", name, response.Error)
	}
	return nil
}

// reset resets consumer name of sessionID to its ack floor, a RESET with no sequence
// ($JS.API.CONSUMER.RESET), and answers the consumer's info as the RESET left it and the sequence
// it delivers from next, the server's ack floor plus one. A RESET that fails writes gap 4's line
// (fenceGapOf); the server's refusal is its error, naming the consumer.
func (s *SessionConsumers) reset(ctx context.Context, sessionID, name string) (*jetstream.ConsumerInfo, uint64, error) {
	var response struct {
		jetstream.ConsumerInfo
		ResetSeq uint64              `json:"reset_seq"`
		Error    *jetstream.APIError `json:"error"`
	}
	s.pendingMu.Lock()
	fault := s.resetFault
	s.pendingMu.Unlock()
	var err error
	if fault != nil {
		err = fault(name)
	}
	if err == nil {
		err = s.client.consumerRequest(ctx, consumerAPI("RESET", name), nil, &response)
	}
	if err == nil && response.Error != nil {
		err = fmt.Errorf("bus: reset session consumer %s: %w", name, response.Error)
	}
	if err != nil {
		s.fenceGapOf(sessionID, name, "reset", err)
		return nil, 0, err
	}
	return &response.ConsumerInfo, response.ResetSeq, nil
}

// pauseEnd is the pause end info reports, its PauseUntil; zero where it reports none.
func pauseEnd(info *jetstream.ConsumerInfo) time.Time {
	if info.Config.PauseUntil == nil {
		return time.Time{}
	}
	return *info.Config.PauseUntil
}

// later is the later of a and b.
func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// fenceWait waits d on the wall clock, or until ctx ends, whose cause it then returns: the fence's
// waits are for the server and for another relay's detach, which no clock of a test moves.
func fenceWait(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}
