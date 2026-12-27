package bus

import (
	"errors"
	"fmt"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type clearRig struct {
	uri      string
	owner    *Client
	listener *SessionConsumers
	kv       natsgo.KeyValue
	clock    *clocktest.Fake
	writes   *testnats.UnansweredRelay
	s        cutSession
}

func newClearRig(t *testing.T, sessionID string) *clearRig {
	t.Helper()
	r := &clearRig{uri: testnats.URL(t)}
	r.writes = testnats.StartUnansweredRelayOn(t, r.uri, savedStartKeys(sessionID)+thisListener)
	r.owner, _ = restartClients(t, []string{r.uri}, []string{r.uri})
	r.listener = savingListener(t, []string{r.writes.URL()})
	r.clock = heldClock(r.listener)
	r.kv = startStoreKV(t, r.owner, r.listener)
	r.s = leaveUnseenMessage(t, r.owner, r.listener, sessionID, true)
	return r
}

func (r *clearRig) restart(t *testing.T) SessionConsumerStart {
	t.Helper()
	start, err := r.listener.RestartAtFloor(testwait.Context(t), r.s.id, r.s.filters)
	if err != nil {
		t.Fatalf("the restart: %v", err)
	}
	return start
}

func (r *clearRig) requireClearDue(t *testing.T, at time.Time) {
	t.Helper()
	r.clock.AwaitArmedAt(t, "the clear of the saved start", at)
	r.clock.Set(at.Add(-1))
	requireSaved(t, r.kv, r.s.id, thisListener, r.s.unseen)
	r.clock.Set(at)
	r.requireGone(t)
}

func (r *clearRig) requireGone(t *testing.T) {
	t.Helper()
	waitUntil(t, "the saved start to be cleared", func() (bool, string) {
		start, ok := savedBy(t, r.kv, r.s.id, thisListener)
		return !ok, fmt.Sprintf("the start %d stands", start)
	})
}

func (r *clearRig) requireStays(t *testing.T, span time.Duration) {
	t.Helper()
	before, err := r.owner.JS().StreamInfo(savedStartStream)
	if err != nil {
		t.Fatalf("read the store: %v", err)
	}
	r.clock.Advance(span)
	if err := r.listener.client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the listener's connection: %v", err)
	}
	after, err := r.owner.JS().StreamInfo(savedStartStream)
	if err != nil {
		t.Fatalf("read the store: %v", err)
	}
	if after.State.LastSeq != before.State.LastSeq {
		t.Fatalf("the store took %d writes in %s, want none", after.State.LastSeq-before.State.LastSeq, span)
	}
	requireSaved(t, r.kv, r.s.id, thisListener, r.s.unseen)
}

func TestASavedStartGoesThirtySecondsAfterARestartThatEndedWell(t *testing.T) {
	t.Parallel()
	t.Run("the session acknowledges the message meanwhile", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_clear_acked")
		putStart(t, r.kv, r.s.id, "an-earlier-process", savedStart{Start: 1, StreamID: "any"})
		r.restart(t)
		due := r.clock.Now().Add(SavedStartClearAfter)
		pull := pullSession(t, r.listener, r.s.id)
		for seq := r.s.unseen; seq < r.s.resume; seq++ {
			if err := requireNext(t, pull, seq, "a message from the saved start on").Ack(); err != nil {
				t.Fatalf("ack %d: %v", seq, err)
			}
		}
		pull.Stop()
		waitForOwedAndNoRequest(t, r.owner, r.listener, r.s.id, 0)
		r.requireClearDue(t, due)
		requireSaved(t, r.kv, r.s.id, "an-earlier-process", 1)
	})
	t.Run("each restart that ends well starts the time again", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_clear_again")
		r.restart(t)
		r.clock.Advance(20 * time.Second)
		if start := r.restart(t); start.Created {
			t.Fatalf("control: the restart with nothing waiting = %+v, want the consumer kept", start)
		}
		r.requireClearDue(t, r.clock.Now().Add(SavedStartClearAfter))
	})
	t.Run("a second save in between is the one that goes", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_clear_saved_again")
		r.restart(t)
		r.clock.Advance(20 * time.Second)
		pull := pullSession(t, r.listener, r.s.id)
		requireNext(t, pull, r.s.unseen, "the message the relay holds back again")
		pull.Stop()
		waitForOwedAndNoRequest(t, r.owner, r.listener, r.s.id, 2)
		if start := r.restart(t); !start.Created {
			t.Fatalf("control: the restart with a message waiting = %+v, want the consumer made again", start)
		}
		r.requireClearDue(t, r.clock.Now().Add(SavedStartClearAfter))
	})
	t.Run("a save that got no answer goes too", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_clear_unknown")
		hold := testnats.StartReplyHold(t, r.uri)
		r.listener = savingListener(t, []string{hold.URL()}, WithClock(r.clock))
		startStoreKV(t, r.owner, r.listener)
		for try := range 3 {
			held := hold.Hold(savedStartKeys(r.s.id) + thisListener)
			ended := startRestart(testwait.Context(t), r.listener, r.s)
			testwait.Receive(t, "the store's answer to the save", held.Withheld())
			r.clock.Advance(savedStartAnswerWait)
			if err := testwait.Receive(t, "the end of the restart whose save got no answer", ended); (err == nil) != (try == 2) {
				t.Fatalf("restart %d whose save got no answer = %v", try+1, err)
			}
		}
		hold.Release()
		r.requireClearDue(t, r.clock.Now().Add(SavedStartClearAfter))
	})
	t.Run("a clear that got no answer is sent again", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_clear_unanswered")
		r.restart(t)
		due := r.clock.Now().Add(SavedStartClearAfter)
		r.clock.AwaitArmedAt(t, "the clear of the saved start", due)
		r.writes.Arm(1)
		cleared := r.clock.StartMove("the first clear", due)
		waitUntil(t, "the clear to be sent", func() (bool, string) { return r.writes.Sent() == 1, "" })
		limit := due.Add(savedStartAnswerWait)
		r.clock.AwaitArmedAt(t, "the limit of the clear", limit)
		r.clock.Set(limit)
		cleared(t)
		r.requireClearDue(t, limit.Add(SavedStartClearAfter))
	})
}

func TestASavedStartStaysWhileItIsOwed(t *testing.T) {
	t.Parallel()
	t.Run("the restart's create failed", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_stays_failed")
		r.listener.SetCreateFault(failCall)
		requireCut(t, startRestart(testwait.Context(t), r.listener, r.s))
		r.requireStays(t, 2*SavedStartClearAfter)
	})
	older := func(t *testing.T, r *clearRig) {
		t.Helper()
		listener := restartingListener(t, []string{r.uri})
		listener.starts.close()
		listener.starts = nil
		if start, err := listener.Ensure(testwait.Context(t), r.s.id, r.s.filters, r.s.unseen+1); err != nil || !start.Created {
			t.Fatalf("an older listener's create above the saved start = %+v, %v", start, err)
		}
	}
	t.Run("another listener's consumer starts above it", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_stays_above")
		r.listener.SetCreateFault(failCall)
		requireCut(t, startRestart(testwait.Context(t), r.listener, r.s))
		r.listener.SetCreateFault(nil)
		older(t, r)
		if start := r.restart(t); start.Created {
			t.Fatalf("control: the restart = %+v, want the other listener's consumer kept", start)
		}
		r.requireStays(t, 2*SavedStartClearAfter)
	})
	t.Run("the create found another listener's consumer", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_stays_exists")
		r.listener.SetCreateFault(func(string) error {
			older(t, r)
			return nil
		})
		if _, err := r.listener.RestartAtFloor(testwait.Context(t), r.s.id, r.s.filters); !errors.Is(err, jetstream.ErrConsumerExists) {
			t.Fatalf("the restart = %v, want ErrConsumerExists", err)
		}
		r.listener.SetCreateFault(nil)
		r.requireStays(t, 2*SavedStartClearAfter)
	})
	t.Run("a delete that got no answer took the next consumer", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_stays_late_delete")
		r.listener.SetDeleteAnswerFault(failCall)
		requireCut(t, startRestart(testwait.Context(t), r.listener, r.s))
		r.listener.SetDeleteAnswerFault(nil)
		r.restart(t)
		r.clock.AwaitArmedAt(t, "the clear of the saved start", r.clock.Now().Add(SavedStartClearAfter))
		if err := r.owner.JS().DeleteConsumer(Stream, fixedName(t, r.s.id)); err != nil {
			t.Fatalf("carry out the delete that got no answer: %v", err)
		}
		r.requireStays(t, 2*SavedStartClearAfter)
		requireNextListenerDelivers(t, r.owner, r.uri, r.s, registerCutSession)
	})
	t.Run("a delete got no answer, and nor does the read of the next consumer", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_stays_unread")
		r.listener.SetDeleteAnswerFault(failCall)
		requireCut(t, startRestart(testwait.Context(t), r.listener, r.s))
		r.listener.SetDeleteAnswerFault(nil)
		r.restart(t)
		r.clock.AwaitArmedAt(t, "the clear of the saved start", r.clock.Now().Add(SavedStartClearAfter))
		r.listener.SetInfoFault(failCall)
		r.requireStays(t, 2*SavedStartClearAfter)
	})
}

func (r *clearRig) markers(t *testing.T) []*natsgo.RawStreamMsg {
	t.Helper()
	info, err := r.owner.JS().StreamInfo(savedStartStream)
	if err != nil {
		t.Fatalf("read the store: %v", err)
	}
	var left []*natsgo.RawStreamMsg
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := r.owner.JS().GetMsg(savedStartStream, seq)
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read message %d of the store: %v", seq, err)
		}
		left = append(left, msg)
	}
	return left
}

func TestTheMarkerOfAClearedStartGoes(t *testing.T) {
	t.Parallel()
	t.Run("after a minute, as the clear asks", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_marker_minute")
		r.restart(t)
		r.requireClearDue(t, r.clock.Now().Add(SavedStartClearAfter))
		if left := r.markers(t); len(left) != 1 || left[0].Header.Get(natsgo.MsgTTLHdr) != "1m0s" {
			t.Fatalf("the store holds %d messages, want the clear's marker alone, with a life of a minute", len(left))
		}
	})
	t.Run("and leaves nothing for a later registration to read", func(t *testing.T) {
		t.Parallel()
		const processes, each = 100, 50 * time.Millisecond
		r := newClearRig(t, "ses_marker_gone")
		state := streamStateOf(t, r.listener)
		for range processes {
			ended := newStartStore(r.listener)
			ended.life = time.Second
			if _, save, err := ended.save(testwait.Context(t), r.s.id, time.Now(), savedStart{Start: 1, StreamID: state.id, LastSeq: state.lastSeq}); err != nil || !ended.confirms(r.s.id, save) {
				t.Fatalf("control: the save %d of a process ended with %v, want it confirmed", save, err)
			}
			record := ended.sessions[r.s.id]
			if err := ended.remove(testwait.Context(t), r.s.id, record.save, record.revision); err != nil {
				t.Fatalf("clear the start of a process: %v", err)
			}
			ended.close()
		}
		waitUntil(t, "the markers of the cleared starts to go", func() (bool, string) {
			info, err := r.owner.JS().StreamInfo(savedStartStream)
			if err != nil {
				t.Fatalf("read the store: %v", err)
			}
			return info.State.Msgs == 0, fmt.Sprintf("%d messages", info.State.Msgs)
		})
		name := fixedName(t, r.s.id)
		if err := r.owner.JS().DeleteConsumer(Stream, name); err != nil {
			t.Fatalf("leave the session no consumer: %v", err)
		}
		registering := listenerOnASlowHub(t, r.uri, r.s.id, each)
		ctx, cancel := limitedAsShown(t, heldClock(registering), registrationReadLimit)
		defer cancel()
		if err := registerCutSession(ctx, registering, r.s); err != nil {
			t.Fatalf("the registration of a session that %d processes restarted, on a hub that answers in %s: %v", processes, each, err)
		}
	})
	t.Run("but stays where the store was made without that setting", func(t *testing.T) {
		t.Parallel()
		const session = "ses_marker_stays"
		owner, first := restartClientsWithAStore(t, testnats.URL(t))
		s := leaveUnseenMessage(t, owner, first, session, true)
		if _, err := first.RestartAtFloor(testwait.Context(t), session, s.filters); err != nil {
			t.Fatalf("the restart: %v", err)
		}
		heldClock(first).Advance(SavedStartClearAfter)
		r := &clearRig{owner: owner}
		if left := r.markers(t); len(left) != 1 || left[0].Header.Get(kvOperationHeader) != kvDeleteMarker || left[0].Header.Get(natsgo.MsgTTLHdr) != "" {
			t.Fatalf("the store holds %d messages, want the plain marker of the cleared start alone", len(left))
		}
	})
}

func TestAClearThatLandsAfterANewerSaveRemovesNothing(t *testing.T) {
	t.Parallel()
	r := newClearRig(t, "ses_clear_late")
	writes, err := r.owner.Conn.SubscribeSync(r.listener.starts.ownKey(r.s.id))
	if err != nil {
		t.Fatalf("subscribe the store's writes: %v", err)
	}
	r.restart(t)
	r.requireClearDue(t, r.clock.Now().Add(SavedStartClearAfter))
	var clear *natsgo.Msg
	for _, what := range []string{"the save", "its clear"} {
		if clear, err = writes.NextMsgWithContext(testwait.Context(t)); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
	}
	if clear.Header.Get(kvOperationHeader) != kvDeleteMarker {
		t.Fatalf("control: the second write has the headers %v, want the clear's", clear.Header)
	}

	pull := pullSession(t, r.listener, r.s.id)
	requireNext(t, pull, r.s.unseen, "the message the relay holds back again")
	pull.Stop()
	waitForOwedAndNoRequest(t, r.owner, r.listener, r.s.id, 2)
	r.listener.SetCreateFault(failCall)
	requireCut(t, startRestart(testwait.Context(t), r.listener, r.s))
	requireSaved(t, r.kv, r.s.id, thisListener, r.s.unseen)
	answer, err := r.owner.Conn.RequestMsgWithContext(testwait.Context(t), &natsgo.Msg{Subject: clear.Subject, Header: clear.Header})
	if err != nil {
		t.Fatalf("send the first clear again: %v", err)
	}
	if start, ok := savedBy(t, r.kv, r.s.id, thisListener); !ok || start != r.s.unseen {
		t.Fatalf("the store holds %d (%t) after the clear of an older save, answered %s; want the newer save's %d", start, ok, answer.Data, r.s.unseen)
	}
}

func TestALateSaveNeverTakesTheNewestSavesPlace(t *testing.T) {
	t.Parallel()
	t.Run("a save that is not sent yet", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_clear_late_save")
		r.restart(t)
		due := r.clock.Now().Add(SavedStartClearAfter)
		state := streamStateOf(t, r.listener)
		newest := r.listener.starts.sessions[r.s.id].save
		r.listener.starts.saveMeanwhile(r.s.id, newest-1, savedStart{Start: 1, StreamID: state.id, LastSeq: state.lastSeq})
		r.requireClearDue(t, due)
	})
	t.Run("a save whose answer comes after the newer one's", func(t *testing.T) {
		t.Parallel()
		r := newClearRig(t, "ses_clear_late_answer")
		hold := testnats.StartReplyHold(t, r.uri)
		r.listener = savingListener(t, []string{hold.URL()}, WithClock(r.clock))
		startStoreKV(t, r.owner, r.listener)
		save := savedStartKeys(r.s.id) + thisListener
		for range 2 {
			held := hold.Hold(save)
			ended := startRestart(testwait.Context(t), r.listener, r.s)
			testwait.Receive(t, "the store's answer to the save", held.Withheld())
			r.clock.Advance(savedStartAnswerWait)
			if err := testwait.Receive(t, "the end of the restart whose save got no answer", ended); !errors.Is(err, ErrStartStoreUnknown) {
				t.Fatalf("control: the restart whose save got no answer = %v, want ErrStartStoreUnknown", err)
			}
		}
		older := hold.Hold(save)
		r.restart(t)
		testwait.Receive(t, "the store's answer to the older save", older.Withheld())
		hold.Release()

		pull := pullSession(t, r.listener, r.s.id)
		if err := requireNext(t, pull, r.s.unseen, "the message the relay held back").Ack(); err != nil {
			t.Fatalf("ack %d: %v", r.s.unseen, err)
		}
		r.s.unseen++
		requireNext(t, pull, r.s.unseen, "the next message")
		pull.Stop()
		waitForOwedAndNoRequest(t, r.owner, r.listener, r.s.id, 1)
		if start := r.restart(t); start.StartSeq != r.s.unseen {
			t.Fatalf("control: the newer restart = %+v, want a start at %d", start, r.s.unseen)
		}
		due := r.clock.Now().Add(SavedStartClearAfter)
		waitForConfirmedSave(t, r.listener, r.s.id)
		newest, _ := r.listener.starts.current(r.s.id, r.listener.starts.saves)
		older.Forward(t)
		r.listener.starts.calls.Wait()
		kept, ok := r.listener.starts.current(r.s.id, newest.save)
		if !ok || kept.own != newest.own || kept.revision != newest.revision || kept.own.Start != r.s.unseen {
			t.Fatalf("after the older save's answer the listener knows the save %+v, want %+v", kept, newest)
		}
		r.requireClearDue(t, due)
	})
}

func TestAListenersClearLeavesTheStartOfAnotherThatEnded(t *testing.T) {
	t.Parallel()
	const session = "ses_clear_pair"
	r := newClearRig(t, session)
	creates := testnats.StartReplyHold(t, r.uri)
	whole := restartingListener(t, []string{creates.URL()}, WithClock(r.clock))
	startStoreKV(t, r.owner, whole)
	deletes := testnats.StartUnansweredRelayOn(t, r.uri, consumerAPI("DELETE", fixedName(t, session)))
	ending := restartingListener(t, []string{deletes.URL()})
	startStoreKV(t, r.owner, ending)

	release := make(chan struct{})
	deletes.HoldNext(release)
	ending.SetCreateFault(failCall)
	ended := startRestart(testwait.Context(t), ending, r.s)
	testnats.AwaitSent(t, deletes, 1, "the restart that ends", ended)
	created := creates.Hold(consumerAPI("CREATE", fixedName(t, session)))
	finished := startRestart(testwait.Context(t), whole, r.s)
	testwait.Receive(t, "the server's answer to the whole restart's create", created.Withheld())
	close(release)
	requireCut(t, ended)
	creates.Forward(t)
	if err := testwait.Receive(t, "the end of the whole restart", finished); err != nil {
		t.Fatalf("the whole restart: %v", err)
	}
	ending.Close()
	due := r.clock.Now().Add(SavedStartClearAfter)
	r.clock.AwaitArmedAt(t, "the clear of the whole listener's start", due)
	r.clock.Set(due)
	waitUntil(t, "the whole listener to clear its start", func() (bool, string) {
		_, ok := savedBy(t, r.kv, session, whole.starts.listener)
		return !ok, ""
	})
	whole.Close()

	requireNextListenerDelivers(t, r.owner, r.uri, r.s, registerCutSession)
}

func TestARestartThatKeepsItsConsumerSavesNothing(t *testing.T) {
	t.Parallel()
	const session = "ses_saves_nothing"
	uri := testnats.URL(t)
	owner, consumers := restartClients(t, []string{uri}, []string{uri})
	kv := startStoreKV(t, owner, consumers)
	s := newCutSession(session)
	if _, err := consumers.Ensure(testwait.Context(t), session, s.filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if start, err := consumers.RestartAtFloor(testwait.Context(t), session, s.filters); err != nil || start.Created {
		t.Fatalf("the restart with nothing waiting = %+v, %v; want the consumer kept", start, err)
	}
	if keys, err := kv.Keys(); !errors.Is(err, natsgo.ErrNoKeysFound) {
		t.Fatalf("the store holds %v (%v), want nothing", keys, err)
	}
}
