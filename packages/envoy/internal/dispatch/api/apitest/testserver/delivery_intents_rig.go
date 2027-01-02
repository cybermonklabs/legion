//go:build testhooks

package testserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type IntentRig struct {
	*ReadAsBeforeRig
	Served   *api.ServerForTest
	Listened *apitest.ListenerLog
}

func NewIntentRig(t *testing.T, project string, listener *apitest.ReadAsBeforeListener, fake *clocktest.Fake, options TestServerOptions) *IntentRig {
	t.Helper()
	listened := apitest.NewListenerLog(t, listener.Url)
	options.EnvoyURL = listened.Url
	if fake == nil {
		options.EnvoyTimeout = apitest.PastAnyRun
	} else {
		listener.Calls.On(fake)
		options.Clock = fake
	}
	handler, database, _, served := NewRegisteredTestServer(t, options)
	issue := apitest.CreateInteractionIssue(t, handler, project, "Deliveries read as before", "before")
	return &IntentRig{
		ReadAsBeforeRig: &ReadAsBeforeRig{Handler: handler, Database: database, Served: served, Listener: listener, Clock: fake, Issue: issue.Key},
		Served:          served,
		Listened:        listened,
	}
}

func RelayOf(deps core.Deps) model.RelayFunc {
	return api.ServerBackgroundForTest(DirectServer(deps)).RelayIntent
}

func RunRelayBeside(t *testing.T, served *api.ServerForTest) *apitest.RecordingOutboxPublisher {
	t.Helper()
	published := &apitest.RecordingOutboxPublisher{}
	runRelayBesideThrough(t, served, published)
	return published
}

func runRelayBesideThrough(t *testing.T, served *api.ServerForTest, publisher outbox.Publisher) {
	t.Helper()
	RunRelayBesideUntil(t, served, publisher, func(f func()) { testcleanup.Add(t, f) })
}

// RunRelayBesideUntil runs the outbox of served until atEnd's functions run, woken for each event by a
// notice hub of its own.
func RunRelayBesideUntil(t *testing.T, served *api.ServerForTest, publisher outbox.Publisher, atEnd func(func())) {
	t.Helper()
	runOutboxOnItsOwnWake(t, relayBesideDeps(served, publisher), atEnd)
}

func runOutboxOnItsOwnWake(t *testing.T, deps outbox.Deps, atEnd func(func())) {
	t.Helper()
	notices := apitest.NewNoticeHub(deps.Store)
	deps.Events = notices.Hub.Wake(events.EventsChannel)
	notices.RunUntil(t, atEnd)
	apitest.RunOutboxUntil(deps, atEnd)
}

func runRelayOnWake(served *api.ServerForTest, publisher outbox.Publisher, wake <-chan struct{}, atEnd func(func())) {
<<<<<<< HEAD
	_, admitted := publisher.(AdmittedOutboxPublisher)
	deps := outbox.Deps{
=======
	deps := relayBesideDeps(served, publisher)
	deps.Events = wake
	apitest.RunOutboxUntil(deps, atEnd)
}

func relayBesideDeps(served *api.ServerForTest, publisher outbox.Publisher) outbox.Deps {
	return outbox.Deps{
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
		Store: api.ServerDepsForTest(served).Store, Publisher: publisher,
		Broker:     api.ServerDepsForTest(served).Events,
		Listen:     api.ServerDepsForTest(served).Store.Pool.Listener,
		RoleClaims: apitest.ClaimedRole{}, Sessions: apitest.ClaimedRole{},
<<<<<<< HEAD
		Intents:                api.ServerBackgroundForTest(served).RelayIntent,
		ControllerDeliveryGate: admitted,
		SessionCopyForm:        api.ServerDepsForTest(served).SessionCopyForm,
=======
		Intents:         api.ServerBackgroundForTest(served).RelayIntent,
		Undelivered:     api.ServerBackgroundForTest(served).Undelivered,
		SessionCopyForm: api.ServerDepsForTest(served).SessionCopyForm,
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
	}
}

func RelaySeededIntents(t *testing.T, served *api.ServerForTest, database *store.Store, posts ...string) {
	t.Helper()
	RequireRelay(t, served)
	relay := api.ServerBackgroundForTest(served).RelayIntent
	ctx := context.Background()
	const tries = 8
	for range tries {
		intents, err := ReadDeliveryIntents(ctx, database.Pool, `post_id = any($1::uuid[]) and state = 'pending'`, posts)
		if err != nil {
			t.Fatalf("read the pending delivery intents of %v: %v", posts, err)
		}
		if len(intents) == 0 {
			return
		}
		for _, intent := range intents {
			if _, err := relay(ctx, intent, nil, model.Fence{}); err != nil {
				t.Fatalf("relay the delivery intent %s of %s %s: %v", intent.ID, intent.PostKind, intent.PostID, err)
			}
		}
	}
	t.Fatalf("the delivery intents of %v are still pending after %d passes of the relay", posts, tries)
}

func ReadDeliveryIntents(ctx context.Context, db core.QueryerForTest, where string, args ...any) ([]model.DeliveryIntent, error) {
	rows, err := db.Query(ctx, `select `+apitest.DeliveryIntentColumns+` from delivery_intents where `+where+` order by created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.DeliveryIntent, error) {
		var intent model.DeliveryIntent
		err := row.Scan(&intent.ID, &intent.PostKind, &intent.PostID, &intent.Target, &intent.Attempt, &intent.EventID,
			&intent.EventOwner, &intent.EventSeq, &intent.Addressee, &intent.Reason, &intent.Delivery, &intent.ConnectedOnly,
			&intent.ControllerBound, &intent.DedupeID, &intent.State, &intent.AttemptCount, &intent.NextAttemptAt, &intent.ClaimedAt,
			&intent.FirstTriedAt, &intent.LastError, &intent.CreatedAt, &intent.SettledAt)
		return intent, err
	})
}

func IntentsOf(t *testing.T, database *store.Store, posts ...string) []model.DeliveryIntent {
	t.Helper()
	intents, err := ReadDeliveryIntents(context.Background(), database.Pool, `post_id = any($1::uuid[])`, posts)
	if err != nil {
		t.Fatalf("read the delivery intents of %v: %v (delivery_intents is the table of dispatch://INFRA-7343's W2, and the writers commit their intents in it from its W3)", posts, err)
	}
	return intents
}

func AwaitIntentsSettled(t *testing.T, database *store.Store, posts ...string) []model.DeliveryIntent {
	t.Helper()
	RelayBesideOnce(t, database)
	return testwait.Until(t, fmt.Sprintf("the relay to settle every delivery intent of %v", posts), func() ([]model.DeliveryIntent, bool) {
		intents := IntentsOf(t, database, posts...)
		for _, post := range posts {
			if !slices.ContainsFunc(intents, func(intent model.DeliveryIntent) bool { return intent.PostID == post }) {
				return intents, false
			}
		}
		for _, intent := range intents {
			if intent.State == model.IntentPending {
				return intents, false
			}
		}
		return intents, true
	})
}

func AwaitIntentOfMessage(t *testing.T, database *store.Store, body string) (string, []model.DeliveryIntent) {
	t.Helper()
	intents := testwait.Until(t, fmt.Sprintf("the message %q to commit its delivery intent", body), func() ([]model.DeliveryIntent, bool) {
		intents, err := ReadDeliveryIntents(context.Background(), database.Pool,
			`post_id in (select id from comments where body = $1)`, body)
		if err != nil {
			t.Fatalf("read the delivery intents of the message %q: %v (delivery_intents is the table of dispatch://INFRA-7343's W2, and the writers commit their intents in it from its W3)", body, err)
		}
		return intents, len(intents) > 0
	})
	return intents[0].PostID, intents
}

func AwaitAttemptSettled(t *testing.T, database *store.Store, post, target string, attempt int) string {
	t.Helper()
	return awaitAttemptSettledStepping(t, database, post, target, attempt, nil)
}

func awaitAttemptSettledOn(
	t *testing.T, database *store.Store, post, target string, attempt int, fake *clocktest.Fake, calls *apitest.ListenerCalls,
) string {
	t.Helper()
	return awaitAttemptSettledStepping(t, database, post, target, attempt, func() { apitest.StepListenerWaits(fake, calls) })
}

func awaitAttemptSettledStepping(
	t *testing.T, database *store.Store, post, target string, attempt int, step func(),
) string {
	t.Helper()
	RelayBesideOnce(t, database)
	return testwait.Until(t, fmt.Sprintf("attempt %d of %s %s to settle", attempt, post, target), func() (string, bool) {
		if step != nil {
			step()
		}
		var state string
		var err error
		if target != "" {
			err = database.Pool.QueryRow(context.Background(), `
				select state from comment_deliveries where comment_id = $1 and target = $2 and attempt = $3
			`, post, target, attempt).Scan(&state)
		} else {
			err = database.Pool.QueryRow(context.Background(), `
				select state from comment_deliveries where comment_id = $1 and attempt = $2
			`, post, attempt).Scan(&state)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read attempt %d of %s %s: %v", attempt, post, target, err)
		}
		return state, state != "" && state != "pending"
	})
}

func RelayOutOfItsRetries(t *testing.T, database *store.Store, posts ...string) {
	t.Helper()
	RelayOutOfItsRetriesStepping(t, database, nil, posts...)
}

func RelayOutOfItsRetriesStepping(t *testing.T, database *store.Store, step func(), posts ...string) {
	t.Helper()
	RelayBesideOnce(t, database)
	testwait.Until(t, fmt.Sprintf("the relay to try every pending delivery intent of %v and back off", posts),
		func() ([]model.DeliveryIntent, bool) {
			if step != nil {
				step()
			}
			intents, err := ReadDeliveryIntents(context.Background(), database.Pool,
				`post_id = any($1::uuid[]) and state = 'pending'`, posts)
			if err != nil {
				t.Fatalf("read the pending delivery intents of %v: %v", posts, err)
			}
			for _, intent := range intents {
				if intent.AttemptCount == 0 || intent.NextAttemptAt == nil {
					return intents, false
				}
			}
			return intents, true
		})
	if _, err := database.Pool.Exec(context.Background(), `
		with aged as (
			update delivery_intents
			set created_at = case when starts_with(last_error, $2) then created_at
			                      when starts_with(last_error, $3) then created_at - make_interval(secs => $4)
			                      else created_at - interval '73 hours' end,
			    first_tried_at = first_tried_at - case when starts_with(last_error, $2) then interval '1 hour'
			                                           else interval '73 hours' end,
			    next_attempt_at = now()
			where post_id = any($1::uuid[]) and state = 'pending'
			returning event_id)
		update event_delivery_state set next_attempt_at = now()
		where id in (select event_id from aged) and published_at is null
	`, posts, contracts.NoLiveSession, model.RoleVacancyRetryPrefix, (model.IntentSendWindow + time.Hour).Seconds()); err != nil {
		t.Fatalf("age the pending delivery intents of %v past the relay's retries: %v", posts, err)
	}
	apitest.WakeTheRelay(t, database)
}

// AgeRoleWaitPastTheSendWindow waits until every pending delivery intent for target waits for a
// role holder with failure as the listener's answer, then ages each past the send window and wakes
// the relay, so its next try ends the wait.
func AgeRoleWaitPastTheSendWindow(t *testing.T, database *store.Store, target, failure string) {
	t.Helper()
	waiting := model.RoleVacancyRetryPrefix + failure
	testwait.Until(t, fmt.Sprintf("the relay to record that %s waits for a holder (%q)", target, waiting),
		func() ([]model.DeliveryIntent, bool) {
			intents, err := ReadDeliveryIntents(context.Background(), database.Pool,
				`target = $1 and state = 'pending'`, target)
			if err != nil {
				t.Fatalf("read the pending delivery intents for %s: %v", target, err)
			}
			for _, intent := range intents {
				if intent.LastError == nil || *intent.LastError != waiting || intent.NextAttemptAt == nil {
					return intents, false
				}
			}
			return intents, len(intents) > 0
		})
	tag, err := database.Pool.Exec(context.Background(), `
		update delivery_intents
		set created_at = created_at - make_interval(secs => $3), next_attempt_at = now()
		where target = $1 and state = 'pending' and last_error = $2
	`, target, waiting, (model.IntentSendWindow + time.Hour).Seconds())
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("age the delivery intents waiting for a holder of %s past the send window: %v (%d rows)", target, err, tag.RowsAffected())
	}
	apitest.WakeTheRelay(t, database)
}
