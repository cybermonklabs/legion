//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const inHandQuiet = time.Second

type inHandHold struct {
	reached chan struct{}
	proceed func()
}

func holdingFirstInHand(t *testing.T, matches func(context.Context) bool) (func(context.Context), inHandHold) {
	t.Helper()
	var first atomic.Bool
	reached, goOn := make(chan struct{}), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(proceed)
	return func(ctx context.Context) {
		if !matches(ctx) || !first.CompareAndSwap(false, true) {
			return
		}
		close(reached)
		<-goOn
	}, inHandHold{reached: reached, proceed: proceed}
}

func heldInHand[A any](t *testing.T, what string, hold inHandHold, answered <-chan A) {
	t.Helper()
	select {
	case <-hold.reached:
	case got := <-answered:
		t.Fatalf("%s answered %+v before it held its answer in hand", what, got)
	case <-testwait.Context(t).Done():
		t.Fatalf("%s never held its answer in hand", what)
	}
}

func inHandPublish(t *testing.T, client *Client) (subject string, held func(context.Context) bool, publish func(context.Context) error) {
	t.Helper()
	key := "in_hand_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	subject = contracts.AgentSubject(contracts.NoProject, "ses_"+key)
	held = func(ctx context.Context) bool {
		p := openPublishIn(ctx)
		return p != nil && p.matches(subject)
	}
	publish = func(ctx context.Context) error {
		ack, err := client.PublishStoredAck(ctx, subject, contracts.Envelope{Topic: subject, Source: "test", DedupeKey: key}, key)
		if err != nil || ack.Sequence == 0 || ack.Duplicate {
			return fmt.Errorf("the stored publish answered %+v, %v, want the stream's acknowledgement of its one copy", ack, err)
		}
		return nil
	}
	return subject, held, publish
}

func inHandConsumer(t *testing.T, client *Client) string {
	t.Helper()
	durable := "in-hand-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatalf("open a JetStream context: %v", err)
	}
	config := nats.ConsumerConfig{Durable: durable, AckPolicy: nats.AckExplicitPolicy, FilterSubject: DispatchTopicPrefix + ">"}
	if _, err := js.AddConsumer(Stream, &config); err != nil {
		t.Fatalf("create consumer %s: %v", durable, err)
	}
	t.Cleanup(func() { _ = js.DeleteConsumer(Stream, durable) })
	return durable
}

func TestARefusalHeardWhileItsAnswerIsInHandKeepsTheOriginalAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		send func(t *testing.T, client *Client) (refused string, held func(context.Context) bool, call func(context.Context) error)
	}{
		{"stored publish", func(t *testing.T, client *Client) (string, func(context.Context) bool, func(context.Context) error) {
			return inHandPublish(t, client)
		}},
		{"typed consumer-info read", func(t *testing.T, client *Client) (string, func(context.Context) bool, func(context.Context) error) {
			durable := inHandConsumer(t, client)
			return jsAPI("CONSUMER.INFO", Stream, durable), func(context.Context) bool { return true }, func(ctx context.Context) error {
				info, err := client.JS().ConsumerInfo(Stream, durable, nats.Context(ctx))
				if err != nil {
					return fmt.Errorf("the consumer read answered %v, want the info of consumer %s", err, durable)
				}
				if info.Name != durable {
					return fmt.Errorf("the consumer read answered the info of consumer %s, want %s", info.Name, durable)
				}
				return nil
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, _ := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
			refused, held, call := row.send(t, client)
			hook, hold := holdingFirstInHand(t, held)
			var repeated atomic.Bool
			ended := make(chan string, 2)
			dial := func() {
				repeated.Store(true)
				select {
				case ended <- "a definite repeat's dial":
				default:
				}
			}
			client.beforeDefiniteDial.Store(&dial)
			t.Cleanup(func() { client.beforeDefiniteDial.Store(nil) })
			ctx := context.WithValue(testwait.Context(t), answerInHandHoldKey{}, hook)
			answered := make(chan error, 1)
			go func() {
				err := call(ctx)
				select {
				case ended <- "its end":
				default:
				}
				answered <- err
			}()
			heldInHand(t, "the "+row.name, hold, answered)
			hearPublishRefusal(client.Connection(), permissionsViolationOf(refused))
			testwait.Quiet(t, "an end or a definite repeat of the "+row.name+" while its answer is in hand", ended, inHandQuiet,
				"the worker holds the server's answer and only its return is left; no state of the send's says whether it waits for that return or acts on the refusal, and the only later action, the proceed, is what a send that keeps the answer waits for")
			hold.proceed()
			if err := testwait.Receive(t, "the "+row.name+"'s answer", answered); err != nil {
				t.Fatal(err)
			}
			if repeated.Load() {
				t.Fatalf("the %s sent a definite repeat, though its worker held the original answer", row.name)
			}
		})
	}
}

func TestAStoredPublishWhoseCallerCancelsWhileItsAcknowledgementIsInHandKeepsIt(t *testing.T) {
	t.Parallel()
	client, _ := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	_, held, publish := inHandPublish(t, client)
	hook, hold := holdingFirstInHand(t, held)
	ctx, cancel := context.WithCancel(context.WithValue(testwait.Context(t), answerInHandHoldKey{}, hook))
	defer cancel()
	answered := make(chan error, 1)
	go func() { answered <- publish(ctx) }()
	heldInHand(t, "the stored publish", hold, answered)
	cancel()
	testwait.Quiet(t, "the stored publish after its caller's cancel while its acknowledgement is in hand", answered, inHandQuiet,
		"the worker holds the stream's acknowledgement and only its return is left; no state of the publish's says whether it waits for that return or acts on the cancel, and the only later action, the proceed, is what a publish that keeps the acknowledgement waits for")
	hold.proceed()
	if err := testwait.Receive(t, "the stored publish's answer", answered); err != nil {
		t.Fatalf("%v, after its caller's cancel while the worker held that acknowledgement", err)
	}
}

func TestATypedReadWhoseCallerCancelsWhileItsAnswerIsInHandKeepsIt(t *testing.T) {
	t.Parallel()
	client, _ := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	durable := inHandConsumer(t, client)
	hook, hold := holdingFirstInHand(t, func(context.Context) bool { return true })
	ctx, cancel := context.WithCancel(context.WithValue(testwait.Context(t), answerInHandHoldKey{}, hook))
	defer cancel()
	type consumerRead struct {
		name string
		err  error
	}
	answered := make(chan consumerRead, 1)
	go func() {
		info, err := client.JS().ConsumerInfo(Stream, durable, nats.Context(ctx))
		read := consumerRead{err: err}
		if err == nil {
			read.name = info.Name
		}
		answered <- read
	}()
	heldInHand(t, "the consumer read", hold, answered)
	cancel()
	testwait.Quiet(t, "the consumer read after its caller's cancel while its answer is in hand", answered, inHandQuiet,
		"the worker holds the server's answer and only its return is left; no state of the read's says whether it waits for that return or acts on the cancel, and the only later action, the proceed, is what a read that keeps the answer waits for")
	hold.proceed()
	if got := testwait.Receive(t, "the consumer read's answer", answered); got.err != nil || got.name != durable {
		t.Fatalf("the consumer read answered %q, %v after its caller's cancel, want the info of consumer %s that its worker held", got.name, got.err, durable)
	}
}

func TestAServerAnswerIsNamedAsItsOwnWhileAWriteHoldsNatsLock(t *testing.T) {
	t.Parallel()
	client, hold := heldHandshakeClient(t, WithStreamSubjectsRefresh(time.Hour))
	conn := client.Connection()
	missing := "in-hand-missing-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	var first atomic.Bool
	reached, goOn := make(chan struct{}), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(proceed)
	naming := func(err error) {
		if !errors.Is(err, nats.ErrConsumerNotFound) || !first.CompareAndSwap(false, true) {
			return
		}
		close(reached)
		<-goOn
	}
	ctx, cancel := context.WithTimeout(context.WithValue(testwait.Context(t), namingHoldKey{}, naming), 3*time.Second)
	defer cancel()
	call := startHeldCall(func() error {
		_, err := client.JS().ConsumerInfo(Stream, missing, nats.Context(ctx))
		return err
	})
	heldInHand(t, "the read of a missing consumer", inHandHold{reached: reached, proceed: proceed}, call.answer)
	release := hold.HoldWriteLockUnfrozen(t, conn)
	proceed()
	err := answeredWhileHeld(t, conn, "the read of a missing consumer", call)
	release()
	if !errors.Is(err, nats.ErrConsumerNotFound) || errors.Is(err, ErrReconnecting) {
		t.Fatalf("the read of a missing consumer answered %v while a write held nats.go's connection lock, want nats.ErrConsumerNotFound as the server answered it", err)
	}
}

func TestARequestKeepsTheServersAnswerInHandWhenItsConnectionIsLost(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{proxy.URL()}, answered(t, WithStreamSubjectsRefresh(time.Hour))...)
	if err != nil {
		t.Fatalf("connect the read's client: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(proxy.Restore)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatalf("open a JetStream context: %v", err)
	}
	named := namedJetStream(client.Connection(), js)
	missing := "in-hand-lost-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	var first atomic.Bool
	reached, goOn := make(chan context.Context, 1), make(chan struct{})
	proceed := sync.OnceFunc(func() { close(goOn) })
	t.Cleanup(proceed)
	hook := func(ctx context.Context) {
		if !first.CompareAndSwap(false, true) {
			return
		}
		reached <- ctx
		<-goOn
	}
	ctx := context.WithValue(testwait.Context(t), answerInHandHoldKey{}, hook)
	answers := make(chan error, 1)
	go func() {
		_, err := RequestOnConnectionWithoutWait(ctx, client, func(call context.Context) (*nats.ConsumerInfo, error) {
			return named.ConsumerInfo(Stream, missing, nats.Context(call))
		})
		answers <- err
	}()
	var held context.Context
	select {
	case held = <-reached:
	case err := <-answers:
		t.Fatalf("the read of a missing consumer answered %v before it held the server's answer in hand", err)
	case <-testwait.Context(t).Done():
		t.Fatalf("the read of a missing consumer never held the server's answer in hand")
	}
	proxy.Cut()
	testwait.Receive(t, "the read's watch to end the read at the loss of its connection", held.Done())
	proceed()
	err = testwait.Receive(t, "the read's answer", answers)
	if !errors.Is(err, nats.ErrConsumerNotFound) || errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the read of a missing consumer whose answer was in hand when its connection was lost answered %v, want nats.ErrConsumerNotFound as the server answered it, not the loss", err)
	}
}
