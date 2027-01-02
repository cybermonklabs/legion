//go:build linux

package executor

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// rightWatch records the launch right of one call: the attempt the log granted, and the row as it
// stood when the call's tool_result was sent to the log.
type rightWatch struct {
	mu       sync.Mutex
	attempt  uuid.UUID
	atResult []sessionlog.LaunchRight
}

func watchRight(t *testing.T, r *rig, call string) *rightWatch {
	t.Helper()
	ctx := testwait.Context(t)
	w := &rightWatch{}
	r.log.setAfterConsume(func(attempt uuid.UUID) {
		// The first right a Run consumes may be its generation's reaper's; only the call's own
		// right is watched.
		right, err := r.log.PG.LaunchRight(ctx, r.sid, attempt)
		if err != nil || right.Kind != "call" || right.CallID != call {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.attempt == uuid.Nil {
			w.attempt = attempt
		}
	})
	r.log.setBeforeResult(func(sid uuid.UUID, c string) {
		if sid != r.sid || c != call {
			return
		}
		attempt := w.granted()
		right, err := r.log.PG.LaunchRight(ctx, sid, attempt)
		if err != nil {
			t.Errorf("read the right %s as the result of %s was sent: %v", attempt, call, err)
		}
		w.mu.Lock()
		w.atResult = append(w.atResult, right)
		w.mu.Unlock()
	})
	return w
}

func (w *rightWatch) granted() uuid.UUID {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.attempt
}

func (w *rightWatch) seen() []sessionlog.LaunchRight {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]sessionlog.LaunchRight(nil), w.atResult...)
}

// refuseCallHandoffs makes the log refuse a call's handoff as answer(n) says, n counting from 1.
func refuseCallHandoffs(r *rig, answer func(n int32) error) *atomic.Int32 {
	var asked atomic.Int32
	r.log.setFailClose(func(reason, detail string) error {
		if reason != "handoff" || !strings.HasPrefix(detail, "call ") {
			return nil
		}
		return answer(asked.Add(1))
	})
	return &asked
}

var errHandoffRefused = errors.New("test: the log does not take this handoff")

// No result of a call reaches the log while this incarnation still holds the call's launch right
// open. The handoff Run makes is refused, or slower than closeTimeout with its commit never heard
// of, so the right is still consumed when the tool exits; the follower settles it before it sends
// the result. The right is read at the moment the result is sent, through either result door.
//
// Control: the third case is the same executor with the follower's settle turned off. Its result is
// sent while the right is still consumed, and the assertion the first two cases pass sees it.
func TestAResultIsSentOnlyOnceItsRightIsHandedOff(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		answer  func(n int32) error
		control bool
		asked   int32
	}{
		{name: "a_handoff_refused_twice", asked: 3, answer: func(n int32) error {
			if n <= 2 {
				return errHandoffRefused
			}
			return nil
		}},
		{name: "a_handoff_slower_than_close_timeout", asked: 2, answer: func(n int32) error {
			if n == 1 {
				return errHandoffRefused
			}
			return errLostAfterCommit
		}},
		{name: "control_without_the_settle", control: true, answer: func(int32) error { return errHandoffRefused }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			ctx := testwait.Context(t)
			r.e.skipResultSettle = tc.control
			w := watchRight(t, r, "one")
			asked := refuseCallHandoffs(r, tc.answer)

			r.run("one", `true`)
			if res := r.result("one"); res.Status != event.StatusOK {
				t.Fatalf("the tool did not run: %+v", res)
			}
			seen := w.seen()
			if len(seen) != 1 {
				t.Fatalf("the right was read at %d result sends; want one", len(seen))
			}
			if tc.control {
				if seen[0].State != "consumed" {
					t.Fatalf("without the settle the right read %s/%q as the result was sent; want it consumed, or this control shows nothing", seen[0].State, seen[0].ClosedReason)
				}
				return
			}
			if seen[0].State != "closed" || seen[0].ClosedReason != "handoff" {
				t.Fatalf("the right read %s/%q as the result was sent; want closed/handoff first", seen[0].State, seen[0].ClosedReason)
			}
			if n := asked.Load(); n != tc.asked {
				t.Fatalf("the log was asked for %d handoffs; want %d, the refusals and then the one it took", n, tc.asked)
			}
			s, err := r.e.settleRight(ctx, r.sid, w.granted())
			if err != nil || s.Outcome != RightHandedOff {
				t.Fatalf("settleRight answered %+v, %v; want RightHandedOff", s, err)
			}
			if s.Right.Kind != "call" || s.Right.CallID != "one" || s.Right.Epoch != r.epoch || s.Right.Seq == 0 {
				t.Fatalf("settleRight read the row %+v; want call one reserved at epoch %d", s.Right, r.epoch)
			}
			if n := asked.Load(); n != tc.asked {
				t.Fatalf("settleRight of a closed right asked the log for a handoff: %d asks, want %d", n, tc.asked)
			}
			if kept := keptCloses(r); kept != 0 {
				t.Fatalf("the executor still keeps %d closes after the right was handed off", kept)
			}
		})
	}
}

// settleRight answers from the log's row. A session with no right for the attempt is ErrNoRight.
// A right another incarnation holds open is ErrRightHeldElsewhere at once, with no close tried,
// and the follower the replacement resumes still sends the call's normal result.
func TestSettleRightClosesOnlyARightThisIncarnationHolds(t *testing.T) {
	t.Parallel()
	t.Run("no_right", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		if _, err := r.e.settleRight(testwait.Context(t), r.sid, uuid.New()); !errors.Is(err, ErrNoRight) {
			t.Fatalf("settleRight of an attempt the log never granted answered %v; want ErrNoRight", err)
		}
	})
	t.Run("a_restart_between_the_release_and_the_handoff", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		ctx := testwait.Context(t)
		w := watchRight(t, r, "one")
		asked := refuseCallHandoffs(r, func(int32) error { return errHandoffRefused })

		r.run("one", `true`)
		testwait.Eventually(t, "the tool of call one to exit", func() bool {
			rec, err := toolwrap.ReadRecord(recordPath(r.dir, r.sid, "one"))
			return err == nil && rec != nil && rec.State == toolwrap.StateExited
		})
		// The hold: the earlier incarnation's right is open, so its follower sends no result.
		if testwait.Holds(time.Second, testwait.Poll, func() bool {
			_, _, ok := r.log.result(t, r.sid, "one")
			return ok
		}) {
			t.Fatal("the result of call one was sent while its right was still open")
		}
		prior := r.e.incarnation
		_ = r.e.Close()
		r.e = r.open()
		if r.e.incarnation == prior {
			t.Fatalf("the replacement runs as incarnation %s, the same as before; this case needs a new one", prior)
		}
		before := asked.Load()
		s, err := r.e.settleRight(ctx, r.sid, w.granted())
		if !errors.Is(err, ErrRightHeldElsewhere) || s.Right.State != "consumed" || s.Right.Incarnation.String() != prior {
			t.Fatalf("settleRight of the earlier incarnation's right answered %+v, %v; want ErrRightHeldElsewhere with the consumed row", s, err)
		}
		if n := asked.Load(); n != before {
			t.Fatalf("settleRight tried %d closes of a right another incarnation holds", n-before)
		}
		if _, err := r.e.Reconcile(ctx, command.Reconcile{Session: r.sid, Epoch: r.epoch}); err != nil {
			t.Fatalf("Reconcile: %v", err)
		}
		if res := r.result("one"); res.Status != event.StatusOK {
			t.Fatalf("the replacement sent %+v for call one; want its normal result", res)
		}
	})
}

// settleRight ends with its caller's context, the close it is trying included: a caller that gives
// up mid-close is answered ErrRightOpen at once, the right stays consumed in the log, and the close
// is kept again, so a later settle still hands the right off.
//
// The handoff Run makes is refused, and the follower's settle is off, so the result is sent and
// the right is left consumed with its close kept. The settle's own handoff then answers nothing
// until its context ends.
//
// Control: the detached close settleRight used before, tryClose, holds the same cancelled caller
// for closeTimeout, which the bound on the first case catches.
func TestSettleRightEndsWithItsContext(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		detached bool
	}{
		{name: "a_cancel_mid_close"},
		{name: "control_a_detached_close", detached: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t)
			r.e.skipResultSettle = true
			w := watchRight(t, r, "one")
			asked := refuseCallHandoffs(r, func(n int32) error {
				if n == 1 {
					return errHandoffRefused
				}
				return errBlockUntilDone
			})

			r.run("one", `true`)
			if res := r.result("one"); res.Status != event.StatusOK {
				t.Fatalf("the tool did not run: %+v", res)
			}
			attempt := w.granted()
			incarnation := uuid.MustParse(r.e.incarnation)
			if state := openTicketState(t, r, incarnation, attempt); state != "consumed" {
				t.Fatalf("the right of call one is %q after its handoff was refused; want consumed", state)
			}
			if kept := keptCloses(r); kept != 1 {
				t.Fatalf("the executor keeps %d closes after the refused handoff; want 1", kept)
			}

			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			time.AfterFunc(200*time.Millisecond, cancel)
			start := time.Now()
			var err error
			if tc.detached {
				c, ok := r.e.closes.takeAttempt(r.sid, attempt)
				if !ok {
					t.Fatal("the close of call one is not kept")
				}
				err = r.e.tryClose(ctx, c)
				r.e.closes.keep(c)
			} else {
				var s RightSettlement
				s, err = r.e.settleRight(ctx, r.sid, attempt)
				if s.Right.State != "consumed" {
					t.Fatalf("settleRight read the right as %+v; want it consumed", s.Right)
				}
			}
			elapsed := time.Since(start)
			if tc.detached {
				if elapsed < closeTimeout {
					t.Fatalf("the detached close returned after %s, before closeTimeout %s (%v); this control shows nothing", elapsed, closeTimeout, err)
				}
				return
			}
			if !errors.Is(err, ErrRightOpen) {
				t.Fatalf("settleRight with its context cancelled mid-close answered %v; want ErrRightOpen", err)
			}
			if elapsed >= closeTimeout/2 {
				t.Fatalf("settleRight returned %s after its caller gave up at 200ms; want it at once", elapsed)
			}
			if n := asked.Load(); n != 2 {
				t.Fatalf("the log was asked for %d handoffs; want 2, the refused release and the settle's", n)
			}
			if state := openTicketState(t, r, incarnation, attempt); state != "consumed" {
				t.Fatalf("the right is %q after the cancelled settle; want still consumed", state)
			}
			if kept := keptCloses(r); kept != 1 {
				t.Fatalf("the executor keeps %d closes after the cancelled settle; want the close kept again", kept)
			}

			// The kept close still settles the right once the log answers.
			r.log.setFailClose(nil)
			s, err := r.e.settleRight(testwait.Context(t), r.sid, attempt)
			if err != nil || s.Outcome != RightHandedOff {
				t.Fatalf("settleRight after the log answers again: %+v, %v; want RightHandedOff", s, err)
			}
			if kept := keptCloses(r); kept != 0 {
				t.Fatalf("the executor still keeps %d closes after the handoff", kept)
			}
		})
	}
}
