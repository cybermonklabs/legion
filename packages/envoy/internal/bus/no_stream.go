package bus

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// sentAgainWhileNoStream is what send, one write to a stream (a key's put, create, update, delete
// or purge, or a stored publish), answers, sent again while that answer is
// "no response from stream", a read of the stream after it says the write may still be taken
// (willNotTake answers false: the stream is there and captures the write's subject), and ctx
// lasts. Its callers are the bucket handle's writes (writtenOn, writtenWithin) and the stored
// publish path (sendStored).
//
// That answer is nats.go's for a publish the server answered "no responders":
// nats.ErrNoStreamResponse from the legacy handle and the stored path (nats.go v1.55.0
// js.go:597-623), and jetstream.ErrNoStreamResponse from the jetstream handle a write under its
// caller's context goes through (jetstream/publish.go:280-291). No subscription in the account
// took the message, so no stream stored it, and sending it again cannot store it twice. A stream
// that is there answers so for a moment after its leader takes the lead. A start waits until the
// stream's leader reports the moment it took the lead, a read's Cluster.LeaderSince
// (awaitStreamLeader, leaderNotServing), which the leader stores as it applies its first entries
// as leader (nats-server v2.15.1 server/raft.go:1611). The stream subscribes to its subjects only
// after that, when its monitor reads the change of lead and hands the stream the lead
// (mset.setLeader, server/jetstream_cluster.go:6224), and every other member learns of that
// subscription over its route. A write sent in between, a start's caller's first write among
// them, draws that answer: "nats: no response from stream". nats.go's own sends again exist for
// such a blip in a lead and end after half a second; these go on while the stream is there and
// captures the write's subject, until ctx, the write's own bound, ends.
//
// A stream that is gone answers the same, and so does a stream whose subjects do not capture the
// write's subject, as a hub move's quiesce narrows a role's kept lane: sending again cannot be
// taken by either. So after each such answer the stream is read once (willNotTake). When the
// read is answered with the stream's configuration whose subjects do not capture the publish's
// subject (streamWillNotTake), the send's answer is returned at once: a publish to a subject the
// stream does not capture is sent once. When the info read is answered "stream not found"
// (streamNotFound), a lagging preferred member that holds an applied assignment can answer the
// same before building its local copy, so the bus reads the meta leader's $JS.API.STREAM.NAMES
// filtered by subject within the same run's read limit (streamAssigned): if the stream is listed,
// the write keeps being sent again; if the stream is not listed, or the names read is refused,
// draws no answer, or fails with any error, the write stops at once as gone. During a leader's
// first moments the stream's configured subjects capture the subject, so the write is sent again.
// A stream info read that finds the stream capturing the subject, or draws no answer, says nothing
// against sending again. A stored publish whose info read the server refuses stops at once too
// (streamWillNotTake): the grant lacks the read, which no send again changes. A bucket write reads
// only whether its stream is gone (streamGone), since a bucket's stream captures every key's
// subject.
//
// Between two sends it waits noStreamPause, which grows with each send, so the writes of every
// client a recovering cluster has made wait do not all come back at once. No send again starts
// once ctx is canceled or within noStreamMargin of its deadline (nearEnd), and the last send's
// answer is returned then. For the stored path that is nats.ErrNoStreamResponse itself, so a
// caller still reads that the stream stored nothing. A bucket write under its caller's context
// (CreateWithin, UpdateWithin, PutWithin, DeleteWithin; writtenWithin) sends under a context that
// ends noStreamMargin earlier, so a send of it that runs into that end answers the context's end,
// a deadline or a cancel, and that is the answer returned: a write no stream takes until its bound
// usually ends so. That is why this loop is the bus's and not nats.go's RetryAttempts(-1):
// nats.go's loop sends again with a ctx that ended in its pause and answers ctx's error
// (js.go:598-618), which the stored path must read as a send that may have stored the message
// (sendUnanswered); the bucket's legacy writes take no publish options at all; and a delete's
// options (nats.DeleteOpt) cannot be read outside nats.go to build the publish here. Any other
// answer is returned at once.
// A send already in flight when the bound ends is answered by its own wait, which the stored path
// reads as a send that may have stored the message (sendUnanswered).
func sentAgainWhileNoStream[T any](ctx context.Context, send func() (T, error), willNotTake func(context.Context) bool) (T, error) {
	for sent := 1; ; sent++ {
		value, err := send()
		if !isNoStreamResponse(err) || willNotTake(ctx) {
			return value, err
		}
		if nearEnd(ctx) || pause(ctx, noStreamPause(sent, rand.Int64N)) != nil || nearEnd(ctx) {
			return value, err
		}
	}
}

// isNoStreamResponse reports whether err is nats.go's answer "no response from stream", from its
// legacy JetStream (nats.ErrNoStreamResponse) or its jetstream package
// (jetstream.ErrNoStreamResponse): the answer sentAgainWhileNoStream sends a write again on.
func isNoStreamResponse(err error) bool {
	return errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, jetstream.ErrNoStreamResponse)
}

// noStreamMargin is how long before its context's deadline a write no stream took is no longer
// sent again (nearEnd), and how much earlier than its caller's context a bucket write the jetstream
// handle sends ends (writtenWithin). Deadline timers can report late under load, so the retry
// decision reads the deadline directly and keeps a 100 ms margin.
const noStreamMargin = 100 * time.Millisecond

// nearEnd reports whether ctx has ended or its deadline is within noStreamMargin, read from the
// deadline itself rather than from ctx's end (noStreamMargin).
func nearEnd(ctx context.Context) bool {
	if ctx.Err() != nil {
		return true
	}
	deadline, ok := ctx.Deadline()
	return ok && time.Until(deadline) < noStreamMargin
}

// noStreamPause is the wait after the sent'th send of a write no stream took
// (sentAgainWhileNoStream): a prompt redial's wait in its sent'th round (promptRedialWait), which
// grows with each send up to a cap and is drawn anew each time.
func noStreamPause(sent int, draw func(n int64) int64) time.Duration {
	return promptRedialWait(sent, draw)
}

// streamGone reports whether read, one read of a bucket stream's info, made within ctx and its
// run's read limit (limitedRead), says a bucket write no stream took will not be taken by sending
// it again (sentAgainWhileNoStream). A member that has the stream's assignment but has not built
// its local copy yet can answer STREAM.INFO with "stream not found" (streamNotFound), so on that
// answer listed reads the meta leader's $JS.API.STREAM.NAMES filtered by the bucket's subject
// within the same run's read limit (streamAssigned): if the stream is listed, the write keeps
// being sent again; if it is absent, or the names read is refused, unanswered, or fails with any
// error, it falls back to stop. An info read that succeeds, draws no answer, or fails with any
// other error never calls listed and says nothing against sending again. It is the bucket writes'
// reading (sentAgainOn): a bucket's stream captures every key's subject ($KV.<bucket>.>), so a
// bucket stream that is there takes the write once its leader serves. The stored path reads the
// stream's subjects too (streamWillNotTake).
func streamGone(ctx context.Context, owner *Client, read func() error, listed func(context.Context) (bool, error)) bool {
	limit := readLimitOf(ctx)
	_, _, answered, err := limitedRead(ctx, limit, func() (struct{}, error) { return struct{}{}, read() })
	if !answered || !streamNotFound(err) {
		return false
	}
	return !streamAssigned(ctx, limit, owner, listed)
}

// streamWillNotTake reports whether read, one read of the info of the stream a stored publish
// expects (the notification stream, or CIEventsStream for a CI publish; sendStored), made within
// ctx and its run's read limit (limitedRead), says a publish to subject that no stream took will
// not be taken by sending it again (sentAgainWhileNoStream): the read is answered with the
// stream's configuration, none of whose subjects captures subject (subjectsCapture), or with
// "stream not found" (streamNotFound) and the meta leader's $JS.API.STREAM.NAMES read (listed,
// streamAssigned) does not list the stream, or the server refuses the read (ErrPublishDenied, which
// read names as the client's own JetStream context names a refusal: refusalReads). A lagging member
// that has the assignment but has not built its local copy yet can answer STREAM.INFO with "stream
// not found", so listed tells an applied recreation from a deletion; a refusal, silence, or any
// error on listed falls back to stop. A narrowed-subject answer never reaches listed. It is the
// stored path's reading (sendStored). During a stream leader's first moments, which the loop sends
// again for, the stream's configured subjects capture the subject; during a narrowing, as a hub
// move's quiesce narrows a role's kept lane, they do not, and the publish is sent once. A refused
// read is a grant that lacks the stream's info, a misconfiguration no send again can change: sent
// again, the publish would only draw the same refusal until its bound. So it stops after that one
// send, as for a stream that is gone, and the connection's report of the refusal, one ERROR line
// naming the refused subject (Connect's AsyncErrorCB), is the one line the publish logs for it.
// Under such a grant a leader change of the stream fails each publish rather than sending it
// again. An info read that draws no answer, or that is answered with any other error, says
// nothing against sending again. The subjects it reads answer this one question: the deployed
// subjects the client holds (Client.deployedSubjects, DeployedStreamCaptures) stay as they were,
// so the publish still fails with its own send's answer, nats.ErrNoStreamResponse.
func streamWillNotTake(ctx context.Context, subject string, owner *Client, read func() (*nats.StreamInfo, error), listed func(context.Context) (bool, error)) bool {
	limit := readLimitOf(ctx)
	info, _, answered, err := limitedRead(ctx, limit, read)
	if !answered {
		return false
	}
	if err != nil {
		if errors.Is(err, ErrPublishDenied) {
			return true
		}
		if !streamNotFound(err) {
			return false
		}
		return !streamAssigned(ctx, limit, owner, listed)
	}
	return !subjectsCapture(info.Config.Subjects, subject)
}

// streamAssigned reports whether listed, one read of the meta leader's $JS.API.STREAM.NAMES
// filtered by subject, made within ctx and limit (limitedRead), lists the stream: true means the
// meta leader holds an applied assignment and the member that answered STREAM.INFO with not found
// lags behind it, so the write keeps being sent again; false means the stream is absent
// (deleted), or the read was refused, drew no answer within limit, or failed with any error,
// falling back to stop as gone. A server refusal (ErrPublishDenied) is logged once per owner at
// WARN; a nil owner logs nothing.
func streamAssigned(ctx context.Context, limit *readLimit, owner *Client, listed func(context.Context) (bool, error)) bool {
	readCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	found, _, answered, err := limitedRead(ctx, limit, func() (bool, error) {
		return listed(readCtx)
	})
	if !answered {
		return false
	}
	if err != nil {
		if errors.Is(err, ErrPublishDenied) {
			owner.logStreamNamesRefusal(err)
		}
		return false
	}
	return found
}

// logStreamNamesRefusal logs, once per owning client, that the server refused $JS.API.STREAM.NAMES
// so a write no stream took was classified gone without the meta leader's assignment read. A nil
// client logs nothing.
func (c *Client) logStreamNamesRefusal(err error) {
	if c == nil || !c.streamNamesRefusalLogged.CompareAndSwap(false, true) {
		return
	}
	c.log().Warn("envoy nats STREAM.NAMES refused; write classified gone without meta leader assignment read",
		slog.String("name", c.name),
		slog.String("subject", jsAPI("STREAM.NAMES")),
		slog.String("error", err.Error()),
	)
}
