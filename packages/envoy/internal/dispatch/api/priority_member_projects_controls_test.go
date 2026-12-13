package api

import (
	"bytes"
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func priorityProjectsPublicStatementSequence(t *testing.T, w priorityProjectsWorld) {
	t.Helper()
	systemTrace := &storetest.StatementRecorder{}
	// The shared server outlives the traced pool owned by this helper's test.
	originalSystem := w.served.deps.System
	defer func() { w.served.deps.System = originalSystem }()
	w.served.deps.System = storetest.TracedStore(t, w.database, systemTrace)
	for _, target := range []struct {
		path    string
		summary bool
	}{
		{"/api/v1/priorities", false}, {"/api/v1/priorities?summary=true", true},
		{"/api/v2/priorities", false}, {"/api/v2/priorities?limit=0", true},
	} {
		var requests, system []string
		for _, filled := range []bool{false, true} {
			setPriorityProjectsRecords(t, w, true, filled)
			w.served.priorityMembersFields.filled.Store(false)
			w.served.priorityMembersFields.rereadAt.Store(0)
			rq, sy := len(w.trace.Statements()), len(systemTrace.Statements())
			w.asOK(t, rlsMember, http.MethodGet, target.path, nil, http.StatusOK)
			sent, own := w.trace.Statements()[rq:], systemTrace.Statements()[sy:]
			priorityProjectsStatement(t, sent, target.summary, true)
			for _, sql := range own {
				if strings.Contains(sql, "priority_member_projects_fill") {
					t.Fatal("the fast path read the new fill record")
				}
			}
			if !filled {
				requests, system = sent, own
			} else if !slices.Equal(requests, sent) || !slices.Equal(system, own) {
				t.Fatalf("%s changed the fast path's cold-cache SQL sequence when the copy fill ended:\nrequest %v / %v\nsystem %v / %v", target.path, requests, sent, system, own)
			}
		}
	}
}

func priorityProjectsOwnOnlyControl(t *testing.T, w priorityProjectsWorld) {
	t.Helper()
	setPriorityProjectsRecords(t, w, true, true)
	before := w.asOK(t, rlsMember, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK)
	priorityProjectDriveExec(t, w.database, `alter table priority_members disable trigger priority_members_copy`)
	priorityProjectDriveExec(t, w.database, `update priority_members set rule_projects=array['OPEN'] where issue_key=$1`, w.child)
	priorityProjectDriveExec(t, w.database, `alter table priority_members enable trigger priority_members_copy`)
	wrong := w.asOK(t, rlsMember, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK)
	if bytes.Equal(before.Body.Bytes(), wrong.Body.Bytes()) {
		t.Fatal("own-project-only control did not reveal the public child of the hidden parent")
	}
	if _, err := w.database.FillPriorityMemberProjects(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func priorityProjectsReadingOffControl(t *testing.T, w priorityProjectsWorld) {
	t.Helper()
	setPriorityProjectsRecords(t, w, true, true)
	before := w.asOK(t, rlsMember, http.MethodGet, "/api/v1/priorities?summary=true", nil, http.StatusOK)
	priorityProjectDriveExec(t, w.database, `drop policy viewer_project on priority_members;
		create policy viewer_project on priority_members for select to public using ((select dispatch_viewer_open())
		and cardinality(rule_projects)>0 and (select dispatch_viewer_projects()) @> rule_projects)`)
	wrong := w.asOK(t, rlsMember, http.MethodGet, "/api/v1/priorities?summary=true", nil, http.StatusOK)
	if bytes.Equal(before.Body.Bytes(), wrong.Body.Bytes()) {
		t.Fatal("the reading-switched project-set control did not lose visible members")
	}
	priorityProjectDriveExec(t, w.database, `drop policy viewer_project on priority_members;
		create policy viewer_project on priority_members for select to public using ((select dispatch_viewer_open())
		and cardinality(rule_projects)>0 and (select dispatch_viewer_project_keys()) @> rule_projects)`)
}

func priorityProjectsRunners(t *testing.T) {
	w := newPriorityProjectsWorld(t)
	priorityProjectDriveExec(t, w.database, `alter table priority_members disable trigger priority_members_copy`)
	priorityProjectDriveExec(t, w.database, `update priority_members set rule_projects=null where issue_key=$1`, w.own)
	priorityProjectDriveExec(t, w.database, `alter table priority_members enable trigger priority_members_copy`)
	request := storetest.Request(t, w.database)
	RunPriorityMemberProjectsFill(t.Context(), request)
	var projects []string
	if err := w.database.Pool.QueryRow(t.Context(), `select rule_projects from priority_members where issue_key=$1`, w.own).Scan(&projects); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(projects, []string{rlsOpen}) {
		t.Fatalf("system-work start pass left copy=%v", projects)
	}
	priorityProjectDriveExec(t, w.database, `alter table priority_members disable trigger priority_members_copy`)
	priorityProjectDriveExec(t, w.database, `update priority_members set rule_projects=null where issue_key=$1`, w.own)
	priorityProjectDriveExec(t, w.database, `alter table priority_members enable trigger priority_members_copy`)
	priorityProjectDriveExec(t, w.database, `select priority_members_owe($1)`, w.own)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); RunPriorityMemberProjectsDrain(ctx, request) }()
	waitUntil(t, "the system-work drain to repair a priority copy", func() bool {
		var repaired bool
		if err := w.database.Pool.QueryRow(t.Context(), `select rule_projects=array['OPEN']::text[] from priority_members where issue_key=$1`, w.own).Scan(&repaired); err != nil {
			return false
		}
		return repaired
	})
	cancel()
	testwait.Receive(t, "the unleased priority drain to stop", done)
}

func priorityProjectsCutStatement(t *testing.T, w priorityProjectsWorld, ctx context.Context) {
	t.Helper()
	for _, summary := range []bool{false, true} {
		before := len(w.trace.Statements())
		if _, _, err := w.served.readPriorities(ctx, nil, summary); err != nil {
			t.Fatal(err)
		}
		walked := false
		for _, sql := range w.trace.Statements()[before:] {
			if strings.Contains(sql, "members_spread as (") {
				walked = true
			}
			if strings.Contains(sql, "from priority_members m") {
				t.Fatal("a read at a cut sent stored membership")
			}
		}
		if !walked {
			t.Fatal("a read at a cut sent no membership walk")
		}
	}
}
