package answerswindow_test

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/answerswindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

func dispatchForm(t *testing.T, project, session string) string {
	t.Helper()
	subject, err := native.DispatchAgentSubject(project, session)
	if err != nil {
		t.Fatalf("build Dispatch's form of %s under %s: %v", session, project, err)
	}
	return subject
}

func TestTheWindowReadsADeliveryOnEitherFormOnceForItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const reader, other = "session-reader", "session-other"
	subagent := contracts.TaskSubagentPrefix + "czE~task1"
	owner := "notifications.dispatch.issue.AN-1.comment.created"
	role := contracts.RoleTopicPrefix + "reviewer"
	var newest time.Time
	if err := database.Pool.QueryRow(ctx, `select date_trunc('second', now())`).Scan(&newest); err != nil {
		t.Fatalf("read the database's now: %v", err)
	}
	deliveries := []struct {
		at           time.Time
		destinations []string
	}{
		{newest, []string{owner, dispatchForm(t, contracts.NoProject, reader)}},
		{newest.Add(-time.Hour), []string{owner, contracts.LegacyAgentSubject(reader), role}},
		{newest.Add(-2 * time.Hour), []string{owner, dispatchForm(t, "AN", reader)}},
		{newest.Add(-3 * time.Hour), []string{owner, contracts.LegacyAgentSubject(reader), dispatchForm(t, contracts.NoProject, reader)}},
		{newest.Add(-100 * time.Hour), []string{owner, dispatchForm(t, "AN", reader)}},
		{newest.Add(-4 * time.Hour), []string{owner, dispatchForm(t, "AN", other), contracts.LegacyAgentSubject(other)}},
		{newest.Add(-5 * time.Hour), []string{owner, contracts.LegacyAgentSubject(other)}},
		{newest.Add(-6 * time.Hour), []string{owner, contracts.AgentSubject("AN", other)}},
		{newest.Add(-7 * time.Hour), []string{owner, contracts.LegacyAgentSubject(subagent)}},
		{newest.Add(-8 * time.Hour), []string{owner, dispatchForm(t, "INFRA", "five-session")}},
		{newest.Add(-9 * time.Hour), []string{owner, dispatchForm(t, "ABCDEFGHIJ", "ten-session")}},
		{newest.Add(-10 * time.Hour), []string{owner, dispatchForm(t, "A1", "digit-session")}},
		{newest.Add(-11 * time.Hour), []string{owner, dispatchForm(t, "AN", "eq=session")}},
	}
	for _, malformed := range []string{
		"notifications.dispatch.agent.aN.session-reader",
		"notifications.dispatch.agent.A.session-reader",
		"notifications.dispatch.agent.ABCDEFGHIJK.session-reader",
		"notifications.dispatch.agent.12.session-reader",
		"notifications.dispatch.agent.AN.",
		"notifications.dispatch.agent.AN.*",
		"notifications.dispatch.agent.AN.>",
		"notifications.dispatch.agent.AN.bad session",
		"notifications.dispatch.agent.AN.bad~session",
		"notifications.dispatch.agent.AN.é",
		"notifications.dispatch.agent.AN." + strings.Repeat("s", native.NativeSessionIDMaxBytes+1),
	} {
		if _, _, ok := native.ParseDispatchAgentSubject(malformed); ok {
			t.Fatalf("the Go parser accepts malformed subject %q", malformed)
		}
		deliveries = append(deliveries, struct {
			at           time.Time
			destinations []string
		}{newest.Add(time.Hour), []string{owner, malformed}})
	}
	batch := &pgx.Batch{}
	for _, delivery := range deliveries {
		batch.Queue(`
			with written as (
				insert into events (seq, type, actor, payload, notify, created_at)
				values (0, 'comment.created', '{"kind":"user","id":"alice"}', '{}', false, $1)
				returning id, created_at
			)
			insert into event_delivery_state (id, published_at, published_destinations) select id, created_at, $2::text[] from written
		`, delivery.at, delivery.destinations)
	}
	if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("record the deliveries: %v", err)
	}
	since := newest.Add(-answerswindow.Length)

	rows, err := database.Pool.Query(ctx, answerswindow.SessionsQuery("event_delivery"), since)
	if err != nil {
		t.Fatalf("count each session's deliveries: %v", err)
	}
	counted, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (answerswindow.Subject, error) {
		var subject answerswindow.Subject
		return subject, row.Scan(&subject.Session, &subject.InWindow, &subject.BeforeWindow)
	})
	if err != nil {
		t.Fatalf("count each session's deliveries: %v", err)
	}
	wantCounted := []answerswindow.Subject{
		{Session: "digit-session", InWindow: 1, BeforeWindow: 0},
		{Session: "eq=session", InWindow: 1, BeforeWindow: 0},
		{Session: "five-session", InWindow: 1, BeforeWindow: 0},
		{Session: other, InWindow: 3, BeforeWindow: 0},
		{Session: reader, InWindow: 4, BeforeWindow: 1},
		{Session: subagent, InWindow: 1, BeforeWindow: 0},
		{Session: "ten-session", InWindow: 1, BeforeWindow: 0},
	}
	if !reflect.DeepEqual(counted, wantCounted) {
		t.Errorf("SessionsQuery counts %+v, want %+v", counted, wantCounted)
	}

	subjects, err := answerswindow.Read(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the window: %v", err)
	}
	want := answerswindow.Subjects{Since: since.UTC(), Old: wantCounted[4], Most: wantCounted[3], Fewest: wantCounted[0]}
	if !reflect.DeepEqual(subjects, want) {
		t.Errorf("Read answers %+v, want %+v", subjects, want)
	}

	// A schema without the view keeps a delivery in the columns of events alone, and has no trigger that can refuse
	// a write to them.
	if _, err := database.Pool.Exec(ctx, `
		drop trigger event_delivery_legacy on events;
		update events e set published_at = s.published_at, published_destinations = s.published_destinations
		from event_delivery_state s where s.id = e.id
	`); err != nil {
		t.Fatalf("put the deliveries in the columns of events: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `drop view public.event_delivery`); err != nil {
		t.Fatalf("take the window back to a schema with no view event_delivery: %v", err)
	}
	if subjects, err := answerswindow.Read(ctx, database.Pool); err != nil || !reflect.DeepEqual(subjects, want) {
		t.Errorf("Read answers %+v (%v) over the columns of events, want %+v", subjects, err, want)
	}
}
