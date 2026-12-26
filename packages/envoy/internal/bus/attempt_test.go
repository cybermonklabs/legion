package bus

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAttemptClientNeverReconnectsOrRedials(t *testing.T) {
	for _, closeConnection := range []bool{false, true} {
		name := "physical_disconnect"
		if closeConnection {
			name = "closed_before_callback"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			server, uri := testnats.Start(t)
			owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
			if err != nil {
				t.Fatal(err)
			}
			defer owner.Close()
			attempt, err := owner.NewAttempt(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer attempt.Close()
			conn := attempt.Connection()
			if conn.Opts.AllowReconnect || conn.Opts.ReconnectBufSize >= 0 {
				t.Fatal("attempt connection permits reconnect or buffered publication")
			}
			if _, err := attempt.SubscribeCoreChecked("notifications.team.attempt", "attempt", func(*nats.Msg) {}); err != nil {
				t.Fatal(err)
			}
			beforeConns := len(server.Connections(t))
			release := make(chan struct{})
			if closeConnection {
				disconnected := conn.Opts.DisconnectedErrCB
				conn.SetDisconnectErrHandler(func(nc *nats.Conn, err error) {
					<-release
					disconnected(nc, err)
				})
				closed := conn.Opts.ClosedCB
				conn.SetClosedHandler(func(nc *nats.Conn) {
					<-release
					closed(nc)
				})
				defer close(release)
				conn.Close()
			} else {
				conn.Opts.CustomDialer.(*severableDialer).sever()
				testwait.Receive(t, "the attempt to stop after socket loss", attempt.Done())
			}
			if err := attempt.ensureConnWithContext(ctx); err == nil {
				t.Error("ended attempt accepted a new connection request")
			}
			attempt.recover()
			if _, err := attempt.restoreSubscriptions(); err == nil {
				t.Error("ended attempt restored its subscriptions")
			}
			item := contracts.Envelope{EventID: "evt-attempt-ended", Topic: "notifications.team.attempt"}
			if err := attempt.PublishCoreContext(ctx, item.Topic, item); err == nil {
				t.Error("ended attempt published a core message")
			}
			if _, err := attempt.PublishStoredAck(ctx, item.Topic, item, "attempt-ended"); err == nil {
				t.Error("ended attempt stored a publication")
			}
			if attempt.Connection() != conn || conn.Stats().Reconnects != 0 {
				t.Fatal("ended attempt reconnected or installed a replacement")
			}
			if gotConns := len(server.Connections(t)); gotConns != beforeConns {
				t.Fatalf("ended attempt redialed the server: connections %d -> %d", beforeConns, gotConns)
			}
			if !owner.Connected() {
				t.Fatal("ending the attempt ended its ordinary owner")
			}
			ownerBefore := owner.Connection()
			ownerBefore.Close()
			if err := owner.PublishCoreContext(ctx, item.Topic, item); err != nil {
				t.Fatalf("ordinary owner did not recover after close: %v", err)
			}
			if owner.Connection() == ownerBefore || !owner.Connected() {
				t.Fatal("ordinary owner did not install a replacement connection after close")
			}
		})
	}
}

func TestAttemptClientEndsWhenItsContextEnds(t *testing.T) {
	owner := sharedServerClient(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	attempt, err := owner.NewAttempt(ctx)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	defer attempt.Close()
	cancel()
	testwait.Receive(t, "the canceled attempt to stop", attempt.Done())
	testwait.Until(t, "the canceled attempt connection to close", func() (bool, bool) {
		closed := attempt.Connection().IsClosed()
		return closed, closed
	})
	if !owner.Connected() {
		t.Fatal("attempt cancellation closed the ordinary owner")
	}
}

func TestAttemptClientForcedReconnectCannotReachAnotherServer(t *testing.T) {
	ctx := testwait.Context(t)
	first, firstURL := testnats.Start(t)
	second, secondURL := testnats.Start(t)
	owner, err := Connect([]string{firstURL, secondURL}, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	attempt, err := owner.NewAttempt(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Close()
	conn := attempt.Connection()
	beforeFirst, beforeSecond := len(first.Connections(t)), len(second.Connections(t))
	if err := conn.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "forced reconnect to end the physical attempt", attempt.Done())
	testwait.Until(t, "forced reconnect to close the physical attempt connection", func() (bool, bool) {
		closed := conn.IsClosed()
		return closed, closed
	})
	if attempt.Connection() != conn || conn.Stats().Reconnects != 0 {
		t.Fatal("forced reconnect reopened the attempt on another physical connection")
	}
	if gotFirst, gotSecond := len(first.Connections(t)), len(second.Connections(t)); gotFirst != beforeFirst || gotSecond != beforeSecond {
		t.Fatalf("forced reconnect dialed a server: connections (%d, %d) -> (%d, %d)", beforeFirst, beforeSecond, gotFirst, gotSecond)
	}
	if !owner.Connected() {
		t.Fatal("attempt forced reconnect ended its ordinary owner")
	}
}

type attemptTestKeeper struct {
	started chan *nats.Conn
	exited  chan struct{}
}

func (k attemptTestKeeper) Keep(ctx context.Context, conn *nats.Conn) {
	k.started <- conn
	<-ctx.Done()
	close(k.exited)
}

func TestAttemptClientJoinsItsCredentialKeeper(t *testing.T) {
	owner := sharedServerClient(t)
	keeper := attemptTestKeeper{started: make(chan *nats.Conn, 1), exited: make(chan struct{})}
	owner.attemptOptions.credentialKeeper = keeper
	owner.attemptOptions.newAttemptCredential = nil
	attempt, err := owner.NewAttempt(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if conn := testwait.Receive(t, "the attempt credential keeper to start", keeper.started); conn != attempt.Connection() {
		t.Fatal("credential keeper runs on another connection")
	}
	attempt.Close()
	select {
	case <-keeper.exited:
	default:
		t.Fatal("attempt close returned before its credential keeper exited")
	}
	if !owner.Connected() {
		t.Fatal("attempt keeper shutdown closed the ordinary owner")
	}
}

func TestAttemptStoredSendDoesNotResendAfterConnectionLoss(t *testing.T) {
	ctx := testwait.Context(t)
	owner, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	attempt, err := owner.NewAttempt(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Close()
	conn := attempt.Connection()
	resent := false
	attempt.beforeStoredSend = func(resend bool) {
		if resend {
			resent = true
			return
		}
		conn.Close()
	}
	subject := KeptRoleSubject("attempt-send-loss")
	_, err = attempt.PublishStoredAck(ctx, subject, contracts.Envelope{EventID: "evt-attempt-send-loss", Topic: subject}, "attempt-send-loss")
	if err == nil {
		t.Fatal("a send held until connection loss returned a stored acknowledgement")
	}
	if resent || attempt.Connection() != conn || conn.Stats().Reconnects != 0 {
		t.Fatal("the stored send retried on a replacement connection")
	}
}

type exitingAttemptKeeper struct {
	started chan struct{}
	release chan struct{}
}

func (k exitingAttemptKeeper) Keep(context.Context, *nats.Conn) {
	close(k.started)
	<-k.release
}

func TestAttemptClientEndsWhenCredentialKeeperExits(t *testing.T) {
	owner := sharedServerClient(t)
	keeper := exitingAttemptKeeper{started: make(chan struct{}), release: make(chan struct{})}
	owner.attemptOptions.credentialKeeper = keeper
	owner.attemptOptions.newAttemptCredential = nil
	attempt, err := owner.NewAttempt(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Close()
	testwait.Receive(t, "the attempt keeper to enter", keeper.started)
	close(keeper.release)
	testwait.Receive(t, "keeper exit to end the attempt", attempt.Done())
	testwait.Until(t, "keeper exit to close the attempt connection", func() (bool, bool) {
		closed := attempt.Connection().IsClosed()
		return closed, closed
	})
	if !owner.Connected() {
		t.Fatal("attempt keeper exit closed the ordinary owner")
	}
}

func TestAttemptReusesGivenCredentialWithoutReadingEnvironmentAgain(t *testing.T) {
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyAuthorized(t, public)
	environmentReads := 0
	owner, err := Connect([]string{uri}, WithCredential(nats.Nkey(public, func(nonce []byte) ([]byte, error) {
		key, err := nkeys.FromSeed([]byte(seed))
		if err != nil {
			return nil, err
		}
		return key.Sign(nonce)
	}), nil), WithEnvironment(func(string) (string, bool) {
		environmentReads++
		return "", false
	}))
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	before := environmentReads
	attempt, err := owner.NewAttempt(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	defer attempt.Close()
	if !attempt.Connected() || environmentReads != before {
		t.Fatal("attempt did not reuse its owner's credential and resolved dial settings")
	}
}
