package main

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// assertEveryIssueOpensWithItsCreate holds the seeded log to the creates production's log holds,
// one `issue.created` with every issue the create route writes: each issue's first event, at seq
// 1, is its `issue.created`, and it has no second; every project that holds issues holds their
// creates, which is how the load test's copy census counts the log's writes, by type and project;
// each create is by the seed's person, whom the issue's row names as its creator, or by a session
// where the issue has a stored filing; and each payload decodes as the create route's, with no
// field the type does not know, naming its issue under the row's title, in triage, open, at
// last_seq 1.
func assertEveryIssueOpensWithItsCreate(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select i.key, i.title, coalesce(e.type, ''), coalesce(e.seq, 0),
		       coalesce(e.actor = $1::jsonb, false), coalesce(e.actor->>'kind', ''), coalesce(e.payload::text, ''),
		       exists (select 1 from issue_filings f where f.issue_key = i.key),
		       (select count(*) from events c where c.issue_key = i.key and c.type = 'issue.created')
		from issues i
		left join lateral (select type, seq, actor, payload from events where issue_key = i.key order by seq limit 1) e on true
		order by i.key`, seedActor)
	if err != nil {
		t.Fatalf("read each issue's first event: %v", err)
	}
	var key, title, eventType, actorKind, raw string
	var seq, creates int
	var bySeedPerson, filed bool
	issues := 0
	if _, err := pgx.ForEachRow(rows, []any{&key, &title, &eventType, &seq, &bySeedPerson, &actorKind, &raw, &filed, &creates}, func() error {
		issues++
		switch {
		case eventType != "issue.created" || seq != 1:
			t.Errorf("issue %s opens with %q at seq %d, not its issue.created at seq 1", key, eventType, seq)
			return nil
		case creates != 1:
			t.Errorf("issue %s holds %d issue.created events, not one", key, creates)
		case filed && actorKind != "session":
			t.Errorf("issue %s has a stored filing, and its issue.created is by a %q, not the filing session", key, actorKind)
		case !filed && !bySeedPerson:
			t.Errorf("issue %s's issue.created is not by the seed's person, whom its row names as its creator", key)
		}
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.DisallowUnknownFields()
		var payload model.IssueEventPayload
		if err := decoder.Decode(&payload); err != nil {
			t.Errorf("issue %s's issue.created does not decode as the create route's payload: %v\n%s", key, err, raw)
		} else if payload.Key != key || payload.Title != title || payload.Status != model.IssueStatusTriage || payload.ClosedAt != nil || payload.LastSeq != 1 {
			t.Errorf("issue %s's issue.created names issue %s titled %q in %s, closed at %v, at last_seq %d",
				key, payload.Key, payload.Title, payload.Status, payload.ClosedAt, payload.LastSeq)
		}
		return nil
	}); err != nil {
		t.Fatalf("read each issue's first event: %v", err)
	}
	if issues == 0 {
		t.Fatal("the database holds no issue, so this check examined nothing")
	}
	rows, err = database.Pool.Query(ctx, `
		select p.key from projects p
		where exists (select 1 from issues i where i.project_key = p.key)
		  and not exists (select 1 from events e join issues i on i.key = e.issue_key
		                  where i.project_key = p.key and e.type = 'issue.created')
		order by p.key`)
	if err != nil {
		t.Fatalf("read the projects whose issues hold no issue.created: %v", err)
	}
	bare, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the projects whose issues hold no issue.created: %v", err)
	}
	if len(bare) > 0 {
		t.Errorf("projects %v hold issues and no issue.created of any of them", bare)
	}
}

// TestEveryIssueOpensWithItsCreate calls the seed's event writer (seedRun.writeEvents) on a
// fixture of two projects, SEED1 with two issues and SEED2 with one, two sessions and six events,
// on a fresh database migrated to this head (storetest.Open), and holds the log to
// assertEveryIssueOpensWithItsCreate. Six events give the issues four (eventBudgets): one to each
// of SEED1's and two to SEED2-1, so each issue's create stands at the position of a session's turn
// (fillerActor), and is still by the seed's person. The fixture's Legion plan holds no filing, as
// writeFixtureEvents' does; TestSeedAtASmallScale holds a whole seed, with its filings, to the
// same check.
//
// Control: a second database, written by the same fixture, on which SEED2-1's first event is the
// filler event of its turn rather than its create, must fail the check, naming the issue and its
// project.
func TestEveryIssueOpensWithItsCreate(t *testing.T) {
	t.Parallel()
	seeded, control := storetest.Open(t), storetest.Open(t)
	writeCreateFixture(t, "the seeded database", seeded)
	writeCreateFixture(t, "the control's database", control)
	if _, err := control.Pool.Exec(context.Background(), `
		update events set type = 'comment.resolved', payload = '{"seeded":true}'::jsonb
		where issue_key = 'SEED2-1' and seq = 1`); err != nil {
		t.Fatalf("take SEED2-1's create out of the control's log: %v", err)
	}
	assertEveryIssueOpensWithItsCreate(t, seeded)
	explaintest.RequireControlFails(t, "a log whose SEED2-1 opens with a filler event", "the control",
		"a log that opens every issue with its create from one that leaves an issue and its project without one", nil,
		func(tb testing.TB) { assertEveryIssueOpensWithItsCreate(tb, control) })
}

// writeCreateFixture writes on database, named by what in its failures, the fixture
// TestEveryIssueOpensWithItsCreate runs the seed's event writer on: the two projects and their
// three issues, whose rows it inserts as writeFixtureEvents does, and a run whose plan holds them
// and two sessions (planSessions), sized at six events, over which it calls writeEvents.
func writeCreateFixture(t *testing.T, what string, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('SEED1', 'Seed creates', $1), ('SEED2', 'Seed creates too', $1)
	`, seedAuthor.ID); err != nil {
		t.Fatalf("create the projects on %s: %v", what, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank) values
			('SEED1-1', 'SEED1', 1, 'The first create', $1::jsonb, 'n'),
			('SEED1-2', 'SEED1', 2, 'The second create', $1::jsonb, 'o'),
			('SEED2-1', 'SEED2', 1, 'The other project''s create', $1::jsonb, 'n')
	`, seedActor); err != nil {
		t.Fatalf("create the issues on %s: %v", what, err)
	}
	fixture := sizes{Events: 6, Sessions: 2}
	plan := &seedPlan{
		sizes:    fixture,
		projects: []projectPlan{{Key: "SEED1"}, {Key: "SEED2"}},
		issues: []issuePlan{
			{Key: "SEED1-1", Project: 0, Status: model.IssueStatusTriage},
			{Key: "SEED1-2", Project: 0, Status: model.IssueStatusTriage},
			{Key: "SEED2-1", Project: 1, Status: model.IssueStatusTriage},
		},
	}
	plan.planSessions()
	run := &seedRun{database: database, sizes: fixture, out: io.Discard, plan: plan, legion: newLegionPlan(fixture)}
	if err := run.writeEvents(ctx); err != nil {
		t.Fatalf("write the fixture's events on %s: %v", what, err)
	}
}
