package bus

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func leavePullRequestWaiting(t *testing.T, owner *Client, consumers *SessionConsumers, consumer string) {
	t.Helper()
	conn := owner.Connection()
	inbox := conn.NewInbox()
	sub, err := conn.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("subscribe the pull's inbox: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	if err := conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+Stream+"."+consumer, inbox, []byte(`{"batch":1}`)); err != nil {
		t.Fatalf("send the pull request: %v", err)
	}
	waitUntil(t, "the pull request to wait on the consumer", func() (bool, string) {
		info, err := consumers.info(testwait.Context(t), consumer)
		if err != nil {
			return false, err.Error()
		}
		return info.NumWaiting == 1, fmt.Sprintf("%d wait", info.NumWaiting)
	})
}

func leaveMessageUnacked(t *testing.T, r *twoSessions) {
	t.Helper()
	publishStored(t, r.owner, r.first.agent, "not acked")
	pull := pullSessionNamed(t, r.listener, r.first.id, r.first.consumer)
	next(t, pull)
	pull.Stop()
	waitForAckPending(t, r.listener, r.first.id, 1)
}

func TestAConsumerMadeAfterALossGetsNoAckedMessageAgainWhenARestartMakesItAgain(t *testing.T) {
	t.Parallel()
	const added = "notifications.team.two-skips-added"
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, tc := range []struct {
			name    string
			restart func(t *testing.T, r *twoSessions) (SessionConsumerStart, error)
		}{
			{"a pull request waits", func(t *testing.T, r *twoSessions) (SessionConsumerStart, error) {
				t.Helper()
				leavePullRequestWaiting(t, r.owner, r.listener, r.first.consumer)
				return r.listener.RestartAtFloorDroppingRequests(testwait.Context(t), r.first.id, []string{r.first.agent})
			}},
			{"its filter changed", func(t *testing.T, r *twoSessions) (SessionConsumerStart, error) {
				t.Helper()
				leaveMessageUnacked(t, r)
				return r.listener.RestartAtFloor(testwait.Context(t), r.first.id, []string{r.first.agent, added})
			}},
			{"the server lost it", func(t *testing.T, r *twoSessions) (SessionConsumerStart, error) {
				t.Helper()
				r.listener.SetUpdateFault(func(string) error { return jetstream.ErrConsumerDoesNotExist })
				defer r.listener.SetUpdateFault(nil)
				return r.listener.RestartAtFloor(testwait.Context(t), r.first.id, []string{r.first.agent, added})
			}},
		} {
			t.Run(string(mode)+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				srv, uri := testnats.Start(t)
				r := startTwoSessions(t, uri, mode)
				r.loseEveryMessage(t, srv)
				after := r.startRelay(t, r.listener)
				if known := r.listener.carriedLosses(); !after.Created || after.StartSeq != 1 || len(known) != 1 {
					t.Fatalf("set-up: the restart after the loss = %+v, the listener knows the losses %v; want the consumer made again at the first message after the one loss", after, known)
				}
				r.first.consumer = after.Name
				pull := pullSessionNamed(t, r.listener, r.first.id, r.first.consumer)
				var acked []uint64
				for _, seq := range []uint64{1, 3} {
					if err := requireNext(t, pull, seq, "a message stored after the loss").Ack(); err != nil {
						t.Fatalf("ack %d: %v", seq, err)
					}
					acked = append(acked, seq)
				}
				pull.Stop()
				acked = append(acked, r.catchUp(t)...)
				start, err := tc.restart(t, r)
				if err != nil || !start.Created {
					t.Fatalf("set-up: the restart = %+v, %v; want the consumer made again", start, err)
				}
				r.requireNoneAgain(t, r.listener, start, acked)
			})
		}
	}
}

func (r *twoSessions) requireLossKnown(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := r.listener.checkedState(ctx, r.listener.joinStreamRead(), 0)
		return err
	}); err != nil {
		t.Fatalf("read the stream after the loss: %v", err)
	}
	if known := r.listener.carriedLosses(); len(known) != 1 {
		t.Fatalf("set-up: the listener knows the losses %v, want the one", known)
	}
}

func TestEachStartIsJudgedAgainstAKnownLossByItsDate(t *testing.T) {
	t.Parallel()
	const (
		session     = "ses_dated_start"
		clientPoint = storedBeforeTheLoss - 1
		storedLater = 2
		streamEnd   = storedBeforeTheLoss + storedLater
		lossStart   = 1
	)
	subjects := []string{contracts.LegacyAgentSubject(session)}
	register := func(asked uint64) func(*testing.T, *twoSessions, KeptStart) (uint64, error) {
		return func(t *testing.T, r *twoSessions, _ KeptStart) (uint64, error) {
			t.Helper()
			start, err := r.listener.Ensure(testwait.Context(t), session, subjects, asked)
			return start.StartSeq, err
		}
	}
	prepared := func(t *testing.T, r *twoSessions, asked uint64, kept KeptStart) (*SessionConsumerCreate, error) {
		t.Helper()
		_, create, err := r.listener.Prepare(testwait.Context(t), session, subjects, asked, kept, false)
		return create, err
	}
	keepBefore := func(asked uint64) func(*testing.T, *twoSessions) KeptStart {
		return func(t *testing.T, r *twoSessions) KeptStart {
			t.Helper()
			create, err := prepared(t, r, asked, KeptStart{})
			if err != nil {
				t.Fatalf("fix the start before the loss: %v", err)
			}
			return create.Kept
		}
	}
	prepareAgain := func(t *testing.T, r *twoSessions, kept KeptStart) (uint64, error) {
		t.Helper()
		create, err := prepared(t, r, 0, kept)
		if err != nil {
			return 0, err
		}
		return create.Start.StartSeq, nil
	}
	lastFloorBefore := func(t *testing.T, r *twoSessions) KeptStart {
		t.Helper()
		ctx := testwait.Context(t)
		made, err := r.listener.Ensure(ctx, session, subjects, 0)
		if err != nil || made.StartSeq != storedBeforeTheLoss+1 {
			t.Fatalf("set-up: the registration before the loss = %+v, %v; want its consumer at %d", made, err, storedBeforeTheLoss+1)
		}
		if err := r.listener.RecordLastFloor(ctx, session, made.Name, storedBeforeTheLoss, made.StreamID); err != nil {
			t.Fatalf("record the relay's last floor: %v", err)
		}
		if err := r.owner.JS().DeleteConsumer(Stream, made.Name); err != nil {
			t.Fatalf("remove the consumer, as the server does: %v", err)
		}
		return KeptStart{}
	}
	replayBefore := func(t *testing.T, r *twoSessions) KeptStart {
		t.Helper()
		ctx, store := testwait.Context(t), r.listener.fresh.store
		state, err := store.State(ctx)
		if err != nil {
			t.Fatalf("read the bucket's state: %v", err)
		}
		state.ReplayFrom = storedBeforeTheLoss
		if _, err := store.WriteSentinel(ctx, state, 1); err != nil {
			t.Fatalf("set the bucket's replay point: %v", err)
		}
		return KeptStart{}
	}
	for _, tc := range []struct {
		name   string
		mode   consumernames.Mode
		before func(*testing.T, *twoSessions) KeptStart
		start  func(*testing.T, *twoSessions, KeptStart) (uint64, error)
		want   uint64
	}{
		{name: "fixed/the client's own point is not judged", mode: consumernames.ModeFixed, start: register(clientPoint), want: clientPoint},
		{name: "fresh/the client's own point is not judged", mode: consumernames.ModeFresh, start: register(clientPoint), want: clientPoint},
		{name: "fixed/a start read from the stream is younger than the loss", mode: consumernames.ModeFixed, start: register(0), want: streamEnd},
		{name: "fresh/a start read from the stream is younger than the loss", mode: consumernames.ModeFresh, start: register(0), want: streamEnd},
		{name: "fixed/a start kept since before the loss, read from the stream", mode: consumernames.ModeFixed, before: keepBefore(0), start: prepareAgain, want: lossStart},
		{name: "fixed/a start kept since before the loss, the client's own point", mode: consumernames.ModeFixed, before: keepBefore(clientPoint), start: prepareAgain, want: clientPoint},
		{name: "fresh/the last floor that a relay recorded", mode: consumernames.ModeFresh, before: lastFloorBefore, start: register(0), want: lossStart},
		{name: "fresh/the bucket's replay point", mode: consumernames.ModeFresh, before: replayBefore, start: register(0), want: lossStart},
		{name: "fresh/a saved start that nothing dates", mode: consumernames.ModeFresh, want: lossStart, start: func(t *testing.T, r *twoSessions, _ KeptStart) (uint64, error) {
			t.Helper()
			if _, err := r.listener.fresh.store.Write(testwait.Context(t), session, consumernames.Record{Start: streamEnd}, 0); err != nil {
				t.Fatalf("save the start: %v", err)
			}
			return register(0)(t, r, KeptStart{})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, uri := testnats.Start(t)
			r := startTwoSessions(t, uri, tc.mode)
			var kept KeptStart
			if tc.before != nil {
				kept = tc.before(t, r)
			}
			r.loseEveryMessage(t, srv)
			r.requireLossKnown(t)
			for range storedLater {
				publishStored(t, r.owner, r.bystander, "moves the end above each start")
			}
			if end := lastSeqRead(t, r.owner); kept.Seq > end+1 || end+1 != streamEnd {
				t.Fatalf("set-up: the kept start is %d and the stream ends at %d; want the start within it, and the next message at %d", kept.Seq, end, streamEnd)
			}
			if start, err := tc.start(t, r, kept); err != nil || start != tc.want {
				t.Fatalf("the consumer starts at %d, %v; want %d", start, err, tc.want)
			}
		})
	}
}

func TestARestartThatMakesTheConsumerAgainStartsAtTheLoss(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		mode          consumernames.Mode
		filterChanged bool
	}{
		{mode: consumernames.ModeFixed}, {mode: consumernames.ModeFixed, filterChanged: true},
		{mode: consumernames.ModeFresh}, {mode: consumernames.ModeFresh, filterChanged: true},
	} {
		mode, cause := tc.mode, map[bool]string{false: "a pull request waits", true: "its filter changed"}[tc.filterChanged]
		t.Run(string(mode)+"/"+cause, func(t *testing.T) {
			t.Parallel()
			srv, uri := testnats.Start(t)
			r := startTwoSessions(t, uri, mode)
			r.loseEveryMessage(t, srv)
			for range 2 {
				publishStored(t, r.owner, r.bystander, "moves the end to the session's position")
			}
			position, end, unseen := r.standing(t, "before the restart")
			if position > end+1 || len(unseen) == 0 {
				t.Fatalf("set-up: the consumer stands at %d in a stream that ends at %d, above the unseen messages %v; want it within the end, above one", position, end, unseen)
			}
			restart, subjects := r.listener.RestartAtFloorDroppingRequests, []string{r.first.agent}
			if tc.filterChanged {
				restart, subjects = r.listener.RestartAtFloor, append(subjects, "notifications.team.two-skips-added")
				leaveMessageUnacked(t, r)
			} else {
				leavePullRequestWaiting(t, r.owner, r.listener, r.first.consumer)
			}
			start, err := restart(testwait.Context(t), r.first.id, subjects)
			if err != nil || !start.Created || start.StartSeq != 1 {
				t.Fatalf("the restart = %+v, %v; want the consumer made again at 1, the first message stored after the loss", start, err)
			}
			if mode == consumernames.ModeFixed {
				_, record := lastRecordAt(t, r.owner, r.first.id)
				losses, _ := record["losses"].([]any)
				if _, marked := record["from_first"]; record["floor"] != float64(0) || marked || len(losses) != 1 {
					t.Errorf("the restart's record is %v, want the floor 0, before the loss's first message, with no from_first and the one loss", record)
				}
			}
			r.requireNothingSkipped(t, r.listener, start, unseen)
		})
	}
}

func TestARestartMakesNoMoreCallsAfterItsJudgementThanItLeavesTimeFor(t *testing.T) {
	t.Parallel()
	const (
		dropped        = "notifications.team.two-skips-dropped"
		rowReadAndMore = 2
	)
	for _, tc := range []struct {
		name   string
		mode   consumernames.Mode
		gone   bool
		leaves int
	}{
		{"fixed/the consumer is gone at its update", consumernames.ModeFixed, true, callsAfterAKeep},
		{"fresh/the consumer is gone at its update", consumernames.ModeFresh, true, callsAfterAKeep},
		{"fresh/a pull request waits", consumernames.ModeFresh, false, callsAfterAFreshReplace},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := startTwoSessions(t, testnats.URL(t), tc.mode)
			r.listener.SetNarrowed(func(string, map[string]uint64, bool) {})
			ctx := testwait.Context(t)
			if _, err := r.listener.Ensure(ctx, r.first.id, []string{r.first.agent, dropped}, 0); err != nil {
				t.Fatalf("add the topic that the restart drops: %v", err)
			}
			restart, foreign := r.listener.RestartAtFloorDroppingRequests, 0
			if tc.gone {
				foreign = 1
				r.listener.SetUpdateFault(func(name string) error {
					r.listener.SetUpdateFault(nil)
					return r.owner.JS().DeleteConsumer(Stream, name)
				})
			} else {
				leavePullRequestWaiting(t, r.owner, r.listener, r.first.consumer)
			}
			wire, sent := testnats.Connect(t, r.uri), make(chan *natsgo.Msg, 256)
			t.Cleanup(wire.Close)
			for _, subject := range []string{"$JS.API.>", "$KV.>", SessionResumeSubjectPrefix + ">"} {
				if _, err := wire.ChanSubscribe(subject, sent); err != nil {
					t.Fatalf("read the wire on %s: %v", subject, err)
				}
			}
			if err := wire.FlushWithContext(ctx); err != nil {
				t.Fatalf("flush the wire's subscriptions: %v", err)
			}
			if start, err := restart(ctx, r.first.id, []string{r.first.agent}); err != nil || !start.Created {
				t.Fatalf("the restart = %+v, %v; want the consumer made again", start, err)
			}
			if err := wire.FlushWithContext(ctx); err != nil {
				t.Fatalf("read the wire to its end: %v", err)
			}
			var calls []string
			for range len(sent) {
				if msg := <-sent; !readOfALossCheck(msg.Subject, msg.Data) {
					calls = append(calls, msg.Subject)
				}
			}
			judged := max(slices.Index(calls, streamInfoSubject), slices.IndexFunc(calls, func(call string) bool { return strings.HasPrefix(call, "$JS.API.CONSUMER.INFO.") }))
			if judged < 0 {
				t.Fatalf("the restart sent %q, want its reads of the stream and of the consumer", calls)
			}
			later := calls[judged+1:]
			t.Logf("%d calls after the judgement, %d of them the test's own: %q", len(later), foreign, later)
			if made := len(later) - foreign; made+rowReadAndMore > tc.leaves {
				t.Errorf("the restart made %d calls after its judgement, %q; it leaves the time of %d, of which the listener's read of the row takes one and one is to spare: raise its count", made, later, tc.leaves)
			}
		})
	}
}
