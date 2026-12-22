package workflowcore_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// servedLegion is the one repository this file's issues are recorded on, served at main.
type servedLegion struct{}

func (servedLegion) ResolveRepository(resolved string) (engine.Resolution, error) {
	return engine.Resolution{Repo: resolved, DefaultBranch: "main", GitHubRepo: resolved}, nil
}

// A person parks the root of a tree while a member of it tests: the engine takes the root out of
// the workflow at done and stops its tree, and leaves the member in testing. Every start of the
// member is fenced then (engine.StoppedAncestor, which the outbox reads before it runs a start row
// and the merge rows read too), naming the parked root. A person then sets the root back to todo
// with the Legion label, which admission takes as a re-admission of the parked root (a park leaves
// no positive evidence of a merge, so the request runs as today: engine.RouteRequest): the root
// stands in the workflow again at its next generation, and the fence on the member's starts
// answers nothing, so it no longer holds the start that re-admission owes the member.
func TestAParkedRootFencesItsMembersStartsUntilItsReadmission(t *testing.T) {
	t.Parallel()
	const root, member = "LEGION-207", "LEGION-209"
	pool := testpg.ClonePool(t, "legion_workflowcore_test")
	facts := testpg.ForProject(pool).(*store.Pool)
	parent := root
	recordtest.Seed(t, pool, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root,
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "A", HandedOver: true, LastDispatchSeq: 1}, phase.Implementing)
	recordtest.Seed(t, pool, record.Issue{Key: member, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root,
		Parent: &parent, Project: "LEGION", Title: "member", Phase: phase.Testing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "B", LastDispatchSeq: 1}, phase.Testing)
	log := slog.New(slog.DiscardHandler)
	records := record.NewStore()
	workflow := engine.New(records, engine.Config{Project: "LEGION", Repositories: servedLegion{}, Clock: func() time.Time { return epoch }}, log, workflowtest.Core)
	admission := admit.New(records, workflow, 1, "LEGION", log)

	person := func(id string, seq int64, status string) {
		t.Helper()
		result, err := intake.ApplyFact(t.Context(), facts, "dispatch", id, intake.DispatchIssue{Key: root, ResolvedRepo: "sjawhar/legion", Seq: seq,
			Type: "issue.updated", Status: status, Title: "root", Rank: "A", HandedOver: true}, workflow, admission)
		if err != nil || result.Refusal != nil {
			t.Fatalf("apply a person's %s of %s = %+v, %v; want it taken", status, root, result.Refusal, err)
		}
	}
	read := func() (record.Issue, string) {
		t.Helper()
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		issues := map[string]*record.Issue{}
		for _, key := range []string{root, member} {
			if issues[key], err = records.Issue(t.Context(), tx, key); err != nil || issues[key] == nil {
				t.Fatalf("read %s: %+v, %v", key, issues[key], err)
			}
		}
		if issues[member].Phase != phase.Testing || issues[member].Tree != root {
			t.Fatalf("%s = %+v, want it testing in the tree of %s: neither the park nor the re-admission moves a member", member, issues[member], root)
		}
		fence, err := engine.StoppedAncestor(t.Context(), records, tx, *issues[member])
		if err != nil {
			t.Fatalf("read the fence on the starts of %s: %v", member, err)
		}
		return *issues[root], fence
	}

	person("park", 2, "backlog")
	parked, fence := read()
	if parked.Phase != phase.Done || record.InWorkflow(parked) {
		t.Fatalf("the parked root = %+v, want it out of the workflow at done: the test's own premise", parked)
	}
	if want := "ancestor " + root + " is out of the workflow at status backlog in done"; fence != want {
		t.Fatalf("the fence on the starts of %s while its root is parked = %q, want %q", member, fence, want)
	}

	person("readmit", 3, "todo")
	readmitted, fence := read()
	if !record.InWorkflow(readmitted) || readmitted.Generation != parked.Generation+1 || !readmitted.HandedOver {
		t.Fatalf("the root after a person's labelled todo = %+v, want it re-admitted: labelled, in the workflow at generation %d", readmitted, parked.Generation+1)
	}
	if fence != "" {
		t.Fatalf("the fence on the starts of %s once its root is re-admitted = %q, want none", member, fence)
	}
}
