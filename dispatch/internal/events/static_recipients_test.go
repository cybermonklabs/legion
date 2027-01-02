package events

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

type staticIntent struct {
	kind, addressee, reason string
	place                   int64
	personWords, atCommit   bool
	eventAt                 time.Time
}

type staticIntentReader interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func readStaticIntents(t *testing.T, reader staticIntentReader, id int64, when string) ([]staticIntent, bool) {
	t.Helper()
	ctx := context.Background()
	rows, err := reader.Query(ctx, `
		select addressee_kind, addressee, reason, place, person_words, at_commit, event_at
		from event_recipients where event_id = $1 order by place`, id)
	if err != nil {
		t.Fatalf("read the rows of event %d %s: %v", id, when, err)
	}
	intents, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (staticIntent, error) {
		var intent staticIntent
		err := row.Scan(&intent.kind, &intent.addressee, &intent.reason, &intent.place, &intent.personWords, &intent.atCommit, &intent.eventAt)
		return intent, err
	})
	if err != nil {
		t.Fatalf("read the rows of event %d %s: %v", id, when, err)
	}
	var marked bool
	if err := reader.QueryRow(ctx, `select exists (select 1 from event_recipients_written where event_id = $1)`, id).Scan(&marked); err != nil {
		t.Fatalf("read the mark of event %d %s: %v", id, when, err)
	}
	return intents, marked
}

func requireStaticIntents(t *testing.T, when string, got []staticIntent, gotMarked bool, want []staticIntent, marked bool) {
	t.Helper()
	if !slices.EqualFunc(got, want, func(a, b staticIntent) bool {
		return a.kind == b.kind && a.addressee == b.addressee && a.reason == b.reason && a.place == b.place &&
			a.personWords == b.personWords && a.atCommit == b.atCommit && a.eventAt.Equal(b.eventAt)
	}) {
		t.Errorf("%s the event's rows are %+v, want %+v", when, got, want)
	}
	if gotMarked != marked {
		t.Errorf("%s the event is marked: %t, want %t", when, gotMarked, marked)
	}
}

func TestTheStaticIntentsCommitAndRollBackWithTheirEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedEventOwners(t, database)
	const routed = "session-static-route"
	if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where key = 'PP-1'`, "session:"+routed); err != nil {
		t.Fatalf("route PP-1 to %s: %v", routed, err)
	}
	broker := NewBroker()
	comment := func(id string) model.Event {
		return model.Event{
			IssueKey: new("PP-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: id, Body: "The route reads this."}},
		}
	}
	routeRow := func(event model.Event) []staticIntent {
		return []staticIntent{{kind: "session", addressee: routed, reason: "route", place: 1, personWords: true, atCommit: true, eventAt: event.CreatedAt}}
	}

	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	committed, err := broker.Append(ctx, tx, comment("00000000-0000-4000-8000-000000007341"))
	if err != nil {
		t.Fatalf("append the comment: %v", err)
	}
	intents, marked := readStaticIntents(t, tx, committed.ID, "inside its transaction")
	requireStaticIntents(t, "inside its transaction,", intents, marked, routeRow(committed), true)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	intents, marked = readStaticIntents(t, database.Pool, committed.ID, "after its commit")
	requireStaticIntents(t, "after its commit,", intents, marked, routeRow(committed), true)

	rolledBack, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write it rolls back: %v", err)
	}
	defer rolledBack.Rollback(ctx)
	abandoned, err := broker.Append(ctx, rolledBack, comment("00000000-0000-4000-8000-000000007342"))
	if err != nil {
		t.Fatalf("append the comment it rolls back: %v", err)
	}
	intents, marked = readStaticIntents(t, rolledBack, abandoned.ID, "inside the transaction it rolls back")
	requireStaticIntents(t, "inside the transaction it rolls back,", intents, marked, routeRow(abandoned), true)
	if err := rolledBack.Rollback(ctx); err != nil {
		t.Fatalf("roll the write back: %v", err)
	}
	intents, marked = readStaticIntents(t, database.Pool, abandoned.ID, "after its rollback")
	requireStaticIntents(t, "after its rollback,", intents, marked, nil, false)
}

func TestTheFeedThatTheDatabaseWritesIsRecordedAsTheBrokerRecordsOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, recording := range []bool{true, false} {
		t.Run("recording "+strconv.FormatBool(recording), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedEventOwners(t, database)
			if _, err := database.Pool.Exec(ctx, `
				insert into project_controllers (project_key, session, written_at, publication_revision, published_session)
				values ('PP', null, now(), 1, null)`); err != nil {
				t.Fatalf("publish PP's controller record: %v", err)
			}
			broker := NewBroker()
			if !recording {
				broker.LeaveRecipients()
			}
			commit := func(event model.Event) {
				t.Helper()
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the %s: %v", event.Type, err)
				}
				defer tx.Rollback(ctx)
				if _, err := broker.Append(ctx, tx, event); err != nil {
					t.Fatalf("append the %s: %v", event.Type, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the %s: %v", event.Type, err)
				}
			}
			newestFeed := func() (id int64, createdAt time.Time) {
				t.Helper()
				if err := database.Pool.QueryRow(ctx, `
					select id, created_at from events where type = $1 order by id desc limit 1`, model.ControllerFeedEventType).Scan(&id, &createdAt); err != nil {
					t.Fatalf("read the newest feed: %v", err)
				}
				return id, createdAt
			}
			commit(model.Event{
				IssueKey: new("PP-1"), Type: "issue.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.IssueEventPayload{Issue: model.Issue{Key: "PP-1", Project: "PP", Title: "One"}},
			})
			triggered, triggeredAt := newestFeed()
			commit(model.Event{
				ProjectKey: new("PP"), Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
				Payload: model.ControllerFeedEventPayload{Project: "PP", Text: "Created PP-1: One"},
			})
			appended, appendedAt := newestFeed()
			if appended == triggered {
				t.Fatalf("the create wrote no feed: %d is the broker's own", appended)
			}

			want, wantMarked := readStaticIntents(t, database.Pool, appended, "that the broker appended")
			if wantMarked != recording || (len(want) == 1) != recording {
				t.Fatalf("the broker's feed is marked: %t, with the rows %+v, want both exactly where it records", wantMarked, want)
			}
			for i := range want {
				if !want[i].eventAt.Equal(appendedAt) {
					t.Fatalf("the broker's row is of %s, want its event's %s", want[i].eventAt, appendedAt)
				}
				want[i].eventAt = triggeredAt
			}
			got, marked := readStaticIntents(t, database.Pool, triggered, "that the database wrote")
			requireStaticIntents(t, "written by the database,", got, marked, want, wantMarked)
		})
	}
}

func TestARunWritesEachEventsDeliveryStateAndRecipientsAsQueueDoes(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		broker   *Broker
		queue    func(*OwnerAppender, []model.Event, func(model.Event)) error
		recorded bool
		inserts  int
	}{
		{name: "one at a time, recipients recorded", broker: NewBroker(), queue: queueEach, recorded: true, inserts: 10},
		{name: "in runs, recipients recorded", broker: NewBroker(), queue: (*OwnerAppender).QueueRun, recorded: true, inserts: 7},
		{name: "in runs, recipients not recorded", broker: NewBroker().LeaveRecipients(), queue: (*OwnerAppender).QueueRun, inserts: 3},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			artifactID := seedEventOwners(t, database)
			const routed = "session-run-route"
			if _, err := database.Pool.Exec(ctx, `update issues set route = $1 where key = 'PP-1'`, "session:"+routed); err != nil {
				t.Fatalf("route PP-1 to %s: %v", routed, err)
			}
			if _, err := database.Pool.Exec(ctx, `alter table events disable trigger event_delivery_inserted`); err != nil {
				t.Fatalf("leave the delivery state to the append's own statement: %v", err)
			}
			alice := model.Actor{Kind: "user", ID: "alice"}
			issue, document, project := model.Event{IssueKey: new("PP-1")}, model.Event{ArtifactID: new(artifactID)}, model.Event{ProjectKey: new("PP")}
			comment := func(owner model.Event, kind string) model.Event {
				owner.Type, owner.Actor = kind, alice
				owner.Payload = model.CommentEventPayload{Comment: model.Comment{ID: "00000000-0000-4000-8000-000000007361", Body: "The route reads this."}}
				return owner
			}
			withdrawn := model.MessageWithdrawn.New(issue, alice, model.MessageWithdrawnEventPayload{})
			planned := []model.Event{
				comment(issue, "comment.anchor_refreshed"), withdrawn,
				comment(issue, "comment.created"), comment(issue, "comment.created"),
				withdrawn, comment(issue, "comment.anchor_refreshed"),
				comment(document, "comment.created"), comment(document, "comment.created"),
				model.SpecSourceUpdated.New(project, alice, model.SpecSourceEventPayload{}),
				model.ProjectDefaultAssigneeUpdated.New(project, alice, model.ProjectDefaultAssigneeEventPayload{}),
			}

			log := &statementLog{}
			traced := storetest.TracedStore(t, database, log)
			tx, err := traced.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the write: %v", err)
			}
			defer tx.Rollback(ctx)
			since := log.mark()
			var appended []model.Event
			if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
				return test.queue(test.broker.OwnerAppends(batch), planned, func(event model.Event) { appended = append(appended, event) })
			}); err != nil {
				t.Fatalf("append the events: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the events: %v", err)
			}
			if inserts := log.count(since, "insert into events ("); inserts != test.inserts {
				t.Errorf("the %d events were written by %d inserts, want %d", len(planned), inserts, test.inserts)
			}
			if len(appended) != len(planned) {
				t.Fatalf("%d callbacks for %d events", len(appended), len(planned))
			}

			ownerSeqs := map[string]int{}
			for index, event := range appended {
				owner, err := eventOwnerKey(planned[index])
				if err != nil {
					t.Fatalf("name the owner of event %d: %v", index, err)
				}
				ownerSeqs[owner]++
				if event.Type != planned[index].Type || event.Seq != ownerSeqs[owner] {
					t.Errorf("callback %d is %s at sequence %d, want %s at %d", index, event.Type, event.Seq, planned[index].Type, ownerSeqs[owner])
				}
				var stated, atCreation, published, queued bool
				if err := database.Pool.QueryRow(ctx, `
					select s.id is not null, coalesce(s.published_at = e.created_at, true), s.published_at is not null,
						exists (select from event_delivery_queue q where q.id = e.id)
					from events e left join event_delivery_state s on s.id = e.id where e.id = $1
				`, event.ID).Scan(&stated, &atCreation, &published, &queued); err != nil {
					t.Fatalf("read the delivery state of event %d: %v", index, err)
				}
				if complete := event.Type == "message.withdrawn"; !stated || !atCreation || published != complete || queued == complete {
					t.Errorf("event %d (%s) has delivery state %t, publication at its creation or none %t, is published %t and queued %t, want its state, that time, published %t and queued %t",
						index, event.Type, stated, atCreation, published, queued, complete, !complete)
				}
				var want []staticIntent
				if test.recorded && event.IssueKey != nil && event.Type == "comment.created" {
					want = []staticIntent{{kind: "session", addressee: routed, reason: "route", place: 1, personWords: true, atCommit: true, eventAt: event.CreatedAt}}
				}
				when := "for event " + strconv.Itoa(index) + " (" + event.Type + ")"
				intents, marked := readStaticIntents(t, database.Pool, event.ID, when)
				requireStaticIntents(t, when+",", intents, marked, want, test.recorded)
			}
		})
	}
}

func queueEach(appends *OwnerAppender, events []model.Event, appended func(model.Event)) error {
	for _, event := range events {
		if err := appends.Queue(event, appended); err != nil {
			return err
		}
	}
	return nil
}
