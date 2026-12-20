package bus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func withBeforeStoredSend(before func(resend bool)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeStoredSend = before })
}

// newestMsgID is the Nats-Msg-Id of the newest message the stream holds on subject, read on a
// connection of its own.
func newestMsgID(t *testing.T, subject string) string {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the server: %v", err)
	}
	msg, err := js.GetLastMsg(Stream, subject)
	if err != nil {
		t.Fatalf("read the newest message on %s: %v", subject, err)
	}
	return msg.Header.Get(nats.MsgIdHdr)
}

// A delete whose resume record's first send would go out on the JetStream context of a connection
// the session consumers' client has just replaced does not make that send, which nats.go would
// refuse on the closed connection before writing anything: it is turned down as the loss, unsent
// (sendStored's errHandleReplaced). The delete sends the record again on the replacement
// connection, where the stream stores it once, and the stored record carries a Nats-Msg-Id. It
// then answers the floor it recorded and deletes the consumer. The row makes that
// order certain rather than likely: the seam runs after the client has read its JetStream context
// and before the first send (withBeforeStoredSend), closes the connection and waits there for the
// client to replace it, so the first send is due on the closed connection's context however
// loaded the box. The replacement is still up when the seam runs again, before sendStored's
// closed-connection wait for the second send's connection (connForRequest), so that wait
// serves it at once. A later record of the session is a message of its own under a fresh id of its
// own, so the stream holds both and the reader takes the newest (resumeFloor), each record
// carrying its id.
func TestAResumeRecordWhoseConnectionClosedUnderItIsSentAgainAndStoredOnce(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, startDeadline(t))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	var stage atomic.Pointer[func(resend bool)]
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, startDeadline(t), WithPublishAcknowledgementClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))), withBeforeStoredSend(func(resend bool) {
		if run := stage.Load(); run != nil {
			(*run)(resend)
		}
	}))
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	const session = "ses_resume_closed"
	agent := contracts.LegacyAgentSubject(session)
	subject := SessionResumeSubject(session)
	if _, err := consumers.Ensure(ctx, session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure the session's consumer: %v", err)
	}

	client := consumers.client
	closed := client.Connection()
	var replaced *nats.Conn
	var replaceErr error
	var sent, upAtResend bool
	run := func(resend bool) {
		if resend {
			upAtResend = client.Connection().IsConnected()
			stage.Store(nil)
			return
		}
		sent = true
		closed.Close()
		replaceErr = client.ensureConnWithContext(ctx)
		replaced = client.Connection()
	}
	stage.Store(&run)
	floor, err := consumers.Delete(ctx, session, nil)
	stage.Store(nil)
	if !sent {
		t.Fatalf("the delete made no stored send (%d, %v), so no connection closed under its resume record", floor, err)
	}
	if replaceErr != nil || replaced == closed || !replaced.IsConnected() {
		t.Fatalf("the client did not replace its closed connection before the record's send: %v", replaceErr)
	}
	if err != nil {
		t.Fatalf("the delete whose resume record's connection closed under it answered %v, want the record sent again on the replacement and the consumer deleted", err)
	}
	if !upAtResend {
		t.Fatalf("the record reached no wait for its second send with the replacement up (floor %d): it did not take sendStored's branch for a closed connection", floor)
	}
	if _, err := consumers.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer's info after the delete = %v, want ErrSessionConsumerNotFound", err)
	}
	if stored := storedOn(t, subject); stored != 1 {
		t.Fatalf("the stream holds %d resume records of %s, want the one its second send stored", stored, session)
	}
	first := newestMsgID(t, subject)
	if first == "" {
		t.Fatalf("the resume record of %s carries no Nats-Msg-Id", session)
	}
	streamID := streamIDOf(t, consumers)
	if got, recorded, err := consumers.resumeFloor(ctx, session, streamID); err != nil || !recorded || got != floor {
		t.Fatalf("the resume record after the delete = %d, %t, %v; want the floor %d the delete answered", got, recorded, err, floor)
	}

	later := publishStored(t, owner, agent, "stored after the delete")
	if recorded, err := consumers.recordResumeFloorAt(ctx, session, later); err != nil || recorded != later {
		t.Fatalf("a later resume record of %s = %d, %v; want the floor %d", session, recorded, err, later)
	}
	if stored := storedOn(t, subject); stored != 2 {
		t.Fatalf("the stream holds %d resume records of %s, want 2: the later write is a message of its own", stored, session)
	}
	if second := newestMsgID(t, subject); second == "" || second == first {
		t.Fatalf("the later resume record carries Nats-Msg-Id %q beside the first's %q, want an id of its own", second, first)
	}
	if got, recorded, err := consumers.resumeFloor(ctx, session, streamID); err != nil || !recorded || got != later {
		t.Fatalf("the resume record after the later write = %d, %t, %v; want the newest, floor %d", got, recorded, err, later)
	}
}

// A delete whose resume record's send would go out on the JetStream context of a connection the
// session consumers' client has just replaced, as in the row above, and whose replacement is down
// when the record would be sent again, answers the loss at once (ErrRequestLostWithConnection,
// connForRequest) rather than waiting for the connection with the session's lock held, which the
// listener's delete holds while it calls this (cmd/listener's deleteConsumer). It deletes nothing
// and writes no record, so the consumer stands. Once the connection is back (Reconnected), the
// delete made again, as the listener's delete makes it after the wait and the sweep's next pass
// would, records the floor and deletes the consumer.
//
// The order is made certain rather than likely by the seam (withBeforeStoredSend): before the
// first send it closes the connection and waits for the client to replace it, through the hold;
// before the wait for the second send's connection it cuts the hold (testnats.ReplyHold.Cut), so
// no reconnect can land, and waits until the replacement is not connected. The answer then comes
// while the hold still refuses every reconnect and the delete's own context runs, so a delete that
// waited for the connection could end only at a deadline, the record's own bound (publishBound)
// or that context's, and not with ErrRequestLostWithConnection, which fails the row.
//
// The control is this row with sendStored's branch for a closed connection waiting through
// ensureConnWithContext, as at 7ae8da8a4f: the delete waits, with the session's lock held in the
// listener, for a connection the hold refuses, until its own context's deadline: the record's
// bound (publishBound) runs on the acknowledgement clock the row holds until its give-up.
func TestAResumeRecordWhoseReplacementIsDownAnswersTheLossAtOnceAndDeletesNothing(t *testing.T) {
	t.Parallel()
	replacementDownRow(t, "ses_resume_closed_down", false)
}

// The row above with the replacement closed in turn, as nats.go closes a connection it gives up
// on, rather than reconnecting: a delete whose resume record's replacement connection is closed
// when the record would be sent again answers the loss at once too, unsent, rather than dialling
// the next replacement with the session's lock held, deletes nothing and writes no record; once
// the hold serves again, Reconnected dials that replacement, reporting true only once it is
// connected, and the delete made again records the floor and deletes the consumer.
//
// The seam cuts the hold and then closes the replacement before the wait for the second send's
// connection, so no dial can connect until the row restores the hold. A dial through the cut hold
// fails at each attempt and is made again a second later, up to ten attempts (connectWithContext),
// and the record's bound (publishBound) runs on the acknowledgement clock the row holds until its
// give-up, so it ends no such dial first; a dial that ran its ten attempts would answer a loss
// carrying nats.go's ErrNoServers (lostIfClosed), and the row requires the loss connForRequest
// gives at once, with no cause of nats.go's own.
//
// The control is this row with connForRequest's `!conn.IsClosed()` restored, as at b5dc181071:
// the wait for the second send dials the closed replacement through the cut hold, with the
// session's lock held in the listener, and the delete answers no loss at once.
func TestAResumeRecordWhoseReplacementClosedAgainAnswersTheLossAtOnceAndDeletesNothing(t *testing.T) {
	t.Parallel()
	replacementDownRow(t, "ses_resume_closed_again", true)
}

// replacementDownRow is the two rows above: a delete of session's consumer whose resume record's
// first send goes out on the JetStream context of a connection the client has just replaced, and
// whose replacement is down before the second, cut and, when closeAgain is true, closed. Each call
// on the session consumers runs within the row's own context (ownWait), which the first delete
// must answer while it runs: that answer is the row's subject. The calls the row does not make to
// see the loss - the create before it, and the record's read once the delete made again has
// answered - are made again once the connection is back where they sent nothing
// (madeAgainOnceBack), as its info reads and its second delete are: the session consumers' client
// reads its connection within ConnLockWait before each request (connForRequest), which a loaded
// runner can read down for a connection that is up.
func replacementDownRow(t *testing.T, session string, closeAgain bool) {
	t.Helper()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, startDeadline(t))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	hold := testnats.StartReplyHold(t, uri)
	var stage atomic.Pointer[func(resend bool)]
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil, startDeadline(t), WithPublishAcknowledgementClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))), withBeforeStoredSend(func(resend bool) {
		if run := stage.Load(); run != nil {
			(*run)(resend)
		}
	}))
	if err != nil {
		t.Fatalf("connect session consumers through the hold: %v", err)
	}
	t.Cleanup(consumers.Close)
	t.Cleanup(hold.Restore)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	agent := contracts.LegacyAgentSubject(session)
	subject := SessionResumeSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure the session's consumer: %v", err)
	}

	client := consumers.client
	closed := client.Connection()
	var replaced *nats.Conn
	var replaceErr error
	var sent, cut bool
	run := func(resend bool) {
		if !resend {
			sent = true
			closed.Close()
			replaceErr = client.ensureConnWithContext(ctx)
			replaced = client.Connection()
			return
		}
		cut = true
		stage.Store(nil)
		hold.Cut()
		if closeAgain {
			replaced.Close()
		}
		testwait.Until(t, "the replacement connection to drop under the cut", func() (string, bool) {
			connected, closed := replaced.IsConnected(), replaced.IsClosed()
			return fmt.Sprintf("connected %t, closed %t", connected, closed), !connected && (!closeAgain || closed)
		})
	}
	stage.Store(&run)
	floor, err := consumers.Delete(ctx, session, nil)
	// Connected follows the client's callbacks; this row observes nats.go's close before its
	// callback necessarily runs, so read the connection's own status as connForRequest does.
	current := client.Connection()
	connected, ended := current.IsConnected(), ctx.Err()
	stage.Store(nil)
	if !sent {
		t.Fatalf("the delete made no stored send (%d, %v), so no connection closed under its resume record", floor, err)
	}
	if replaceErr != nil || replaced == closed {
		t.Fatalf("the client did not replace its closed connection before the record's send: %v", replaceErr)
	}
	if !cut {
		t.Fatalf("the delete answered %d, %v before any wait for a second send of its record, so the hold was never cut", floor, err)
	}
	var lost *connectionLost
	atOnce := errors.As(err, &lost) && lost.unsent && lost.cause == nil
	if !errors.Is(err, ErrRequestLostWithConnection) || !atOnce || ended != nil || connected {
		t.Fatalf("the delete whose record's replacement connection was down (closed again: %t) answered %d, %v (its context: %v, connected: %t); want ErrRequestLostWithConnection at once, unsent and before any dial, while its context runs and the client is not connected", closeAgain, floor, err, ended, connected)
	}
	if closeAgain && current != replaced {
		t.Fatal("the client's connection changed while the hold refused every dial")
	}
	if floor != 0 {
		t.Fatalf("the delete that wrote no record answered floor %d, want 0", floor)
	}
	if stored := storedOn(t, subject); stored != 0 {
		t.Fatalf("the stream holds %d resume records of %s, want none: the record was answered unsent", stored, session)
	}

	hold.Restore()
	if !Reconnected(ctx, err) {
		t.Fatalf("the client did not recover its connection within the row's wait: %v", err)
	}
	if !client.Connection().IsConnected() {
		t.Fatal("Reconnected reported the connection back and the client is not connected")
	}
	if closeAgain && client.Connection() == replaced {
		t.Fatal("Reconnected reported the connection back on the closed replacement, with no connection dialled in its place")
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("the consumer's info after the delete that wrote no record = %v, want the consumer still there", err)
	}
	err = madeAgainOnceBack(ctx, func() (err error) {
		floor, err = consumers.Delete(ctx, session, nil)
		return err
	})
	if err != nil {
		t.Fatalf("the delete made again once the connection was back answered %v, want the floor recorded and the consumer deleted", err)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Info(ctx, session)
		return err
	}); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer's info after the second delete = %v, want ErrSessionConsumerNotFound", err)
	}
	if stored := storedOn(t, subject); stored != 1 {
		t.Fatalf("the stream holds %d resume records of %s after the second delete, want 1", stored, session)
	}
	streamID := streamIDOf(t, consumers)
	var got uint64
	var recorded bool
	if err := madeAgainOnceBack(ctx, func() (err error) {
		got, recorded, err = consumers.resumeFloor(ctx, session, streamID)
		return err
	}); err != nil || !recorded || got != floor {
		t.Fatalf("the resume record after the second delete = %d, %t, %v; want the floor %d it answered", got, recorded, err, floor)
	}
}

// A resume record whose acknowledgement the connection's drop lost, on the session consumers'
// client, answers ErrRequestLostWithConnection and is not sent again, its id notwithstanding: that
// client answers a lost connection to its caller at once (withLossAtOnce), and the caller releases
// what it holds, waits for the connection and retries (Reconnected, cmd/listener's deleteConsumer).
// The stream holds the one copy the first send stored, and the retry is a write of its own under an
// id of its own, which the stream stores beside it as the newest record. The hold withholds the
// record's acknowledgement, so the first send reached the stream, and then drops the connection
// and holds nothing more (testnats.ReplyHold.Drop).
//
// The control is this row with sendStored sending a publish again after a lost answer on that
// client too: the record is acknowledged.
func TestAResumeRecordWhoseAckTheDropLostAnswersTheLossOnTheSessionConsumersClient(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, startDeadline(t))
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	hold := testnats.StartReplyHold(t, uri)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil, startDeadline(t), WithPublishAcknowledgementClock(movedAtTheGiveUp(t, clocktest.New(time.Now()))))
	if err != nil {
		t.Fatalf("connect session consumers through the hold: %v", err)
	}
	t.Cleanup(consumers.Close)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	const session = "ses_resume_lost"
	subject := SessionResumeSubject(session)

	held := hold.Hold(subject)
	answered := make(chan error, 1)
	go func() {
		_, err := consumers.recordResumeFloorAt(ctx, session, 0)
		answered <- err
	}()
	testwait.Receive(t, "the hold to withhold the acknowledgement of the resume record", held.Withheld())
	hold.Drop()
	err = testwait.Receive(t, "an answer of the resume record whose acknowledgement the drop lost", answered)
	if !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the resume record whose acknowledgement the drop lost answered %v, want ErrRequestLostWithConnection: the session consumers' client answers the loss to its caller", err)
	}
	if stored := storedOn(t, subject); stored != 1 {
		t.Fatalf("the stream holds %d resume records of %s, want the one its first send stored", stored, session)
	}
	first := newestMsgID(t, subject)

	if !Reconnected(ctx, err) {
		t.Fatalf("the client did not recover its connection within the row's wait: %v", err)
	}
	later := publishStored(t, owner, contracts.LegacyAgentSubject(session), "stored before the retry")
	var recorded uint64
	if err := madeAgainOnceBack(ctx, func() (err error) {
		recorded, err = consumers.recordResumeFloorAt(ctx, session, later)
		return err
	}); err != nil || recorded != later {
		t.Fatalf("the caller's retry of the resume record = %d, %v; want the floor %d", recorded, err, later)
	}
	if stored := storedOn(t, subject); stored != 2 {
		t.Fatalf("the stream holds %d resume records of %s, want 2: the retry is a write of its own", stored, session)
	}
	if second := newestMsgID(t, subject); second == "" || second == first {
		t.Fatalf("the retry's resume record carries Nats-Msg-Id %q beside the first's %q, want an id of its own", second, first)
	}
	if got, recorded, err := consumers.resumeFloor(ctx, session, streamIDOf(t, consumers)); err != nil || !recorded || got != later {
		t.Fatalf("the resume record after the retry = %d, %t, %v; want the newest, floor %d", got, recorded, err, later)
	}
}
