package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sweepCallBound is the bound cmd/listener's sweep gives each CleanRetired it makes
// (sessionConsumerCallTimeout).
const sweepCallBound = SessionConsumerCallBound

// retiredReadFailure is how a row fails a read of the retired predecessor: refused before it is
// sent, or sent with its reply withheld by the proxy.
type retiredReadFailure int

const (
	readRefused retiredReadFailure = iota + 1
	readWithheld
)

// A clean-up of a session's retired consumers (CleanRetired, as cmd/listener's sweep calls it)
// deletes a retired predecessor only after a read of it that succeeded and found no pull request
// waiting on it. Each row builds a fresh-mode session whose replace retired a predecessor the
// server still holds, opens one pull request on that predecessor from a connection of the row's
// own, and waits until the server reports it waiting. In (a) every read of the predecessor answers
// as the server does; in (b) the clean-up's first read of it answers and every later one fails; in
// (c) every read of it fails. (b) and (c) fail a read three ways: refused before it is sent with an
// error of the form of the server's 10008 answer (clusterNotAvailable); sent on a context with no
// deadline of its own and its reply withheld by the proxy until the read's own bound
// (storedMessageWait, the client sets no request wait); and the same on the sweep's context
// (sweepCallBound). In each of these no delete of the predecessor goes out: the predecessor is
// still held, its request still waiting, and that request got no 409. In (d) no pull request waits
// on the predecessor and the clean-up deletes it, so the row can see a delete.
//
// The control is the code of c88e5ff8, where the bus read the predecessor a second time behind the
// delete (sessionNamesServer.Delete) and sent the delete when that read failed: row (b)'s refusal
// and its reply withheld to its own bound fail at the no-delete assertion, the delete sent and the
// request answered 409.
func TestACleanUpDeletesARetiredConsumerOnlyAfterAReadThatFindsNoPullRequestWaiting(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	ctx := testwait.Context(t)
	owner, err := ConnectOwningStream([]string{url}, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	conn := testnats.Connect(t, url)
	if _, err := consumernames.CreateSessionBucket(ctx, conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	for _, row := range []struct {
		name string
		// failFrom is the clean-up's first read of the predecessor that fails, 0 for none.
		failFrom int
		failure  retiredReadFailure
		sweep    bool
		// waiting is whether a pull request waits on the predecessor.
		waiting bool
	}{
		{name: "a: every read answers", waiting: true},
		{name: "b: later reads refused", failFrom: 2, failure: readRefused, waiting: true},
		{name: "b: later reads withheld to their own bound", failFrom: 2, failure: readWithheld, waiting: true},
		{name: "b: later reads withheld on the sweep's context", failFrom: 2, failure: readWithheld, sweep: true, waiting: true},
		{name: "c: every read refused", failFrom: 1, failure: readRefused, waiting: true},
		{name: "c: every read withheld to its own bound", failFrom: 1, failure: readWithheld, waiting: true},
		{name: "c: every read withheld on the sweep's context", failFrom: 1, failure: readWithheld, sweep: true, waiting: true},
		{name: "d: no request waits"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			session := fmt.Sprintf("ses_retired_delete_%d_%d", row.failFrom, row.failure)
			if row.sweep {
				session += "_sweep"
			}
			if !row.waiting {
				session += "_idle"
			}
			proxy := testnats.StartProxy(t, url)
			consumers, predecessor := retiredPredecessor(t, ctx, proxy.URL(), session)
			var old *oldRequest
			if row.waiting {
				old = sendOldRequest(t, url, predecessor, consumers.pullExpires)
				awaitWaiting(t, consumers, predecessor, 1)
			}

			var mu sync.Mutex
			reads, deletes := 0, 0
			consumers.SetInfoFault(func(name string) error {
				if name != predecessor {
					return nil
				}
				mu.Lock()
				defer mu.Unlock()
				if reads++; row.failFrom == 0 || reads < row.failFrom {
					return nil
				}
				if row.failure == readWithheld {
					if reads == row.failFrom {
						proxy.Withhold(consumerAPI("INFO", name), "")
					}
					return nil
				}
				return fmt.Errorf("bus: read session consumer %s: %w", name,
					&jetstream.APIError{Code: 503, ErrorCode: clusterNotAvailable, Description: "JetStream cluster not available"})
			})
			consumers.SetDeleteSendFault(func(name string) error {
				if name == predecessor {
					mu.Lock()
					deletes++
					mu.Unlock()
				}
				return nil
			})
			clean := context.Background()
			if row.sweep {
				var cancel context.CancelFunc
				clean, cancel = context.WithTimeout(clean, sweepCallBound)
				defer cancel()
			}
			deleted, cleanErr := consumers.CleanRetired(clean, session)
			consumers.SetInfoFault(nil)
			mu.Lock()
			made, sent := reads, deletes
			mu.Unlock()
			info, err := owner.JS().ConsumerInfo(Stream, predecessor, nats.Context(testnats.Context(t)))
			t.Logf("CleanRetired deleted %d (%v); %d reads of the predecessor, %d deletes of it sent; its read now: %v", deleted, cleanErr, made, sent, err)

			if !row.waiting {
				if deleted != 1 || sent != 1 || !errors.Is(err, nats.ErrConsumerNotFound) {
					t.Fatalf("the clean-up of a retired %s no request waits on deleted %d, sent %d deletes of it, and its read now answers %v; want it deleted", predecessor, deleted, sent, err)
				}
				return
			}
			statuses := old.statuses()
			if deleted == 0 && sent == 0 && err == nil && info.NumWaiting == 1 && !statuses[deletedStatus] {
				return
			}
			if sent > 0 && errors.Is(err, nats.ErrConsumerNotFound) && !statuses[deletedStatus] {
				statuses = testwait.Until(t, "the waiting request's answer to the delete sent under it", func() (map[string]bool, bool) {
					statuses := old.statuses()
					return statuses, statuses[deletedStatus]
				})
			}
			waiting := -1
			if err == nil {
				waiting = info.NumWaiting
			}
			t.Fatalf("a delete of the retired %s went out under its waiting request: %d deletes sent, CleanRetired deleted %d, its read now %v with %d waiting, the request's statuses %v; want none sent, the predecessor held with its request waiting, and no %s",
				predecessor, sent, deleted, err, waiting, statuses, deletedStatus)
		})
	}
}

// A launch of a session's consumer that the stream refuses at its max_consumers at its first
// attempt (consumernames Names.Replace, which deletes the retired names the server holds to free a
// slot, settleRetired) deletes a retired predecessor only after a read of it that succeeded and
// found no pull request waiting on it. In the first row a pull request waits on the predecessor,
// the launch's first read of it answers as the server does and every later read is refused in the
// form of the server's 10008 answer: no delete of it goes out, and it is still held, its request
// still waiting with no 409. In the second no pull request waits and the launch deletes it. The
// rows lower the stream's max_consumers, which every consumer of the test's server shares, so they
// run one after the other in a test of their own.
//
// The control is the code of c88e5ff8, where the bus read the predecessor a second time behind the
// launch's delete and sent the delete when that read failed: the first row fails at its no-delete
// assertion.
func TestALaunchAtTheConsumerCapDeletesARetiredConsumerOnlyAfterAReadThatFindsNoPullRequestWaiting(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	ctx := testwait.Context(t)
	owner, err := ConnectOwningStream([]string{url}, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	conn := testnats.Connect(t, url)
	if _, err := consumernames.CreateSessionBucket(ctx, conn, ConnRequester{Conn: conn}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name    string
		waiting bool
	}{
		{name: "e: a request waits, later reads refused", waiting: true},
		{name: "e: no request waits"},
	} {
		t.Run(row.name, func(t *testing.T) {
			session := "ses_retired_cap_idle"
			if row.waiting {
				session = "ses_retired_cap_waiting"
			}
			consumers, predecessor := retiredPredecessor(t, ctx, url, session)
			var old *oldRequest
			if row.waiting {
				old = sendOldRequest(t, url, predecessor, consumers.pullExpires)
				awaitWaiting(t, consumers, predecessor, 1)
			}
			info, err := js.StreamInfo(Stream)
			if err != nil {
				t.Fatal(err)
			}
			capped := info.Config
			capped.MaxConsumers = info.State.Consumers
			if _, err := js.UpdateStream(&capped); err != nil {
				t.Fatalf("lower the consumer cap to %d: %v", capped.MaxConsumers, err)
			}
			t.Cleanup(func() {
				if _, err := js.UpdateStream(&info.Config); err != nil {
					t.Errorf("restore the consumer cap to %d: %v", info.Config.MaxConsumers, err)
				}
			})
			sel, err := consumers.fresh.names.Select(ctx, session, nil)
			if err != nil {
				t.Fatal(err)
			}
			subjects := []string{contracts.LegacyAgentSubject(session)}
			filters, err := freshTarget(session, subjects)
			if err != nil {
				t.Fatal(err)
			}

			var mu sync.Mutex
			reads, deletes := 0, 0
			consumers.SetInfoFault(func(name string) error {
				if name != predecessor || !row.waiting {
					return nil
				}
				mu.Lock()
				defer mu.Unlock()
				if reads++; reads < 2 {
					return nil
				}
				return fmt.Errorf("bus: read session consumer %s: %w", name,
					&jetstream.APIError{Code: 503, ErrorCode: clusterNotAvailable, Description: "JetStream cluster not available"})
			})
			consumers.SetDeleteSendFault(func(name string) error {
				if name == predecessor {
					mu.Lock()
					deletes++
					mu.Unlock()
				}
				return nil
			})
			var result SessionConsumerStart
			_, launchErr := consumers.fresh.names.Replace(ctx, sel, 0, consumers.freshCreate(session, filters, &result, nil, nil))
			consumers.SetInfoFault(nil)
			consumers.SetDeleteSendFault(nil)
			mu.Lock()
			made, sent := reads, deletes
			mu.Unlock()
			held, err := owner.JS().ConsumerInfo(Stream, predecessor, nats.Context(testnats.Context(t)))
			t.Logf("the launch at the cap answered %v; %d reads of the retired predecessor, %d deletes of it sent; its read now: %v", launchErr, made, sent, err)
			if !row.waiting {
				if sent != 1 || !errors.Is(err, nats.ErrConsumerNotFound) {
					t.Fatalf("the launch at the cap sent %d deletes of the retired %s no request waits on, and its read now answers %v; want it deleted", sent, predecessor, err)
				}
				return
			}
			statuses := old.statuses()
			if sent == 0 && err == nil && held.NumWaiting == 1 && !statuses[deletedStatus] {
				return
			}
			if sent > 0 && errors.Is(err, nats.ErrConsumerNotFound) && !statuses[deletedStatus] {
				statuses = testwait.Until(t, "the waiting request's answer to the delete sent under it", func() (map[string]bool, bool) {
					statuses := old.statuses()
					return statuses, statuses[deletedStatus]
				})
			}
			waiting := -1
			if err == nil {
				waiting = held.NumWaiting
			}
			t.Fatalf("a delete of the retired %s went out under its waiting request at the consumer cap: %d deletes sent, its read now %v with %d waiting, the request's statuses %v; want none sent, the predecessor held with its request waiting, and no %s",
				predecessor, sent, err, waiting, statuses, deletedStatus)
		})
	}
}

// deletedStatus is the status a pull request waiting on a consumer gets when the consumer is
// deleted under it.
const deletedStatus = "409"

// statuses are the statuses the old request's inbox has been sent so far, by code, taking every
// message the inbox holds.
func (o *oldRequest) statuses() map[string]bool {
	got := map[string]bool{}
	for {
		select {
		case msg := <-o.got:
			if status := msg.Header.Get("Status"); status != "" {
				got[status] = true
			}
		default:
			return got
		}
	}
}

// retiredPredecessor connects session consumers of the fresh mode through url, with no request
// wait of their own, so a consumer read whose reply never comes ends at storedMessageWait, and
// gives session a predecessor its replace retired that the server still holds: the delete that
// replace sent of it is failed by the row, so it stays retired for the clean-up. It returns the
// consumers and the predecessor's name.
func retiredPredecessor(t *testing.T, ctx context.Context, url, session string) (*SessionConsumers, string) {
	t.Helper()
	options := []ConnectOption{WithConsumerNames(consumernames.ModeFresh)}
	if end, bounded := testwait.GiveUpAt(t); bounded {
		options = append(options, WithStartHangGuard(time.Until(end)))
	}
	consumers, err := ConnectSessionConsumers([]string{url}, 0, nil, options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	subjects := []string{contracts.LegacyAgentSubject(session)}
	filters, err := freshTarget(session, subjects)
	if err != nil {
		t.Fatal(err)
	}
	created, err := consumers.Ensure(ctx, session, subjects, 0)
	if err != nil {
		t.Fatal(err)
	}
	sel, err := consumers.fresh.names.Select(ctx, session, nil)
	if err != nil {
		t.Fatal(err)
	}
	consumers.SetDeleteSendFault(func(name string) error {
		if name == created.Name {
			return errors.New("the row holds the predecessor's delete")
		}
		return nil
	})
	var result SessionConsumerStart
	replaced, err := consumers.fresh.names.Replace(ctx, sel, created.StartSeq, consumers.freshCreate(session, filters, &result, nil, nil))
	consumers.SetDeleteSendFault(nil)
	if err != nil {
		t.Fatalf("replace the current: %v", err)
	}
	if replaced.Record.Current == created.Name {
		t.Fatalf("the replace left %s current", created.Name)
	}
	return consumers, created.Name
}
