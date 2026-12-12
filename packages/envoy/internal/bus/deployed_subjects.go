package bus

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// streamSubjectsRefresh is how often a client reads the deployed stream's subjects again: a newer
// build that adds a subject while this process runs is followed within it.
const streamSubjectsRefresh = 60 * time.Second

// firstStreamSubjectsRead bounds the read of the deployed stream's subjects that a client that owns
// no stream makes at connect. A server answers it at once, unless the NATS user may not read the
// stream: the server then drops the request, and the read waits out this bound. A client that
// connects in the foreground waits for it at connect, so the server's report of that refusal
// reaches the connection before the client's first publish. A core publish whose flush the report
// reached would otherwise fail as unconfirmed, since the report names another subject
// (confirmPublished, publishDenial); a JetStream publish reads only its own subject's refusal and
// is not affected. A client that connects in the background (WithConnectInBackground) makes this
// read in a hook of its first connection, and its publishes do not wait for it. For a client that
// set no request wait (WithRequestWait) it also bounds each read a judgement makes again
// (startRereadLocked), which a fresh judgement waits for (SubjectsAsk.Uncaptured), and how long
// such a read counts as in flight for a publish's transport, which answers on the subjects the
// client holds meanwhile rather than wait (PublishTakesJetStream); a client that set one bounds
// both by it (subjectsRereadWait), since the read is a wait for one answer of the NATS server.
const firstStreamSubjectsRead = 2 * time.Second

// streamSubjectsRead bounds each read of the deployed stream's subjects followDeployedSubjects
// makes (followRead), for a client that set no request wait (WithRequestWait): one that set it
// waits that long, since the read is a wait for one answer of the NATS server.
const streamSubjectsRead = 10 * time.Second

// streamSubjectsRereadGap is the least time from the end of one read of the deployed stream's
// subjects a judgement makes again (startRereadLocked) to the start of the next. It bounds the
// server's load: however many judgements of topics the stream does not capture come at once - a
// registration naming several, every session following an ad-hoc topic at its heartbeat, a
// publish of each - the client sends at most one STREAM.INFO per gap. A fresh judgement inside the
// gap waits out the rest of it and reads (SubjectsAsk.Uncaptured), so it costs the caller up to
// this much more and never answers on a read made before it asked. A publish's transport answers
// on the subjects the client holds inside the gap (PublishTakesJetStream).
const streamSubjectsRereadGap = 250 * time.Millisecond

// ensureStream ensures the stream through js, for at, the caller that ensures it (streamEnsure),
// and keeps the subjects it carries afterwards as a read of them like any other: numbered as it
// starts, and kept unless the client already keeps a read that started after it (keepSubjects).
// The ensure's own list is what it wrote, after a read of its own, or what that read answered
// when it wrote nothing (the stream needed no change, or a newer
// build's generation owns its settings). A read the client began between the ensure's read and its
// write can be answered before the write lands, so when a read began while the ensure ran, the
// subjects are read back once the ensure ends, numbered as that read-back starts: a read answered
// before the write started before it and keeps nothing over it. An ensure no read began during
// keeps its own list, numbered as the ensure started, as does one whose read-back fails.
// defaultsAnUnsetCap is what the connected server is, read from the version it answers
// (serverDefaultsAnUnsetCap): whether a deployed stream with no consumer cap is one the server
// caps at a default of its own. ctx ends the ensure's waits on the server, which the start's hang
// guard bounds too (ensureStreamWithConfig); the guard is the client's (WithStartHangGuard,
// ownStartGuard), and it and the limits of the ensure's reads run on the client's clock
// (WithClock), each carried by ctx (withStartGuard, withWaitClock).
func (c *Client) ensureStream(ctx context.Context, js nats.JetStreamContext, defaultsAnUnsetCap bool, at streamEnsure) error {
	started := c.subjectsReadSeq.Add(1)
	subjects, err := ensureStreamWithConfig(withStartGuard(withWaitClock(ctx, c.ownClock()), c.ownStartGuard()), c.log(), js, c.streamConfig, defaultsAnUnsetCap, at)
	if err != nil {
		return err
	}
	if c.subjectsReadSeq.Load() != started {
		readBack := c.subjectsReadSeq.Add(1)
		if info, err := js.StreamInfo(Stream); err == nil {
			started, subjects = readBack, info.Config.Subjects
		}
	}
	c.keepSubjects(started, subjects)
	return nil
}

// ensureStreamOn is an owning client's reconnect hook: it ensures the stream on conn after each
// connection event, so a stream lost while the process runs is created again. It reads the
// version off the connection nats.go hands it, so the ensure asks the server it writes to whether
// a stream with no consumer cap is one that server caps (ensureStreamReported), and it looks once
// and waits for nothing: a connection that reports no version has dropped again, and a run of the
// hooks that waited out that outage would keep the next reconnect's run behind it (rewatch). A
// connection reports no version only when it is not CONNECTED, so the run that met it is
// superseded (runSuperseded): it starts no recovery and leaves the hooks due, and the run the next
// connection event brings makes the ensure again (onReconnect, onClosed). Every request of the
// ensure is made under ctx, the run's context (requestsUnder), so one sent on a connection that
// drops ends with it, and the ensure's waits on the server end with it too. The hooks run one at a
// time and this one runs first, so a request whose answer died with a connection that dropped again
// mid-ensure would otherwise hold every hook after it - the KV rewatches among them - for the
// JetStream context's whole 10 s wait. It waits for no election it did not cause (atReconnect): a
// stream it finds with no leader is left to elect one, so the hooks after it run, unless the stream
// must be reconciled, an update that fails at once while the cluster has no quorum; a
// create or a raise it makes is waited out.
func (c *Client) ensureStreamOn(ctx context.Context, conn *nats.Conn) error {
	js, err := JetStreamOn(conn, nats.MaxWait(c.jetStreamWait()))
	if err == nil {
		err = c.ensureStreamReported(lookOnce(), ctx, conn, requestsUnder(ctx, js), atReconnect)
	}
	if err != nil {
		return fmt.Errorf("ensure stream %s: %w", Stream, err)
	}
	return nil
}

// ensureStreamReported ensures the stream through js with what conn's server reports it is
// (Client.connectedDefaultsAnUnsetCap), waiting for that report until versionCtx is done or
// natsversion.VersionWait passes; a connection that reports none in that time ensures nothing and
// answers the error. ctx ends the ensure itself, made for at (ensureStream).
func (c *Client) ensureStreamReported(versionCtx, ctx context.Context, conn *nats.Conn, js nats.JetStreamContext, at streamEnsure) error {
	defaultsAnUnsetCap, err := c.connectedDefaultsAnUnsetCap(versionCtx, conn)
	if err != nil {
		return err
	}
	return c.ensureStream(ctx, c.readsOwnRefusals(conn, js), defaultsAnUnsetCap, at)
}

// lookOnce is a context already done, for a read of the server version that must not wait: given
// it, natsversion.ConnectedVersion answers at its first look.
func lookOnce() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// untilStopped is a context that ends when the client stops (Close or Drain), for a wait that a
// stop must not outlast; the caller cancels it when the wait is over.
func (c *Client) untilStopped() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-c.stopCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

// readDeployedSubjects reads the deployed stream's subjects on conn within timeout and within ctx,
// numbered as it starts (readDeployedSubjectsAs).
func (c *Client) readDeployedSubjects(ctx context.Context, conn *nats.Conn, timeout time.Duration) bool {
	return c.readDeployedSubjectsAs(ctx, conn, timeout, c.subjectsReadSeq.Add(1))
}

// readDeployedSubjectsAs reads the deployed stream's subjects on conn within timeout, and within
// ctx, and keeps them for DeployedStreamCaptures as the read numbered started (subjectsReadSeq),
// unless the client already keeps a read of them that started after this one did (keepSubjects).
// started is taken before the read's request is sent, so a request that asked before it was taken
// asked before this read did (SubjectsAsk). A read that fails keeps what the client held. It
// reports false only when the server refused the read under the NATS user's permissions: such a
// user cannot read them later either, so the client keeps deciding by what it holds, and reads no
// more (subjectsRefused).
func (c *Client) readDeployedSubjectsAs(ctx context.Context, conn *nats.Conn, timeout time.Duration, started uint64) bool {
	js, err := jetstream.New(conn, jetstream.WithDefaultTimeout(timeout))
	if err == nil {
		var subjects []string
		if subjects, err = readStreamSubjects(ctx, clientOwning(conn), conn, js); err == nil {
			c.keepSubjects(started, subjects)
			return true
		}
	}
	if errors.Is(err, ErrPublishDenied) || publishDenial(conn.LastError(), streamInfoSubject) != nil {
		c.log().Info("envoy nats may not read the stream's subjects; the client decides each topic's transport by the subjects it compiles",
			slog.String("name", c.name), slog.String("subject", streamInfoSubject))
		c.subjectsRefused.Store(true)
		return false
	}
	c.log().Debug("envoy nats could not read the stream's subjects", slog.String("name", c.name), slog.String("error", err.Error()))
	return true
}

// subjectsRead is a read of the deployed stream's subjects the client keeps: the subjects it
// answered, and seq, its number among the client's reads, taken as it started
// (Client.subjectsReadSeq).
type subjectsRead struct {
	seq      uint64
	subjects []string
}

// keepSubjects keeps subjects, the answer of the read numbered started (subjectsReadSeq), for
// DeployedStreamCaptures, unless the client already keeps the answer of a read that started after
// it. The client's reads overlap - a judgement's read again (startRereadLocked), the periodic one
// (followDeployedSubjects) and an ensure's (ensureStream) - and end in any order, so a read that
// started before another and ended after it would otherwise put back the older list over the
// newer one: the subjects as they stood before a newer build's start added its own, judged
// uncaptured again until the next read. The compare-and-swap leaves every judgement one atomic load
// of the list it reads.
func (c *Client) keepSubjects(started uint64, subjects []string) {
	if c.beforeSubjectsKept != nil {
		c.beforeSubjectsKept()
	}
	read := &subjectsRead{seq: started, subjects: subjects}
	for {
		kept := c.deployedSubjects.Load()
		if kept != nil && kept.seq > started {
			return
		}
		if c.deployedSubjects.CompareAndSwap(kept, read) {
			return
		}
	}
}

// readDeployedSubjectsUntilRead is the reconnect hook of a client that connects in the background
// and owns no stream: on its first connection, and on each later one until a read has succeeded, it
// reads the deployed subjects within firstStreamSubjectsRead and the run's context, as Connect's
// constructor does at connect for a client that waits. A read that fails fails no hook: the client
// decides by what it holds, as at connect, and followDeployedSubjects reads again.
func (c *Client) readDeployedSubjectsUntilRead(ctx context.Context, conn *nats.Conn) error {
	if c.deployedSubjects.Load() == nil && !c.subjectsRefused.Load() {
		c.readDeployedSubjects(ctx, conn, firstStreamSubjectsRead)
	}
	return nil
}

// streamInfoSubject is the JetStream API subject a read of the stream's configuration is sent on.
const streamInfoSubject = "$JS.API.STREAM.INFO." + Stream

// followDeployedSubjects reads the deployed stream's subjects every interval, while the client is
// connected, until the client stops or the server refuses the read.
func (c *Client) followDeployedSubjects(every time.Duration) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-c.stopCh:
			return
		case <-ticker.C:
		}
		c.mu.Lock()
		conn := c.Conn
		c.mu.Unlock()
		if !conn.IsConnected() {
			continue
		}
		if c.subjectsRefused.Load() || !c.followRead(conn) {
			return
		}
	}
}

// followRead is one read of followDeployedSubjects, within the client's request wait or
// streamSubjectsRead, and until the client stops.
func (c *Client) followRead(conn *nats.Conn) bool {
	ctx, cancel := c.untilStopped()
	defer cancel()
	return c.readDeployedSubjects(ctx, conn, cmp.Or(c.requestWait, streamSubjectsRead))
}

// startKeeperOnce is the reconnect hook of an owning client that connects in the background: it
// ensures the stream on every connection event (ensureStreamOn), and the first ensure that
// succeeds starts the client's keeper with buckets and interval (startKeeper), where every other
// owning client's constructor starts it. It is the client's first hook, and the hooks run one at a
// time (rewatch), so keeping needs no lock of its own. No pass of the keeper runs before that
// first ensure: a pass that read the stream before the ensure's write and wrote after it would put
// back a subject the ensure replaced, and no later ensure would remove it. A client stopped before
// then never starts one.
func (c *Client) startKeeperOnce(buckets []string, interval time.Duration) func(context.Context, *nats.Conn) error {
	keeping := false
	return func(ctx context.Context, conn *nats.Conn) error {
		if err := c.ensureStreamOn(ctx, conn); err != nil {
			return err
		}
		if !keeping {
			keeping = true
			c.startKeeper(*c.streamConfig, buckets, interval)
		}
		return nil
	}
}
