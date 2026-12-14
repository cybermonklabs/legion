package bus_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// attemptLog is what a client's WithPublishAttempt callback was told, in order, since it was last
// taken.
type attemptLog struct {
	mu       sync.Mutex
	subjects []string
}

func (l *attemptLog) record(subject string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.subjects = append(l.subjects, subject)
}

// take is every subject recorded since the last take, which it forgets.
func (l *attemptLog) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	taken := l.subjects
	l.subjects = nil
	return taken
}

// entryPoint is one publish entry point's row: for a run of it named run, the physical subject the
// call publishes on, and the call itself on a client, answering its error. A call that needs a
// stored record to write over writes it on setup, a client that reports no attempt, so the client
// under test makes the one call the row counts.
type entryPoint func(run string, setup *bus.Client) (subject string, call func(ctx context.Context, client *bus.Client) error)

// errUnanswered is a window send's answer when ctx ended before the window answered it, which no
// row takes for the window's own refusal.
var errUnanswered = errors.New("the window did not answer the send")

// attemptAnswer is the answer a window send gives in answer, or errUnanswered once ctx ends first.
func attemptAnswer(ctx context.Context, answer <-chan error) error {
	select {
	case err := <-answer:
		return err
	case <-ctx.Done():
		return errUnanswered
	}
}

// errorOf drops a call's answer and keeps its error.
func errorOf[T any](_ T, err error) error { return err }

// attemptEnvelope is an envelope on topic.
func attemptEnvelope(topic string) contracts.Envelope {
	return contracts.Envelope{EventID: "attempt-" + topic, Source: "test", Topic: topic, DedupeKey: "attempt." + topic, IssuedAt: contracts.NowMillis()}
}

// attemptRole is the role a run names its lanes after: each run has a role, a role topic
// (attemptRoleTopic) and an agent subject (attemptAgentTopic) of its own, so no run's stored write
// meets another's.
func attemptRole(run string) string { return "attempt-" + run }

func attemptRoleTopic(run string) string { return contracts.RoleTopicPrefix + attemptRole(run) }

func attemptAgentTopic(run string) string { return contracts.AgentTopicPrefix + "ses_attempt_" + run }

func attemptTakeoverSubject(run string) string {
	return bus.TakeoverSubject(attemptRole(run), "ses_previous", "attempt")
}

// attemptRecord is a takeover record of run's role, taken from ses_previous.
func attemptRecord(run string) bus.TakeoverRecord {
	return bus.TakeoverRecord{Role: attemptRole(run), Previous: "ses_previous", ClaimedAt: time.Now().UnixMilli()}
}

// clientEntryPoints is every publish entry point of Client, by name. A role lane, the exception
// lane of one and a role publish's core path report the role subject they go out on; a stored copy
// away from its envelope's topic (a kept copy, a forward, a dead letter) reports the subject it is
// stored on, not the topic its envelope names.
var clientEntryPoints = map[string]entryPoint{
	"Send": func(run string, setup *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptRoleTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			messages, err := setup.Conn.SubscribeSync(subject)
			if err != nil {
				return err
			}
			defer messages.Unsubscribe()
			if err := setup.Conn.FlushWithContext(ctx); err != nil {
				return err
			}
			if err := c.Send(bus.SubjectWrite{Subject: subject, Data: []byte("attempt send")}); err != nil {
				return err
			}
			if err := c.Flush(ctx); err != nil {
				return err
			}
			message, err := messages.NextMsgWithContext(ctx)
			if err != nil {
				return err
			}
			if message.Subject != subject || string(message.Data) != "attempt send" {
				return fmt.Errorf("the core send delivered subject %q and data %q, want %q and %q", message.Subject, message.Data, subject, "attempt send")
			}
			return nil
		}
	},
	"RequestCore": func(run string, setup *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptRoleTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			responded := make(chan error, 1)
			responder, err := setup.Conn.Subscribe(subject, func(message *natsgo.Msg) {
				responded <- message.Respond([]byte("attempt reply"))
			})
			if err != nil {
				return err
			}
			defer responder.Unsubscribe()
			if err := setup.Conn.FlushWithContext(ctx); err != nil {
				return err
			}
			answer, err := c.RequestCore(ctx, subject, setup.Conn.NewInbox(), nil)
			if err != nil {
				return err
			}
			if string(answer.Data) != "attempt reply" {
				return fmt.Errorf("the core request returned %q, want %q", answer.Data, "attempt reply")
			}
			return attemptAnswer(ctx, responded)
		}
	},
	"Publish": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := bus.ExceptionTopicPrefix + attemptRoleTopic(run)
		return subject, func(_ context.Context, c *bus.Client) error { return c.Publish(attemptEnvelope(subject)) }
	},
	"PublishWithin": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptRoleTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error { return c.PublishWithin(ctx, attemptEnvelope(subject)) }
	},
	"PublishReportingDuplicate": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(_ context.Context, c *bus.Client) error {
			return errorOf(c.PublishReportingDuplicate(attemptEnvelope(subject)))
		}
	},
	"PublishReportingDuplicateWithin": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptRoleTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return errorOf(c.PublishReportingDuplicateWithin(ctx, attemptEnvelope(subject)))
		}
	},
	"PublishAckWithin": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return errorOf(c.PublishAckWithin(ctx, attemptEnvelope(subject)))
		}
	},
	"PublishAckWithinKeptFor": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			item := attemptEnvelope(subject)
			return errorOf(c.PublishAckWithinKeptFor(ctx, item, bus.KeepFor(time.Hour, item.DedupeKey)))
		}
	},
	"PublishEachWithin": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptRoleTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return c.PublishEachWithin(ctx, attemptEnvelope(subject), nil)
		}
	},
	"PublishAckOn": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptRoleTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return errorOf(c.PublishAckOn(ctx, attemptEnvelope(subject), false))
		}
	},
	"PublishCoreContext": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptRoleTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return c.PublishCoreContext(ctx, subject, attemptEnvelope(subject))
		}
	},
	"PublishStoredAck": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := bus.KeptRoleSubject(attemptRole(run))
		return subject, func(ctx context.Context, c *bus.Client) error {
			item := attemptEnvelope(attemptRoleTopic(run))
			return errorOf(c.PublishStoredAck(ctx, subject, item, bus.KeptMsgID(item.DedupeKey, attemptRole(run))))
		}
	},
	"PublishStoredAckKeptFor": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := bus.KeptRoleSubject(attemptRole(run))
		return subject, func(ctx context.Context, c *bus.Client) error {
			item := attemptEnvelope(attemptRoleTopic(run))
			return errorOf(c.PublishStoredAckKeptFor(ctx, subject, item, bus.KeptMsgID(item.DedupeKey, attemptRole(run)), bus.KeepFor(time.Hour, item.DedupeKey)))
		}
	},
	"PublishStoredAs": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return c.PublishStoredAs(ctx, subject, attemptEnvelope(attemptRoleTopic(run)), "dead-letter-"+run)
		}
	},
	"PublishCursorAt": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := bus.KeptRoleCursorSubject(attemptRole(run))
		return subject, func(ctx context.Context, c *bus.Client) error {
			return errorOf(c.PublishCursorAt(ctx, subject, []byte(`{"kept":0}`), 0))
		}
	},
	"PublishRetained": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return errorOf(c.PublishRetained(ctx, subject, []byte("retained"), "retained-"+run))
		}
	},
	"PublishKeptCopyExpiry": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		return bus.KeptExpiredSubject(attemptRole(run)), func(ctx context.Context, c *bus.Client) error {
			return c.PublishKeptCopyExpiry(ctx, bus.KeptCopyExpiry{EventID: "expiry-" + run, Role: attemptRole(run), Sequence: 1, DedupeKey: "attempt." + run})
		}
	},
	"StartRequestStoredTo": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(_ context.Context, c *bus.Client) error {
			item := attemptEnvelope(attemptRoleTopic(run))
			forward, err := c.StartRequestStoredTo(subject, item, bus.ForwardMsgID(item.DedupeKey, subject), time.Minute, bus.Keep{})
			if err != nil {
				return err
			}
			return errorOf(forward.Wait())
		}
	},
	"StartRequestStoredWithin": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			ctx, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			item := attemptEnvelope(attemptRoleTopic(run))
			forward, err := c.StartRequestStoredWithin(ctx, subject, item, bus.ForwardMsgID(item.DedupeKey, subject), bus.Keep{})
			if err != nil {
				return err
			}
			return errorOf(forward.Wait())
		}
	},
	"Store": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return errorOf(c.Store(ctx, subject, bus.PublicationID("store-"+run), attemptEnvelope(subject)))
		}
	},
	"StoreMessage": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return errorOf(c.StoreMessage(ctx, bus.Stream, bus.SubjectWrite{Subject: subject, Data: []byte("stored")}, bus.PublicationID("message-"+run)))
		}
	},
	"PublishIfLastSubjectSequence": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return errorOf(c.PublishIfLastSubjectSequence(ctx, bus.Stream, bus.SubjectWrite{Subject: subject, Data: []byte("first")}, "", 0))
		}
	},
	"PublishIfLastSubjectAndStreamSequence": func(run string, setup *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			status, err := setup.StreamStatus(ctx, bus.Stream, "")
			if err != nil {
				return errors.Join(errors.New("read the stream's last sequence to write at"), err)
			}
			return errorOf(c.PublishIfLastSubjectAndStreamSequence(ctx, bus.Stream, bus.SubjectWrite{Subject: subject, Data: []byte("first")}, 0, status.LastSequence))
		}
	},
	"WriteTakeoverRecord": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptTakeoverSubject(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return c.WriteTakeoverRecord(ctx, subject, attemptRecord(run))
		}
	},
	"WriteHandoverRecord": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := bus.HandoverSubject(attemptRole(run), "ses_previous", "ses_successor")
		return subject, func(ctx context.Context, c *bus.Client) error {
			return c.WriteHandoverRecord(ctx, subject, attemptRecord(run))
		}
	},
	"WriteTakeoverRecordAt": func(run string, setup *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptTakeoverSubject(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			record := attemptRecord(run)
			if err := setup.WriteTakeoverRecord(ctx, subject, record); err != nil {
				return errors.Join(errors.New("set up the record to write over"), err)
			}
			records, _, err := setup.TakeoverRecords(ctx, attemptRole(run))
			if err != nil || len(records) != 1 {
				return errors.Join(errors.New("read back the record to write over"), err)
			}
			record.Next = 1
			return errorOf(c.WriteTakeoverRecordAt(ctx, records[0], record))
		}
	},
}

// clientNotEntryPoints are the methods of Client named as a publish entry point is that publish
// nothing, each with why.
var clientNotEntryPoints = map[string]string{
	"PublishTakesJetStream": "a predicate: it judges the transport a publish of a topic takes, and sends nothing",
}

// windowEntryPoints is every send of a publish window (Client.WindowUntil), by its Sender method,
// each made on a window of its own.
var windowEntryPoints = map[string]entryPoint{
	"PublishAsync": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			return attemptAnswer(ctx, c.WindowUntil(nil).PublishAsync(attemptEnvelope(subject)))
		}
	},
	"PublishStoredAsync": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := bus.KeptRoleSubject(attemptRole(run))
		return subject, func(ctx context.Context, c *bus.Client) error {
			item := attemptEnvelope(attemptRoleTopic(run))
			return attemptAnswer(ctx, c.WindowUntil(nil).PublishStoredAsync(subject, item, bus.KeptMsgID(item.DedupeKey, attemptRole(run))))
		}
	},
	"Request": func(run string, _ *bus.Client) (string, func(context.Context, *bus.Client) error) {
		subject := attemptAgentTopic(run)
		return subject, func(ctx context.Context, c *bus.Client) error {
			item := attemptEnvelope(attemptRoleTopic(run))
			return attemptAnswer(ctx, c.WindowUntil(nil).Request(subject, item, bus.RequestOptions{MsgID: bus.ForwardMsgID(item.DedupeKey, subject)}))
		}
	},
}

// windowNotEntryPoints are the methods of Sender that publish nothing, each with why.
var windowNotEntryPoints = map[string]string{
	"Probe": "a flush of the window's connection: it sends no message",
}

// The listener's role retirement counts read each publish attempt of its clients at the bus's one
// callback (WithPublishAttempt), so the bus calls it once for each call of each publish entry point
// of the client that set it, with the physical subject the call publishes on, whether the call is
// sent or refused before anything is sent: here because the client is stopped. The entry points
// are Send, RequestCore, every exported method of Client whose name starts Publish, Store,
// StartRequestStored or Write, and every send of a publish window (Sender), both listed by
// reflection: a method the tables do not name fails the row, so an entry point added later is held
// to the callback too.
func TestEachPublishEntryPointReportsOneAttempt(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	var live, stopped attemptLog
	liveClient := attemptsClient(t, url, bus.WithPublishAttempt(live.record))
	stoppedClient := attemptsClient(t, url, bus.WithPublishAttempt(stopped.record))
	stoppedClient.Close()
	setup := attemptsClient(t, url)
	if connected, closed := live.take(), stopped.take(); len(connected) != 0 || len(closed) != 0 {
		t.Fatalf("a connect reported the attempts %q and a connect and close %q, want none", connected, closed)
	}

	requireEveryEntryPointListed(t, reflect.TypeFor[*bus.Client](), clientEntryPoints, clientNotEntryPoints, func(name string) bool {
		return name == "Send" || name == "RequestCore" ||
			slices.ContainsFunc([]string{"Publish", "Store", "StartRequestStored", "Write"}, func(prefix string) bool { return strings.HasPrefix(name, prefix) })
	})
	requireEveryEntryPointListed(t, reflect.TypeFor[bus.Sender](), windowEntryPoints, windowNotEntryPoints, func(string) bool { return true })

	for _, table := range []map[string]entryPoint{clientEntryPoints, windowEntryPoints} {
		for _, name := range slices.Sorted(maps.Keys(table)) {
			for _, outcome := range []struct {
				name, run string
				client    *bus.Client
				log       *attemptLog
				sent      bool
			}{
				{name: "a call sent", run: "sent", client: liveClient, log: &live, sent: true},
				{name: "a call refused before transport by a stopped client", run: "refused", client: stoppedClient, log: &stopped},
			} {
				t.Run(name+"/"+outcome.name, func(t *testing.T) {
					subject, call := table[name](strings.ToLower(name)+"-"+outcome.run, setup)
					err := call(testwait.Context(t), outcome.client)
					switch {
					case outcome.sent && err != nil:
						t.Fatalf("%s on a live client: %v, want it sent", name, err)
					case !outcome.sent && (err == nil || errors.Is(err, errUnanswered)):
						t.Fatalf("%s on a stopped client answered %v, want it refused", name, err)
					}
					if got := outcome.log.take(); !slices.Equal(got, []string{subject}) {
						t.Fatalf("%s reported the attempts %q, want one on %s", name, got, subject)
					}
				})
			}
		}
	}
}

// requireEveryEntryPointListed fails unless each method of typ that isEntryPoint names is a row of
// entryPoints or a method of notEntryPoints, and each name of either is a method of typ.
func requireEveryEntryPointListed(t *testing.T, typ reflect.Type, entryPoints map[string]entryPoint, notEntryPoints map[string]string, isEntryPoint func(string) bool) {
	t.Helper()
	methods := map[string]bool{}
	for i := range typ.NumMethod() {
		name := typ.Method(i).Name
		methods[name] = true
		_, listed := entryPoints[name]
		_, excluded := notEntryPoints[name]
		if isEntryPoint(name) && !listed && !excluded {
			t.Errorf("%s.%s is a publish entry point no row names: add its row, with the physical subject it publishes on", typ, name)
		}
	}
	for _, name := range slices.Concat(slices.Collect(maps.Keys(entryPoints)), slices.Collect(maps.Keys(notEntryPoints))) {
		if !methods[name] {
			t.Errorf("a row names %s, which is no method of %s", name, typ)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

// attemptsClient is a client owning the notification stream on url, made with options, which the
// test closes as it ends.
func attemptsClient(t *testing.T, url string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{url}, options...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}
