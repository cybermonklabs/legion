package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const bindParkRefusal = "only a person or the project's controller"

type bindChildRow struct {
	status, parent, labels, closed string
	seq, events                    int64
}

func (s *boundariesRun) bindAdmitAndPark(t *testing.T) {
	r := s.r
	db := s.bindDB(t)
	s.bindUnheldKeyShowsNoChild(t, db)

	unfiled := s.project + "-9999"
	filed := bindIssueCount(t, db, s.project)
	held := bindJSON(t, readTypedPlan(t, s.client, s.root).Plan)
	document, version := s.bindRootVersion(t, "plan-unfiled.md", bindRootPlan(unfiled))
	status, answer := s.bindRegister(t, s.architect, s.root, document, version)
	if status == http.StatusOK || !strings.Contains(answer, unfiled) {
		t.Fatalf("%s's architect selects a plan whose task names %s, an issue Dispatch does not hold: wanted plan refusal naming %q, got %d %s",
			s.root, unfiled, unfiled, status, answer)
	}
	if now := bindIssueCount(t, db, s.project); now != filed {
		t.Fatalf("the refused selection left %d issues in %s, %d before it", now, s.project, filed)
	}
	if status, _ := s.person(t, http.MethodGet, "/api/v1/issues/"+unfiled, nil); status != http.StatusNotFound {
		t.Fatalf("GET %s after the refused selection = %d, want 404", unfiled, status)
	}
	if kept := bindJSON(t, readTypedPlan(t, s.client, s.root).Plan); kept != held {
		t.Fatalf("the refused selection moved %s's plan from %s to %s", s.root, held, kept)
	}

	before := bindRowOf(t, db, s.child)
	s.rootPlan, version = s.bindRootVersion(t, "plan.md", bindRootPlan(s.child))
	status, answer = s.bindRegister(t, s.architect, s.root, s.rootPlan, version)
	if status != http.StatusOK {
		t.Fatalf("the same architect binds the existing child: status=%d %s", status, answer)
	}
	if now := bindIssueCount(t, db, s.project); now != filed {
		t.Fatalf("the selection that binds %s left %d issues in %s, %d before it", s.child, now, s.project, filed)
	}
	if after := bindRowOf(t, db, s.child); after.status != before.status || after.parent != before.parent || after.closed != before.closed {
		t.Fatalf("the selection that binds %s moved its row from %+v to %+v", s.child, before, after)
	}
	bound := readTypedPlan(t, s.client, s.root)
	delegate := typedPlanSlot(t, bound, "delegate")
	s.childTask = delegate.ID
	if delegate.Attempt != "" || delegate.Child == nil || delegate.Child.Issue != s.child {
		t.Fatalf("%s's task %s after the selection = %+v; want it to name %s and hold no attempt", s.root, delegate.ID, delegate, s.child)
	}
	s.bindSameChild(t)

	from := len(r.rt.Calls())
	rootSpec := r.specs[s.root]
	if status, answer := s.person(t, http.MethodPost, "/api/v1/artifacts/"+rootSpec+"/reviews", map[string]any{"state": "approved"}); status != http.StatusCreated {
		t.Fatalf("the person's approval of %s's spec = %d %s, want 201", s.root, status, answerNote(answer))
	}
	s.bindHeld(t, s.root, dispatch.RoleHolder{Role: string(claim.RoleArchitect), Session: s.architect.session})
	status, raw := s.as(t, s.architect.session, s.project, http.MethodPatch, "/api/v2/issues/"+s.child, map[string]any{"status": "todo"})
	if status != http.StatusOK {
		t.Fatalf("%s, the managing architect, sets %s to todo: %d %s, want 200", s.architect.session, s.child, status, answerNote(raw))
	}
	childArchitect := r.workerOf(s.child, claim.RoleArchitect)
	if !slices.ContainsFunc(readTypedPlan(t, s.client, s.child).Tasks, bindFreeTask) {
		childPlan := s.bindUpload(t, s.child, "child-plan.md", ":::plan_task{#a role=\"implementer\" merges=\"false\"}\nMake the change the child asks for.\n:::\n")
		if status, answer := s.bindRegister(t, childArchitect, s.child, childPlan, 1); status != http.StatusOK {
			t.Fatalf("%s's own architect registers its plan: %d %s, want 200", s.child, status, answer)
		}
	}
	token, role := s.bindTaskLaunch(t, s.child, from)
	custody := r.launched(token, s.child, role, false)
	worker := r.launched(r.taskLaunchOf(s.root, claim.RoleImplementer, from), s.root, claim.RoleImplementer, false)
	s.worker = custody
	childView := readTypedPlan(t, s.client, s.child)
	if own := slices.IndexFunc(childView.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
		attempt := bindAttemptOf(childView, slot.Attempt)
		return slot.Child == nil && attempt != nil && attempt.Current && (attempt.TeamIssue == "" || attempt.TeamIssue == s.child)
	}); own < 0 {
		t.Fatalf("%s's tasks after its admission = %+v (attempts %+v); want one held by a current attempt of %s's own team", s.child, childView.Tasks, childView.Attempts, s.child)
	}
	if delegate := typedPlanSlot(t, readTypedPlan(t, s.client, s.root), s.childTask); delegate.Attempt != "" {
		t.Fatalf("%s's task %s holds attempt %s once %s works; want the child's work on the child's own attempt alone", s.root, s.childTask, delegate.Attempt, s.child)
	}
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, s.child+" in progress in Dispatch", func() bool {
		return bindRowOf(t, db, s.child).status == "in_progress"
	})
	s.bindSameChild(t)
	s.bindHeld(t, s.root, dispatch.RoleHolder{Role: string(claim.RoleImplementer), Session: worker.session})
	s.bindHeld(t, s.child, dispatch.RoleHolder{Role: string(role), Session: custody.session, Claim: string(custody.token)})
	s.bindHeld(t, s.unrelated, dispatch.RoleHolder{Role: string(claim.RoleArchitect), Session: s.unrelatedArchitect.session})

	for _, caller := range []struct{ who, session string }{
		{"the implementer of " + s.root + "'s own task", worker.session},
		{"the architect of " + s.unrelated, s.unrelatedArchitect.session},
		{"the agent that holds " + s.child + "'s task", custody.session},
	} {
		before := bindRowOf(t, db, s.child)
		status, raw := s.as(t, caller.session, s.project, http.MethodPatch, "/api/v2/issues/"+s.child, map[string]any{"status": "backlog"})
		after := bindRowOf(t, db, s.child)
		if status != http.StatusForbidden || refusalCode(raw) != "STATUS_WRITE_NOT_PERMITTED" || !strings.Contains(string(raw), bindParkRefusal) {
			t.Fatalf("%s (%s) moves %s to backlog: status=%d body=%s; want 403 STATUS_WRITE_NOT_PERMITTED naming %q",
				caller.who, caller.session, s.child, status, answerNote(raw), bindParkRefusal)
		}
		if after != before {
			t.Fatalf("the refused move of %s by %s changed its row from %+v to %+v", s.child, caller.who, before, after)
		}
	}

	status, raw = s.as(t, s.architect.session, s.project, http.MethodPatch, "/api/v2/issues/"+s.child, map[string]any{"status": "backlog"})
	if status != http.StatusOK {
		t.Fatalf("%s, the managing architect, moves its active child %s to backlog: %d %s, want 200", s.architect.session, s.child, status, answerNote(raw))
	}
	if parked := bindRowOf(t, db, s.child); parked.status != "backlog" || parked.parent != s.root {
		t.Fatalf("%s after its managing architect's move = %+v; want backlog under %s", s.child, parked, s.root)
	}
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the daemon's stop of "+s.child+" at its park", func() bool {
		_, releases := processEnds(r.rt, custody.token)
		return releases > 0 && r.d.state().Issues[s.child].Phase == phase.Done
	})
}

func bindJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return string(raw)
}

func bindRootPlan(child string) string {
	return fmt.Sprintf(":::plan_task{#delegate role=\"implementer\" merges=\"false\" issue=%q}\nThe child carries this part of the change.\n:::\n\n", "dispatch://"+child) +
		":::plan_task{#work role=\"implementer\" merges=\"false\"}\nMake the root's own part of the change.\n:::\n"
}

func (s *boundariesRun) bindUnheldKeyShowsNoChild(t *testing.T, db *pgx.Conn) {
	t.Helper()
	var holder createdIssue
	status, raw := s.person(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": s.project, "title": "A plan whose one task names a lost issue"})
	if status != http.StatusCreated || json.Unmarshal(raw, &holder) != nil || holder.Key == "" {
		t.Fatalf("the person's create of a plan holder in %s = %d %s, want 201", s.project, status, answerNote(raw))
	}
	id := uuid.NewString()
	merges := false
	if _, err := s.client.PutTaskPlan(t.Context(), holder.Key, id, dispatch.TaskPlanWrite{Generation: 1, Source: "default",
		Tasks: []dispatch.WorkflowTask{{ID: "lost", Role: string(claim.RoleImplementer), Needs: []string{}, Merges: &merges}}}); err != nil {
		t.Fatalf("the daemon's selection of %s's plan: %v", holder.Key, err)
	}
	lost := s.project + "-9998"
	tag, err := db.Exec(t.Context(), `update workflow_nodes set attributes = jsonb_set(attributes, '{tasks,0,child_issue}', to_jsonb($1::text))
		where kind = 'plan' and id = $2`, lost, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("name %s in %s's plan %s: %v (%d rows)", lost, holder.Key, id, err, tag.RowsAffected())
	}
	if status, _ := s.person(t, http.MethodGet, "/api/v1/issues/"+lost, nil); status != http.StatusNotFound {
		t.Fatalf("GET %s = %d, want 404: the plan must name a key Dispatch does not hold", lost, status)
	}
	var workflow dispatch.WorkflowSnapshot
	s.read(t, "/api/v2/issues/"+holder.Key+"/workflow", &workflow)
	slot := typedPlanSlot(t, workflow, "lost")
	if slot.Child != nil || slices.ContainsFunc(workflow.Children, func(child dispatch.WorkflowChild) bool { return child.Issue == lost }) {
		t.Fatalf("the parent's view of %s (slot %+v, children %+v) is not the child's own: Dispatch holds no issue %s", lost, slot.Child, workflow.Children, lost)
	}
}

func (s *boundariesRun) bindSameChild(t *testing.T) {
	t.Helper()
	var own struct {
		Key      string     `json:"key"`
		Status   string     `json:"status"`
		Parent   *string    `json:"parent"`
		Labels   []string   `json:"labels"`
		ClosedAt *time.Time `json:"closed_at"`
	}
	s.read(t, "/api/v1/issues/"+s.child, &own)
	mine := readTypedPlan(t, s.client, s.child)
	parent := readTypedPlan(t, s.client, s.root)
	slot := typedPlanSlot(t, parent, s.childTask)
	labeled := slices.ContainsFunc(own.Labels, func(label string) bool { return strings.EqualFold(label, "legion") })
	state := dispatch.WorkflowIssueState{Issue: own.Key, Status: own.Status, Open: own.ClosedAt == nil}
	listed := dispatch.WorkflowChild{WorkflowIssueState: state, TaskKey: slot.Key, Labeled: labeled}
	same := own.Key == s.child && own.Parent != nil && *own.Parent == s.root &&
		slot.Child != nil && *slot.Child == state && slices.Equal(parent.Children, []dispatch.WorkflowChild{listed}) &&
		mine.Issue == own.Key && mine.Status == own.Status && mine.Open == state.Open && mine.Labeled == labeled &&
		mine.Parent != nil && *mine.Parent == dispatch.WorkflowTaskReference{Issue: s.root, TaskKey: slot.Key}
	if !same {
		t.Fatalf("the parent's view of %s (slot %+v, children %+v) is not the child's own (issue %s %s under %v labels %v open %t; workflow %s %s open %t labeled %t parent %+v)",
			s.child, slot.Child, parent.Children, own.Key, own.Status, own.Parent, own.Labels, state.Open, mine.Issue, mine.Status, mine.Open, mine.Labeled, mine.Parent)
	}
}

func (s *boundariesRun) bindHeld(t *testing.T, issue string, want dispatch.RoleHolder) {
	t.Helper()
	var last []dispatch.RoleHolder
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		var set struct {
			Holders []dispatch.RoleHolder `json:"holders"`
		}
		s.read(t, "/api/v2/issues/"+issue+"/role-holder-session-set", &set)
		last = set.Holders
		return slices.ContainsFunc(set.Holders, func(holder dispatch.RoleHolder) bool {
			return holder.Role == want.Role && holder.Session == want.Session && (want.Claim == "" || holder.Claim == want.Claim) && (holder.WorksStep || !want.WorksStep)
		})
	}) {
		t.Fatalf("%s's published role holders are %+v; want %+v among them", issue, last, want)
	}
}

func (s *boundariesRun) bindUpload(t *testing.T, issue, name, markdown string) string {
	t.Helper()
	status, raw := s.person(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": name, "content": markdown})
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if status != http.StatusCreated || json.Unmarshal(raw, &created) != nil || created.Artifact.ID == "" {
		t.Fatalf("the person's upload of %s on %s = %d %s, want 201 with an artifact", name, issue, status, answerNote(raw))
	}
	return created.Artifact.ID
}

func (s *boundariesRun) bindRootVersion(t *testing.T, name, markdown string) (string, int) {
	t.Helper()
	held := readTypedPlan(t, s.client, s.root).Plan
	if held == nil || held.ArtifactID == nil || held.Version == nil {
		return s.bindUpload(t, s.root, name, markdown), 1
	}
	var document struct {
		Name string `json:"name"`
	}
	s.read(t, "/api/v1/artifacts/"+*held.ArtifactID, &document)
	var text struct {
		Token string `json:"token"`
	}
	s.read(t, "/api/v1/artifacts/"+*held.ArtifactID+"/text?blocks=true", &text)
	status, raw := s.person(t, http.MethodPost, "/api/v1/issues/"+s.root+"/artifacts", map[string]any{"name": document.Name,
		"content": markdown, "precondition": map[string]string{"document": text.Token}})
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if status != http.StatusCreated || json.Unmarshal(raw, &created) != nil || created.Artifact.ID != *held.ArtifactID || created.Version.Number <= *held.Version {
		t.Fatalf("the person's next version of %s's plan document %s (%q, held at version %d) = %d %s, want 201 with a later version of it",
			s.root, *held.ArtifactID, document.Name, *held.Version, status, answerNote(raw))
	}
	return created.Artifact.ID, created.Version.Number
}

func (s *boundariesRun) bindRegister(t *testing.T, architect *stepClaimant, issue, artifact string, version int) (int, string) {
	t.Helper()
	status, raw := s.r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: architect.grant(), Issue: issue, ArtifactID: artifact, Version: version}, false)
	return status, string(raw)
}

func (s *boundariesRun) bindDB(t *testing.T) *pgx.Conn {
	t.Helper()
	db, err := pgx.Connect(t.Context(), s.r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	return db
}

func bindIssueCount(t *testing.T, db *pgx.Conn, project string) int64 {
	t.Helper()
	var count int64
	if err := db.QueryRow(t.Context(), `select count(*) from issues where key like $1 || '-%'`, project).Scan(&count); err != nil {
		t.Fatalf("count the issues of %s: %v", project, err)
	}
	return count
}

func bindRowOf(t *testing.T, db *pgx.Conn, key string) bindChildRow {
	t.Helper()
	var row bindChildRow
	if err := db.QueryRow(t.Context(), `select i.status, coalesce(i.parent_key, ''), array_to_string(i.labels, ','), coalesce(i.closed_at::text, ''), i.last_seq,
		(select count(*) from events e where e.issue_key = i.key) from issues i where i.key = $1`, key).
		Scan(&row.status, &row.parent, &row.labels, &row.closed, &row.seq, &row.events); err != nil {
		t.Fatalf("read the row of %s: %v", key, err)
	}
	return row
}

func bindAttemptOf(view dispatch.WorkflowSnapshot, id string) *dispatch.WorkflowAttempt {
	for i := range view.Attempts {
		if view.Attempts[i].ID == id {
			return &view.Attempts[i]
		}
	}
	return nil
}

func bindFreeTask(slot dispatch.WorkflowTaskSlot) bool {
	return slot.Ready && !slot.Cancelled && slot.ClosedAt == nil && slot.Child == nil && slot.Attempt == "" && slot.Key != "@plan"
}

func (s *boundariesRun) bindTaskLaunch(t *testing.T, issue string, from int) (claim.Token, claim.Role) {
	t.Helper()
	var token claim.Token
	var role claim.Role
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the daemon's launch of a worker for a task of "+issue, func() bool {
		for _, call := range s.r.rt.Calls()[from:] {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue && call.Spec.Role != claim.RoleArchitect {
				token, role = call.Spec.Claim, call.Spec.Role
				return true
			}
		}
		return false
	})
	return token, role
}
