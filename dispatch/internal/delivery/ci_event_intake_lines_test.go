//go:build testhooks

package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/dispatch/internal/cievents"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/eventline/eventlinetest"
	"github.com/cybermonklabs/legion/packages/envoy/linequery"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
)

// The CI intake writes one envoy.durable_ack line for each answer it sends dispatch-ci, once the
// client sent it: ack for the acknowledgement of a message applied, parked for a missing handler,
// refused as a copy of one applied or parked for a missing handler, or copied of an event the CI
// record does not apply; give_up, and no ack, for the
// acknowledgement of a message it will never apply, parked poison or undecodable or refused for its
// subject; and nak for each hand-back, with a delay or without. A message whose metadata does not
// parse, which its reader passes over as one of another consumer, gets no answer and so no line. Each
// row runs an intake of its own and stops it before it reads the lines, so every answer the intake
// sent has its line by then. Each message of a row is a clause of its own, and so is a line at a
// sequence no answer of the row was sent for. Mutants, each failing its own message's clause: a
// failed commit's hand-back writes no line; the hand-back at the stop writes none; the poison park
// writes ack; the refusal for its subject writes ack; the message whose metadata does not parse
// writes a line.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheCIIntakeWritesALineForEachAnswerToItsDurable(t *testing.T) {
	t.Run("applied, refused and parked messages", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		var laterCalls atomic.Int64
		r := newCIRig(t, ciLinesRegistry(func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			if msg.ID == "later" && laterCalls.Add(1) == 1 {
				return fmt.Errorf("%w: at its first delivery", cievents.RetryLater)
			}
			return nil
		}), ciRigOptions{})
		r.tuning.retryLaterDelay = 10 * time.Millisecond
		applied := r.publishDelivery(ciTestKind, "applied", `{}`)
		later := r.publishDelivery(ciTestKind, "later", `{}`)
		noHandler := r.publishDelivery(contracts.GithubCheckSuite, "suite", `{"action":"completed","check_suite":{"id":7}}`)
		undecodable := r.publishRaw(ciCopySubject(ciTestKind), "undecodable", []byte("not an envelope"))
		notRecorded := r.publishDelivery("merge_group", "group", `{"action":"checks_requested"}`)
		outside := r.publishDelivery(ciOutsideKind, "outside", `{}`)
		_, stop := r.start()
		r.awaitAckFloor(outside)
		copied := r.publishWithID(ciEnvelope(ciTestKind, "applied", `{}`), "applied-copy")
		parkedCopy := r.publishWithID(ciEnvelope(contracts.GithubCheckSuite, "suite", `{"action":"completed","check_suite":{"id":7}}`), "suite-copy")
		r.awaitAckFloor(parkedCopy)
		stop()

		assertCIAnswerLines(t, lines, []ciAnswers{
			{"the message applied", applied, []string{"other ack 1"}},
			{"the copy refused as a duplicate", copied, []string{"other ack 1"}},
			{"the copy of the message parked for a missing handler, refused as a duplicate", parkedCopy, []string{"other ack 1"}},
			{"the message handed back to retry later", later, []string{"other nak 1", "other ack 2"}},
			{"the message parked for a missing handler", noHandler, []string{"other ack 1"}},
			{"the message parked undecodable", undecodable, []string{"other give_up 1"}},
			{"the copy of an event the CI record does not apply", notRecorded, []string{"other ack 1"}},
			{"the message refused outside the CI subjects", outside, []string{"other give_up 1"}},
		})
		if refused := r.logged(ciRefused); len(refused) != 1 || refused[0]["stream_seq"] != float64(outside) {
			t.Errorf("the lines of refused messages = %v, want one, for sequence %d", refused, outside)
		}
	})

	t.Run("a batch whose commit fails", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		r := newCIRig(t, ciLinesRegistry(nil), ciRigOptions{})
		batch := r.publishBatch("commit", 3)
		failOnce := failingOnce("the injected commit failure")
		r.tuning.beforeCommit.Store(&failOnce)
		_, stop := r.start()
		r.awaitAckFloor(batch[len(batch)-1])
		stop()
		assertCIAnswerLines(t, lines, handedBackOnce("the message of the batch whose commit failed", batch))
	})

	t.Run("a batch whose fetch record fails", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		var aloneCalls atomic.Int64
		r := newCIRig(t, ciLinesRegistry(func(_ context.Context, _ pgx.Tx, msg cievents.Message) error {
			if msg.ID == "alone" && aloneCalls.Add(1) < ciRepeatedDeliveries {
				return fmt.Errorf("%w: at each of its first four deliveries", cievents.RetryLater)
			}
			return nil
		}), ciRigOptions{maxAckPending: 4})
		r.tuning.retryLaterDelay, r.tuning.fetchWait = 10*time.Millisecond, time.Second
		afterTheFourth := func() bool { return aloneCalls.Load() == ciRepeatedDeliveries-1 }
		atTheFourth, published := make(chan struct{}), make(chan struct{})
		var paused atomic.Bool
		counted := r.tuning.fetched.Load()
		pauseAfterTheFourth := func(n int) {
			(*counted)(n)
			if afterTheFourth() && paused.CompareAndSwap(false, true) {
				close(atTheFourth)
				<-published
			}
		}
		r.tuning.fetched.Store(&pauseAfterTheFourth)
		var failed atomic.Bool
		failWithTheFifth := func() error {
			if afterTheFourth() && failed.CompareAndSwap(false, true) {
				return errors.New("the injected failure of the fetch's record")
			}
			return nil
		}
		r.tuning.beforeFetchRecord.Store(&failWithTheFifth)
		alone := r.publishDelivery(ciTestKind, "alone", `{}`)
		_, stop := r.start()
		release := sync.OnceFunc(func() { close(published) })
		t.Cleanup(release)
		testwait.Receive(t, "the intake to hand the message back at its fourth delivery", atTheFourth)
		batch := r.publishBatch("record", 3)
		release()
		r.awaitAckFloor(batch[len(batch)-1])
		stop()
		assertCIAnswerLines(t, lines, append(handedBackOnce("the message of the fetch whose record failed", batch),
			ciAnswers{"the message of that fetch at its fifth delivery", alone, []string{
				"other nak 1", "other nak 2", "other nak 3", "other nak 4", "other nak 5", "other ack 6",
			}}))
	})

	t.Run("a message parked poison at its fifth delivery", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		var calls atomic.Int64
		r := newCIRig(t, ciLinesRegistry(func(context.Context, pgx.Tx, cievents.Message) error {
			if calls.Add(1) < ciRepeatedDeliveries {
				return fmt.Errorf("%w: at each of its first four deliveries", cievents.RetryLater)
			}
			return errors.New("the injected failure of every apply")
		}), ciRigOptions{})
		r.tuning.retryLaterDelay = 10 * time.Millisecond
		poison := r.publishDelivery(ciTestKind, "poison", `{}`)
		_, stop := r.start()
		r.awaitAckFloor(poison)
		stop()
		if parked, ok := r.parked(r.streamEpoch(), poison); !ok || parked.reason != cievents.ParkedPoison {
			t.Fatalf("the message is parked as %+v (held %t), want poison", parked, ok)
		}
		assertCIAnswerLines(t, lines, []ciAnswers{{"the message parked poison", poison, []string{
			"other nak 1", "other nak 2", "other nak 3", "other nak 4", "other give_up 5",
		}}})
	})

	t.Run("a fetched batch handed back at the stop", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		r := newCIRig(t, ciLinesRegistry(nil), ciRigOptions{})
		batch := r.publishBatch("stop", 2)
		holding := make(chan struct{})
		var held atomic.Bool
		holdUntilTheStop := func(ctx context.Context, n int, _ error) {
			if n > 0 && held.CompareAndSwap(false, true) {
				close(holding)
				<-ctx.Done()
			}
		}
		r.tuning.afterFetch.Store(&holdUntilTheStop)
		_, stop := r.start()
		testwait.Receive(t, "the intake's fetch to bring the batch", holding)
		stop()
		answers := make([]ciAnswers, len(batch))
		for i, seq := range batch {
			answers[i] = ciAnswers{fmt.Sprintf("the message of the fetched batch %d", i), seq, []string{"other nak 1"}}
		}
		assertCIAnswerLines(t, lines, answers)
	})

	t.Run("a message whose metadata does not parse", func(t *testing.T) {
		lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
		r := newCIRig(t, ciLinesRegistry(nil), ciRigOptions{clientLogs: true})
		r.tuning.fetchWait = time.Second
		var answered atomic.Bool
		pulls, err := r.admin.Subscribe("$JS.API.CONSUMER.MSG.NEXT."+ciRigStream+"."+ciRigDurable, func(pull *natsgo.Msg) {
			if answered.CompareAndSwap(false, true) {
				if err := r.admin.Publish(pull.Reply, []byte("a message with no metadata")); err != nil {
					t.Errorf("answer the intake's pull: %v", err)
				}
			}
		})
		if err != nil {
			t.Fatalf("watch the intake's pulls: %v", err)
		}
		t.Cleanup(func() { _ = pulls.Unsubscribe() })
		if err := r.admin.Flush(); err != nil {
			t.Fatalf("flush the watch of the intake's pulls: %v", err)
		}
		noFetchFails := func(running context.Context, _ int, err error) {
			if err != nil && running.Err() == nil {
				t.Errorf("a fetch of the intake = %v, want the message with no metadata passed over", err)
			}
		}
		r.tuning.afterFetch.Store(&noFetchFails)
		_, stop := r.start()
		testwait.Until(t, "the intake's reader to say that it passed over the message with no metadata", func() ([]map[string]any, bool) {
			lines := loggedRecords(r.logs)
			return lines, slices.ContainsFunc(lines, func(line map[string]any) bool {
				return line["msg"] == natsconn.ForeignDeliveryLine && line["consumer"] == ciRigDurable && line["reply"] == ""
			})
		})
		after := r.publishDelivery(ciTestKind, "after", `{}`)
		r.awaitAckFloor(after)
		stop()
		assertCIAnswerLines(t, lines, []ciAnswers{{"the message published after the one with no metadata", after, []string{"other ack 1"}}})
	})
}

func ciLinesRegistry(answer func(context.Context, pgx.Tx, cievents.Message) error) *cievents.Registry {
	return cievents.NewRegistry(ciHandler(ciTestKind, "ci_rig_lines", &recordingCI{}, answer))
}

const ciOutsideKind = "deployment"

func (r *ciRig) publishRaw(subject, msgID string, data []byte) uint64 {
	r.t.Helper()
	ack, err := r.js.PublishMsg(&natsgo.Msg{Subject: subject, Data: data, Header: natsgo.Header{natsgo.MsgIdHdr: []string{msgID}}})
	if err != nil {
		r.t.Fatalf("publish %s: %v", subject, err)
	}
	return ack.Sequence
}

func (r *ciRig) publishBatch(name string, n int) []uint64 {
	r.t.Helper()
	seqs := make([]uint64, n)
	for i := range seqs {
		seqs[i] = r.publishDelivery(ciTestKind, fmt.Sprintf("%s-%d", name, i), `{}`)
	}
	testwait.Until(r.t, fmt.Sprintf("the durable to count the %d messages pending", n), func() (uint64, bool) {
		pending := r.consumer().NumPending
		return pending, pending == uint64(n)
	})
	return seqs
}

func failingOnce(cause string) func() error {
	var failed atomic.Bool
	return func() error {
		if failed.CompareAndSwap(false, true) {
			return errors.New(cause)
		}
		return nil
	}
}

func handedBackOnce(name string, batch []uint64) []ciAnswers {
	answers := make([]ciAnswers, len(batch))
	for i, seq := range batch {
		answers[i] = ciAnswers{fmt.Sprintf("%s %d", name, i), seq, []string{"other nak 1", "other ack 2"}}
	}
	return answers
}

type ciAnswers struct {
	name  string
	seq   uint64
	lines []string
}

func assertCIAnswerLines(t *testing.T, lines *eventlinetest.Lines, want []ciAnswers) {
	t.Helper()
	got := map[uint64][]string{}
	for _, entry := range lines.Entries(t) {
		if entry["event"] != "envoy.durable_ack" || entry["durable"] != ciRigDurable {
			continue
		}
		seq, _ := entry["stream_seq"].(float64)
		got[uint64(seq)] = append(got[uint64(seq)], fmt.Sprintf("%v %v %v", entry["subject_family"], entry["outcome"], entry["delivery_count"]))
	}
	for _, message := range want {
		have, wanted := slices.Sorted(slices.Values(got[message.seq])), slices.Sorted(slices.Values(message.lines))
		if !slices.Equal(have, wanted) {
			t.Errorf("%s, at %d: the lines of %s are %q, want %q", message.name, message.seq, ciRigDurable, have, wanted)
		}
		delete(got, message.seq)
	}
	for seq, unasked := range got {
		t.Errorf("stream sequence %d, for which no answer of the row was sent, has the lines %q", seq, unasked)
	}
	assertCIAckCount(t, lines, want)
}

func assertCIAckCount(t *testing.T, lines *eventlinetest.Lines, answered []ciAnswers) {
	t.Helper()
	acked := 0
	for _, message := range answered {
		if slices.ContainsFunc(message.lines, func(line string) bool { return strings.HasPrefix(line, "other ack ") }) {
			acked++
		}
	}
	var want []string
	if acked > 0 {
		want = []string{fmt.Sprintf(`{"durable":%q,"subject_family":"other","acks":%d}`, ciRigDurable, acked)}
	}
	in := linequery.Input{WindowStart: time.Now().Add(-time.Hour), WindowEnd: time.Now().Add(time.Minute)}
	for line := range strings.Lines(string(lines.Bytes())) {
		in.Entries = append(in.Entries, linequery.Entry{Line: line})
	}
	if got := linequery.Run(t, "durable_acks.sql", in); !slices.Equal(got, want) {
		t.Errorf("durable_acks.sql over the row's own lines answers %q, want %q", got, want)
	}
}
