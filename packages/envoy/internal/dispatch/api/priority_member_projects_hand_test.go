package api

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func priorityProjectsUnassertedPair(t *testing.T) {
	w := newPriorityProjectsWorld(t)
	parent := createdIssue(t, "unasserted parent", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{"project": rlsOpen, "title": "Unasserted parent", "force": true})).Key
	child := createdIssue(t, "unasserted child", w.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{"project": rlsOpen, "title": "Unasserted child", "parent": parent, "force": true})).Key
	w.asOK(t, rlsOwner, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "in_progress"}, http.StatusOK)
	setPriorityProjectsRecords(t, w, true, true)
	count := func() int {
		return priorityRow(t, decodeBody[displaymodel.Priorities](t, w.asOK(t, rlsMember, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK)), w.priority).Work.ByStatus["in_progress"]
	}
	before := count()
	priorityProjectDriveExec(t, w.database, `insert into priority_members(priority_id,issue_key,own,inherited,project_key,status,closed_at,claimed,last_seq,last_event_at,last_event_at_seq,rank,created_at)
		select $1,i.key,true,false,i.project_key,i.status,i.closed_at,i.claimed_by is not null,i.last_seq,i.last_event_at,i.last_event_at_seq,i.rank,i.created_at
		from issues i where i.key=$2`, w.priority, child)
	if got := count(); got != before+1 {
		t.Fatalf("the fast path lost the base's hand pair: count=%d before=%d", got, before)
	}
	if _, err := w.database.FillPriorityMemberProjects(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := count(); got != before+1 {
		t.Fatal("the copy fill removed an unasserted pair")
	}
	priorityProjectDriveExec(t, w.database, `update issues set project_key='LIST',number=900 where key=$1`, parent)
	drainPriorityProjectsForAPI(t, w.database)
	if got := count(); got != before+1 {
		t.Fatal("the owed drain removed an unasserted pair")
	}
	var empty, own, inherited bool
	if err := w.database.Pool.QueryRow(t.Context(), `select rule_projects is null,own,inherited from priority_members where priority_id=$1 and issue_key=$2`, w.priority, child).Scan(&empty, &own, &inherited); err != nil {
		t.Fatal(err)
	}
	if !empty || !own || inherited {
		t.Fatal("copy upkeep changed the hand pair's base columns or invented a chain")
	}
	makeRLSPrivate(t, w.database, w.deps.Events, rlsHush)
	for _, form := range prioritiesReadForms {
		setPriorityProjectsRecords(t, w, true, true)
		stored := w.asOK(t, rlsMember, http.MethodGet, form.target(nil), nil, http.StatusOK)
		setPriorityProjectsRecords(t, w, false, false)
		walk := w.asOK(t, rlsMember, http.MethodGet, form.target(nil), nil, http.StatusOK)
		if !bytes.Equal(stored.Body.Bytes(), walk.Body.Bytes()) {
			t.Fatalf("an empty hand copy escaped its off-fast-path policy:\nstored=%s\nwalk=%s", stored.Body.String(), walk.Body.String())
		}
	}
}
