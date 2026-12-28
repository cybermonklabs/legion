package bus

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const slowHubAnswer = 255 * time.Millisecond

func (s *SessionConsumers) awaitNoWalk(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the listener's walk through the remembered messages to end", func() (string, bool) {
		s.losses.mu.Lock()
		defer s.losses.mu.Unlock()
		return fmt.Sprintf("%d messages unread", len(s.losses.unread)), s.losses.walk == nil
	})
}

// slowChecks relays a listener whose checks for lost messages run on a held clock, which moves by each
// for every read of a check that reaches the hub. The channel holds those reads.
func slowChecks(t *testing.T, uri string, each time.Duration) (*testnats.UnansweredRelay, *clocktest.Fake, <-chan []byte) {
	t.Helper()
	held, asked := clocktest.New(time.Now()), make(chan []byte, 256)
	return testnats.StartPublishRewriteRelayOn(t, uri, storedMessageAPI, func(data []byte) ([]byte, error) {
		if readOfALossCheck(storedMessageAPI, data) {
			held.Advance(each)
			asked <- slices.Clone(data)
		}
		return data, nil
	}), held, asked
}

type walkedStream struct {
	owner     *Client
	consumers *SessionConsumers
	relay     *testnats.UnansweredRelay
	held      *clocktest.Fake
	logs      *capturedLogs
	asked     <-chan []byte
	uri       string
}

func startWalkedStream(t *testing.T, each time.Duration) *walkedStream {
	t.Helper()
	uri := testnats.URL(t)
	w := &walkedStream{uri: uri, owner: streamOwner(t, uri), logs: captureLogs()}
	w.relay, w.held, w.asked = slowChecks(t, uri, each)
	w.consumers = sessionListener(t, w.relay.URL(), w.logs.logger, WithReconnectWait(cutReconnectWait))
	w.consumers.losses.clock = w.held
	return w
}

func (w *walkedStream) store(t *testing.T, body string) storedEnd {
	t.Helper()
	message, err := w.owner.storedAt(testwait.Context(t), publishStored(t, w.owner, contracts.LegacyAgentSubject("ses_walked_stream"), body))
	if err != nil {
		t.Fatalf("read the message %q: %v", body, err)
	}
	return message
}

func (w *walkedStream) pull(messages ...storedEnd) {
	for _, message := range messages {
		w.consumers.losses.second = 0
		w.consumers.rememberPulled(message.seq, message.time)
	}
}

func (w *walkedStream) pullStored(t *testing.T, messages int) {
	t.Helper()
	for i := range messages {
		w.pull(w.store(t, fmt.Sprintf("message %d", i+1)))
	}
}

func (w *walkedStream) recordOfAnotherSession(t *testing.T, lost storedEnd) {
	t.Helper()
	id, _, err := w.owner.StreamIDAndLastSequence(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	data, err := json.Marshal(SessionResumeRecord{StreamID: id, Losses: []string{recordTime(lost.time)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.owner.JS().Publish(SessionResumeSubject("ses_walked_other"), data); err != nil {
		t.Fatalf("store another session's record: %v", err)
	}
}

// readStream makes one shared read of the stream. Of the message reads that follow, the hub answers the
// first ones, and then leaves as many without an answer.
func (w *walkedStream) readStream(t *testing.T, answered, unanswered int) *streamRead {
	t.Helper()
	w.relay.PassThenDrop(answered, unanswered)
	read := w.consumers.joinStreamRead()
	if _, err := read.wait(testwait.Context(t)); err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if unanswered > 0 {
		testwait.Until(t, "the read that gets no answer", func() (int, bool) { return w.relay.Sent(), w.relay.Sent() > answered })
	}
	return read
}

func (w *walkedStream) reads(t *testing.T, want ...string) {
	t.Helper()
	for i := range want {
		data := testwait.Receive(t, fmt.Sprintf("the answered read %d of %q", i+1, want), w.asked)
		var request struct {
			Seq   uint64 `json:"seq"`
			Last  string `json:"last_by_subj"`
			Since string `json:"start_time"`
		}
		if err := json.Unmarshal(data, &request); err != nil {
			t.Fatalf("read the request %q: %v", data, err)
		}
		if read := cmp.Or(map[bool]string{true: "lane"}[request.Last != ""], map[bool]string{true: "after the loss"}[request.Since != ""], fmt.Sprint(request.Seq)); read != want[i] {
			t.Fatalf("the answered read %d is %q, want the reads %q, one at a time in that order", i+1, read, want)
		}
	}
}

func (w *walkedStream) knows(t *testing.T, lost storedEnd) {
	t.Helper()
	want := []string{recordTime(lost.time)}
	testwait.Until(t, fmt.Sprintf("the listener to know the losses %v", want), func() ([]string, bool) {
		known := w.consumers.carriedLosses()
		return known, slices.Equal(known, want)
	})
}

func TestALossThatOnlyTheOldestOfAMinutesMessagesShowsIsFoundInOneWalkOnASlowHub(t *testing.T) {
	t.Parallel()
	w := startWalkedStream(t, slowHubAnswer)
	w.store(t, "survives the loss")
	lose := loseBackTo(t, w.uri)
	lost := w.store(t, "remembered, then lost")
	w.pull(lost)
	lose()
	w.pullStored(t, 60)
	w.readStream(t, 0, 0)
	w.knows(t, lost)
}

func TestARunningWalkReadsWhatALaterReadHandsOverTheNewestFirst(t *testing.T) {
	t.Parallel()
	w := startWalkedStream(t, 0)
	w.pullStored(t, 4)
	w.readStream(t, 2, 1)
	w.pullStored(t, 2)
	w.readStream(t, 0, 0)
	w.reads(t, "lane", "4", "lane")
	w.held.Advance(leaderReadTry)
	w.reads(t, "3", "6", "5", "4", "2", "1")
}

func TestARunningWalkKeepsNoLaterReadFromTheLane(t *testing.T) {
	t.Parallel()
	w := startWalkedStream(t, 0)
	w.store(t, "survives the loss")
	lose := loseBackTo(t, w.uri)
	lost := w.store(t, "lost, and never remembered here")
	lose()
	w.pullStored(t, 2)
	w.readStream(t, 1, 1)
	w.recordOfAnotherSession(t, lost)
	w.readStream(t, 0, 0)
	w.knows(t, lost)
	w.reads(t, "lane", "lane", "after the loss")
}

func TestAJudgementGoesOnAtALossAndTheWalkReadsTheRest(t *testing.T) {
	t.Parallel()
	w := startWalkedStream(t, 0)
	w.pullStored(t, 2)
	lose := loseBackTo(t, w.uri)
	lost := w.store(t, "remembered, then lost")
	w.pull(lost)
	lose()
	w.store(t, "takes the lost message's sequence")
	read := w.readStream(t, 3, 1)
	testwait.Receive(t, "the judgement to go on at the loss, with the rest unread", read.checked)
	w.knows(t, lost)
	w.reads(t, "lane", "3", "after the loss")
	w.held.Advance(leaderReadTry)
	w.reads(t, "2", "1")
}

func TestAWalkThatGetsNoAnswerEndsAndTheNextOneGoesOn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(w *walkedStream)
	}{
		{name: "the read's own time is over", end: func(w *walkedStream) { w.held.Advance(lossReadWait) }},
		{name: "the connection is lost", end: func(w *walkedStream) { w.relay.Drop() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := startWalkedStream(t, 0)
			w.pullStored(t, 5)
			w.readStream(t, 2, 100)
			tc.end(w)
			w.consumers.awaitNoWalk(t)
			w.reads(t, "lane", "5")
			w.pullStored(t, 1)
			w.relay.PassThenDrop(0, 0)
			ctx := testwait.Context(t)
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := w.consumers.streamState(ctx)
				return err
			}); err != nil {
				t.Fatalf("read the stream again: %v", err)
			}
			w.reads(t, "lane", "6", "5", "4", "3", "2", "1")
		})
	}
}

func TestTheClientsCloseEndsAWalkThatWaitsForAnAnswer(t *testing.T) {
	t.Parallel()
	w := startWalkedStream(t, 0)
	w.pullStored(t, 2)
	w.readStream(t, 1, 100)
	w.consumers.Close()
	w.consumers.awaitNoWalk(t)
}

func TestAWalkLearnsNothingForAStreamThatIsNoLongerTheListeners(t *testing.T) {
	t.Parallel()
	w := startWalkedStream(t, 0)
	w.store(t, "survives the loss")
	lose := loseBackTo(t, w.uri)
	w.pull(w.store(t, "remembered, then lost"))
	lose()
	w.store(t, "takes the lost message's sequence")
	w.readStream(t, 1, 1)
	w.consumers.losses.take("another stream", storedEnd{}, time.Now())
	lostThere := storedEnd{time: time.Now()}
	if err := w.consumers.learn(testwait.Context(t), "another stream", lostThere.time); err != nil {
		t.Fatalf("learn of a loss of the other stream: %v", err)
	}
	w.held.Advance(leaderReadTry)
	w.consumers.awaitNoWalk(t)
	w.reads(t, "lane", "after the loss", "2")
	if known, want := w.consumers.carriedLosses(), []string{recordTime(lostThere.time)}; !slices.Equal(known, want) {
		t.Fatalf("after a walk found a loss of the stream before, the listener knows the losses %v, want only that of its present stream: %v", known, want)
	}
}

func TestTheEndOfAReadWhoseCheckGotNoAnswerIsRemembered(t *testing.T) {
	t.Parallel()
	w := startWalkedStream(t, 0)
	w.store(t, "survives the loss")
	lose := loseBackTo(t, w.uri)
	lost := w.store(t, "the end of the read whose check gets no answer")
	read := w.readStream(t, 0, 1)
	w.held.Advance(lossCheckWait)
	testwait.Receive(t, "the check to be cut off", read.checked)
	lose()
	w.store(t, "stored after the loss")
	w.readStream(t, 0, 0)
	w.knows(t, lost)
}

func TestAMessageHandedOutAfterItsLossShowsTheLoss(t *testing.T) {
	t.Parallel()
	w := startWalkedStream(t, 0)
	w.store(t, "survives the loss, and is the last read's end")
	testwait.Receive(t, "the first check to end", w.readStream(t, 0, 0).checked)
	lose := loseBackTo(t, w.uri)
	buffered := w.store(t, "lost while it waits in one session's buffer")
	lose()
	w.store(t, "takes the lost message's sequence")
	w.pull(w.store(t, "handed to another session at once"), buffered)
	w.readStream(t, 0, 0)
	w.knows(t, buffered)
}

func TestMessagesDroppedUnreadAreLogged(t *testing.T) {
	t.Parallel()
	const tooMany = 5
	w := startWalkedStream(t, 0)
	stored := w.store(t, "stands for each message")
	for i := range rememberedMost + tooMany {
		w.pull(storedEnd{seq: stored.seq, time: stored.time.Add(-time.Duration(i) * time.Second)})
	}
	w.readStream(t, 0, 1)
	lines := w.logs.recordsWithMsg(t, "the listener dropped messages that it had no time to read again, so it misses a loss that only they show")
	if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["messages"] != float64(tooMany) {
		t.Fatalf("the listener logged %v, want one WARN line for the %d messages", lines, tooMany)
	}
}

// The hub answers three reads in the check's second. So the sign-off is judged while the walk has not
// reached the lost message yet, and by the stream's end alone, which hides the loss.
func TestASessionDeletedBeforeAWalkFindsTheLossSkipsNothingWhenItRegisters(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			srv, uri := testnats.Start(t)
			r := startTwoSessions(t, uri, mode)
			relay, held, _ := slowChecks(t, uri, slowHubAnswer)
			r.listener = sessionListener(t, relay.URL(), nil, WithReconnectWait(cutReconnectWait), WithConsumerNames(mode))
			r.listener.losses.clock = held
			ctx := testwait.Context(t)
			if _, err := r.listener.streamState(ctx); err != nil {
				t.Fatalf("read the stream before the loss: %v", err)
			}
			r.loseEveryMessage(t, srv)
			for range 4 {
				seq := publishStored(t, r.owner, r.bystander, "moves the end above the session's position")
				message, err := r.owner.storedAt(ctx, seq)
				if err != nil {
					t.Fatalf("read the message at %d: %v", seq, err)
				}
				r.listener.losses.second = 0
				r.listener.rememberPulled(message.seq, message.time)
			}
			r.requireEndHidesTheLoss(t, "before the sign-off")
			_, _, unseen := r.standing(t, "at the sign-off")

			began := held.Now()
			relay.PassThenDrop(3, 1)
			ending := runCall(func() (SessionConsumerDelete, error) { return r.listener.Delete(ctx, r.first.id, nil) })
			testnats.AwaitSent(t, relay, 4, "the walk's read that waits for its answer", ending.done)
			held.Set(began.Add(lossCheckWait))
			deleted, err := ending.await(t, "the sign-off to go on without the walk's result")
			if err != nil || !deleted.Deleted || deleted.Floor != storedBeforeTheLoss {
				t.Fatalf("the sign-off = %+v, %v; want the consumer deleted and the floor %d, which the loss has not moved", deleted, err, storedBeforeTheLoss)
			}
			if known := r.listener.carriedLosses(); len(known) != 0 {
				t.Fatalf("set-up: the listener knows the losses %v at the sign-off, want none", known)
			}
			held.Advance(leaderReadTry)
			testwait.Until(t, "the walk to find the loss", func() ([]string, bool) {
				known := r.listener.carriedLosses()
				return known, len(known) == 1
			})
			r.requireNothingSkipped(t, r.listener, r.register(t, &r.first), unseen)
		})
	}
}
