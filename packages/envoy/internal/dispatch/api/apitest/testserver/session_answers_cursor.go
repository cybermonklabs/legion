//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (f *AnswersFixture) NewestEvent(t *testing.T) (int64, time.Time) {
	t.Helper()
	var id int64
	var createdAt time.Time
	if err := f.Database.Pool.QueryRow(context.Background(), `
		select id, created_at from events order by id desc limit 1
	`).Scan(&id, &createdAt); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	return id, createdAt
}

func (f *AnswersFixture) AnswersRead(t *testing.T, session, query string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/agents/"+session+"/answers"+query, nil, "alice")
}

func (f *AnswersFixture) ChangesAfter(t *testing.T, session, cursor string) displaymodel.SessionAnswersChanges {
	t.Helper()
	response := f.AnswersRead(t, session, "?after="+url.QueryEscape(cursor))
	if response.Code != http.StatusOK {
		t.Fatalf("read %s answers after %s: status=%d body=%s", session, cursor, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, response)
}

// CatchUpAnswers runs the recipients' catch-up pass until its cursor passes every published
// person's event. Between passes it can wait for the oldest pending publication to become
// readable. It keeps regular polling for the last publication margin before the test gives up.
func (f *AnswersFixture) CatchUpAnswers(t *testing.T) {
	t.Helper()
	began := time.Now()
	var polls, read, written, hidden int64
	var passWork, checkWork time.Duration
	var nextPass time.Time
	var deferred int
	limit, bounded := testwait.GiveUpAt(t)
	passedWait := false
	defer func() {
		t.Logf("answer-load-catch-up passed=%t bounded=%t initial_slack_ns=%d",
			passedWait, bounded, limit.Sub(began).Nanoseconds())
		t.Logf("answer-margin-defer delayed_passes=%d", deferred)
		t.Logf("answer-fixture-catch-up polls=%d read=%d written=%d hidden=%d pass_ns=%d check_ns=%d total_ns=%d",
			polls, read, written, hidden, passWork.Nanoseconds(), checkWork.Nanoseconds(), time.Since(began).Nanoseconds())
	}()
	testwait.Until(t, "the answers catch-up pass to pass every published person's event", func() (struct{}, bool) {
		if delay := time.Until(nextPass); delay > 0 && (!bounded || nextPass.Before(limit.Add(-store.RecipientsCatchUpMargin))) {
			deferred++
			time.Sleep(delay)
		}
		polls++
		started := time.Now()
		pass, err := f.Database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL)
		passWork += time.Since(started)
		if err != nil {
			t.Fatalf("run the answers catch-up pass: %v", err)
		}
		read += pass.Read
		written += pass.Written
		if pass.Hidden {
			hidden++
		}
		started = time.Now()
		var oldest pgtype.Timestamptz
		var databaseNow time.Time
		if err := f.Database.Pool.QueryRow(t.Context(), `
			select min(e.published_at), clock_timestamp()
			from event_delivery e
			where e.actor->>'kind' = 'user' and e.type in `+model.PersonWordsEventTypesSQL+`
			  and e.published_at is not null
			  and not exists (
				select from event_recipients_catch_up k where (k.published_at, k.event_id) >= (e.published_at, e.id)
			  )
		`).Scan(&oldest, &databaseNow); err != nil {
			t.Fatalf("read whether the catch-up cursor passed every published person's event: %v", err)
		}
		checkWork += time.Since(started)
		nextPass = time.Time{}
		if oldest.Valid && oldest.InfinityModifier == pgtype.Finite {
			eligible := oldest.Time.Add(store.RecipientsCatchUpMargin + 2*time.Microsecond)
			nextPass = started.Add(eligible.Sub(databaseNow))
		}
		return struct{}{}, !oldest.Valid
	})
	passedWait = true
}
