package outbox

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/rolesend"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
)

type commitTimesTo struct{ *events.LiveDelivery }

func (to commitTimesTo) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	for _, payload := range args[0].([]string) {
		to.Heard(payload)
	}
	return pgconn.CommandTag{}, nil
}

func TestTheBusPathHoldsTheEventsThisRecordMarkedPublished(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name              string
		holdLost          bool
		recordedBefore    int
		want, wantWithin5 float64
	}{
		{"both under the process's own hold", false, 0, 2, 1},
		{"both after another process took the hold", true, 0, 2, 1},
		{"the later one, another record having marked the earlier", false, 1, 1, 1},
		{"the later one after another process took the hold and recorded the earlier", true, 1, 1, 1},
		{"neither, another process having taken the hold and recorded both", true, 2, 0, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			fake := clocktest.New(time.Now().Truncate(time.Microsecond))
			registry, counter := publishedCounter()
			broker := events.NewBroker()
			delivery := events.NewLiveDelivery(registry, fake)
			written := []model.Event{appendIssueMessage(t, database, broker), appendIssueMessage(t, database, broker)}
			broker.TimeDeliveries(delivery)
			broker.Committed(written[0])
			fake.Advance(17 * time.Second)
			broker.Committed(written[1])
			delivery.SendLast(ctx, commitTimesTo{delivery})
			fake.Advance(3 * time.Second)

			deps := Deps{Store: database, Publisher: newAcknowledgingPublisher(fake), Broker: broker, EventsPublished: counter, clock: fake.Now}
			deps.lanes = newLanes(func() {})
			holder := holding(t, deps).instance
			pending, stopped, _, err := readBatch(ctx, deps, holder)
			if err != nil || stopped || len(pending) != 2 {
				t.Fatalf("the batch read %d events, stopped = %v, %v, want both events", len(pending), stopped, err)
			}
			if test.holdLost {
				holdRow(t, database, uuid.New())
			}
			for _, event := range written[:test.recordedBefore] {
				if _, err := database.Pool.Exec(ctx, `update event_delivery_state set published_at = now() where id = $1`, event.ID); err != nil {
					t.Fatalf("record event %d before the batch does: %v", event.ID, err)
				}
			}
			if _, err := publishBatch(ctx, deps, unfenced{}, holder, pending, false); err != nil {
				t.Fatalf("publish the batch: %v", err)
			}

			for _, event := range written {
				if publishedAt(t, database, event.ID) == nil {
					t.Fatalf("event %d is not recorded as published", event.ID)
				}
			}
			if got := publishedTotal(t, registry); got != test.want {
				t.Fatalf("the batch counted %v events published, want %v", got, test.want)
			}
			bucket := func(le string) float64 {
				return metricValue(t, registry, events.LiveDeliveryMetric+`_bucket{path="bus",le="`+le+`"}`)
			}
			if all, within5 := bucket("+Inf"), bucket("5"); all != test.want || within5 != test.wantWithin5 {
				t.Errorf("%v events are observed and %v within 5 s, want %v and %v: the earlier took 20 s and the later 3 s",
					all, within5, test.want, test.wantWithin5)
			}
			if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != 0 {
				t.Errorf("%v events that the bus answered are counted as untimed, want 0", got)
			}
		})
	}
}

func TestABatchThatTheDatabaseRefusesTogetherTimesEachEventThatItsOwnRecordPublishes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := clocktest.New(time.Now().Truncate(time.Microsecond))
	group := newOwnerGroup(t, 3, newAcknowledgingPublisher(fake))
	registry, counter := publishedCounter()
	delivery := events.NewLiveDelivery(registry, fake)
	group.deps.EventsPublished, group.deps.clock = counter, fake.Now
	group.deps.Broker.TimeDeliveries(delivery)
	written := group.messages(t, 1, 2, 3)
	group.deps.Broker.Committed(written...)
	delivery.SendLast(ctx, commitTimesTo{delivery})
	group.refuseRecords(t, 2, pgerrcode.RaiseException)
	requireTimed := func(what string, want float64) {
		t.Helper()
		timed := metricValue(t, registry, events.LiveDeliveryMetric+`_bucket{path="bus",le="+Inf"}`)
		untimed := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`)
		if counted := publishedTotal(t, registry); timed != want || untimed != 0 || counted != want {
			t.Fatalf("%s: %v events are timed, %v are untimed and %v are counted as published, want %v, 0 and %v", what, timed, untimed, counted, want, want)
		}
	}

	if end := group.scan(t); end.err == nil || end.result.published != 2 {
		t.Fatalf("the batch came to %+v and %v, want the refusal and the two other owners' events published", end.result, end.err)
	}
	requireTimed("after the refusal", 2)
	if _, err := group.database.Pool.Exec(ctx, `drop trigger refuse_records on event_delivery_state`); err != nil {
		t.Fatalf("let the database take the refused owner's record: %v", err)
	}
	if end := group.scan(t); end.err != nil || end.result.published != 1 {
		t.Fatalf("the next batch came to %+v and %v, want the refused owner's event published", end.result, end.err)
	}
	requireTimed("after the next batch", 3)
}

func TestABatchTimesAnIntentToItsAnswerAndNotToItsSettlement(t *testing.T) {
	t.Parallel()
	for _, unsent := range []string{model.IntentRefused, model.IntentSent} {
		t.Run("the second intent settles "+unsent+" with no send", func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			fake := clocktest.New(time.Now().Truncate(time.Microsecond))
			registry, counter := publishedCounter()
			broker := events.NewBroker()
			delivery := events.NewLiveDelivery(registry, fake)
			broker.TimeDeliveries(delivery)
			targeted := func() model.Event {
				return appendEvent(t, database, broker, model.Event{
					IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-1"), Target: new("session:s1"), Body: "timed"}},
				})
			}
			answered, silent := targeted(), targeted()
			broker.Committed(answered, silent)
			delivery.SendLast(ctx, commitTimesTo{delivery})
			topics := []string{contracts.DispatchIssueSubject("TT", "T-1", "message.created")}
			if _, err := database.Pool.Exec(ctx, `update event_delivery_state set published_destinations = $2 where id = $1`, silent.ID, topics); err != nil {
				t.Fatalf("record the second event's topics as reached by an earlier batch: %v", err)
			}
			for _, event := range []model.Event{answered, silent} {
				if _, err := database.Pool.Exec(ctx, `
					insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, connected_only, dedupe_id, state)
					values ('message', gen_random_uuid(), 'session:s1', 1, $1::bigint, 'T-1', $2, 's1', 'direct', 'steer', false, 'timed-' || $1::bigint, 'pending')
				`, event.ID, event.Seq); err != nil {
					t.Fatalf("write the intent of event %d: %v", event.ID, err)
				}
			}

			publisher := newAcknowledgingPublisher(fake)
			var mu sync.Mutex
			relayed := map[int64]int{}
			outbox := holding(t, Deps{
				Store: database, Publisher: publisher, Broker: broker, EventsPublished: counter, clock: fake.Now,
				Intents: func(ctx context.Context, intent model.DeliveryIntent, turn *model.SendTurn, fence model.Fence) (model.IntentOutcome, error) {
					mu.Lock()
					relayed[*intent.EventID]++
					mu.Unlock()
					if err := turn.Await(ctx); err != nil {
						return model.IntentOutcome{}, err
					}
					if *intent.EventID == silent.ID {
						return model.IntentOutcome{Settled: true, State: unsent, Unsent: true}, nil
					}
					fake.Advance(time.Second)
					fence.Delivered(sendSession)
					fence.RunAfterAnswered()
					fake.Advance(20 * time.Second)
					return model.IntentOutcome{Settled: true, State: model.IntentSent}, nil
				},
			})
			outbox.scan(ctx, unfenced{})

			for _, event := range []model.Event{answered, silent} {
				if publishedAt(t, database, event.ID) == nil || relayed[event.ID] != 1 {
					t.Fatalf("event %d: published_at %v after %d relays of its intent, want it published after one",
						event.ID, publishedAt(t, database, event.ID), relayed[event.ID])
				}
			}
			if sent := publisher.all(); len(sent) != len(topics) {
				t.Fatalf("the batch made %d topic sends, want the first event's %d alone", len(sent), len(topics))
			}
			bucket := func(le string) float64 {
				return metricValue(t, registry, events.LiveDeliveryMetric+`_bucket{path="bus",le="`+le+`"}`)
			}
			if all, before, by := bucket("+Inf"), bucket("0.75"), bucket("1.5"); all != 1 || before != 0 || by != 1 {
				t.Errorf("%v events are observed, %v within 0.75 s and %v within 1.5 s, want the first alone, answered at 1 s", all, before, by)
			}
			if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != 1 {
				t.Errorf("%v events are counted as untimed, want the second alone", got)
			}
		})
	}
}

func TestAnEventIsNotTimedWhileTheIntentPassHasASendOfItToMake(t *testing.T) {
	t.Parallel()
	type attempt struct {
		kind    string
		number  int
		state   string
		ofEvent bool
	}
	for _, test := range []struct {
		name     string
		attempts []attempt
		untimed  float64
	}{
		{"a person's Retry is pending", []attempt{{model.IntentPostMessage, 1, model.IntentFailed, true}, {model.IntentPostMessage, 2, model.IntentPending, true}}, 1},
		{"the first attempt waits behind a newer one", []attempt{{model.IntentPostMessage, 1, model.IntentPending, true}, {model.IntentPostMessage, 2, model.IntentPending, false}}, 1},
		{"a later release sends the attempt", []attempt{{model.IntentPostMessage, 1, model.IntentPending, true}, {model.IntentPostComment, 1, model.IntentPending, false}}, 1},
		{"the first attempt was sent before this batch", []attempt{{model.IntentPostMessage, 1, model.IntentSent, true}}, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			fake := clocktest.New(time.Now().Truncate(time.Microsecond))
			registry, counter := publishedCounter()
			broker := events.NewBroker()
			delivery := events.NewLiveDelivery(registry, fake)
			broker.TimeDeliveries(delivery)
			post := uuid.NewString()
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{ID: post, IssueKey: new("T-1"), Target: new("session:s1"), Body: "timed"}},
			})
			broker.Committed(event)
			delivery.SendLast(ctx, commitTimesTo{delivery})
			for _, one := range test.attempts {
				if _, err := database.Pool.Exec(ctx, `
					insert into delivery_intents (post_kind, post_id, target, attempt, event_id, event_owner, event_seq, addressee, reason, delivery, dedupe_id, state)
					values ($7, $1, 'session:s1', $2, case when $3::boolean then $4::bigint end, 'T-1', $5, 's1', 'direct', 'steer', 'timed', $6)
				`, post, one.number, one.ofEvent, event.ID, event.Seq, one.state, one.kind); err != nil {
					t.Fatalf("write attempt %d of the message's intent: %v", one.number, err)
				}
			}
			fake.Advance(3 * time.Second)

			holding(t, Deps{
				Store: database, Publisher: newAcknowledgingPublisher(fake), Broker: broker, EventsPublished: counter, clock: fake.Now,
			}).scan(ctx, unfenced{})

			if publishedAt(t, database, event.ID) == nil {
				t.Fatal("the event is not recorded as published")
			}
			if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != test.untimed {
				t.Errorf("%v events are counted as untimed, want %v", got, test.untimed)
			}
			count, sum := metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`), metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`)
			if want := 1 - test.untimed; count != want || sum != 3*want {
				t.Errorf("%v deliveries of %v s in all are observed, want %v of 3 s each", count, sum, want)
			}
		})
	}
}

func TestAnEventIsNotTimedWhenItsRetryIsSentBeforeItsRecord(t *testing.T) {
	t.Parallel()
	const retried, slow = "s-retried", "s-slow"
	ctx := testwait.Context(t)
	listener := newStandInListener(t, map[string]string{retried: answersStored, slow: answersStored}, nil)
	rig := newRelayRig(t, listener)
	fake := clocktest.New(time.Now().Truncate(time.Microsecond))
	registry, counter := publishedCounter()
	delivery := events.NewLiveDelivery(registry, fake)
	rig.broker.TimeDeliveries(delivery)

	comment := rig.mention(t, "A mention whose first attempt failed.", nil, "session:"+retried)
	first := requireCommittedIntents(t, rig.database, comment, 1)[0]
	execOne(t, rig, "leave attempt 1 failed", `update comment_deliveries set state = 'failed' where comment_id = $1 and attempt = 1`, comment)
	execOne(t, rig, "leave its intent so", `update delivery_intents set state = 'failed', settled_at = now() where id = $1`, first.ID)
	later := rig.mention(t, "A later mention whose send waits for its answer.", nil, "session:"+slow)
	waiting := requireCommittedIntents(t, rig.database, later, 1)[0]
	release := listener.hold(t, waiting.DedupeID)
	delivery.SendLast(ctx, commitTimesTo{delivery})
	fake.Advance(3 * time.Second)

	deps := rig.deps(t)
	deps.Publisher, deps.EventsPublished, deps.clock = newAcknowledgingPublisher(fake), counter, fake.Now
	outbox := holding(t, deps)
	deps = outbox.deps
	deps.lanes = newLanes(func() {})
	pending, stopped, _, err := readBatch(ctx, deps, outbox.instance)
	if err != nil || stopped || len(pending) != 2 {
		t.Fatalf("the batch read %d events, stopped = %v, %v, want both comments' events", len(pending), stopped, err)
	}
	ended := make(chan error, 1)
	go func() {
		_, err := publishBatch(ctx, deps, unfenced{}, outbox.instance, pending, false)
		ended <- err
	}()
	testwait.Eventually(t, "the later mention's send to wait for its answer", func() bool {
		return len(listener.sendsUnder(waiting.DedupeID)) == 1
	})

	answer := dispatchAs(t, rig.handler, http.MethodPost, "/api/v1/comments/"+comment+"/deliveries",
		map[string]any{"delivery": "steer", "target": "session:" + retried})
	if attempt := createdAttempt(t, "the mention's Retry", answer); attempt != 2 {
		t.Fatalf("the Retry opened attempt %d, want 2", attempt)
	}
	if _, failed, fenced, _ := outbox.relayDueIntents(ctx, unfenced{}, false); failed || fenced {
		t.Fatalf("the intent pass failed (%t) or was fenced (%t)", failed, fenced)
	}
	created := eventOfPost(t, rig.database, "comment.created", comment)
	retry := intentsOfPost(t, rig.database, comment)[1]
	if sends := listener.sendsUnder(retry.DedupeID); retry.State != model.IntentSent || *retry.EventID != created || len(sends) != 1 {
		t.Fatalf("the Retry's intent is %+v and the listener took %v, want it sent once, on event %d", retry, sends, created)
	}
	if at := publishedAt(t, rig.database, created); at != nil {
		t.Fatalf("the comment's event was recorded as published at %v, want no record while the later mention waits", at)
	}
	fake.Advance(4 * time.Second)
	release()
	if err := testwait.Receive(t, "the batch to end", ended); err != nil {
		t.Fatalf("publish the batch: %v", err)
	}

	for _, event := range []int64{created, eventOfPost(t, rig.database, "comment.created", later)} {
		if publishedAt(t, rig.database, event) == nil {
			t.Fatalf("event %d is not recorded as published", event)
		}
	}
	if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != 1 {
		t.Errorf("%v events are counted as untimed, want the retried comment's alone", got)
	}
	count, sum := metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`), metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`)
	if count != 1 || sum != 7 {
		t.Errorf("%v deliveries of %v s in all are observed, want the later comment's alone, of 7 s", count, sum)
	}
}

func TestAnEventSentThroughTheRoleServiceHasNoBusTime(t *testing.T) {
	t.Parallel()
	for _, outcome := range []rolesend.Outcome{rolesend.Delivered, rolesend.Stored} {
		t.Run("the role service answers "+string(outcome), func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			if _, err := database.Pool.Exec(ctx, `
				insert into issues (key, project_key, number, title, route, created_by, rank)
				values ('T-2', 'TT', 2, 'Routed', 'role:reviewer', '{"kind":"user","id":"alice"}', 'U')
			`); err != nil {
				t.Fatalf("create the issue routed to a role: %v", err)
			}
			fake := clocktest.New(time.Now().Truncate(time.Microsecond))
			registry, counter := publishedCounter()
			broker := events.NewBroker()
			delivery := events.NewLiveDelivery(registry, fake)
			broker.TimeDeliveries(delivery)
			plain := appendIssueMessage(t, database, broker)
			routed := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-2"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-2"), Body: "for the role"}},
			})
			broker.Committed(plain)
			fake.Advance(17 * time.Second)
			broker.Committed(routed)
			delivery.SendLast(ctx, commitTimesTo{delivery})
			fake.Advance(3 * time.Second)

			publisher, service := newAcknowledgingPublisher(fake), &toldRoles{rest: rolesend.Answer{Outcome: outcome}}
			holding(t, withHeldRoles(Deps{
				Store: database, Publisher: publisher, Broker: broker, EventsPublished: counter, RoleSender: service, clock: fake.Now,
			})).scan(ctx, unfenced{})

			for _, event := range []model.Event{plain, routed} {
				if publishedAt(t, database, event.ID) == nil {
					t.Fatalf("event %d is not recorded as published", event.ID)
				}
			}
			acknowledged := 0
			for _, item := range publisher.all() {
				if strings.Contains(item.Topic, "T-2") {
					acknowledged++
				}
			}
			if asked := service.requests(); len(asked) != 1 || acknowledged == 0 {
				t.Fatalf("the role service got %d sends and the bus acknowledged %d of the routed event, want one and at least one", len(asked), acknowledged)
			}
			bucket := func(le string) float64 {
				return metricValue(t, registry, events.LiveDeliveryMetric+`_bucket{path="bus",le="`+le+`"}`)
			}
			if all, within5 := bucket("+Inf"), bucket("5"); all != 1 || within5 != 0 {
				t.Errorf("%v events are observed and %v within 5 s, want the plain one alone at 20 s: the bus acknowledged the routed one's topics at 3 s", all, within5)
			}
			if got := metricValue(t, registry, events.LiveDeliveryUntimedMetric+`{path="bus",reason="no_bus_answer"}`); got != 1 {
				t.Errorf("%v events are counted as untimed, want the routed one alone", got)
			}
		})
	}
}

func TestAControllerFeedIsTimedFromTheCommitOfTheWriteThatCausedIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	if _, err := database.Pool.Exec(ctx, `
		insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
		values ('TT', null, now(), 1, null)`); err != nil {
		t.Fatalf("publish the project's controller record: %v", err)
	}
	fake := clocktest.New(time.Now().Truncate(time.Microsecond))
	registry, counter := publishedCounter()
	broker := events.NewBroker()
	delivery := events.NewLiveDelivery(registry, fake)
	broker.TimeDeliveries(delivery)
	write := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "issue.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.IssueEventPayload{Issue: model.Issue{Key: "T-1", Project: "TT", Title: "Test issue"}},
	})
	var feed int64
	var feedCreated time.Time
	if err := database.Pool.QueryRow(ctx, `select id, created_at from events where type = 'controller.feed'`).Scan(&feed, &feedCreated); err != nil {
		t.Fatalf("read the feed that the write caused: %v", err)
	}
	if !feedCreated.Equal(write.CreatedAt) {
		t.Errorf("the feed was created at %v and its write at %v, want one time: a feed is timed by its write's id and its own created_at", feedCreated, write.CreatedAt)
	}
	broker.Committed(write)
	delivery.SendLast(ctx, commitTimesTo{delivery})
	fake.Advance(3 * time.Second)

	holding(t, withHeldRoles(Deps{
		Store: database, Publisher: newAcknowledgingPublisher(fake), Broker: broker, EventsPublished: counter, clock: fake.Now,
	})).scan(ctx, unfenced{})
	delivery.SendLast(ctx, commitTimesTo{delivery})

	for _, event := range []int64{write.ID, feed} {
		if publishedAt(t, database, event) == nil {
			t.Fatalf("event %d is not recorded as published", event)
		}
	}
	if got := metricValue(t, registry, events.LiveDeliveryUnstampedMetric+`{path="bus"}`); got != 0 {
		t.Errorf("%v deliveries had no commit time, want 0", got)
	}
	count, sum := metricValue(t, registry, events.LiveDeliveryMetric+`_count{path="bus"}`), metricValue(t, registry, events.LiveDeliveryMetric+`_sum{path="bus"}`)
	if count != 2 || sum != 6 {
		t.Errorf("%v deliveries of %v s in all are observed, want the write's and its feed's, of 3 s each", count, sum)
	}
}
