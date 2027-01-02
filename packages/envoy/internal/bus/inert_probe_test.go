//go:build testhooks

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	probedSubject  = "notifications.probed"
	probedConsumer = "kept"
	probedMessages = 3
)

type heldConsumer struct {
	Config  nats.ConsumerConfig
	Created time.Time
}

type heldStream struct {
	Config    nats.StreamConfig
	Created   time.Time
	Messages  uint64
	FirstSeq  uint64
	LastSeq   uint64
	Consumers map[string]heldConsumer
}

func probedServer(t *testing.T, deny ...string) (*Client, nats.JetStreamContext) {
	t.Helper()
	server := testnats.StartGrantedAnonymously(t, probedGrant(deny...))
	js := holdProbedStream(t, server.AdminURL)
	client, err := Connect([]string{server.URL()})
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return client, js
}

func probedGrant(deny ...string) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}, Deny: deny},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}
}

func holdProbedStream(t *testing.T, adminURL string) nats.JetStreamContext {
	t.Helper()
	js, err := testnats.Connect(t, adminURL).JetStream()
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: Stream, Subjects: []string{"notifications.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	for range probedMessages {
		if _, err := js.Publish(probedSubject, []byte("held")); err != nil {
			t.Fatalf("store a message in the stream: %v", err)
		}
	}
	if _, err := js.AddConsumer(Stream, &nats.ConsumerConfig{Durable: probedConsumer, AckPolicy: nats.AckExplicitPolicy, FilterSubject: probedSubject}); err != nil {
		t.Fatalf("create the consumer: %v", err)
	}
	return js
}

func serverHoldings(t *testing.T, js nats.JetStreamContext) map[string]heldStream {
	t.Helper()
	read := nats.Context(testnats.Context(t))
	held := map[string]heldStream{}
	for name := range js.StreamNames(read) {
		info, err := js.StreamInfo(name, read)
		if err != nil {
			t.Fatalf("read the stream %s: %v", name, err)
		}
		stream := heldStream{Config: info.Config, Created: info.Created, Messages: info.State.Msgs, FirstSeq: info.State.FirstSeq, LastSeq: info.State.LastSeq, Consumers: map[string]heldConsumer{}}
		for consumer := range js.ConsumerNames(name, read) {
			info, err := js.ConsumerInfo(name, consumer, read)
			if err != nil {
				t.Fatalf("read the consumer %s of %s: %v", consumer, name, err)
			}
			stream.Consumers[consumer] = heldConsumer{Config: info.Config, Created: info.Created}
		}
		held[name] = stream
	}
	return held
}

func apiErrors(t *testing.T, js nats.JetStreamContext) uint64 {
	t.Helper()
	info, err := js.AccountInfo(nats.Context(testnats.Context(t)))
	if err != nil {
		t.Fatalf("read the account's JetStream use: %v", err)
	}
	return info.API.Errors
}

func probeUncertainty(subject string) error {
	return &publishUncertain{subject: subject, violation: fmt.Errorf("%w: Permissions Violation for Publish to %q", nats.ErrPermissionViolation, subject)}
}

func writeBody(t *testing.T, write any) []byte {
	t.Helper()
	if write == nil {
		return nil
	}
	if body, ok := write.([]byte); ok {
		return body
	}
	body, err := json.Marshal(write)
	if err != nil {
		t.Fatalf("encode the write %+v: %v", write, err)
	}
	return body
}

func consumerCreate(config nats.ConsumerConfig) map[string]any {
	return map[string]any{"stream_name": Stream, "config": config}
}

func TestAnInertProbeChangesNoStreamAndNoConsumer(t *testing.T) {
	t.Parallel()
	client, js := probedServer(t)
	held := serverHoldings(t, js)
	stream, ok := held[Stream]
	if _, kept := stream.Consumers[probedConsumer]; !ok || !kept || stream.Messages != probedMessages {
		t.Fatalf("the server holds %+v, want the stream %s with %d messages and the consumer %s: a probe's change could not be seen", held, Stream, probedMessages, probedConsumer)
	}
	changedStream := stream.Config
	changedStream.Description = "changed by the write"
	changedConsumer := stream.Consumers[probedConsumer].Config
	changedConsumer.Description = "changed by the write"
	for _, row := range []struct {
		name      string
		subject   string
		write     any
		err       error
		ownerless bool
		probed    bool
	}{
		{name: "a create of a stream that is absent", subject: jsAPI("STREAM.CREATE", "ABSENT"), write: nats.StreamConfig{Name: "ABSENT", Subjects: []string{"absent.>"}, Storage: nats.MemoryStorage}, probed: true},
		{name: "an update of the stream", subject: jsAPI("STREAM.UPDATE", Stream), write: changedStream, probed: true},
		{name: "a create of the consumer under its name and filter", subject: jsAPI("CONSUMER.CREATE", Stream, probedConsumer, probedSubject), write: consumerCreate(changedConsumer), probed: true},
		{name: "a create of a consumer that is absent", subject: jsAPI("CONSUMER.CREATE", Stream, "absent", probedSubject), write: consumerCreate(nats.ConsumerConfig{Durable: "absent", AckPolicy: nats.AckExplicitPolicy, FilterSubject: probedSubject}), probed: true},
		{name: "a create of a consumer with no name", subject: jsAPI("CONSUMER.CREATE", Stream), write: consumerCreate(nats.ConsumerConfig{AckPolicy: nats.AckExplicitPolicy, FilterSubject: probedSubject}), probed: true},
		{name: "a create of a durable that is absent", subject: jsAPI("CONSUMER.DURABLE.CREATE", Stream, "durable"), write: consumerCreate(nats.ConsumerConfig{Durable: "durable", AckPolicy: nats.AckExplicitPolicy}), probed: true},
		{name: "a purge of the stream", subject: jsAPI("STREAM.PURGE", Stream), probed: true},
		{name: "a delete of the consumer", subject: jsAPI("CONSUMER.DELETE", Stream, probedConsumer), probed: true},
		{name: "a delete of the stream", subject: jsAPI("STREAM.DELETE", Stream)},
		{name: "a publish to the stream's subject", subject: probedSubject, write: []byte("stored")},
		{name: "a key-value write", subject: "$KV.absent.key", write: []byte("stored")},
		{name: "a purge that is not uncertain", subject: jsAPI("STREAM.PURGE", Stream), err: context.DeadlineExceeded},
		{name: "a delete of the consumer with no client", subject: jsAPI("CONSUMER.DELETE", Stream, probedConsumer), ownerless: true},
	} {
		owner, err := client, row.err
		if row.ownerless {
			owner = nil
		}
		if err == nil {
			err = probeUncertainty(row.subject)
		}
		before, answered := apiErrors(t, js), uint64(0)
		if row.probed {
			answered = 1
		}
		if refusal := probedRefusal(testnats.Context(t), owner, &nats.Msg{Subject: row.subject, Data: writeBody(t, row.write)}, err); refusal != nil {
			t.Errorf("the probe after %s = %v, want no refusal: the grant permits %s", row.name, refusal, row.subject)
		}
		if got := apiErrors(t, js) - before; got != answered {
			t.Errorf("JetStream requests answered with an error after %s = %d, want %d", row.name, got, answered)
		}
		if now := serverHoldings(t, js); !reflect.DeepEqual(now, held) {
			t.Errorf("the probe after %s changed what the server holds:\nbefore %+v\nafter  %+v", row.name, held, now)
			held = now
		}
	}
}

func TestAProbeOfASubjectTheGrantRefusesIsTheWritesDefiniteRefusal(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name      string
		subject   string
		err       error
		ownerless bool
		denied    bool
	}{
		{name: "a stream create", subject: jsAPI("STREAM.CREATE", "REFUSED"), denied: true},
		{name: "a stream update", subject: jsAPI("STREAM.UPDATE", Stream), denied: true},
		{name: "a stream purge", subject: jsAPI("STREAM.PURGE", Stream), denied: true},
		{name: "a consumer create with a name and a filter", subject: jsAPI("CONSUMER.CREATE", Stream, "refused", probedSubject), denied: true},
		{name: "a consumer create with no name", subject: jsAPI("CONSUMER.CREATE", Stream), denied: true},
		{name: "a durable create", subject: jsAPI("CONSUMER.DURABLE.CREATE", Stream, "refused"), denied: true},
		{name: "a consumer delete", subject: jsAPI("CONSUMER.DELETE", Stream, "refused"), denied: true},
		{name: "a stream delete", subject: jsAPI("STREAM.DELETE", Stream)},
		{name: "a stream read", subject: jsAPI("STREAM.INFO", "REFUSED")},
		{name: "a stream create with a token too many", subject: jsAPI("STREAM.CREATE", "REFUSED", "more")},
		{name: "a consumer delete that names no consumer", subject: jsAPI("CONSUMER.DELETE", "REFUSED")},
		{name: "a publish to the stream's subject", subject: probedSubject},
		{name: "a key-value write", subject: "$KV.refused.key"},
		{name: "a core publish", subject: "refused.core"},
		{name: "a purge that is not uncertain", subject: jsAPI("STREAM.PURGE", Stream), err: context.DeadlineExceeded},
		{name: "a purge with no client", subject: jsAPI("STREAM.PURGE", Stream), ownerless: true},
	}
	var deny []string
	for _, row := range rows {
		deny = append(deny, row.subject)
	}
	client, _ := probedServer(t, deny...)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			owner, err := client, row.err
			if row.ownerless {
				owner = nil
			}
			if err == nil {
				err = probeUncertainty(row.subject)
			}
			refusal := probedRefusal(testnats.Context(t), owner, &nats.Msg{Subject: row.subject}, err)
			if !row.denied {
				if refusal != nil {
					t.Fatalf("the probe after %s = %v, want none: no probe is sent for it", row.name, refusal)
				}
				return
			}
			if !errors.Is(refusal, ErrPublishDenied) || errors.Is(refusal, ErrPublishUncertain) {
				t.Fatalf("the probe after %s = %v, want ErrPublishDenied", row.name, refusal)
			}
			if want := `Permissions Violation for Publish to "` + row.subject + `"`; !strings.Contains(refusal.Error(), want) {
				t.Fatalf("the probe's refusal = %v, want it to name %q", refusal, want)
			}
		})
	}
}

func TestADefiniteCallReturnsWithinItsBudgetWhileItsCloseIsHeld(t *testing.T) {
	t.Parallel()
	const budget, slack = 2 * time.Second, 3 * time.Second
	client := connectRefused(t, refusingGrant())
	closing, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	hold := func(*nats.Conn) {
		closing <- struct{}{}
		<-release
	}
	client.definiteClose.Store(&hold)
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := client.definiteRequest(ctx, &nats.Msg{Subject: hiddenSubject}, nil)
		answered <- err
	}()
	select {
	case err := <-answered:
		if !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("the definite request to %s, which the grant refuses, = %v, want ErrPublishDenied", hiddenSubject, err)
		}
	case <-time.After(budget + slack):
		t.Fatalf("the definite call has not returned %s after its %s budget began while its connection's close is held", budget+slack, budget)
	}
	testwait.Receive(t, "the definite call to close its connection, so the row holds a close", closing)
}

func TestADefiniteCallHandsOutItsAnswerWhileItsCloseIsHeld(t *testing.T) {
	t.Parallel()
	const budget, guard = time.Minute, 10 * time.Second
	client := connectRefused(t, refusingGrant())
	closing, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	hold := func(*nats.Conn) {
		closing <- struct{}{}
		<-release
	}
	client.definiteClose.Store(&hold)
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := client.definiteRequest(ctx, &nats.Msg{Subject: hiddenSubject}, nil)
		answered <- err
	}()
	testwait.Receive(t, "the close of the connection for a definite answer to be held", closing)
	timer := time.NewTimer(guard)
	defer timer.Stop()
	select {
	case err := <-answered:
		if !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("the definite request to %s, which the grant refuses, = %v, want ErrPublishDenied", hiddenSubject, err)
		}
	case <-timer.C:
		t.Fatalf("the definite call held its known answer for %s after its connection's close began, while the close was held, with its %s budget not yet spent", guard, budget)
	}
}

//nolint:paralleltest // it changes readFloor, which every readWithin in the process reads.
func TestADefiniteCallReturnsWithinItsBudgetWhileItsFallbackFlushIsHeld(t *testing.T) {
	const budget, slack, raisedFloor = 2 * time.Second, 3 * time.Second, 10 * time.Second
	floor := readFloor.Swap(int64(raisedFloor))
	t.Cleanup(func() { readFloor.Store(floor) })
	client := connectRefused(t, refusingGrant())
	flushing, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	hold := func(*nats.Conn) {
		select {
		case flushing <- struct{}{}:
		default:
		}
		<-release
	}
	client.definiteFlush.Store(&hold)
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := definiteCall(ctx, client, func(context.Context, *nats.Conn) (struct{}, error) { return struct{}{}, io.EOF })
		answered <- err
	}()
	select {
	case err := <-answered:
		if !errors.Is(err, errNoDefiniteAnswer) {
			t.Fatalf("the definite call whose flush after the call is held = %v, want no definite answer", err)
		}
	case <-time.After(budget + slack):
		t.Fatalf("the definite call has not returned %s after its %s budget began while its flush after the call is held", budget+slack, budget)
	}
	select {
	case <-flushing:
	default:
		t.Fatal("the definite call never flushed after its call, so the row held no flush")
	}
}

func TestALocalRefusalOfTheDefiniteRepeatLeavesTheSendUncertain(t *testing.T) {
	t.Parallel()
	client := connectRefused(t, refusingGrant())
	const subject = "notifications.oversized"
	oversized := func(nc *nats.Conn) *nats.Msg {
		return &nats.Msg{Subject: subject, Data: make([]byte, nc.MaxPayload()+1)}
	}
	admitted := func() (func(), error) { return func() {}, nil }
	for _, row := range []struct {
		name   string
		local  error
		repeat func(context.Context, *nats.Conn) (any, error)
	}{
		{"stored publish", nats.ErrMaxPayload, func(ctx context.Context, nc *nats.Conn) (any, error) {
			ack, err := publishDefinitely(ctx, nc, oversized(nc))
			return ack, err
		}},
		{"request", nats.ErrMaxPayload, func(ctx context.Context, nc *nats.Conn) (any, error) {
			reply, err := askDefinitely(ctx, nc, oversized(nc), nil)
			return reply, err
		}},
		{"window send", nats.ErrMaxPayload, func(ctx context.Context, nc *nats.Conn) (any, error) {
			reply, err := askAdmitted(ctx, nc, oversized(nc), nil, admitted, func() {})
			return reply, err
		}},
		{"typed read", nats.ErrMaxPayload, func(ctx context.Context, nc *nats.Conn) (any, error) {
			js, err := jetStreamOn(nc, 0)
			if err != nil {
				return nil, err
			}
			info, err := js.StreamInfo(Stream, &nats.StreamInfoRequest{SubjectsFilter: strings.Repeat("a", int(nc.MaxPayload())+1)}, nats.Context(ctx))
			return info, err
		}},
		{"typed key-value lookup whose connection closed before its version check", ErrNoServerVersion, func(_ context.Context, nc *nats.Conn) (any, error) {
			js, err := jetStreamOn(nc, 0)
			if err != nil {
				return nil, err
			}
			nc.Close()
			kv, err := js.KeyValue("refused")
			return kv, err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var refused atomic.Pointer[error]
			repeat := func(ctx context.Context, nc *nats.Conn) (any, error) {
				answer, err := row.repeat(ctx, nc)
				refused.Store(&err)
				return answer, err
			}
			_, err := answeredDefinitely(testnats.Context(t), client, any(nil), probeUncertainty(subject), repeat)
			seen := refused.Load()
			if seen == nil {
				t.Fatalf("the %s's repeat never ran", row.name)
			}
			if !errors.Is(*seen, row.local) {
				t.Fatalf("the %s's repeat ended with %v, want %v from the isolated connection, so the row tested no local refusal", row.name, *seen, row.local)
			}
			if !errors.Is(err, ErrPublishUncertain) || errors.Is(err, row.local) {
				t.Fatalf("the %s whose repeat the isolated connection refused before sending = %v, want the send's uncertainty, as the repeat gave no verdict", row.name, err)
			}
		})
	}
}

func TestADefiniteCallReturnsWithinItsBudgetWhileItsStatusReadIsHeld(t *testing.T) {
	t.Parallel()
	const budget, slack = 2 * time.Second, 3 * time.Second
	client := connectRefused(t, refusingGrant())
	reading, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	hold := func(*nats.Conn) {
		select {
		case reading <- struct{}{}:
		default:
		}
		<-release
	}
	client.definiteStatus.Store(&hold)
	ctx, cancel := context.WithTimeout(t.Context(), budget)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		_, err := definiteCall(ctx, client, func(context.Context, *nats.Conn) (struct{}, error) {
			return struct{}{}, errors.New("a local error that is no answer")
		})
		answered <- err
	}()
	select {
	case err := <-answered:
		if !errors.Is(err, errNoDefiniteAnswer) {
			t.Fatalf("the definite call whose read of its connection's state is held = %v, want no definite answer", err)
		}
	case <-time.After(budget + slack):
		t.Fatalf("the definite call has not returned %s after its %s budget began while its read of its connection's state is held", budget+slack, budget)
	}
	select {
	case <-reading:
	default:
		t.Fatal("the definite call never read its connection's state, so the row held nothing")
	}
}

func TestARepeatThatNoResponderHeardLeavesTheSendUncertain(t *testing.T) {
	t.Parallel()
	client := connectRefused(t, refusingGrant())
	const subject = "repeat.nobody.listens"
	stored := &nats.Msg{Subject: subject, Header: nats.Header{nats.MsgIdHdr: []string{"repeat-nobody-listens"}}, Data: []byte("stored")}
	var seen atomic.Pointer[error]
	_, err := answeredDefinitely(testnats.Context(t), client, (*nats.PubAck)(nil), probeUncertainty(subject), func(ctx context.Context, nc *nats.Conn) (*nats.PubAck, error) {
		ack, err := publishDefinitely(ctx, nc, stored)
		seen.Store(&err)
		return ack, err
	})
	got := seen.Load()
	if got == nil {
		t.Fatal("the stored publish's repeat never ran")
	}
	if !errors.Is(*got, nats.ErrNoResponders) {
		t.Fatalf("the repeat ended with %v, want nats.ErrNoResponders from the server, so the row tested no answer that reached no one", *got)
	}
	if !errors.Is(err, ErrPublishUncertain) || !sendUnanswered(err) {
		t.Fatalf("the stored publish whose repeat no responder heard = %v, want the send's uncertainty beside the repeat's answer, as the first copy may be stored", err)
	}
}

func TestARepeatThatReadAMissKeepsItWhenItsConnectionClosesAfterIt(t *testing.T) {
	t.Parallel()
	client := connectRefused(t, refusingGrant())
	const present = "repeat-miss-present"
	if _, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: present}); err != nil {
		t.Fatalf("create the bucket %s: %v", present, err)
	}
	for _, row := range []struct {
		name string
		miss error
		read func(servedJetStream) error
	}{
		{"a bucket the server does not hold", nats.ErrBucketNotFound, func(js servedJetStream) error {
			_, err := js.KeyValue("repeat-miss-absent")
			return err
		}},
		{"a key the bucket does not hold", nats.ErrKeyNotFound, func(js servedJetStream) error {
			kv, err := js.KeyValue(present)
			if err != nil {
				return err
			}
			_, err = kv.Get("absent")
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var seen atomic.Pointer[error]
			_, err := answeredDefinitely(testnats.Context(t), client, any(nil), probeUncertainty(jsAPI("STREAM.INFO", "KV_"+present)), func(_ context.Context, nc *nats.Conn) (any, error) {
				js, err := jetStreamOn(nc, 0)
				if err == nil {
					err = row.read(js)
				}
				nc.Close()
				seen.Store(&err)
				return nil, err
			})
			got := seen.Load()
			if got == nil {
				t.Fatalf("the repeat of the read of %s never ran", row.name)
			}
			if !errors.Is(*got, row.miss) {
				t.Fatalf("the repeat of the read of %s ended with %v, want %v from the server, so the row tested no miss", row.name, *got, row.miss)
			}
			if !errors.Is(err, row.miss) || errors.Is(err, ErrPublishUncertain) {
				t.Fatalf("the read of %s whose connection of its own closed after the server's answer = %v, want that answer, %v", row.name, err, row.miss)
			}
		})
	}
}

func TestARepeatThatReadAMissKeepsItWhileTheFlushAfterItIsHeld(t *testing.T) {
	t.Parallel()
	const budget, slack = 2 * time.Second, 3 * time.Second
	client := connectRefused(t, refusingGrant())
	const present = "repeat-miss-held-present"
	if _, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: present}); err != nil {
		t.Fatalf("create the bucket %s: %v", present, err)
	}
	flushing, release := make(chan struct{}, 1), make(chan struct{})
	defer close(release)
	hold := func(*nats.Conn) {
		select {
		case flushing <- struct{}{}:
		default:
		}
		<-release
	}
	client.definiteFlush.Store(&hold)
	for _, row := range []struct {
		name string
		miss error
		read func(servedJetStream) error
	}{
		{"a bucket the server does not hold", nats.ErrBucketNotFound, func(js servedJetStream) error {
			_, err := js.KeyValue("repeat-miss-held-absent")
			return err
		}},
		{"a key the bucket does not hold", nats.ErrKeyNotFound, func(js servedJetStream) error {
			kv, err := js.KeyValue(present)
			if err != nil {
				return err
			}
			_, err = kv.Get("absent")
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), budget)
			defer cancel()
			var seen atomic.Pointer[error]
			answered := make(chan error, 1)
			go func() {
				_, err := answeredDefinitely(ctx, client, any(nil), probeUncertainty(jsAPI("STREAM.INFO", "KV_"+present)), func(_ context.Context, nc *nats.Conn) (any, error) {
					js, err := jetStreamOn(nc, 0)
					if err == nil {
						err = row.read(js)
					}
					seen.Store(&err)
					return nil, err
				})
				answered <- err
			}()
			var err error
			select {
			case err = <-answered:
			case <-time.After(budget + slack):
				t.Fatalf("the read of %s has not returned %s after its %s budget began while the flush after its repeat is held", row.name, budget+slack, budget)
			}
			got := seen.Load()
			if got == nil {
				t.Fatalf("the repeat of the read of %s never ran", row.name)
			}
			if !errors.Is(*got, row.miss) {
				t.Fatalf("the repeat of the read of %s ended with %v, want %v from the server, so the row tested no miss", row.name, *got, row.miss)
			}
			select {
			case <-flushing:
			default:
				t.Fatalf("the definite call never flushed after the repeat of the read of %s, so the row held no flush", row.name)
			}
			if !errors.Is(err, row.miss) || errors.Is(err, ErrPublishUncertain) {
				t.Fatalf("the read of %s whose flush after the server's answer was held past its budget = %v, want that answer, %v", row.name, err, row.miss)
			}
		})
	}
}

func TestATypedReadWhoseRepeatNoResponderHeardLeavesTheSendUncertain(t *testing.T) {
	t.Parallel()
	client := connectRefused(t, refusingGrant())
	const stream, consumer, answering = "REPEAT_NOBODY", "reader", "$ANSWERING.API"
	notEnabled := []byte(`{"type":"io.nats.jetstream.api.v1.consumer_info_response","error":{"code":503,"err_code":10076,"description":"jetstream not enabled"}}`)
	var answers atomic.Int32
	if _, err := client.ConnectedConn().Subscribe(answering+".CONSUMER.INFO."+stream+"."+consumer, func(msg *nats.Msg) {
		answers.Add(1)
		_ = msg.Respond(notEnabled)
	}); err != nil {
		t.Fatalf("subscribe the answering consumer info: %v", err)
	}
	if err := client.ConnectedConn().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the answering subscription: %v", err)
	}
	for _, row := range []struct {
		name      string
		prefix    string
		uncertain bool
	}{
		{"a protocol 503, which nats.go turns into JetStream not enabled", "$UNSERVED.API", true},
		{"the server's answer that JetStream is not enabled", answering, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			var seen atomic.Pointer[error]
			_, err := answeredDefinitely(testnats.Context(t), client, (*nats.ConsumerInfo)(nil), probeUncertainty(jsAPI("CONSUMER.INFO", stream, consumer)), func(ctx context.Context, nc *nats.Conn) (*nats.ConsumerInfo, error) {
				js, err := jetStreamOn(nc, 0, nats.APIPrefix(row.prefix))
				if err != nil {
					return nil, err
				}
				info, err := js.ConsumerInfo(stream, consumer, nats.Context(ctx))
				seen.Store(&err)
				return info, err
			})
			got := seen.Load()
			if got == nil {
				t.Fatalf("the consumer info repeat under %s never ran", row.prefix)
			}
			if !errors.Is(*got, nats.ErrJetStreamNotEnabled) {
				t.Fatalf("the consumer info repeat under %s ended with %v, want nats.ErrJetStreamNotEnabled, so the row tested neither form of it", row.prefix, *got)
			}
			if row.uncertain {
				if answers.Load() != 0 {
					t.Fatalf("a responder answered %d consumer info requests, want none, so the 503 under %s was no protocol 503", answers.Load(), row.prefix)
				}
				if !errors.Is(err, ErrPublishUncertain) || !sendUnanswered(err) {
					t.Fatalf("the consumer info whose repeat no responder heard = %v, want the send's uncertainty beside the repeat's answer, as the first copy may have gone out", err)
				}
				return
			}
			if answers.Load() == 0 {
				t.Fatalf("the responder under %s never answered, so the row tested no answer of the server", row.prefix)
			}
			if !errors.Is(err, nats.ErrJetStreamNotEnabled) || errors.Is(err, ErrPublishUncertain) {
				t.Fatalf("the consumer info whose repeat the server answered that JetStream is not enabled = %v, want that answer as the verdict", err)
			}
		})
	}
}

type subjectsReadCaller struct{}

func TestTheDefiniteRepeatOfTheStreamsSubjectsReadRunsInItsCallersContext(t *testing.T) {
	t.Parallel()
	client, _ := probedServer(t, jsAPI("STREAM.INFO", Stream))
	var dials atomic.Int64
	var marked atomic.Bool
	seen := func(ctx context.Context) {
		dials.Add(1)
		if ctx.Value(subjectsReadCaller{}) == t.Name() {
			marked.Store(true)
		}
	}
	client.definiteDialIn.Store(&seen)
	ctx, cancel := context.WithTimeout(context.WithValue(t.Context(), subjectsReadCaller{}, t.Name()), 10*time.Second)
	defer cancel()
	if client.readDeployedSubjectsAs(ctx, client.Connection(), time.Second, 0) {
		t.Fatal("the read of the stream's subjects, which the grant refuses, went on as if it had read them or could not tell")
	}
	if dials.Load() == 0 {
		t.Fatal("the read of the stream's subjects dialed no connection for a definite answer, so the row tested no repeat")
	}
	if !marked.Load() {
		t.Fatal("the definite repeat of the stream's subjects read ran outside its caller's context")
	}
}

func TestTheStartupReadOfTheStreamsSubjectsRepeatsWithinItsOwnWait(t *testing.T) {
	t.Parallel()
	const wait, slack = 500 * time.Millisecond, 3 * time.Second
	client, _ := probedServer(t, jsAPI("STREAM.INFO", Stream))
	release := make(chan struct{})
	defer close(release)
	left := make(chan time.Duration, 1)
	stall := func(ctx context.Context) {
		remaining := time.Duration(-1)
		if deadline, ok := ctx.Deadline(); ok {
			remaining = time.Until(deadline)
		}
		select {
		case left <- remaining:
		default:
		}
		select {
		case <-ctx.Done():
		case <-release:
		}
	}
	client.definiteDialIn.Store(&stall)
	read := make(chan bool, 1)
	go func() { read <- client.readDeployedSubjectsAs(context.Background(), client.Connection(), wait, 0) }()
	select {
	case <-read:
	case <-time.After(wait + slack):
		t.Fatalf("the startup read of the stream's subjects has not returned %s after it began with its own %s wait, while its repeat's dial stalls", wait+slack, wait)
	}
	select {
	case remaining := <-left:
		if remaining < 0 || remaining > wait {
			t.Fatalf("the repeat's dial of the startup read began with %v left, want at most the read's own %s wait", remaining, wait)
		}
	default:
		t.Fatal("the startup read of the stream's subjects dialed no connection for a definite answer, so the row tested no repeat")
	}
}

func TestADefiniteCallKeepsTheAnswerInHandWhenItsBudgetEnds(t *testing.T) {
	t.Parallel()
	const budget, rounds = 1500 * time.Millisecond, 12
	client := connectRefused(t, refusingGrant())
	const present = "definite-answer-in-hand"
	if _, err := client.JS().CreateKeyValue(&nats.KeyValueConfig{Bucket: present}); err != nil {
		t.Fatalf("create the bucket %s: %v", present, err)
	}
	var inHand atomic.Int32
	selecting := func(ctx context.Context, answered func() bool) {
		for !answered() && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		if answered() {
			inHand.Add(1)
		}
		<-ctx.Done()
	}
	client.definiteSelect.Store(&selecting)
	for round := range rounds {
		ctx, cancel := context.WithTimeout(t.Context(), budget)
		_, err := answeredDefinitely(ctx, client, any(nil), probeUncertainty(jsAPI("STREAM.INFO", "KV_"+present)), func(_ context.Context, nc *nats.Conn) (any, error) {
			js, err := jetStreamOn(nc, 0)
			if err != nil {
				return nil, err
			}
			kv, err := js.KeyValue(present)
			if err != nil {
				return nil, err
			}
			_, err = kv.Get("absent")
			return nil, err
		})
		cancel()
		if !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("round %d: a definite call whose miss was in hand when its %s budget ended answered %v, want the miss", round, budget, err)
		}
	}
	if got := inHand.Load(); got != rounds {
		t.Fatalf("the miss was in hand before the budget ended in %d of %d rounds, so the test held no answer in hand", got, rounds)
	}
}

func serveAnswered(t *testing.T, url, subject string, options ...nats.Option) {
	t.Helper()
	responder := testnats.Connect(t, url, options...)
	if _, err := responder.Subscribe(subject, func(m *nats.Msg) { _ = m.Respond([]byte("answered")) }); err != nil {
		t.Fatal(err)
	}
	if err := responder.Flush(); err != nil {
		t.Fatal(err)
	}
}

// TestADefiniteCallWhoseAnswerIsInHandAtTheEndOfItsBudgetKeepsWhatItsConnectionHeard ends each
// definite call's budget with its call's answer in hand. In one mode the call's wait starts only once
// the call has returned and the budget has ended. In the other the wait starts once the call has
// returned, and the verdict, once the flush after the call has its result, waits until the budget has
// ended. An answer that nats.go gave before it sent an ask keeps its cause. A refusal that the answer to
// a PING behind the refused publish confirmed, or a refused reply subscription of an ask, is the answer
// over the call's own error, and a refused publish of the call that no PING's answer confirmed leaves
// no definite answer, also where the connection received a message. It catches a call that drops the
// cause at the end of its budget, and one that keeps the call's own error where its connection heard a
// refusal.
func TestADefiniteCallWhoseAnswerIsInHandAtTheEndOfItsBudgetKeepsWhatItsConnectionHeard(t *testing.T) {
	t.Parallel()
	const budget, rounds = time.Second, 10
	own := errors.New("the call's own error")
	served := func(ctx context.Context, nc *nats.Conn) error {
		_, err := AskDefinitely(ctx, nc, &nats.Msg{Subject: "definite.served"})
		return err
	}
	for _, row := range []struct {
		name    string
		grant   testnats.Grant
		settles bool
		call    func(context.Context, *nats.Conn) (*nats.Msg, error)
		want    func(error) bool
	}{
		{"an ask that nats.go refused before its send", refusingGrant(), true, func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
			return AskDefinitely(ctx, nc, &nats.Msg{})
		}, func(err error) bool { return errors.Is(err, ErrNoDefiniteAnswer) && errors.Is(err, nats.ErrBadSubject) }},
		{"a refused reply subscription of an ask", refusingGrant("_INBOX.>"), true, func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
			echo, err := nc.SubscribeSync("definite.echo")
			if err != nil {
				return nil, err
			}
			if err := nc.Publish("definite.echo", nil); err != nil {
				return nil, err
			}
			if _, err := echo.NextMsgWithContext(ctx); err != nil {
				return nil, err
			}
			if _, err := AskDefinitely(ctx, nc, &nats.Msg{Subject: "definite.served"}); !errors.Is(err, nats.ErrPermissionViolation) {
				return nil, fmt.Errorf("the ask whose reply subscription was refused answered %w, want nats.ErrPermissionViolation", err)
			}
			return nil, own
		}, func(err error) bool { return errors.Is(err, nats.ErrPermissionViolation) && !errors.Is(err, own) }},
		{"a refusal that a flush confirmed", refusingGrant(), false, func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
			if err := served(ctx, nc); err != nil {
				return nil, err
			}
			if _, err := AskDefinitely(ctx, nc, &nats.Msg{Subject: hiddenSubject}); !errors.Is(err, ErrPublishDenied) {
				return nil, fmt.Errorf("the ask of %s answered %w, want ErrPublishDenied", hiddenSubject, err)
			}
			return nil, own
		}, func(err error) bool { return errors.Is(err, ErrPublishDenied) && !errors.Is(err, own) }},
		{"a refused publish that no flush confirmed", refusingGrant(), false, func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
			if err := served(ctx, nc); err != nil {
				return nil, err
			}
			refusals := askRefusalsOf(nc)
			if err := nc.Publish(hiddenSubject, nil); err != nil {
				return nil, err
			}
			for ctx.Err() == nil {
				refusals.mu.Lock()
				_, heard := refusals.published[hiddenSubject]
				refusals.mu.Unlock()
				if heard {
					return nil, own
				}
				time.Sleep(time.Millisecond)
			}
			return nil, fmt.Errorf("the refusal of the publish to %s was not heard: %w", hiddenSubject, ctx.Err())
		}, func(err error) bool {
			return !errors.Is(err, own) && (errors.Is(err, ErrNoDefiniteAnswer) || errors.Is(err, ErrPublishDenied))
		}},
	} {
		for _, mode := range []struct {
			name    string
			settled bool
		}{
			{name: "its wait starting after the budget"},
			{name: "its verdict held past the budget after the flush", settled: true},
		} {
			t.Run(row.name+", "+mode.name, func(t *testing.T) {
				t.Parallel()
				client := connectRefused(t, row.grant)
				serveAnswered(t, client.Connection().ConnectedUrl(), "definite.served", nats.CustomInboxPrefix("_SERVED"))
				var inHand, held, reached atomic.Int32
				selecting := func(ctx context.Context, answered func() bool) {
					for !answered() && ctx.Err() == nil {
						time.Sleep(time.Millisecond)
					}
					if answered() {
						inHand.Add(1)
					}
					if !mode.settled {
						<-ctx.Done()
					}
				}
				client.definiteSelect.Store(&selecting)
				if mode.settled {
					settling := func(ctx context.Context) {
						held.Add(1)
						<-ctx.Done()
					}
					client.definiteSettle.Store(&settling)
				}
				call := func(ctx context.Context, nc *nats.Conn) (*nats.Msg, error) {
					reply, err := row.call(ctx, nc)
					if errors.Is(err, own) || errors.Is(err, nats.ErrBadSubject) {
						reached.Add(1)
					}
					return reply, err
				}
				for n := range rounds {
					ctx, cancel := context.WithTimeout(t.Context(), budget)
					_, err := definiteCall(ctx, client, call)
					cancel()
					if !row.want(err) {
						t.Fatalf("round %d: the definite call whose answer was in hand when its %s budget ended answered %v", n, budget, err)
					}
				}
				if got, ended := inHand.Load(), reached.Load(); got != rounds || ended != rounds || mode.settled && row.settles && held.Load() != rounds {
					t.Fatalf("the call's answer was in hand before the budget ended in %d of %d rounds, the call reached its end in %d and the verdict was held after the flush in %d, so the test held no answer in hand", got, rounds, ended, held.Load())
				}
			})
		}
	}
}

func TestADefiniteCallKeepsTheDenialInHandWhenItsBudgetEndsAfterARefusal(t *testing.T) {
	t.Parallel()
	const wait, budgetWakes, flushWakes, most = 10 * time.Second, 8, 1, 400
	const stream = "DEFINITE_DENIAL_IN_HAND"
	refused := jsAPI("STREAM.INFO", stream)
	client := connectRefused(t, probedGrant(refused))
	var end context.CancelFunc
	var reading *atomic.Bool
	var inHand, waiting bool
	var woken refusedWake
	selecting := func(ctx context.Context, queued func() bool) {
		for !queued() && ctx.Err() == nil {
			time.Sleep(time.Millisecond)
		}
		if ctx.Err() == nil {
			inHand, waiting = true, reading.Load()
			end()
		}
		<-ctx.Done()
	}
	wake := func(by refusedWake) { woken = by }
	client.definiteRefusedSelect.Store(&selecting)
	client.definiteRefusedWake.Store(&wake)
	wakes := map[refusedWake]string{wokenByFlush: "the flush's verdict", wokenByBudget: "the budget's end"}
	woke := map[refusedWake]int{}
	round := 0
	for ; woke[wokenByBudget] < budgetWakes || woke[wokenByFlush] < flushWakes; round++ {
		if round == most {
			t.Fatalf("in %d rounds the budget's end woke the refused wait of the definite call in %d and the flush's verdict in %d, want at least %d and %d, so the test did not reach each way out of the wait", most, woke[wokenByBudget], woke[wokenByFlush], budgetWakes, flushWakes)
		}
		ctx, cancel := context.WithTimeout(t.Context(), wait)
		read := new(atomic.Bool)
		end, reading, inHand, waiting, woken = cancel, read, false, false, 0
		_, err := answeredDefinitely(ctx, client, (*nats.StreamInfo)(nil), probeUncertainty(refused), func(ctx context.Context, nc *nats.Conn) (*nats.StreamInfo, error) {
			js, err := jetStreamOn(nc, 0)
			if err != nil {
				return nil, err
			}
			read.Store(true)
			info, err := js.StreamInfo(stream, nats.Context(ctx))
			read.Store(false)
			return info, err
		})
		cancel()
		if !inHand {
			t.Fatalf("round %d: the flush after the refusal of %s queued no verdict before the budget ended, so the round held no denial in hand", round, refused)
		}
		if !waiting {
			t.Fatalf("round %d: the typed read of %s was not waiting for its reply when the budget ended, so the round tested no call that waits", round, stream)
		}
		by, ok := wakes[woken]
		if !ok {
			t.Fatalf("round %d: the refused wait of the definite call ended after wake %d, want the flush's verdict or the budget's end", round, woken)
		}
		woke[woken]++
		if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) || !strings.Contains(err.Error(), `denied the publish to "`+refused+`"`) {
			t.Fatalf("round %d: a definite call whose denial of %s was in hand when its budget ended answered %v after %s woke its refused wait, want ErrPublishDenied naming it", round, refused, err, by)
		}
	}
	t.Logf("in %d rounds the budget's end woke the refused wait in %d and the flush's verdict in %d, and each answered the denial", round, woke[wokenByBudget], woke[wokenByFlush])
}
