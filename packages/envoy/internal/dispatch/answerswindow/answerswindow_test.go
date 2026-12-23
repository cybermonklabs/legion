package answerswindow_test

import (
	"context"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/answerswindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestMain(m *testing.M) {
	os.Exit(storetest.Main(m))
}

// dispatchForm is Dispatch's form of session's copy under project (native.DispatchAgentSubject).
func dispatchForm(t *testing.T, project, session string) string {
	t.Helper()
	subject, err := native.DispatchAgentSubject(project, session)
	if err != nil {
		t.Fatalf("build Dispatch's form of %s under %s: %v", session, project, err)
	}
	return subject
}

// A person's comments delivered to two sessions, each recorded on the session's own subject, on
// Dispatch's form with no project or under a project, or on both forms, beside the owner's topic
// and a role's topic, which name no session. The newest is recorded on Dispatch's form alone, and
// one of session-reader's is before the window. The window starts 72 hours before the newest
// delivery, and SessionsQuery and Read list each session once, each delivery counted once
// whichever form, or forms, recorded it. A delivery on the project form of an agent subject
// (contracts.AgentSubject) and one on a task subagent's address are read as before Dispatch's form:
// each counts for the name after contracts.AgentTopicPrefix.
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
	}
	batch := &pgx.Batch{}
	for _, delivery := range deliveries {
		batch.Queue(`
			insert into events (seq, type, actor, payload, notify, created_at, published_at, published_destinations)
			values (0, 'comment.created', '{"kind":"user","id":"alice"}', '{}', false, $1, $1, $2)
		`, delivery.at, delivery.destinations)
	}
	if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("record the deliveries: %v", err)
	}
	since := newest.Add(-answerswindow.Length)

	rows, err := database.Pool.Query(ctx, answerswindow.SessionsQuery, since)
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
		{Session: "AN." + other, InWindow: 1, BeforeWindow: 0},
		{Session: other, InWindow: 2, BeforeWindow: 0},
		{Session: reader, InWindow: 4, BeforeWindow: 1},
		{Session: subagent, InWindow: 1, BeforeWindow: 0},
	}
	if !reflect.DeepEqual(counted, wantCounted) {
		t.Errorf("SessionsQuery counts %+v, want %+v", counted, wantCounted)
	}

	subjects, err := answerswindow.Read(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read the window: %v", err)
	}
	want := answerswindow.Subjects{Since: since.UTC(), Old: wantCounted[2], Most: wantCounted[1], Fewest: wantCounted[0]}
	if !reflect.DeepEqual(subjects, want) {
		t.Errorf("Read answers %+v, want %+v", subjects, want)
	}
}
