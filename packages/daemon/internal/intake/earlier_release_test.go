package intake

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// earlierRelease is what a daemon of the release before the consumer table left on a heldRig's
// stream for CAPTURE (leaveEarlierRelease): the Dispatch, GitHub and wake consumers as that release
// built them, the Dispatch and GitHub ones as their infos read once it stopped, the Dispatch
// consumer's ack floor, the stream sequence of the merge holds event it was delivered and recorded
// a failure of, and the event id of every event this release has to apply, each once.
type earlierRelease struct {
	dispatch, github *jetstream.ConsumerInfo
	floor            uint64
	failed           uint64
	events           []string
}

// leaveEarlierRelease builds on rig what the release before the consumer table leaves: its three
// consumers, made as that release made them (the Dispatch consumer on the issue family and the
// project's merge holds document, the GitHub consumer on one filter per repository, the wake
// consumer on the shared wake subject), each at the next message. The Dispatch and GitHub consumers
// each applied one event, so each stands with an ack floor; then a merge holds event and an issue
// event were delivered to the Dispatch consumer and not acknowledged, the merge holds event's
// failure recorded under that consumer as an open failure; then one event on each filter, the
// GitHub ones of a repository the daemon hears, was left with nothing delivered.
func leaveEarlierRelease(t *testing.T, rig *heldRig) earlierRelease {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	project := rig.spec.Project
	dispatch, github, wake := dispatchConsumerName(project), githubConsumerName(project), wakeConsumerName(project)
	for _, config := range []jetstream.ConsumerConfig{
		{Durable: dispatch, FilterSubjects: []string{tableRow(project, "dispatch").Filter, tableRow(project, "merge-holds").Filter}},
		{Durable: github, FilterSubjects: []string{
			githubRepositoryPrefix(ghrepo.MustParse("sjawhar/legion")) + ".>", githubRepositoryPrefix(ghrepo.MustParse("acme/widgets")) + ".>",
		}},
		{Durable: wake, FilterSubject: legionWakeSubject},
	} {
		config.AckPolicy, config.AckWait, config.DeliverPolicy = jetstream.AckExplicitPolicy, rig.spec.AckWait, jetstream.DeliverNewPolicy
		if _, err := rig.stream.CreateConsumer(ctx, config); err != nil {
			t.Fatalf("create the earlier release's %s: %v", config.Durable, err)
		}
	}
	const issueSubject = "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated"
	holdSubject := documentSubject(project, record.MergeHoldsDocument, "artifact.version")
	issue := func(id string) []byte { return envelopeWithID(t, capturedIssueUpdatedEnvelope(t), id) }
	hold := func(id string) []byte {
		return envelopeWithID(t, documentEnvelope(t, project, "artifact.version", true), id)
	}

	publish(t, rig.admin, issueSubject, issue("dispatch-applied-0"))
	take(t, rig.stream, dispatch, 1, true)
	subject, data := pullRequestOpenedOn(t, "sjawhar/legion", 1)
	publish(t, rig.admin, subject, data)
	take(t, rig.stream, github, 1, true)

	publish(t, rig.admin, holdSubject, hold("dispatch-hold-1"))
	publish(t, rig.admin, issueSubject, issue("dispatch-issue-1"))
	delivered := take(t, rig.stream, dispatch, 2, false)
	failed, err := delivered[0].Metadata()
	if err != nil || delivered[0].Subject() != holdSubject {
		t.Fatalf("the earlier release's Dispatch consumer was delivered %s first (%v), want the merge holds event", delivered[0].Subject(), err)
	}
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		_, err := record.NewStore().NoteFailure(ctx, tx, record.IntakeMessage{Project: project, Consumer: dispatch, Subject: holdSubject,
			StreamSeq: failed.Sequence.Stream, StoredAt: failed.Timestamp, Payload: delivered[0].Data(), EventSource: "dispatch",
			EventID: "dispatch-hold-1"}, 1, "the earlier release's handler failed", time.Now())
		return err
	}); err != nil {
		t.Fatalf("record the earlier release's failure of the merge holds event: %v", err)
	}

	publish(t, rig.admin, issueSubject, issue("dispatch-issue-2"))
	publish(t, rig.admin, holdSubject, hold("dispatch-hold-2"))
	subject, data = pullRequestOpenedOn(t, "sjawhar/legion", 2)
	publish(t, rig.admin, subject, data)
	publish(t, rig.admin, legionWakeSubject, envelopeJSON(t, "listener-wake-left", "envoy",
		fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, time.Now().UnixMilli())))

	before := earlierRelease{dispatch: consumerInfo(t, rig.stream, dispatch), github: consumerInfo(t, rig.stream, github), failed: failed.Sequence.Stream,
		events: []string{"dispatch-hold-1", "dispatch-hold-2", "dispatch-issue-1", "dispatch-issue-2", "listener-wake-left", "pr-opened-sjawhar/legion-2"}}
	before.floor = before.dispatch.AckFloor.Stream
	if before.floor == 0 || before.github.AckFloor.Stream == 0 || before.dispatch.NumAckPending != 2 {
		t.Fatalf("the earlier release's Dispatch consumer stands at ack floor %d with %d awaiting an ack, its GitHub consumer at %d; want each with a floor, and the two delivered events awaiting theirs, so this test shows nothing",
			before.floor, before.dispatch.NumAckPending, before.github.AckFloor.Stream)
	}
	return before
}

// take fetches n messages from consumer, as the earlier release's daemon was delivered them, and
// acknowledges each where ack says so.
func take(t *testing.T, stream jetstream.Stream, consumer string, n int, ack bool) []jetstream.Msg {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	handle, err := stream.Consumer(ctx, consumer)
	if err != nil {
		t.Fatalf("open %s: %v", consumer, err)
	}
	var taken []jetstream.Msg
	for len(taken) < n && ctx.Err() == nil {
		batch, err := handle.Fetch(n-len(taken), jetstream.FetchMaxWait(5*time.Second))
		if err != nil {
			t.Fatalf("fetch from %s: %v", consumer, err)
		}
		for message := range batch.Messages() {
			if ack {
				if err := message.DoubleAck(ctx); err != nil {
					t.Fatalf("acknowledge %s's message: %v", consumer, err)
				}
			}
			taken = append(taken, message)
		}
	}
	if len(taken) != n {
		t.Fatalf("%s delivered %d messages, want %d", consumer, len(taken), n)
	}
	return taken
}

// requireUpdatedInPlace holds the consumer before is the info of to filter exactly, on one filter
// and no list, with before's creation, ack floor and deliveries: updated in place, not made again
// (#4743's requireUpdatedInPlace).
func requireUpdatedInPlace(t *testing.T, stream jetstream.Stream, before *jetstream.ConsumerInfo, filter string) {
	t.Helper()
	after := consumerInfo(t, stream, before.Name)
	if after.Config.FilterSubject != filter || len(after.Config.FilterSubjects) != 0 {
		t.Fatalf("%s filters %q %q after the boot, want exactly %s", before.Name, after.Config.FilterSubject, after.Config.FilterSubjects, filter)
	}
	if !after.Created.Equal(before.Created) || after.AckFloor.Stream != before.AckFloor.Stream || after.Delivered.Consumer != before.Delivered.Consumer {
		t.Fatalf("%s after the boot was created %s with ack floor %d and %d delivered; want %s, %d and %d: updated in place",
			before.Name, after.Created, after.AckFloor.Stream, after.Delivered.Consumer, before.Created, before.AckFloor.Stream, before.Delivered.Consumer)
	}
}

// appliedEvents is the event id of every fact pool's processed_events holds, sorted.
func appliedEvents(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select event_id from processed_events`)
	if err != nil {
		t.Fatalf("read processed_events: %v", err)
	}
	events, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read processed_events: %v", err)
	}
	slices.Sort(events)
	return events
}

// requireTheirPlaceKept runs consumers, the boot over earlier, and holds what this release does
// with the consumers the earlier release left: the Dispatch consumer narrowed in place to the issue
// family, the GitHub consumer moved in place onto every repository's events, the wake consumer on
// its filter, and the merge holds consumer started at the Dispatch consumer's ack floor plus one;
// every event the earlier release left is applied once, as the handler's count and processed_events
// read it; the moved failure is cleared on its success, and two passes of the failure sweep give
// nothing up, "consumer moved past" or other; and the server refuses the daemon nothing but what
// allowed names.
func requireTheirPlaceKept(t *testing.T, rig *heldRig, earlier earlierRelease, consumers *Consumers, allowed string) {
	t.Helper()
	project := rig.spec.Project
	requireUpdatedInPlace(t, rig.stream, earlier.dispatch, tableRow(project, "dispatch").Filter)
	requireUpdatedInPlace(t, rig.stream, earlier.github, tableRow(project, "github").Filter)
	if info := consumerInfo(t, rig.stream, wakeConsumerName(project)); info.Config.FilterSubject != legionWakeSubject {
		t.Fatalf("the wake consumer filters %q after the boot, want its own %s", info.Config.FilterSubject, legionWakeSubject)
	}

	var calls atomic.Int32
	stop := runConsumers(t, consumers, handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		calls.Add(1)
		_, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, fmt.Sprintf("%T", fact))
		return Result{}, err
	}))
	defer stop()
	// Every event was stored before the boot, long before this reading, so a consumer that counts
	// nothing pending and nothing awaiting an acknowledgement has handled each of its own, each
	// acknowledged once its transaction committed.
	testwait.Eventually(t, "every public consumer of the table with nothing left to deliver or to acknowledge", func() bool {
		for _, row := range []string{"dispatch", "merge-holds", "github", "wake"} {
			if info := consumerInfo(t, rig.stream, tableRow(project, row).Name); info.NumPending != 0 || info.NumAckPending != 0 {
				return false
			}
		}
		return true
	})
	if got := appliedEvents(t, rig.pool); !slices.Equal(got, earlier.events) || int(calls.Load()) != len(earlier.events) {
		t.Fatalf("applied %q in %d handler calls, want each event the earlier release left applied once, %q", got, calls.Load(), earlier.events)
	}
	held := consumerInfo(t, rig.stream, mergeHoldsConsumerName(project))
	if held.Config.DeliverPolicy != jetstream.DeliverByStartSequencePolicy || held.Config.OptStartSeq != earlier.floor+1 {
		t.Fatalf("the merge holds consumer starts %v at %d, want at the Dispatch consumer's ack floor plus one, %d", held.Config.DeliverPolicy, held.Config.OptStartSeq, earlier.floor+1)
	}

	sweep := &failureSweep{consumers: consumers}
	sweep.pass(context.Background())
	sweep.pass(context.Background())
	if records := intakeRecords(t, rig.pool); len(records) != 0 {
		t.Fatalf("intake_failures = %+v, want none: the moved failure of message %d cleared on its success, and nothing given up", records, earlier.failed)
	}
	var unexpected []string
	for line := range strings.SplitSeq(rig.refusals(), "\n") {
		if line != "" && (allowed == "" || !strings.Contains(line, allowed)) {
			unexpected = append(unexpected, line)
		}
	}
	if len(unexpected) != 0 {
		t.Fatalf("the server refused the daemon a permission:\n%s", strings.Join(unexpected, "\n"))
	}
}

// A daemon of this release keeps the place of every consumer the release before the consumer table
// built, under the held grant (heldRig), which allows its table's consumers alone and no stream
// call. Its boot reads the Dispatch consumer's info, moves that consumer's open failure of the
// merge holds event to the merge holds consumer, makes the merge holds consumer at the Dispatch
// consumer's ack floor plus one, then narrows the Dispatch consumer in place to the issue family
// and moves the GitHub consumer in place onto every repository's events; Run applies each event the
// earlier release left once (requireTheirPlaceKept): the merge holds and issue events it was
// delivered and did not acknowledge, and one event on each filter it was not delivered.
//
// A second row stops the boot after the merge holds consumer's create, before the narrowing (a
// static user of the hub holds the held grant without the Dispatch consumer's create on its one
// filter), and boots again by the service token: nothing is lost or applied twice.
//
// Negative control, run when this was written: the merge holds consumer made at the next message in
// place of the Dispatch consumer's ack floor plus one; it loses the two merge holds events the
// earlier release left, and both rows fail.
func TestTheIntakeKeepsItsPlaceOverAnEarlierReleasesConsumers(t *testing.T) {
	t.Parallel()
	t.Run("one boot", func(t *testing.T) {
		t.Parallel()
		rig := newHeldRig(t)
		earlier := leaveEarlierRelease(t, rig)
		consumers, err := OpenConsumers(context.Background(), rig.connect(t, "held"), rig.pool, rig.spec)
		if err != nil {
			t.Fatalf("OpenConsumers under the held grant over the earlier release's consumers: %v\n%s", err, rig.refusals())
		}
		if moved, found := intakeRecordOf(t, rig.pool, mergeHoldsConsumerName(rig.spec.Project), earlier.failed); !found || moved.GivenUp() {
			t.Fatalf("the merge holds consumer's record of message %d = %+v, %v after the boot, want the earlier release's open failure moved there", earlier.failed, moved, found)
		}
		requireTheirPlaceKept(t, rig, earlier, consumers, "")
	})

	t.Run("a boot that stops before the narrowing, and the next", func(t *testing.T) {
		t.Parallel()
		project := "CAPTURE"
		dispatch := dispatchConsumerName(project)
		narrowing := "$JS.API.CONSUMER.CREATE." + notificationStream + "." + dispatch + "." + tableRow(project, "dispatch").Filter
		seed, public := testnkeys.User(t)
		rig := newHeldRig(t, testnatscallout.WithStaticUser(public, heldGrant(t, narrowing)))
		earlier := leaveEarlierRelease(t, rig)

		conn, err := natsauth.Connect([]string{rig.hub.URL()}, seed, t.Name()+" stopped",
			nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonGrantAccount)), natsauth.LogEvents(rig.spec.Logger))
		if err != nil {
			t.Fatalf("connect as the static user without the narrowing: %v", err)
		}
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		stopped, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, err = OpenConsumers(stopped, js, rig.pool, rig.spec)
		cancel()
		conn.Close()
		if err == nil || !strings.Contains(err.Error(), dispatch) {
			t.Fatalf("OpenConsumers without the narrowing = %v, want it stopped at %s", err, dispatch)
		}
		if info := consumerInfo(t, rig.stream, dispatch); !slices.Equal(info.Config.FilterSubjects, earlier.dispatch.Config.FilterSubjects) {
			t.Fatalf("the Dispatch consumer filters %q after the stopped boot, want the earlier release's %q", info.Config.FilterSubjects, earlier.dispatch.Config.FilterSubjects)
		}
		if held := consumerInfo(t, rig.stream, mergeHoldsConsumerName(project)); held.Delivered.Consumer != 0 {
			t.Fatalf("the merge holds consumer after the stopped boot has delivered %d messages, want it made with nothing delivered", held.Delivered.Consumer)
		}
		if moved, found := intakeRecordOf(t, rig.pool, mergeHoldsConsumerName(project), earlier.failed); !found || moved.GivenUp() {
			t.Fatalf("the merge holds consumer's record of message %d = %+v, %v after the stopped boot, want the earlier release's open failure moved there", earlier.failed, moved, found)
		}

		consumers, err := OpenConsumers(context.Background(), rig.connect(t, "rebooted"), rig.pool, rig.spec)
		if err != nil {
			t.Fatalf("OpenConsumers again after the stopped boot: %v\n%s", err, rig.refusals())
		}
		requireTheirPlaceKept(t, rig, earlier, consumers, narrowing)
	})
}
