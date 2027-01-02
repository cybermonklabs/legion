//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var refusalOnConnection = regexp.MustCompile(`cid:(\d+) .*Publish Violation.*Subject ("(?:[^"\\]|\\.)*")`)

type sameSubjectAsker struct{}

type heldRepeat struct {
	reached, release chan struct{}
}

type sameSubjectSends struct {
	open, armed, heard int
}

type sameSubjectRig struct {
	grant   *testnats.NkeyGrant
	client  *Client
	conn    *nats.Conn
	subject string
	shared  uint64
	handled atomic.Int64

	mu           sync.Mutex
	gate         chan struct{}
	repeats      map[string]int
	askedRepeats int
	otherDials   int
	held         map[string]*heldRepeat
	repeatConns  []uint64
}

func newSameSubjectRig(t *testing.T, grant *testnats.NkeyGrant, client *Client, subject string) *sameSubjectRig {
	t.Helper()
	conn := client.Connection()
	shared, err := conn.GetClientID()
	if err != nil {
		t.Fatalf("read the id the server gave the shared connection: %v", err)
	}
	r := &sameSubjectRig{grant: grant, client: client, conn: conn, subject: subject, shared: shared, repeats: map[string]int{}, held: map[string]*heldRepeat{}}
	testwait.Until(t, "each connection the client dialed as it connected, beside the shared one, to close before the rig counts definite connections", func() ([]uint64, bool) {
		var open []uint64
		for _, connection := range grant.Connections(t) {
			if connection.Cid != shared && connection.Stop == nil {
				open = append(open, connection.Cid)
			}
		}
		return open, len(open) == 0
	})
	handle := conn.ErrorHandler()
	conn.SetErrorHandler(func(nc *nats.Conn, sub *nats.Subscription, err error) {
		r.mu.Lock()
		gate := r.gate
		r.mu.Unlock()
		if gate != nil {
			<-gate
		}
		handle(nc, sub, err)
		if sub == nil && refusalOfSubject(err, subject) {
			r.handled.Add(1)
		}
	})
	t.Cleanup(r.giveRefusals)
	t.Cleanup(r.releaseRepeats)
	dialed := func(ctx context.Context) {
		asker, _ := ctx.Value(sameSubjectAsker{}).(string)
		r.mu.Lock()
		r.repeats[asker]++
		if asker != "" {
			r.askedRepeats++
		} else {
			r.otherDials++
		}
		held := r.held[asker]
		r.mu.Unlock()
		if held == nil {
			return
		}
		select {
		case <-held.reached:
		default:
			close(held.reached)
		}
		select {
		case <-held.release:
		case <-ctx.Done():
		}
	}
	client.definiteDialIn.Store(&dialed)
	closing := func(nc *nats.Conn) {
		id, _ := nc.GetClientID()
		r.mu.Lock()
		r.repeatConns = append(r.repeatConns, id)
		r.mu.Unlock()
	}
	client.definiteClose.Store(&closing)
	return r
}

func (r *sameSubjectRig) startRound() {
	r.mu.Lock()
	defer r.mu.Unlock()
	clear(r.repeats)
	if r.gate == nil {
		r.gate = make(chan struct{})
	}
}

func (r *sameSubjectRig) giveRefusals() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gate != nil {
		close(r.gate)
		r.gate = nil
	}
}

func (r *sameSubjectRig) holdRepeatOf(asker string) *heldRepeat {
	held := &heldRepeat{reached: make(chan struct{}), release: make(chan struct{})}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.held[asker] = held
	return held
}

func (r *sameSubjectRig) releaseRepeats() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for asker, held := range r.held {
		close(held.release)
		delete(r.held, asker)
	}
}

func (r *sameSubjectRig) repeatsOf(asker string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.repeats[asker]
}

func (r *sameSubjectRig) ask(t *testing.T, asker string, call func(context.Context) error) <-chan error {
	t.Helper()
	answered := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.WithValue(testwait.Context(t), sameSubjectAsker{}, asker))
	go func() {
		defer cancel()
		answered <- call(ctx)
	}()
	return answered
}

func (r *sameSubjectRig) sends() sameSubjectSends {
	openPublishes.mu.Lock()
	defer openPublishes.mu.Unlock()
	var sends sameSubjectSends
	for p := range openPublishes.on[r.conn] {
		if !p.matches(r.subject) {
			continue
		}
		sends.open++
		if p.armed {
			sends.armed++
		}
		if p.violation != nil {
			sends.heard++
		}
	}
	return sends
}

func (r *sameSubjectRig) refusalsByConnection(t *testing.T) map[uint64]int {
	t.Helper()
	quoted := strconv.Quote(r.subject)
	byConnection := map[uint64]int{}
	for line := range strings.SplitSeq(r.grant.Log(), "\n") {
		if !strings.Contains(line, "Publish Violation") || !strings.Contains(line, quoted) {
			continue
		}
		match := refusalOnConnection.FindStringSubmatch(line)
		if match == nil {
			t.Fatalf("UNKNOWN: the server logged a refusal of %s with no connection id that this test can read: %q", r.subject, line)
		}
		if subject, err := strconv.Unquote(match[2]); err != nil || subject != r.subject {
			continue
		}
		id, err := strconv.ParseUint(match[1], 10, 64)
		if err != nil {
			t.Fatalf("UNKNOWN: the server logged a refusal of %s with a connection id this test cannot read: %q: %v", r.subject, line, err)
		}
		byConnection[id]++
	}
	return byConnection
}

func (r *sameSubjectRig) awaitOpen(t *testing.T, what string, want sameSubjectSends, shared int) {
	t.Helper()
	var sends sameSubjectSends
	testwait.Until(t, what, func() (string, bool) {
		var sent int
		sends, sent = r.sends(), r.refusalsByConnection(t)[r.shared]
		return fmt.Sprintf("open sends %+v, and %d refused publishes to %s on the shared connection", sends, sent, r.subject), sends.open == want.open && sends.armed == want.armed && sent == shared
	})
	if sends.heard != want.heard {
		t.Fatalf("%s: %d of the %d open sends had heard a refusal, want %d", what, sends.heard, sends.open, want.heard)
	}
}

func (r *sameSubjectRig) requireDeniedByItsRepeat(t *testing.T, round int, asker string, err error) {
	t.Helper()
	repeats := r.repeatsOf(asker)
	if !errors.Is(err, ErrPublishDenied) || !strings.Contains(fmt.Sprint(err), fmt.Sprintf("Publish to %q", r.subject)) || repeats != 1 {
		t.Fatalf("round %d: %s ended %v after %d repeats, want ErrPublishDenied naming %s from one repeat alone on a connection of its own", round, asker, err, repeats, r.subject)
	}
}

func (r *sameSubjectRig) requireConnections(t *testing.T, round, shared int) {
	t.Helper()
	var asked int
	repeats := testwait.Until(t, fmt.Sprintf("round %d: the connection of each definite call, the repeats' and the client's own, to close", round), func() ([]uint64, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		asked = r.askedRepeats
		return slices.Clone(r.repeatConns), len(r.repeatConns) >= asked+r.otherDials
	})
	byConnection := testwait.Until(t, fmt.Sprintf("round %d: the server to log each refused publish to %s", round, r.subject), func() (map[uint64]int, bool) {
		byConnection, total := r.refusalsByConnection(t), 0
		for _, n := range byConnection {
			total += n
		}
		return byConnection, total >= shared+asked
	})
	if got := byConnection[r.shared]; got != shared {
		t.Fatalf("by round %d the shared connection %d carried %d refused publishes to %s, want %d: one from each request, and no repeat", round, r.shared, got, r.subject, shared)
	}
	alone := 0
	for id, n := range byConnection {
		switch {
		case id == r.shared:
		case !slices.Contains(repeats, id):
			t.Fatalf("by round %d connection %d carried %d refused publishes to %s, and it is neither the shared connection %d nor a repeat's connection %v", round, id, n, r.subject, r.shared, repeats)
		case n != 1:
			t.Fatalf("by round %d the repeat's connection %d carried %d refused publishes to %s, want 1: a repeat goes alone on a connection of its own", round, id, n, r.subject)
		default:
			alone++
		}
	}
	if alone != asked {
		t.Fatalf("by round %d the requests made %d repeats, and %d connections of their own each carried one refused publish to %s, want one such connection for each repeat: refused publishes by connection %v", round, asked, alone, r.subject, byConnection)
	}
}

func (r *sameSubjectRig) awaitHandled(t *testing.T, round, shared int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("round %d: the client to handle each refusal of %s on the shared connection before the next round", round, r.subject), func() (int64, bool) {
		handled := r.handled.Load()
		return handled, handled == int64(shared)
	})
}

func (r *sameSubjectRig) requireSameConnection(t *testing.T) {
	t.Helper()
	if r.client.Connection() != r.conn || r.conn.Stats().Reconnects != 0 {
		t.Fatal("the client replaced or reconnected its connection during the rounds, so the shared connection's records prove nothing")
	}
}

func TestRequestsOpenAtOnceOnOneRefusedSubjectAreDeniedOnlyByTheirOwnRepeat(t *testing.T) {
	t.Parallel()
	t.Run("a forward with a message id and a publish with none, on a stored subject", func(t *testing.T) {
		t.Parallel()
		subject := contracts.AgentSubject(contracts.NoProject, "ses_same_subject")
		seed, public := testnats.User(t)
		grant := testnats.StartNkeyGranted(t, public, "$JS.API.>", "_INBOX.>")
		client, err := ConnectOwningStream([]string{grant.URL}, WithReplicas(1), WithEnvironment(testnats.SeedOnly(seed)))
		if err != nil {
			t.Fatalf("connect as the granted user: %v", err)
		}
		t.Cleanup(client.Close)
		r := newSameSubjectRig(t, grant, client, subject)
		item := contracts.Envelope{EventID: "evt_same_subject", Source: "test", Topic: subject}
		const unnamed, forward = "the publish with no message id", "the forward with a message id"
		for round := 1; round <= overlapRounds; round++ {
			r.startRound()
			published := r.ask(t, unnamed, func(ctx context.Context) error {
				_, err := client.PublishStoredAck(ctx, subject, item, "")
				return err
			})
			r.awaitOpen(t, fmt.Sprintf("round %d: %s to be open and armed, its publish refused by the server and the refusal held from the client", round, unnamed), sameSubjectSends{open: 1, armed: 1}, 2*round-1)
			held := r.holdRepeatOf(forward)
			forwarded := r.ask(t, forward, func(ctx context.Context) error {
				pending, err := client.StartRequestStoredWithin(ctx, subject, item, "same-subject", Keep{})
				if err != nil {
					return err
				}
				_, err = pending.Wait()
				return err
			})
			var forwardErr error
			answered := testwait.Until(t, fmt.Sprintf("round %d: %s to hear a refusal and reach its repeat, or to answer", round, forward), func() (bool, bool) {
				select {
				case <-held.reached:
					return false, true
				case forwardErr = <-forwarded:
					return true, true
				default:
					return false, false
				}
			})
			if !answered {
				r.awaitOpen(t, fmt.Sprintf("round %d: both sends open and armed when %s heard the first refusal, and %s not yet given one", round, forward, unnamed), sameSubjectSends{open: 2, armed: 2, heard: 1}, 2*round)
			}
			r.giveRefusals()
			publishErr := testwait.Receive(t, fmt.Sprintf("round %d: %s to answer once the client has the refusals", round, unnamed), published)
			r.releaseRepeats()
			if !answered {
				forwardErr = testwait.Receive(t, fmt.Sprintf("round %d: %s to answer once its repeat goes", round, forward), forwarded)
			}
			if !errors.Is(publishErr, ErrPublishUncertain) || errors.Is(publishErr, ErrPublishDenied) || !strings.Contains(fmt.Sprint(publishErr), fmt.Sprintf("Publish to %q", subject)) {
				t.Fatalf("round %d: %s ended %v, want ErrPublishUncertain naming %s and no ErrPublishDenied: it cannot go again, so it cannot tell its refusal from the forward's", round, unnamed, publishErr, subject)
			}
			if repeats := r.repeatsOf(unnamed); repeats != 0 {
				t.Fatalf("round %d: %s went %d more times on a connection of its own, want none: a publish with no message id is not safe to send twice", round, unnamed, repeats)
			}
			r.requireDeniedByItsRepeat(t, round, forward, forwardErr)
			r.requireConnections(t, round, 2*round)
			r.awaitHandled(t, round, 2*round)
		}
		r.requireSameConnection(t)
	})
	t.Run("two reads of a JetStream subject", func(t *testing.T) {
		t.Parallel()
		const stream = "ENVOY_SAME_SUBJECT"
		subject := jsAPI("STREAM.INFO", stream)
		seed, public := testnats.User(t)
		grant := testnats.StartNkeyGranted(t, public, "_INBOX.>")
		client, err := Connect([]string{grant.URL}, WithEnvironment(testnats.SeedOnly(seed)))
		if err != nil {
			t.Fatalf("connect as the granted user: %v", err)
		}
		t.Cleanup(client.Close)
		r := newSameSubjectRig(t, grant, client, subject)
		read := func(ctx context.Context) error {
			_, err := client.JS().StreamInfo(stream, nats.Context(ctx))
			return err
		}
		const first, second = "the first read", "the second read"
		for round := 1; round <= overlapRounds; round++ {
			r.startRound()
			firstRead := r.ask(t, first, read)
			r.awaitOpen(t, fmt.Sprintf("round %d: %s to be open and armed, its publish refused by the server and the refusal held from the client", round, first), sameSubjectSends{open: 1, armed: 1}, 2*round-1)
			secondRead := r.ask(t, second, read)
			r.awaitOpen(t, fmt.Sprintf("round %d: both reads open and armed, both publishes refused by the server, and neither read given a refusal", round), sameSubjectSends{open: 2, armed: 2}, 2*round)
			r.giveRefusals()
			r.requireDeniedByItsRepeat(t, round, first, testwait.Receive(t, fmt.Sprintf("round %d: %s to answer", round, first), firstRead))
			r.requireDeniedByItsRepeat(t, round, second, testwait.Receive(t, fmt.Sprintf("round %d: %s to answer", round, second), secondRead))
			r.requireConnections(t, round, 2*round)
			r.awaitHandled(t, round, 2*round)
		}
		r.requireSameConnection(t)
	})
}
