package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
)

type priorityProjectsOriginsFixture struct {
	mixed, suppressed, at32, at33 string
}

func seedPriorityProjectsOrigins(t *testing.T, w priorityProjectsWorld) priorityProjectsOriginsFixture {
	t.Helper()
	for _, id := range []string{"origin-inherited", "origin-new"} {
		createTestPriority(t, w.handler, map[string]any{"id": id, "title": id}, rlsOwner)
	}
	file := func(project, parent, status string, advances ...string) string {
		body := map[string]any{"project": project, "title": "Parked origin", "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		created := createdIssue(t, "file a parked origin", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", body))
		key := created.Key
		w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+key,
			map[string]any{"status": status, "advances": advances, "advances_revision": created.AdvancesRevision}, http.StatusOK)
		return key
	}
	visible := file(rlsList, "", "todo", w.priority, "origin-inherited")
	fixture := priorityProjectsOriginsFixture{
		mixed:      file(rlsOpen, visible, "icebox", w.priority, "origin-new"),
		suppressed: file(rlsOpen, visible, "backlog", w.priority),
	}
	// Owner SQL is needed to exercise the chain one link beyond the API's maximum.
	for branch, depth := range []int{32, 33} {
		base := 10000 + branch*100
		priorityProjectDriveExec(t, w.database, `insert into issues
			(key, project_key, number, title, parent_key, created_by, rank, status)
			select 'OPEN-' || ($1::integer + n), 'OPEN', $1::integer + n, 'Origin boundary',
			       case when n > 0 then 'OPEN-' || ($1::integer + n - 1) end,
			       '{"kind":"user","id":"owner"}'::jsonb, 'a0',
			       case when n = $2::integer then 'backlog' else 'todo' end
			from generate_series(0, $2::integer) n`, base, depth)
		root, leaf := fmt.Sprintf("OPEN-%d", base), fmt.Sprintf("OPEN-%d", base+depth)
		if err := pgx.BeginFunc(t.Context(), w.database.Pool, func(tx pgx.Tx) error {
			by := model.Actor{Kind: "user", ID: rlsOwner}
			at := time.Now()
			if err := prioritystore.Advance(t.Context(), tx, root, w.priority, by, at); err != nil {
				return err
			}
			return prioritystore.Advance(t.Context(), tx, leaf, w.priority, by, at)
		}); err != nil {
			t.Fatal(err)
		}
		if depth == 32 {
			fixture.at32 = leaf
		} else {
			fixture.at33 = leaf
		}
	}
	drainPriorityProjectsForAPI(t, w.database)
	return fixture
}

func setPriorityProjectsFields(t *testing.T, w priorityProjectsWorld, key string, filled bool) {
	t.Helper()
	priorityProjectDriveExec(t, w.database, `update priority_members m
		set project_key = case when $1 then i.project_key end,
		    status = case when $1 then i.status end
		from issues i where i.key = m.issue_key and m.issue_key = $2`, filled, key)
	priorityProjectDriveExec(t, w.database, `update priority_members_fields_fill set done = $1`, filled)
}

func priorityProjectsOrigins(t *testing.T, w priorityProjectsWorld, fixture priorityProjectsOriginsFixture) {
	t.Helper()
	body := decodeBody[displaymodel.Priorities](t, w.asOK(t, rlsMember, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK))
	for _, key := range []string{w.own, fixture.mixed, fixture.at33} {
		if !slices.ContainsFunc(body.PriorityWorkParked.Issues, func(issue model.PriorityIssue) bool { return issue.Key == key }) {
			t.Errorf("the visible origin %s is absent from parked work: %+v", key, body.PriorityWorkParked)
		}
	}
	for _, key := range []string{fixture.suppressed, fixture.at32} {
		if slices.ContainsFunc(body.PriorityWorkParked.Issues, func(issue model.PriorityIssue) bool { return issue.Key == key }) {
			t.Errorf("%s originates a priority that a visible ancestor within 32 links states", key)
		}
	}
	for _, issue := range body.PriorityWorkParked.Issues {
		var want []model.IssueAdvance
		switch issue.Key {
		case w.own:
			want = []model.IssueAdvance{{ID: w.priority}}
		case fixture.mixed:
			want = []model.IssueAdvance{{ID: w.priority}, {ID: "origin-inherited", Inherited: true}, {ID: "origin-new"}}
		default:
			continue
		}
		if !slices.Equal(issue.Advances, want) {
			t.Errorf("%s advances=%+v, want %+v", issue.Key, issue.Advances, want)
		}
	}
}
