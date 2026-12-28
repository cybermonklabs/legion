package cistore

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriteUnderACallersLockAnswersWhileAReconnectsHandshakeIsHeld(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "52", "5252525252525252525252525252525252525252"}
	ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	for _, row := range []struct {
		name  string
		write func(ctx context.Context, w *Writer, stream int64) error
	}{
		{"the workflow runs", func(ctx context.Context, w *Writer, _ int64) error {
			_, err := w.RecordWorkflowRuns(ctx, ciHead, nil, []string{"900"})
			return err
		}},
		{"the check runs", func(ctx context.Context, w *Writer, _ int64) error {
			_, err := w.RecordHeadRuns(ctx, ciHead, []contracts.CIObservation{h.check("check-0", 801, "completed", "success", "2026-09-24T01:00:00Z")})
			return err
		}},
		{"the verify answer", func(ctx context.Context, w *Writer, stream int64) error {
			_, err := w.MarkVerified(ctx, ciHead, 1, stream)
			return err
		}},
		{"the stop of a verify episode", func(ctx context.Context, w *Writer, stream int64) error {
			_, _, err := w.RetireVerify(ctx, contracts.CIVerifyRequest{Head: ciHead, Revision: 1, Episode: 1, ClaimID: "claim", Stream: stream})
			return err
		}},
		{"the record's swap in that stop", func(ctx context.Context, w *Writer, _ int64) error {
			_, _, _, err := w.casHead(ctx, w.store.kv(), ciHead, func(*State) (bool, error) { return true, nil })
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			direct, closeDirect := connectNATS(t)
			t.Cleanup(closeDirect)
			openStore(t, direct)
			hold := testnats.StartHandshakeHold(t, serverURL(t))
			client := bustest.HeldClient(t, hold.URL())
			t.Cleanup(hold.Release)
			conn := client.Connection()
			testnats.OwnConnectTimeout(t, conn)
			w := dispatchWriter(t, conn)
			stream := streamOf(t, w)
			onStandingFake(w.store)
			testwait.Receive(t, "a reconnect's handshake to reach the hold", hold.Hold())

			ctx, cancel := context.WithTimeout(bus.WithLockHeld(context.Background()), time.Hour)
			t.Cleanup(cancel)
			answered := make(chan error, 1)
			go func() { answered <- row.write(ctx, w, stream) }()
			err := testwait.Receive(t, "the write of "+row.name+" to answer while the handshake holds nats.go's lock", answered)
			testnats.RequireLockHeld(t, conn)
			requireLost(t, "a write of "+row.name+" under its caller's lock during a held handshake", err)
		})
	}
}

func TestAWholeListingUnderACallersLockAnswersTheLossOfItsReadOfOtherSpellings(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "53", "5353535353535353535353535353535353535353"}
	r := newCILossRig(t)
	w := dispatchWriter(t, r.conn)
	onStandingFake(w.store)
	ctx, cancel := context.WithTimeout(bus.WithLockHeld(context.Background()), time.Hour)
	t.Cleanup(cancel)
	requireLost(t, "a whole listing whose read of the head's other spellings the drop lost", r.lose(t, "$JS.API.CONSUMER.CREATE.KV_"+bus.CIStateBucket, func() error {
		_, err := w.RecordHeadRuns(ctx, contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha},
			[]contracts.CIObservation{h.check("check-0", 801, "completed", "success", "2026-09-24T01:00:00Z")})
		return err
	}))
	if st := getState(t, r.store, h.owner, h.repo, h.number, h.sha); st.Checks["check-0"].Conclusion != "success" {
		t.Fatalf("the head's own record is %+v, want check-0, written before the read that the drop lost", st)
	}
}

func TestAHeadReadIsNotHeldByAnotherThatOpensTheBucket(t *testing.T) {
	t.Parallel()
	direct, closeDirect := connectNATS(t)
	t.Cleanup(closeDirect)
	openStore(t, direct)
	hold := testnats.StartReplyHold(t, serverURL(t))
	t.Cleanup(hold.Restore)
	reader := NewClientReader(bustest.HeldClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond)), WithReaderClock(clocktest.TimeoutsAtGiveUp(t, clock.Real())))
	read := func() (opening <-chan struct{}, answered chan error) {
		opening, answered = hold.Hold(ciStreamRead).Withheld(), make(chan error, 1)
		go func() {
			_, _, err := reader.Head(testwait.Context(t), "example-org", "example-repo", "54", "5454545454545454545454545454545454545454")
			answered <- err
		}()
		return opening, answered
	}

	opening, first := read()
	testwait.Receive(t, "the first head read to open the bucket", opening)
	opening, second := read()
	testwait.Receive(t, "the second head read to open the bucket while the first one's open waits for its reply", opening)
	hold.Cut()
	for _, answered := range []chan error{first, second} {
		requireLost(t, "a head read whose open of the bucket the drop lost", testwait.Receive(t, "a head read to answer the loss of its open", answered))
	}
}

type endsWithItsAnswer struct {
	context.Context
	ended chan struct{}
	over  bool
}

func (c *endsWithItsAnswer) Done() <-chan struct{} {
	synctest.Wait()
	c.over = true
	return c.ended
}

func (c *endsWithItsAnswer) Err() error {
	if c.over {
		return context.DeadlineExceeded
	}
	return nil
}

func TestAnAnswerThatCameByItsContextsEndIsTaken(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		answer, want error
	}{
		{"the loss of its connection", bus.ErrRequestLostWithConnection, bus.ErrRequestLostWithConnection},
		{"no more than the context's end", context.DeadlineExceeded, errKVUnanswered},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ended := make(chan struct{})
				close(ended)
				for range 64 {
					ctx := &endsWithItsAnswer{Context: t.Context(), ended: ended}
					if _, err := kvCall(ctx, logging.New("test"), nil, func() (struct{}, error) { return struct{}{}, row.answer }); !errors.Is(err, row.want) {
						t.Fatalf("a call whose answer, %s, was there as its context ended = %v, want %v", row.name, err, row.want)
					}
				}
			})
		})
	}
}
