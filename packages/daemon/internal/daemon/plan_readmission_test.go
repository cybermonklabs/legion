package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func (r *ownerStepsRig) wantOneNextChangeOnItsKeptGate(issue string, generation uint64) {
	r.t.Helper()
	ctx := context.Background()
	var stored *record.Issue
	var gates map[record.DesignStep]record.DesignGate
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if stored, err = r.records.Issue(ctx, tx, issue); err != nil {
			return err
		}
		gates, err = r.records.GatesOf(ctx, tx, issue)
		return err
	}); err != nil {
		r.t.Fatalf("read %s and its gate: %v", issue, err)
	}
	if stored == nil || stored.NextChange != generation || stored.NextChanges != 1 {
		r.t.Fatalf("%s = %+v, want one next change open at generation %d", issue, stored, generation)
	}
	if len(gates) == 0 {
		r.t.Fatalf("%s holds no gate row after its next change started, want its approved gate kept", issue)
	}
	for step, gate := range gates {
		if gate.ApprovedVersion == nil {
			r.t.Fatalf("%s's %s gate = %+v after its next change started, want it kept approved: no clear runs", issue, step, gate)
		}
	}
}

func (r *ownerStepsRig) childInBacklog() string {
	r.t.Helper()
	var created createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": r.cfg.Project, "title": "A child released after its root runs again",
		"parent": r.key}, http.StatusCreated, &created)
	r.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	return created.Key
}

func (r *ownerStepsRig) moveChildToTodo(child string) {
	r.t.Helper()
	var moved createdIssue
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}, http.StatusOK, &moved)
	r.relayIssueEvent(child, "todo", "issue.updated", moved)
}

func (r *ownerStepsRig) storedPlan(issue string, generation uint64) *record.StoredPlan {
	r.t.Helper()
	ctx := context.Background()
	var stored *record.StoredPlan
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, err = r.records.Plan(ctx, tx, issue, generation)
		return err
	}); err != nil {
		r.t.Fatalf("read the plan of %s at generation %d: %v", issue, generation, err)
	}
	return stored
}

func stepRoles(steps []record.PlanStep) string {
	roles := make([]string, len(steps))
	for i, step := range steps {
		roles[i] = step.Role
	}
	return strings.Join(roles, " ")
}

func (r *stepRecordsRig) waitLingerEnded(generation uint64) {
	r.t.Helper()
	r.closeAsAPerson(r.key)
	event := fmt.Sprintf("linger:%s:%d", r.key, generation)
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the end of the linger of "+r.key, func() bool {
		var applied int
		if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from processed_events where source = 'outbox' and event_id = $1`,
			event).Scan(&applied); err != nil {
			r.t.Fatalf("count the end of the linger of %s: %v", r.key, err)
		}
		return applied == 1
	})
}

func (r *stepRecordsRig) waitTreeCleaned() {
	r.t.Helper()
	testwait.WithinPolling(r.t, stepRecordsWait, 100*time.Millisecond, "the cleanup of the tree of "+r.key, func() bool {
		var cleaned bool
		if err := r.st.Pool().QueryRow(context.Background(), `select exists (select 1 from tree_lifecycles
			where project = $1 and tree = $2 and cleanup_confirmed_at is not null)`, r.project, r.key).Scan(&cleaned); err != nil {
			r.t.Fatalf("read the lifecycle of the tree of %s: %v", r.key, err)
		}
		return cleaned
	})
	for _, c := range r.claims {
		if c.tree != r.key {
			continue
		}
		if !r.letGo(c.token) {
			r.t.Fatalf("the cleanup of the tree of %s was confirmed while the daemon still holds the process of %s: since its last launch "+
				"the runtime was asked for no stop and no release of it, or the store still records a process of it", r.key, c.token)
		}
		c.closeConn()
		c.exited.Store(true)
	}
}

func (r *stepRecordsRig) todoAgain() {
	r.t.Helper()
	r.personMoves("todo", "issue.updated")
}

func (r *stepRecordsRig) waitStands(issue string, generation uint64, want phase.Phase) {
	r.t.Helper()
	var last api.Issue
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, r.d.stateMeets(func(s api.State) bool {
		last = s.Issues[issue]
		return last.Generation == generation && last.Phase == want
	})) {
		r.t.Fatalf("%s stands in %q at generation %d, want %s at %d", issue, last.Phase, last.Generation, want, generation)
	}
}

func (r *ownerStepsRig) doneByPerson() {
	r.t.Helper()
	r.personMoves("done", "issue.closed")
}
