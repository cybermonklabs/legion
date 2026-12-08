package bus

import (
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// withBeforeStoredSend has the client run before in sendStored (beforeStoredSend): between its
// read of the client's JetStream context and its first send on it, with resend false, and in its
// branch for a closed connection, before the wait for the connection the second send goes out on,
// with resend true.
func withBeforeStoredSend(before func(resend bool)) ConnectOption {
	return clientOption(func(o *connectOpts) { o.beforeStoredSend = before })
}

// storedOn is how many messages the stream holds on subject, read through js.
func storedOn(t *testing.T, js nats.JetStreamContext, subject string) uint64 {
	t.Helper()
	info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream's messages on %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

// newestMsgID is the Nats-Msg-Id of the newest message the stream holds on subject, read through js.
func newestMsgID(t *testing.T, js nats.JetStreamContext, subject string) string {
	t.Helper()
	msg, err := js.GetLastMsg(Stream, subject)
	if err != nil {
		t.Fatalf("read the newest message on %s: %v", subject, err)
	}
	return msg.Header.Get(nats.MsgIdHdr)
}

// A delete whose resume record's send goes out on the JetStream context of a connection the
// session consumers' client has just replaced, which nats.go refuses with its close
// (nats.ErrConnectionClosed), sends the record again on the replacement, and the stream stores it
// once: the write carries a Nats-Msg-Id it drew once for its own sends (recordResumeFloorAt), and
// its second send carries the same one. The delete then answers the floor it recorded and deletes
// the consumer. The row makes that order certain rather than likely: the seam runs after the
// client has read its JetStream context and before the first send (withBeforeStoredSend), closes
// the connection and waits there for the client to replace it, so the first send is made on the
// closed connection's context however loaded the box. The replacement is still up when the seam
// runs again, before sendStored's closed-connection wait for the second send's connection
// (ensureConnWithContext), so that wait serves it at once. A later record of the session is a
// message of its own under a fresh id of its own, so the stream holds both and the reader takes
// the newest (resumeFloor), each record carrying its id.
func TestAResumeRecordWhoseConnectionClosedUnderItIsSentAgainAndStoredOnce(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri})
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	var stage atomic.Pointer[func(resend bool)]
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, withBeforeStoredSend(func(resend bool) {
		if run := stage.Load(); run != nil {
			(*run)(resend)
		}
	}))
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	ctx := testwait.Context(t)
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
	if stored := storedOn(t, owner.JS(), subject); stored != 1 {
		t.Fatalf("the stream holds %d resume records of %s, want the one its second send stored", stored, session)
	}
	first := newestMsgID(t, owner.JS(), subject)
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
	if stored := storedOn(t, owner.JS(), subject); stored != 2 {
		t.Fatalf("the stream holds %d resume records of %s, want 2: the later write is a message of its own", stored, session)
	}
	if second := newestMsgID(t, owner.JS(), subject); second == "" || second == first {
		t.Fatalf("the later resume record carries Nats-Msg-Id %q beside the first's %q, want an id of its own", second, first)
	}
	if got, recorded, err := consumers.resumeFloor(ctx, session, streamID); err != nil || !recorded || got != later {
		t.Fatalf("the resume record after the later write = %d, %t, %v; want the newest, floor %d", got, recorded, err, later)
	}
}
