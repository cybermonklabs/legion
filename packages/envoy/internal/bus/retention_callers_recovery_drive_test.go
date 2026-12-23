package bus

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The WARN lines a retention step that failed writes (retentionStepLogged, keepPass).
const (
	retentionNotSwitchedLine     = "envoy nats stream retention not switched; the keeper tries again"
	retentionDurableNotFirstLine = "envoy nats retention durable not created before the stream's ensure"
)

// retentionRig is an owning client of its own on a server of its own, connected through a hold
// (testnats.ReplyHold), that asks for interest retention and makes no retention step until the row
// turns its steps on: its start leaves the stream at limits retention with no retention durable.
// Its keeper runs a pass only when the row moves keeps to the next period, and it reads the
// deployed subjects no more after its start, so each request on the stream is one of the row's
// steps. direct reaches the server on a connection of its own, past the hold.
type retentionRig struct {
	client *Client
	hold   *testnats.ReplyHold
	keeps  *clocktest.Fake
	logs   *capturedLogs
	direct nats.JetStreamContext
}

func newRetentionRig(t *testing.T) *retentionRig {
	t.Helper()
	uri := testnats.URL(t)
	hold := testnats.StartReplyHold(t, uri)
	t.Cleanup(hold.Restore)
	r := &retentionRig{hold: hold, keeps: clocktest.New(time.Now()), logs: captureLogs()}
	client, err := ConnectOwningStream([]string{hold.URL()}, answered(t, WithReplicas(1), WithInterestRetention(true), WithKeepClock(r.keeps),
		WithStreamSubjectsRefresh(time.Hour), WithReconnectWait(10*time.Millisecond), WithLogger(r.logs.logger))...)
	if err != nil {
		t.Fatalf("connect the stream's owner through the hold: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	r.client = client
	if r.direct, err = testnats.Connect(t, uri).JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatalf("open a JetStream context past the hold: %v", err)
	}
	return r
}

// turnStepsOn turns the client's retention steps on as HoldRetention turns them on, without the
// start's steps HoldRetention then makes.
func (r *retentionRig) turnStepsOn() { r.client.retention.enabled.Store(true) }

func (r *retentionRig) retention(t *testing.T) nats.RetentionPolicy {
	t.Helper()
	return readStream(t, r.direct, Stream).Config.Retention
}

// startKeeperPass moves the keeper's clock to its next period once the client reads its connection
// up, so the keeper runs that period's pass, and returns the period.
func (r *retentionRig) startKeeperPass(t *testing.T) time.Time {
	t.Helper()
	testwait.Until(t, "the client to read its connection up before the keeper's pass", func() (bool, bool) {
		up := r.client.Connected()
		return up, up
	})
	next := r.keeps.Now().Add(defaultKeepInterval)
	r.keeps.AwaitArmedAt(t, "the keeper's next period", next)
	r.keeps.Set(next)
	return next
}

// awaitKeeperPass returns once the pass of the period at has ended: the keeper arms the period
// after it only then (keep).
func (r *retentionRig) awaitKeeperPass(t *testing.T, at time.Time) {
	t.Helper()
	r.keeps.AwaitArmedAt(t, "the period after the keeper's pass", at.Add(defaultKeepInterval))
}

// requireLossLogged fails the row unless the client logged a WARN that the switch is left to the
// keeper, naming step and the loss of the connection.
func (r *retentionRig) requireLossLogged(t *testing.T, what, step string) {
	t.Helper()
	records := r.logs.recordsWithMsg(t, retentionNotSwitchedLine)
	for _, record := range records {
		text, _ := record["error"].(string)
		if record["level"] == "WARN" && strings.Contains(text, step) && strings.Contains(text, ErrRequestLostWithConnection.Error()) {
			return
		}
	}
	t.Fatalf("%s logged %v, want a WARN %q naming %q and the loss (%v)", what, records, retentionNotSwitchedLine, step, ErrRequestLostWithConnection)
}

// startStepsLost makes a start's retention steps (HoldRetention) while the hold withholds the reply
// to the first request on prefix and then cuts the connection, refusing every reconnect, and
// requires the steps to return while the client is still disconnected, having logged at WARN that
// the switch is left to the keeper, naming step and the loss, with the stream still at limits
// retention. It restores the hold and waits for the client to reconnect.
func (r *retentionRig) startStepsLost(t *testing.T, prefix, step string) {
	t.Helper()
	const what = "a start's retention steps (HoldRetention)"
	held := heldNow(r.hold, prefix)
	answeredWhileCut(t, r.hold, r.client, what, held, noFlush, runHeld(func() error {
		r.client.HoldRetention()
		return nil
	}))
	r.requireLossLogged(t, what, step)
	if got := r.retention(t); got != nats.LimitsPolicy {
		t.Fatalf("the stream's retention after %s whose request the drop lost = %s, want limits: the switch is left to the keeper", what, got)
	}
}

// A read of a lower generation's retention durable (olderRetentionDurables, under switchRetention)
// whose reply the drop of its connection lost answers the loss, and the switch to interest
// retention is not made:
//   - a start's steps (HoldRetention, retentionStepLogged) log the loss at WARN and return while the
//     connection is still down, leaving the switch to the keeper;
//   - a keeper's pass logs it at WARN, and the keeper's next pass, which its ticker runs whatever
//     the last pass answered (keep), reads the lower durables again and switches the stream.
//
// The hold withholds the reply to the read of generation 1's durable, the first one the step reads,
// then cuts the connection and refuses every reconnect until the step has answered.
//
// The keeper's control is a pass that holds the retention steps back after a failed switch, as a
// grant's refusal holds them back (retentionHold.refusedUntil): the next pass makes no step, and the
// row fails at its check of the stream's retention after that pass.
func TestAnOlderRetentionDurablesReadTheDropLostIsAnsweredAndTheKeepersNextPassSwitches(t *testing.T) {
	t.Parallel()
	older := retentionDurableName(1)
	read := jsAPI("CONSUMER.INFO", Stream, older)
	step := "read the older retention durable " + older
	t.Run("a start's steps log the loss and leave the switch to the keeper", func(t *testing.T) {
		t.Parallel()
		newRetentionRig(t).startStepsLost(t, read, step)
	})
	t.Run("the keeper's next pass switches the stream", func(t *testing.T) {
		t.Parallel()
		r := newRetentionRig(t)
		r.turnStepsOn()
		held := r.hold.Hold(read)
		at := r.startKeeperPass(t)
		testwait.Receive(t, "the hold to withhold the reply to the keeper's read of a lower durable", held.Withheld())
		r.hold.Cut()
		r.awaitKeeperPass(t, at)
		connected := natsReadsConnected(r.client)
		r.hold.Restore()
		if connected {
			t.Fatal("the keeper's pass whose read the drop lost ended only once the client was connected again, want it ended while the client was disconnected")
		}
		r.requireLossLogged(t, "the keeper's pass", step)
		if got := r.retention(t); got != nats.LimitsPolicy {
			t.Fatalf("the stream's retention after the keeper's pass whose read the drop lost = %s, want limits", got)
		}
		r.awaitKeeperPass(t, r.startKeeperPass(t))
		if got := r.retention(t); got != nats.InterestPolicy {
			t.Fatalf("the stream's retention after the keeper's next pass = %s, want interest: that pass reads the lower durables again and switches", got)
		}
	})
}

// A start's delete of a lower generation's retention durable that this build's covers
// (retireOlderRetentionDurables, under switchRetention's retire) whose reply the drop of its
// connection lost answers the loss, and the switch to interest retention after it is not made:
//   - the start's steps (HoldRetention, retentionStepLogged) log the loss at WARN and return while
//     the connection is still down, the stream still at limits retention;
//   - the keeper's next pass, which its ticker runs whatever the start's steps answered (keep),
//     reads the lower durables again and switches the stream to interest retention.
//
// The hold withholds the reply to the delete, which the server makes, then cuts the connection and
// refuses every reconnect until the start's steps have answered.
//
// The keeper's control is a pass with no switch step (keepPass without switchRetention): the stream
// stays at limits retention, and the row fails at its check of the retention after that pass.
func TestALowerRetentionDurablesDeleteTheDropLostIsAnsweredAndTheKeepersNextPassSwitches(t *testing.T) {
	t.Parallel()
	lower := lowerRetentionDurable().Durable
	remove := jsAPI("CONSUMER.DELETE", Stream, lower)
	step := "delete the older retention durable " + lower
	startWithLower := func(t *testing.T) *retentionRig {
		t.Helper()
		r := newRetentionRig(t)
		cfg := lowerRetentionDurable()
		if _, err := r.direct.AddConsumer(Stream, &cfg); err != nil {
			t.Fatalf("create the lower retention durable %s: %v", lower, err)
		}
		return r
	}
	t.Run("a start's steps log the loss and leave the switch to the keeper", func(t *testing.T) {
		t.Parallel()
		startWithLower(t).startStepsLost(t, remove, step)
	})
	t.Run("the keeper's next pass switches the stream", func(t *testing.T) {
		t.Parallel()
		r := startWithLower(t)
		r.startStepsLost(t, remove, step)
		r.awaitKeeperPass(t, r.startKeeperPass(t))
		if got := r.retention(t); got != nats.InterestPolicy {
			t.Fatalf("the stream's retention after the keeper's next pass = %s, want interest: that pass reads the lower durables again and switches", got)
		}
	})
}

// The read of the stream before the retention durable's create (createRetentionDurableFirst) whose
// reply the drop of its connection lost is made again:
//   - on the client's own JetStream context, which the keeper's pass and a start's steps make it on,
//     the read is sent again once the connection is back (readAgain): nothing answers while the
//     connection is down, and once it is back the step creates the durable. The hold withholds the
//     read's reply, then cuts the connection and refuses every reconnect for the outage.
//   - in a reconnect's ensure of the stream (ensureStreamOn, the client's first reconnect hook), the
//     read is made under the run's context (requestsUnder), which the drop ends, so the run lets the
//     hooks go and is superseded, and the run the next connection event brings (rewatch) creates
//     the durable. The hold withholds the reply to the first reconnect's read, then cuts the
//     connection again and lets the next reconnect through.
//
// The first subtest's control is the read made once (js.StreamInfo in place of readAgain): the
// step answers the loss while the connection is down, and the row fails at its outage. The second
// subtest's control is that read made with no context of the run's on it either (ensureStreamOn
// without requestsUnder): it waits out its JetStream wait with the hooks held, and the subtest
// gives up waiting for the first run to log the end of its retention step.
func TestARetentionDurablesFirstReadTheDropLostIsMadeAgain(t *testing.T) {
	t.Parallel()
	t.Run("readAgain sends the read again once the connection is back", func(t *testing.T) {
		t.Parallel()
		r := newRetentionRig(t)
		r.turnStepsOn()
		held := heldNow(r.hold, streamInfoSubject)
		if err := answeredOnceBack(t, r.hold, "the read of the stream before the retention durable's create", held, runHeld(func() error {
			return r.client.createRetentionDurableFirst(testwait.Context(t), r.client.JS())
		})); err != nil {
			t.Fatalf("the step whose read the drop lost = %v, want the durable created once the connection was back", err)
		}
		if _, err := r.direct.ConsumerInfo(Stream, RetentionDurable); err != nil {
			t.Fatalf("the retention durable after the step: %v, want it created", err)
		}
		resent := 0
		for _, record := range r.logs.recordsWithMsg(t, "envoy nats stream request unanswered; sending it again") {
			if record["request"] == Stream+" STREAM.INFO" {
				resent++
			}
		}
		if resent == 0 {
			t.Fatalf("the step logged no send again of its read of the stream, want the read whose reply the drop lost sent again")
		}
	})
	t.Run("a reconnect's run ends its read at the drop and the next run creates the durable", func(t *testing.T) {
		t.Parallel()
		r := newRetentionRig(t)
		r.hold.Cut()
		testwait.Until(t, "the client to read its connection down once the hold was cut", func() (string, bool) {
			return r.client.Connection().Status().String(), !natsReadsConnected(r.client)
		})
		held := r.hold.Hold(streamInfoSubject)
		r.turnStepsOn()
		r.hold.Restore()
		testwait.Receive(t, "the hold to withhold the reply to the first reconnect's read of the stream", held.Withheld())
		r.hold.Cut()
		testwait.Until(t, "the first reconnect's run to log the end of its retention step", func() (int, bool) {
			n := len(r.logs.recordsWithMsg(t, retentionDurableNotFirstLine))
			return n, n > 0
		})
		if natsReadsConnected(r.client) {
			t.Fatal("the client read connected again while the hold still refused every reconnect")
		}
		if _, err := r.direct.ConsumerInfo(Stream, RetentionDurable); !errors.Is(err, nats.ErrConsumerNotFound) {
			t.Fatalf("the retention durable after the run the drop ended: %v, want none created", err)
		}
		r.hold.Restore()
		testwait.Until(t, "the next reconnect's run to create the retention durable", func() (string, bool) {
			_, err := r.direct.ConsumerInfo(Stream, RetentionDurable)
			return fmt.Sprint(err), err == nil
		})
	})
}

// The read of the stream with which the switch to interest retention begins (switchRetention), made
// on the client's own JetStream context, which the keeper's pass and a start's steps make it on,
// whose reply the drop of its connection lost is sent again once the connection is back
// (readAgain): nothing answers while the connection is down, and once it is back the step creates
// the retention durable and switches the stream to interest retention. The hold withholds the read's
// reply, then cuts the connection and refuses every reconnect for the outage.
//
// The control is the read made once (js.StreamInfo in place of readAgain): the step answers the
// loss while the connection is down, and the row fails at its outage.
func TestARetentionSwitchsReadTheDropLostIsReadAgainOnceTheConnectionIsBack(t *testing.T) {
	t.Parallel()
	r := newRetentionRig(t)
	r.turnStepsOn()
	held := heldNow(r.hold, streamInfoSubject)
	if err := answeredOnceBack(t, r.hold, "the switch's read of the stream", held, runHeld(func() error {
		return r.client.switchRetention(testwait.Context(t), r.client.JS(), false)
	})); err != nil {
		t.Fatalf("the switch whose read the drop lost = %v, want the stream switched once the connection was back", err)
	}
	if got := r.retention(t); got != nats.InterestPolicy {
		t.Fatalf("the stream's retention after the switch = %s, want interest", got)
	}
}

// The retention durable's create (ensureRetentionDurable, under createRetentionDurableFirst) whose
// reply the drop of its connection lost answers ErrRequestLostWithConnection at the drop, and the
// step sends it again (sentAgain):
//   - on the client's own connection (the client's requestConfirmed), the step waits for the
//     connection and sends the identical create again once it is back, which the server answers
//     with the durable, and the client confirms the durable. The hold withholds the create's reply,
//     then cuts the connection and refuses every reconnect until the step has logged the create as
//     one it sends again.
//   - on a connection no client owns (RequestConfirmedOnConn), the loss names no client, so the
//     step waits for no connection and sends again after its pause: that send ends at its read of
//     the server's version, which the closed connection reports none of, with no create sent, and
//     the step answers ErrNoServerVersion while the client is still disconnected. The step made
//     again on the client's own JetStream context, as the keeper's next pass makes it, confirms the
//     durable.
//
// The control is the create sent once (r.createConsumer in place of sentAgain): the first subtest
// fails in its wait for the line of the create sent again, the step having answered the loss while
// the connection was down, and the second at its check of the step's answer, the loss in place of
// ErrNoServerVersion.
func TestARetentionDurablesCreateTheDropLostIsSentAgain(t *testing.T) {
	t.Parallel()
	create := jsAPI("CONSUMER.CREATE", Stream, RetentionDurable)
	request := Stream + " CONSUMER.CREATE " + RetentionDurable
	t.Run("on the client's own connection (requestConfirmed)", func(t *testing.T) {
		t.Parallel()
		r := newRetentionRig(t)
		r.turnStepsOn()
		held := heldNow(r.hold, create)
		answers := runHeld(func() error {
			return r.client.createRetentionDurableFirst(testwait.Context(t), r.client.JS())
		})
		awaitWithheld(t, "the retention durable's create", held, withFlush, answers)
		r.hold.Cut()
		testwait.Until(t, "the step to log its lost create as one it sends again (the last read is how many such lines it logged)", func() (int, bool) {
			select {
			case err := <-answers:
				t.Fatalf("the step answered %v while the connection was down, before it logged its lost create as one it sends again", err)
			default:
			}
			lines := sentAgainLines(t, r.logs, request)
			return lines, lines > 0
		})
		if natsReadsConnected(r.client) {
			t.Fatal("the client read connected again while the hold still refused every reconnect")
		}
		r.hold.Restore()
		if err := testwait.Receive(t, "the step's answer once the connection was back", answers); err != nil {
			t.Fatalf("the step whose create the drop lost = %v, want the durable created once the connection was back", err)
		}
		if !r.client.retention.confirmed.Load() {
			t.Fatal("the client has not confirmed the retention durable once the step answered")
		}
		if _, err := r.direct.ConsumerInfo(Stream, RetentionDurable); err != nil {
			t.Fatalf("the retention durable after the step: %v, want it created", err)
		}
	})
	t.Run("on a connection no client owns (RequestConfirmedOnConn)", func(t *testing.T) {
		t.Parallel()
		r := newRetentionRig(t)
		r.turnStepsOn()
		js, err := JetStreamReadingRefusals(testnats.Connect(t, r.hold.URL()), testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open a JetStream context on a connection of its own through the hold: %v", err)
		}
		const what = "the retention durable's create on a connection no client owns"
		held := heldNow(r.hold, create)
		answers := runHeld(func() error {
			return r.client.createRetentionDurableFirst(testwait.Context(t), js)
		})
		awaitWithheld(t, what, held, withFlush, answers)
		r.hold.Cut()
		// The create's connection is not the client's, so its answer can come before the client
		// reads its own connection down; answeredWhileCut's check would then read the client still
		// connected from before the cut.
		testwait.Until(t, "the client to read its own connection down through the cut", func() (string, bool) {
			return r.client.Connection().Status().String(), !natsReadsConnected(r.client)
		})
		err = testwait.Receive(t, what+" whose reply the drop lost", answers)
		r.hold.Restore()
		testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
			return r.client.Connection().Status().String(), natsReadsConnected(r.client)
		})
		if !errors.Is(err, ErrNoServerVersion) {
			t.Fatalf("the step whose create the drop lost on a connection no client owns = %v, want ErrNoServerVersion: the create sent again after the pause ends at its read of the closed connection's version", err)
		}
		var lost []map[string]any
		for _, record := range r.logs.recordsWithMsg(t, sentAgainLine) {
			if record["request"] == request {
				lost = append(lost, record)
			}
		}
		if len(lost) != 1 || !strings.Contains(fmt.Sprint(lost[0]["error"]), ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the step logged %v, want one %q line for %q naming %q", lost, sentAgainLine, request, ErrRequestLostWithConnection)
		}
		if err := r.client.createRetentionDurableFirst(testwait.Context(t), r.client.JS()); err != nil {
			t.Fatalf("the step made again on the client's own JetStream context = %v, want the durable confirmed", err)
		}
		if !r.client.retention.confirmed.Load() {
			t.Fatal("the client has not confirmed the retention durable once the step made again answered")
		}
	})
}
