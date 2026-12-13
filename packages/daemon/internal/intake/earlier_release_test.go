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
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// earlierRelease holds the Dispatch and GitHub consumer info, the sequence of a pending
// document delivery with an open failure, and the IDs of the remaining facts to apply.
type earlierRelease struct {
	dispatch, github *jetstream.ConsumerInfo
	failed           uint64
	events           []string
}

// leaveEarlierRelease creates the earlier release's consumers. With rank, Dispatch has the issue
// family and one project.updated filter for each rank project, including its own. Without it,
// Dispatch has the issue family and merge-holds document. Dispatch and GitHub each acknowledge one
// event to establish a floor. Dispatch leaves two events in flight and stores two more. The rank
// shape leaves a project update both in flight and stored after the floor, for the new project
// consumer to apply. The document shape leaves an open failure that narrowing must clear.
func leaveEarlierRelease(t *testing.T, rig *heldRig, rank bool) earlierRelease {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Remaining(t))
	defer cancel()
	project := rig.spec.Project
	dispatch, github, wake := dispatchConsumerName(project), githubConsumerName(project), wakeConsumerName(project)
	document := "notifications.dispatch.document." + project + ".merge-holds-md."
	dispatchFilters := []string{tableRow(project, "dispatch").Filter, document + ">"}
	if rank {
		dispatchFilters = []string{tableRow(project, "dispatch").Filter, projectUpdatedSubject(project), projectUpdatedSubject("RANK")}
	}
	for _, config := range []jetstream.ConsumerConfig{
		{Durable: dispatch, FilterSubjects: dispatchFilters},
		{Durable: github, FilterSubjects: []string{
			GitHubRepositoryPrefix(ghrepo.MustParse("sjawhar/legion")) + ".>", GitHubRepositoryPrefix(ghrepo.MustParse("acme/widgets")) + ".>",
		}},
		{Durable: wake, FilterSubject: legionWakeSubject},
	} {
		config.AckPolicy, config.AckWait, config.DeliverPolicy = jetstream.AckExplicitPolicy, rig.spec.AckWait, jetstream.DeliverNewPolicy
		if _, err := rig.stream.CreateConsumer(ctx, config); err != nil {
			t.Fatalf("create the earlier release's %s: %v", config.Durable, err)
		}
	}
	const issueSubject = "notifications.dispatch.issue.CAPTURE.CAPTURE-3.issue.updated"
	documentSubject := document + "artifact.version"
	feed := newDispatchFeed()
	rig.spec.ReadDispatchEvent, rig.spec.ReadDispatchProjectEvent = feed.read, feed.read
	issue := func(id int64) []byte { return feed.renumbered(t, capturedIssueUpdatedEnvelope(t), id) }
	documentEvent := func(id int64) []byte {
		return envelopeJSON(t, fmt.Sprintf("dispatch-%d", id), "dispatch", `{"type":"artifact.version"}`)
	}
	pendingSubject, pendingEvent := documentSubject, documentEvent
	if rank {
		pendingSubject = projectUpdatedSubject(project)
		pendingEvent = func(id int64) []byte {
			event := fmt.Sprintf(`{"id":%d,"project":%q,"seq":7,"type":"project.updated","payload":{"key":%q}}`, id, project, project)
			feed.store(project, id, []byte(event))
			return envelopeJSON(t, fmt.Sprintf("dispatch-%d", id), "dispatch", event)
		}
	}

	publish(t, rig.admin, issueSubject, issue(1000))
	take(t, rig.stream, dispatch, 1, true)
	subject, data := pullRequestOpenedOn(t, "sjawhar/legion", 1)
	publish(t, rig.admin, subject, data)
	take(t, rig.stream, github, 1, true)

	publish(t, rig.admin, pendingSubject, pendingEvent(1001))
	publish(t, rig.admin, issueSubject, issue(1002))
	delivered := take(t, rig.stream, dispatch, 2, false)
	failed, err := delivered[0].Metadata()
	if err != nil || delivered[0].Subject() != pendingSubject {
		t.Fatalf("first pending delivery on %s = %s (%v), want %s", dispatch, delivered[0].Subject(), err, pendingSubject)
	}
	if !rank {
		if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
			_, err := record.NewStore().NoteFailure(ctx, tx, record.IntakeMessage{Project: project, Consumer: dispatch, Subject: documentSubject,
				StreamSeq: failed.Sequence.Stream, StoredAt: failed.Timestamp, Payload: delivered[0].Data(), EventSource: "dispatch",
				EventID: "dispatch-1001"}, 1, "document handler failed", time.Now())
			return err
		}); err != nil {
			t.Fatalf("record the failed document delivery: %v", err)
		}
	}

	publish(t, rig.admin, issueSubject, issue(1003))
	publish(t, rig.admin, pendingSubject, pendingEvent(1004))
	subject, data = pullRequestOpenedOn(t, "sjawhar/legion", 2)
	publish(t, rig.admin, subject, data)
	publish(t, rig.admin, legionWakeSubject, envelopeJSON(t, "listener-wake-left", "envoy",
		fmt.Sprintf(`{"kind":"listener_ready","at":%d}`, time.Now().UnixMilli())))

	before := earlierRelease{dispatch: consumerInfo(t, rig.stream, dispatch), github: consumerInfo(t, rig.stream, github), failed: failed.Sequence.Stream,
		events: []string{"dispatch-1002", "dispatch-1003", "listener-wake-left", "pr-opened-sjawhar/legion-2"}}
	if rank {
		before.events = append(before.events, rankEventID(project, "dispatch-1001"), rankEventID(project, "dispatch-1004"))
		before.failed = 0
		slices.Sort(before.events)
	}
	if before.dispatch.AckFloor.Stream == 0 || before.github.AckFloor.Stream == 0 || before.dispatch.NumAckPending != 2 {
		t.Fatalf("Dispatch ack floor %d with %d awaiting an ack, GitHub ack floor %d; want nonzero floors and two in-flight Dispatch events",
			before.dispatch.AckFloor.Stream, before.dispatch.NumAckPending, before.github.AckFloor.Stream)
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

// requireUpdatedInPlace checks that the consumer now has exactly one filter and keeps its
// creation time, ack floor and delivery count.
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

// requireTheirPlaceKept checks the in-place updates and runs intake. Every issue, project update,
// GitHub and wake delivery left for intake applies once. A redelivery of the document is
// acknowledged without a fact, clearing its open failure. The later document outside the filter
// is not delivered. The server refuses no call except the one allowed by the test row.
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
	// Wait until every public consumer has acknowledged its backlog.
	testwait.Eventually(t, "every public consumer of the table with nothing left to deliver or to acknowledge", func() bool {
		for _, row := range []string{"dispatch", "project", "github", "wake"} {
			if info := consumerInfo(t, rig.stream, tableRow(project, row).Name); info.NumPending != 0 || info.NumAckPending != 0 {
				return false
			}
		}
		return true
	})
	if got := appliedEvents(t, rig.pool); !slices.Equal(got, earlier.events) || int(calls.Load()) != len(earlier.events) {
		t.Fatalf("applied %q in %d handler calls, want each fact from the current filters applied once, %q", got, calls.Load(), earlier.events)
	}
	if records := intakeRecords(t, rig.pool); len(records) != 0 {
		t.Fatalf("intake_failures = %+v, want the acknowledged document delivery %d to clear its open failure without a give-up", records, earlier.failed)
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

// The held grant updates earlier consumers in place. The issue-only durable and the multi-filter
// durable that also heard rank project updates both keep their place. The new project consumer
// starts at the earlier Dispatch durable's ack floor + 1, so an update left unacknowledged and
// another stored after the floor each apply once. A refused narrowing leaves the old durable
// intact, and the next boot applies the same backlog.
func TestTheIntakeKeepsItsPlaceOverAnEarlierReleasesConsumers(t *testing.T) {
	t.Parallel()
	for _, rank := range []bool{false, true} {
		name := "issue and document durable"
		if rank {
			name = "main multi-filter rank durable"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("one boot", func(t *testing.T) {
				t.Parallel()
				rig := newHeldRig(t)
				earlier := leaveEarlierRelease(t, rig, rank)
				consumers, err := OpenConsumers(context.Background(), rig.connect(t, "held"), rig.pool, rig.spec)
				if err != nil {
					t.Fatalf("OpenConsumers under the held grant over the earlier release's consumers: %v\n%s", err, rig.refusals())
				}
				if !rank {
					if failure, found := intakeRecordOf(t, rig.pool, earlier.dispatch.Name, earlier.failed); !found || failure.GivenUp() {
						t.Fatalf("the pending document's failure = %+v, %v; want it open on the Dispatch durable until acknowledgement", failure, found)
					}
				}
				requireTheirPlaceKept(t, rig, earlier, consumers, "")
			})

			t.Run("a stopped boot and the next", func(t *testing.T) {
				t.Parallel()
				project := "CAPTURE"
				dispatch := dispatchConsumerName(project)
				narrowing := "$JS.API.CONSUMER.CREATE." + notificationStream + "." + dispatch + "." + tableRow(project, "dispatch").Filter
				seed, public := testnkeys.User(t)
				rig := newHeldRig(t, testnatscallout.WithStaticUser(public, heldGrant(t, narrowing)))
				earlier := leaveEarlierRelease(t, rig, rank)

				js := rig.connectStatic(t, seed, "stopped")
				err := rig.awaitRefusedRequest(t, narrowing, func(ctx context.Context) error {
					_, err := OpenConsumers(ctx, js, rig.pool, rig.spec)
					return err
				})
				js.Conn().Close()
				if !strings.Contains(err.Error(), dispatch) {
					t.Fatalf("OpenConsumers without the narrowing = %v, want it stopped at %s", err, dispatch)
				}
				if info := consumerInfo(t, rig.stream, dispatch); !slices.Equal(info.Config.FilterSubjects, earlier.dispatch.Config.FilterSubjects) {
					t.Fatalf("the Dispatch consumer filters %q after the stopped boot, want the earlier release's %q", info.Config.FilterSubjects, earlier.dispatch.Config.FilterSubjects)
				}
				if !rank {
					if failure, found := intakeRecordOf(t, rig.pool, dispatch, earlier.failed); !found || failure.GivenUp() {
						t.Fatalf("the pending document's failure = %+v, %v after the refused update; want it open on %s", failure, found, dispatch)
					}
				}
				consumers, err := OpenConsumers(context.Background(), rig.connect(t, "rebooted"), rig.pool, rig.spec)
				if err != nil {
					t.Fatalf("OpenConsumers again after the stopped boot: %v\n%s", err, rig.refusals())
				}
				requireTheirPlaceKept(t, rig, earlier, consumers, narrowing)
			})
		})
	}
}
