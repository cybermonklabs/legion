package activityopen

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

// seeded is a database that carries this tree's migrations, and the test that writes its rows
// through the schema's own tables.
type seeded struct {
	t        *testing.T
	database *store.Store
}

func openSeeded(t *testing.T) seeded {
	t.Helper()
	return seeded{t: t, database: storetest.Open(t)}
}

// exec runs one seeding statement and fails the test, naming what it seeds, when it fails.
func (s seeded) exec(what, sql string, args ...any) {
	s.t.Helper()
	if _, err := s.database.Pool.Exec(context.Background(), sql, args...); err != nil {
		s.t.Fatalf("seed %s: %v", what, err)
	}
}

// project writes one project and returns its key.
func (s seeded) project(key string) string {
	s.t.Helper()
	s.exec("the project "+key, `insert into projects (key, name, default_assignee) values ($1, $1, 'nobody@example.test')
		on conflict (key) do nothing`, key)
	return key
}

// nextIssueNumber gives each seeded issue its own number: a number derived from the key can
// collide, and the collision reads as a seeding error rather than as the fault a test is about.
var nextIssueNumber atomic.Int64

// issue writes one open issue of a project with a status and returns its key.
func (s seeded) issue(project, key, status string) string {
	s.t.Helper()
	s.exec("the issue "+key, `insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
		values ($1, $2, $3, $1, $4, '{"kind":"user","id":"seed"}'::jsonb, $1, now(), now())
		on conflict (key) do update set status = excluded.status`, key, project, nextIssueNumber.Add(1), status)
	return key
}

// event writes one event of an issue at a time of the test's choosing, with the issue's next
// sequence number.
func (s seeded) event(issue, kind, actorKind, actorID, payload string, at time.Time) {
	s.t.Helper()
	s.exec(kind+" on "+issue, `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, coalesce(max(seq), 0) + 1, $2, jsonb_build_object('kind', $3::text, 'id', $4::text), $5::jsonb, false, $6
		from events where issue_key = $1`, issue, kind, actorKind, actorID, payload, at)
}

// read is the Read a route hands the reader of the open-issues page: the scope's exact keys, seen by an
// open viewer of the project, a recheck that gives the same scope, and the clock now.
func (s seeded) read(project string, keys []string, now time.Time) activity.Read {
	viewer := model.Viewer{Person: "reader@example.test", Open: true, Sees: []string{project}}
	scope := activity.Scope{Project: project, Issues: keys, Visible: []string{project}, Viewer: viewer}
	return activity.Read{
		Request: activity.Request{
			Project: project,
			Window:  activity.Window{From: now.Add(-24 * time.Hour), To: now},
			By:      activity.ByIssue,
			State:   activity.StateOpen,
			Limit:   50,
		},
		Scope:   scope,
		Recheck: func(context.Context) (activity.Scope, error) { return scope, nil },
		DB:      s.database.Pool,
		Now:     now,
	}
}
