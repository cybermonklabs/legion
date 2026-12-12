package api

import (
	"bytes"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type priorityProjectsWorld struct {
	*rlsServer
	trace                        *storetest.StatementRecorder
	priority, own, hidden, child string
}

func newPriorityProjectsWorld(t *testing.T) priorityProjectsWorld {
	t.Helper()
	db := storetest.Open(t)
	seedRLSPeople(t, db)
	trace := &storetest.StatementRecorder{}
	s := newRLSServer(t, db, rlsServerConfig{requestTracer: trace})
	for _, project := range []string{rlsOpen, rlsHush, rlsList} {
		s.asOK(t, rlsOwner, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}, http.StatusCreated)
	}
	const priority = "chain-projects"
	createTestPriority(t, s.handler, map[string]any{"id": priority, "title": "Chain projects"}, rlsOwner)
	file := func(project, parent string, own, flight bool) string {
		body := map[string]any{"project": project, "title": "A chain issue", "force": true}
		if parent != "" {
			body["parent"] = parent
		}
		key := createdIssue(t, "file a chain issue", s.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", body)).Key
		patch := map[string]any{}
		if own {
			patch["advances"] = []string{priority}
		}
		if flight {
			patch["status"] = "in_progress"
		}
		if len(patch) > 0 {
			s.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+key, patch, http.StatusOK)
		}
		return key
	}
	hidden := file(rlsHush, "", true, false)
	child := file(rlsOpen, hidden, false, true)
	visible := file(rlsOpen, "", true, false)
	middle := file(rlsHush, visible, false, false)
	file(rlsOpen, middle, false, true)
	ownParent := file(rlsHush, "", true, false)
	own := file(rlsOpen, ownParent, true, true)
	listOnProject(t, db, rlsHush, "group", rlsGroup)
	listOnProject(t, db, rlsList, "person", rlsListed)
	listOnProject(t, db, rlsOpen, "person", rlsListed)
	listOnProject(t, db, rlsOpen, "group", rlsGroup)
	fillPriorityMembers(t, db)
	if _, err := db.Pool.Exec(t.Context(), `update priority_member_projects_fill set migration_xid = '0'::xid8`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.FillPriorityMemberProjects(t.Context()); err != nil {
		t.Fatal(err)
	}
	drainPriorityProjectsForAPI(t, db)
	return priorityProjectsWorld{s, trace, priority, own, hidden, child}
}

func drainPriorityProjectsForAPI(t *testing.T, db *store.Store) {
	t.Helper()
	for {
		var pending bool
		if err := db.Pool.QueryRow(t.Context(), `select exists(select from priority_member_projects_owed)`).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if !pending {
			return
		}
		if _, err := db.DrainPriorityMemberProjects(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

func setPriorityProjectsRecords(t *testing.T, w priorityProjectsWorld, members, copies bool) {
	t.Helper()
	if _, err := w.database.Pool.Exec(t.Context(), `update priority_members_fill set done = $1`, members); err != nil {
		t.Fatal(err)
	}
	if _, err := w.database.Pool.Exec(t.Context(), `update priority_member_projects_fill set done = $1`, copies); err != nil {
		t.Fatal(err)
	}
	w.served.priorityMembers.filled.Store(false)
	w.served.priorityMembers.rereadAt.Store(0)
	w.served.priorityMemberProjects.Store(false)
}

func priorityProjectsStoredStatement(sql string) bool {
	return sql == priorityReadQuery || sql == prioritySummaryQuery || sql == priorityReadIssuesQuery ||
		sql == prioritySummaryIssuesQuery || sql == priorityReadProjectsQuery || sql == prioritySummaryProjectsQuery
}

func priorityProjectsStatement(t *testing.T, sent []string, summary, stored bool) {
	t.Helper()
	found := 0
	for _, sql := range sent {
		isStored := priorityProjectsStoredStatement(sql)
		isWalk := sql == priorityReadWalkQuery || sql == prioritySummaryWalkQuery
		if !isStored && !isWalk {
			continue
		}
		found++
		if isStored != stored {
			t.Errorf("stored statement=%t, want %t", isStored, stored)
		}
		isSummary := sql == prioritySummaryQuery || sql == prioritySummaryIssuesQuery || sql == prioritySummaryProjectsQuery || sql == prioritySummaryWalkQuery
		if isSummary != summary {
			t.Errorf("summary statement=%t, want %t", isSummary, summary)
		}
	}
	if found != 1 {
		t.Fatalf("sent %d priority body statements, want exactly one", found)
	}
}

func TestThePrioritiesReadAnswersAsTheWalkForEachViewer(t *testing.T) {
	t.Parallel()
	w := newPriorityProjectsWorld(t)
	origins := seedPriorityProjectsOrigins(t, w)
	logins := []string{rlsOwner, rlsMember, rlsGrouped, rlsListed, rlsUnlisted}
	compare := func(t *testing.T, login, target string, summary bool) {
		t.Helper()
		for _, fields := range []bool{false, true} {
			setPriorityProjectsFields(t, w, origins.mixed, fields)
			w.served.priorityMembersFields.filled.Store(false)
			w.served.priorityMembersFields.rereadAt.Store(0)
			setPriorityProjectsRecords(t, w, false, false)
			before := len(w.trace.Statements())
			walk := w.asOK(t, login, http.MethodGet, target, nil, http.StatusOK)
			priorityProjectsStatement(t, w.trace.Statements()[before:], summary, false)
			setPriorityProjectsRecords(t, w, true, true)
			before = len(w.trace.Statements())
			stored := w.asOK(t, login, http.MethodGet, target, nil, http.StatusOK)
			priorityProjectsStatement(t, w.trace.Statements()[before:], summary, true)
			if !bytes.Equal(stored.Body.Bytes(), walk.Body.Bytes()) {
				t.Fatalf("%s as %s with fields filled=%t differs from its walk:\nstored=%s\nwalk=%s", target, login, fields, stored.Body.String(), walk.Body.String())
			}
		}
	}
	matrix := func(t *testing.T) {
		for _, login := range logins {
			viewer := personViewer(t, w.database, login)
			ctx := store.WithViewer(t.Context(), viewer)
			var own bool
			err := w.deps.Store.Pool.QueryRow(ctx, `select own from priority_members where priority_id=$1 and issue_key=$2`, w.priority, w.own).Scan(&own)
			if viewer.Open {
				if err != nil || !own {
					t.Fatalf("%s lost its visible own member: own=%t err=%v", login, own, err)
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("%s read membership without being open: own=%t err=%v", login, own, err)
			}
			for _, project := range []string{"", "&project=" + rlsOpen, "&project=" + rlsHush} {
				for _, form := range []struct {
					path    string
					summary bool
				}{
					{"/api/v1/priorities?", false}, {"/api/v1/priorities?summary=true", true},
					{"/api/v2/priorities?", false}, {"/api/v2/priorities?limit=0", true},
				} {
					compare(t, login, form.path+project, form.summary)
				}
			}
		}
	}
	t.Run("every_project_public", matrix)
	t.Run("the_fast_paths_statement_sequence_is_unchanged", func(t *testing.T) { priorityProjectsPublicStatementSequence(t, w) })
	makeRLSPrivate(t, w.database, w.deps.Events, rlsHush)
	t.Run("a_project_private", matrix)
	t.Run("an_own_project_only_copy_is_a_negative_control", func(t *testing.T) { priorityProjectsOwnOnlyControl(t, w) })
	t.Run("an_own_member_below_a_hidden_parent_is_parked", func(t *testing.T) {
		w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+w.own, map[string]any{"status": "backlog"}, http.StatusOK)
		matrix(t)
		priorityProjectsOrigins(t, w, origins)
		w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+w.own, map[string]any{"status": "in_progress"}, http.StatusOK)
	})
	t.Run("the_stored_read_with_reading_off", func(t *testing.T) {
		if _, err := w.database.Pool.Exec(t.Context(), `update rule_project_reading set reading = false`); err != nil {
			t.Fatal(err)
		}
		matrix(t)
		priorityProjectsReadingOffControl(t, w)
		if _, err := w.database.Pool.Exec(t.Context(), `update rule_project_reading set reading = true`); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("the_statement_sent", func(t *testing.T) {
		for _, form := range prioritiesReadForms {
			setPriorityProjectsRecords(t, w, true, false)
			before := len(w.trace.Statements())
			w.asOK(t, rlsMember, http.MethodGet, form.target(nil), nil, http.StatusOK)
			priorityProjectsStatement(t, w.trace.Statements()[before:], form.summary, false)
			if _, err := w.database.Pool.Exec(t.Context(), `update priority_member_projects_fill set done = true`); err != nil {
				t.Fatal(err)
			}
			before = len(w.trace.Statements())
			w.asOK(t, rlsMember, http.MethodGet, form.target(nil), nil, http.StatusOK)
			priorityProjectsStatement(t, w.trace.Statements()[before:], form.summary, true)
		}
		ctx := asof.WithCut(asPerson(t, w.served, rlsMember), asof.CutAt(time.Now()))
		if w.served.priorityMemberProjectsFilled(ctx) || w.served.readsPriorityMembers(ctx) {
			t.Fatal("a cut admitted stored membership")
		}
		priorityProjectsCutStatement(t, w, ctx)
		for _, source := range []bool{false, true} {
			if _, err := w.database.Pool.Exec(t.Context(), `update issue_resolved_fill set done = $1`, source); err != nil {
				t.Fatal(err)
			}
			w.served.issueResolved.filled.Store(source)
			if got := w.served.listingSource(asPerson(t, w.served, rlsOwner), true); got != listingWalk {
				t.Fatalf("restricted listing source=%v, want walk even with resolved fill=%t", got, source)
			}
		}
	})
	t.Run("a_null_copy_is_refused", func(t *testing.T) {
		if _, err := w.database.Pool.Exec(t.Context(), `alter table priority_members disable trigger priority_members_copy`); err != nil {
			t.Fatal(err)
		}
		if _, err := w.database.Pool.Exec(t.Context(), `update priority_members set rule_projects = null where priority_id = $1 and issue_key = $2`, w.priority, w.own); err != nil {
			t.Fatal(err)
		}
		if _, err := w.database.Pool.Exec(t.Context(), `alter table priority_members enable trigger priority_members_copy`); err != nil {
			t.Fatal(err)
		}
		ctx := asPerson(t, w.served, rlsMember)
		var visible bool
		if err := w.deps.Store.Pool.QueryRow(ctx, `select exists(select from priority_members where priority_id = $1 and issue_key = $2)`, w.priority, w.own).Scan(&visible); err != nil {
			t.Fatal(err)
		}
		if visible {
			t.Fatal("an off-fast-path viewer read a null copy")
		}
	})
	t.Run("an_own_issue_remains_a_member", func(t *testing.T) {
		if _, err := w.database.FillPriorityMemberProjects(t.Context()); err != nil {
			t.Fatal(err)
		}
		body := decodeBody[displaymodel.Priorities](t, w.asOK(t, rlsMember, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK))
		if got := priorityRow(t, body, w.priority).Work.ByStatus["in_progress"]; got != 1 {
			t.Fatalf("visible own in-progress members=%d, want 1", got)
		}
	})
	t.Run("an_unasserted_pair_keeps_the_bases_read_behavior", priorityProjectsUnassertedPair)
	t.Run("the_unleased_runners_use_system_work", priorityProjectsRunners)
}
