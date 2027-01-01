//go:build testhooks

package bus

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	probedOther          = "PROBED_OTHER"
	writtenMark          = "written-by-the-probed-write"
	probedAnsweredWait   = 5 * time.Second
	probedUnansweredWait = 2 * time.Second
	probedHold           = 200 * time.Millisecond
)

type probedWriteServer struct {
	granted *testnats.Granted
	admin   nats.JetStreamContext
	proxy   *testnats.Proxy
	seed    string
	public  string
	subject string
}

func startProbedWriteServer(t *testing.T, subject string) *probedWriteServer {
	t.Helper()
	seed, public := testnats.User(t)
	granted := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: probedGrant(subject)})
	admin := holdProbedStream(t, granted.AdminURL)
	if _, err := admin.AddStream(&nats.StreamConfig{Name: probedOther, Subjects: []string{"probed.other.>"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatalf("create the stream %s: %v", probedOther, err)
	}
	proxy := testnats.StartProxy(t, granted.URL())
	return &probedWriteServer{granted: granted, admin: admin, proxy: proxy, seed: seed, public: public, subject: subject}
}

func (s *probedWriteServer) regrant(t *testing.T, deny ...string) {
	t.Helper()
	s.granted.Regrant(t, testnats.GrantedUser{Public: s.public, Grant: probedGrant(deny...)})
}

type probedWriteRig struct {
	client *Client
	reads  refusalReads
	admin  nats.JetStreamContext
	long   context.Context
}

func (s *probedWriteServer) connect(t *testing.T, wait time.Duration) *probedWriteRig {
	t.Helper()
	client, err := Connect([]string{s.proxy.URL()}, WithEnvironment(testnats.SeedOnly(s.seed)), WithRequestWait(wait))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	reads, ok := client.servedJS().(refusalReads)
	if !ok {
		t.Fatalf("the client's JetStream is a %T, want refusalReads: no write would go through refusedVia", client.servedJS())
	}
	return &probedWriteRig{client: client, reads: reads, admin: s.admin, long: testwait.Context(t)}
}

func (r *probedWriteRig) updateMarked(name string) error {
	info, err := r.admin.StreamInfo(name, nats.Context(r.long))
	if err != nil {
		return err
	}
	_, err = updateStream(r.long, r.client.log(), r.reads, info, func(from *nats.StreamInfo) (nats.StreamConfig, bool) {
		update := from.Config
		update.Description = writtenMark
		return update, true
	}, func(again *nats.StreamInfo) bool { return again.Config.Description == writtenMark })
	return err
}

type probedWritePath struct {
	name    string
	subject string
	bare    bool
	reads   uint64
	write   func(ctx context.Context, r *probedWriteRig) error
}

func requireOneWriteAndOneProbeApart(t *testing.T, path probedWritePath, sent []testnats.APIRequest) {
	t.Helper()
	probeBody, probed := inertProbeBody(path.subject)
	written := func(body []byte) bool {
		if path.bare {
			return len(body) == 0
		}
		return bytes.Contains(body, []byte(writtenMark))
	}
	if !probed || written(probeBody) {
		t.Fatalf("the probe of %s carries %q, which the test cannot tell from the write", path.subject, probeBody)
	}
	var writes, probes []testnats.APIRequest
	others, carried := 0, map[int]int{}
	for _, request := range sent {
		carried[request.Conn]++
		switch {
		case request.Subject != path.subject:
		case bytes.Equal(request.Body, probeBody):
			probes = append(probes, request)
		case written(request.Body):
			writes = append(writes, request)
		default:
			others++
		}
	}
	if len(writes) != 1 || len(probes) != 1 || others != 0 {
		t.Fatalf("through %s the write went %d times, its probe %d times, and %d other sends of %s went, want the write once and its probe once", path.name, len(writes), len(probes), others, path.subject)
	}
	if writes[0].Conn == probes[0].Conn {
		t.Fatalf("the write through %s and its probe both went on connection %d, want the probe on a connection of its own", path.name, writes[0].Conn)
	}
	if got := carried[probes[0].Conn]; got != 1 {
		t.Fatalf("the probe's connection %d carried %d JetStream API requests, want 1, the probe alone", probes[0].Conn, got)
	}
}

func TestEachCallerPathSendsAnUncertainWriteOnceAndItsProbeAloneOnAConnectionOfItsOwn(t *testing.T) {
	t.Parallel()
	marked := func(name, subjects string) *nats.StreamConfig {
		return &nats.StreamConfig{Name: name, Subjects: []string{subjects}, Storage: nats.MemoryStorage, Description: writtenMark}
	}
	consumer := func(name string) nats.ConsumerConfig {
		return nats.ConsumerConfig{Durable: name, AckPolicy: nats.AckExplicitPolicy, FilterSubject: probedSubject, Description: writtenMark}
	}
	requested := func(subject string, body []byte) func(context.Context, *probedWriteRig) error {
		return func(ctx context.Context, r *probedWriteRig) error {
			_, err := r.client.APIRequester().RequestWithContext(ctx, subject, body)
			return err
		}
	}
	onConn := func(subject string, body []byte) func(context.Context, *probedWriteRig) error {
		return func(ctx context.Context, r *probedWriteRig) error {
			_, err := RequestConfirmedMsgOnConn(ctx, r.client.Connection(), &nats.Msg{Subject: subject, Data: body})
			return err
		}
	}
	created, updated, purged := jsAPI("STREAM.CREATE", "PROBED_REQUESTED"), jsAPI("STREAM.UPDATE", Stream), jsAPI("STREAM.PURGE", Stream)
	keptCreate, deleted := jsAPI("CONSUMER.CREATE", Stream, probedConsumer, probedSubject), jsAPI("CONSUMER.DELETE", Stream, probedConsumer)
	update := writeBody(t, marked(Stream, "notifications.>"))
	purge := nats.StreamPurgeRequest{Subject: "notifications." + writtenMark}
	unnamed := nats.ConsumerConfig{AckPolicy: nats.AckExplicitPolicy, FilterSubject: probedSubject, Description: writtenMark}
	paths := []probedWritePath{
		{name: "refusalReads.AddStream", subject: jsAPI("STREAM.CREATE", "PROBED_ADDED"), write: func(ctx context.Context, r *probedWriteRig) error {
			_, err := r.reads.AddStream(marked("PROBED_ADDED", "probed.added.>"), nats.Context(ctx))
			return err
		}},
		{name: "refusalReads.createStream", subject: jsAPI("STREAM.CREATE", "PROBED_CREATED"), write: func(_ context.Context, r *probedWriteRig) error {
			_, err := createStream(r.reads, marked("PROBED_CREATED", "probed.created.>"))
			return err
		}},
		{name: "refusalReads.UpdateStream", subject: updated, write: func(ctx context.Context, r *probedWriteRig) error {
			_, err := r.reads.UpdateStream(marked(Stream, "notifications.>"), nats.Context(ctx))
			return err
		}},
		{name: "refusalReads.updateStreamServed", subject: updated, write: func(ctx context.Context, r *probedWriteRig) error {
			_, err := r.reads.updateStreamServed(marked(Stream, "notifications.>"), servedSettings{allowBatched: true}, nats.Context(ctx))
			return err
		}},
		{name: "refusalReads.PurgeStream", subject: purged, write: func(ctx context.Context, r *probedWriteRig) error {
			return r.reads.PurgeStream(Stream, nats.Context(ctx), &purge)
		}},
		{name: "refusalReads.UpdateConsumer", subject: keptCreate, write: func(ctx context.Context, r *probedWriteRig) error {
			config := consumer(probedConsumer)
			_, err := r.reads.UpdateConsumer(Stream, &config, nats.Context(ctx))
			return err
		}},
		{name: "refusalReads.AddConsumer of a consumer the stream does not hold", subject: jsAPI("CONSUMER.CREATE", Stream, "absent", probedSubject), reads: 1, write: func(ctx context.Context, r *probedWriteRig) error {
			config := consumer("absent")
			_, err := r.reads.AddConsumer(Stream, &config, nats.Context(ctx))
			return err
		}},
		{name: "refusalReads.DeleteConsumer", subject: deleted, bare: true, write: func(ctx context.Context, r *probedWriteRig) error {
			return r.reads.DeleteConsumer(Stream, probedConsumer, nats.Context(ctx))
		}},
		{name: "updateStream of a stream the bus does not keep", subject: jsAPI("STREAM.UPDATE", probedOther), write: func(_ context.Context, r *probedWriteRig) error {
			return r.updateMarked(probedOther)
		}},
		{name: "updateStream of the notifications stream", subject: updated, write: func(_ context.Context, r *probedWriteRig) error {
			return r.updateMarked(Stream)
		}},
		{name: "Client.request of a stream create", subject: created, write: requested(created, writeBody(t, marked("PROBED_REQUESTED", "probed.requested.>")))},
		{name: "Client.request of a stream update", subject: updated, write: requested(updated, update)},
		{name: "Client.request of a stream purge", subject: purged, write: requested(purged, writeBody(t, purge))},
		{name: "Client.request of a named consumer create", subject: keptCreate, write: requested(keptCreate, writeBody(t, consumerCreate(consumer(probedConsumer))))},
		{name: "Client.request of a consumer create with no name", subject: jsAPI("CONSUMER.CREATE", Stream), write: requested(jsAPI("CONSUMER.CREATE", Stream), writeBody(t, consumerCreate(unnamed)))},
		{name: "Client.request of a durable create", subject: jsAPI("CONSUMER.DURABLE.CREATE", Stream, "durable"), write: requested(jsAPI("CONSUMER.DURABLE.CREATE", Stream, "durable"), writeBody(t, consumerCreate(consumer("durable"))))},
		{name: "Client.request of a consumer delete", subject: deleted, bare: true, write: requested(deleted, nil)},
		{name: "RequestConfirmedMsgOnConn of a stream update", subject: updated, write: onConn(updated, update)},
		{name: "RequestConfirmedMsgOnConn of a consumer delete", subject: deleted, bare: true, write: onConn(deleted, nil)},
		{name: "Client.UpdateExistingConsumer", subject: keptCreate, write: func(ctx context.Context, r *probedWriteRig) error {
			_, err := r.client.UpdateExistingConsumer(ctx, Stream, consumer(probedConsumer))
			return err
		}},
	}
	outcomes := []struct {
		name     string
		wait     time.Duration
		denied   bool
		answered uint64
		atDial   func(t *testing.T, s *probedWriteServer) *testnats.Withheld
	}{
		{name: "its probe is admitted", wait: probedAnsweredWait, answered: 1, atDial: func(t *testing.T, s *probedWriteServer) *testnats.Withheld {
			s.regrant(t)
			t.Cleanup(func() { s.regrant(t, s.subject) })
			return nil
		}},
		{name: "its probe gets no answer", wait: probedUnansweredWait, atDial: func(t *testing.T, s *probedWriteServer) *testnats.Withheld {
			held := s.proxy.Withhold(s.subject, "")
			t.Cleanup(held.Drop)
			return held
		}},
		{name: "its probe is refused", wait: probedAnsweredWait, denied: true, atDial: func(*testing.T, *probedWriteServer) *testnats.Withheld { return nil }},
	}
	for _, path := range paths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			s := startProbedWriteServer(t, path.subject)
			for _, outcome := range outcomes {
				t.Run(outcome.name, func(t *testing.T) {
					r := s.connect(t, outcome.wait)
					var dials atomic.Int64
					dialing, ready := make(chan struct{}), make(chan struct{})
					hook := func(ctx context.Context) {
						if dials.Add(1) > 1 {
							return
						}
						select {
						case dialing <- struct{}{}:
						case <-ctx.Done():
							return
						}
						select {
						case <-ready:
						case <-ctx.Done():
						}
					}
					r.client.definiteDialIn.Store(&hook)
					heldPast := func(caller context.Context) {
						if caller.Err() != nil {
							<-time.After(probedHold)
						}
					}
					r.client.definiteEnd.Store(&heldPast)
					before, answeredBefore := len(s.proxy.Traffic().APIRequests), apiErrors(t, s.admin)
					ctx, cancel := context.WithTimeout(t.Context(), outcome.wait)
					defer cancel()
					ended := make(chan error, 1)
					go func() { ended <- path.write(ctx, r) }()
					var held *testnats.Withheld
					var err error
					select {
					case <-dialing:
						held = outcome.atDial(t, s)
						close(ready)
						err = testwait.Receive(t, "the end of the write through "+path.name, ended)
					case err = <-ended:
					case <-testwait.GiveUpContext(t).Done():
						t.Fatalf("the write through %s neither dialed a connection for its probe nor ended", path.name)
					}
					if outcome.denied {
						if !errors.Is(err, ErrPublishDenied) || errors.Is(err, ErrPublishUncertain) {
							t.Errorf("the write through %s = %v, want ErrPublishDenied: %s", path.name, err, outcome.name)
						} else if want := `Permissions Violation for Publish to "` + path.subject + `"`; !strings.Contains(err.Error(), want) {
							t.Errorf("the refusal of the write through %s = %v, want it to name %q", path.name, err, want)
						}
					} else if !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) {
						t.Errorf("the write through %s = %v, want ErrPublishUncertain: %s", path.name, err, outcome.name)
					}
					if got := dials.Load(); got != 1 {
						t.Errorf("the write through %s dialed %d connections for a definite answer, want 1, its probe's", path.name, got)
					}
					if held != nil && held.Requests() != 1 {
						t.Errorf("the proxy withheld %d sends of %s, want 1, the probe", held.Requests(), path.subject)
					}
					if got, want := apiErrors(t, s.admin)-answeredBefore, path.reads+outcome.answered; got != want {
						t.Errorf("JetStream answered %d requests with an error while the write went through %s, want %d", got, path.name, want)
					}
					requireOneWriteAndOneProbeApart(t, path, s.proxy.Traffic().APIRequests[before:])
				})
			}
		})
	}
}

func TestARefusalReadWhoseRepeatGivesNoVerdictBeforeTheCallersDeadlineStaysUncertain(t *testing.T) {
	t.Parallel()
	read := jsAPI("STREAM.INFO", probedOther)
	s := startProbedWriteServer(t, read)
	r := s.connect(t, probedUnansweredWait)
	var dials atomic.Int64
	stalled := func(ctx context.Context) {
		dials.Add(1)
		<-ctx.Done()
		<-time.After(probedHold)
	}
	r.client.definiteDialIn.Store(&stalled)
	ctx, cancel := context.WithTimeout(t.Context(), probedUnansweredWait)
	defer cancel()
	_, err := r.reads.StreamInfo(probedOther, nats.Context(ctx))
	if !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrPublishDenied) {
		t.Fatalf("the read of %s = %v, want ErrPublishUncertain: its repeat gave no verdict before the caller's deadline", read, err)
	}
	if got := dials.Load(); got != 1 {
		t.Fatalf("the read of %s dialed %d connections for a definite answer, want 1, its repeat's", read, got)
	}
}

func TestAnEpochTheRepeatOfARefusedReadAnswersIsAskedAtTheRepeat(t *testing.T) {
	t.Parallel()
	read := jsAPI("STREAM.INFO", probedOther)
	s := startProbedWriteServer(t, read)
	r := s.connect(t, probedAnsweredWait)
	var dials atomic.Int64
	dialing, ready := make(chan struct{}), make(chan struct{})
	hook := func(ctx context.Context) {
		if dials.Add(1) > 1 {
			return
		}
		select {
		case dialing <- struct{}{}:
		case <-ctx.Done():
			return
		}
		select {
		case <-ready:
		case <-ctx.Done():
		}
	}
	r.client.definiteDialIn.Store(&hook)
	before := len(s.proxy.Traffic().APIRequests)
	ctx, cancel := context.WithTimeout(t.Context(), probedAnsweredWait)
	defer cancel()
	type answer struct {
		epoch int64
		asked time.Time
		err   error
	}
	ended := make(chan answer, 1)
	go func() {
		epoch, asked, err := StreamEpochFromLeader(ctx, r.client.Connection(), probedOther)
		ended <- answer{epoch: epoch, asked: asked, err: err}
	}()
	var dialed time.Time
	select {
	case <-dialing:
		dialed = time.Now()
		s.regrant(t)
		close(ready)
	case got := <-ended:
		t.Fatalf("the epoch read of %s = %d, %v before it dialed a connection for its repeat, want the refusal of %s to leave it uncertain", probedOther, got.epoch, got.err, read)
	case <-testwait.GiveUpContext(t).Done():
		t.Fatalf("the epoch read of %s neither dialed a connection for its repeat nor ended", probedOther)
	}
	got := testwait.Receive(t, "the end of the epoch read of "+probedOther, ended)
	info, err := s.admin.StreamInfo(probedOther, nats.Context(r.long))
	if err != nil {
		t.Fatalf("read the stream %s: %v", probedOther, err)
	}
	if want := StreamEpoch(info.Created); got.err != nil || got.epoch != want {
		t.Fatalf("the epoch read of %s = %d, %v; want %d from its repeat on a connection of its own", probedOther, got.epoch, got.err, want)
	}
	var asks []testnats.APIRequest
	for _, request := range s.proxy.Traffic().APIRequests[before:] {
		if request.Subject == read {
			asks = append(asks, request)
		}
	}
	if len(asks) != 2 || asks[0].Conn == asks[1].Conn {
		t.Fatalf("the epoch read sent %s %d times (%+v), want twice: refused on the client's connection, then again on a connection of its own", read, len(asks), asks)
	}
	if !got.asked.After(dialed) || got.asked.After(asks[1].At) {
		t.Fatalf("the epoch read says it asked at %s, want a time after its repeat's connection was dialed at %s (after the refused request at %s) and not after the repeat that answered it at %s", got.asked, dialed, asks[0].At, asks[1].At)
	}
}
