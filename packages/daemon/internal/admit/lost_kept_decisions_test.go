package admit

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// namings is everything the architect of tree is told of what a person decided while nobody in
// that tree could hear it: the task of each architect start queued for it
// (workflow.Engine.ParkedDecisionTask) and what each of its catch-ups says was decided
// (record.CatchUp.Decided). Those are the only two texts that name a kept decision to an
// architect, so a decision named in none of them reaches that architect never.
func namings(t *testing.T, pool *pgxpool.Pool, tree string) []string {
	t.Helper()
	var told []string
	for _, queued := range effects(t, pool) {
		if queued.issue != tree {
			continue
		}
		switch payload := queued.payload.(type) {
		case record.SuperviseRequest:
			if payload.Op == "start" && payload.Role == claim.RoleArchitect {
				told = append(told, payload.Task)
			}
		case record.Notice:
			if payload.CatchUp != nil {
				told = append(told, payload.CatchUp.Decided)
			}
		}
	}
	return told
}

// timesNamed is how many of the texts name ref.
func timesNamed(told []string, ref string) int {
	named := 0
	for _, text := range told {
		if strings.Contains(text, ref) {
			named++
		}
	}
	return named
}

// A person who unlinks a parked child of a closed tree from its parent and sets it back to todo
// with the label makes it an orphan root of its own, carrying no run (its phase is done). The
// decisions a person made on it while that tree was nobody's to hear are owed to the architect of
// the root it becomes: its start names them. Left under the closed root, they stand where nothing
// names them again.
func TestAnOrphanedParkedChildTakesTheDecisionKeptOnIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	const old, child = "LEGION-208", "LEGION-209"
	putIssue(t, pool, record.Issue{Key: old, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: old, Project: testProject, Title: old, Phase: phase.Done, Generation: 1, Status: "done", Rank: "A",
		HandedOver: true, LastDispatchSeq: 1})
	parent := old
	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: old, Project: testProject, Parent: &parent, Title: child, Phase: phase.Done, Generation: 1,
		Status: "backlog", Rank: "B", LastDispatchSeq: 1})
	childAsk := "dispatch://LEGION-209/ask/ask-1"
	keepParkedDecision(t, pool, old, child, childAsk)

	applyMirrored(t, pool, admission, "person-unlinks-and-labels", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets",
		Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Rank: "B", HandedOver: handed, PersonActor: "a-person"},
		admission.engine)
	if got := issue(t, pool, child); got.Tree != child || got.CarriesRun() {
		t.Fatalf("%s = %#v, want a tree of its own carrying no run", child, got)
	}

	task := architectStartTask(t, pool, child)
	if !strings.Contains(task, childAsk) {
		t.Fatalf("the start task of %s = %q, want it to name %s, which a person decided on %s while its tree was closed: "+
			"an orphan takes what was decided on it, or nobody is ever told", child, task, childAsk, child)
	}
	if issue, claimTree := keptOwner(t, pool, childAsk); issue != child || claimTree != child {
		t.Fatalf("%s stands under %q, claimed by a row of tree %q; want it under %s, claimed by that tree's start until its "+
			"architect's turn on the task starts", childAsk, issue, claimTree, child)
	}
}

// A root that waits for its slot keeps a person's decision for the start its admission will queue
// (record.RelayParkedDecision, RelayKept). When a person makes that root a child of a live tree
// instead, admission adopts it into that tree (adoptQueuedRoots) and it takes no start of its own
// ever again: the decision is owed to the architect of the tree it joined. That architect already
// runs and no ready follows the adoption, so the adoption itself writes it a catch-up naming the
// decision; a later ready of that architect drops that catch-up and names the decision again in
// its own, once. Left under the adopted root, it would be named to nobody.
func TestAnAdoptionIntoATreeWhoseArchitectRunsWritesItACatchUp(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const tree, queued = "LEGION-168", "LEGION-214"
	seedOpenTree(t, pool, tree)
	putIssue(t, pool, queuedRoot(queued, tree, "B", 1))
	ask := "dispatch://LEGION-214/ask/ask-1"
	keepParkedDecision(t, pool, queued, queued, ask)

	applyFact(t, pool, admission, "tick", intake.ControllerTick{})
	if got := issue(t, pool, queued); got.Tree != tree {
		t.Fatalf("%s = %#v, want it adopted into the live tree of %s", queued, got, tree)
	}
	if told := namings(t, pool, tree); timesNamed(told, ask) != 1 {
		t.Fatalf("after the adoption the architect of %s was told %q, want %s named once by a catch-up the adoption writes: "+
			"its architect already runs, and no ready is coming", tree, told, ask)
	}
	applyFact(t, pool, admission, "architect-ready", intake.ClaimReady{Issue: tree, Role: claim.RoleArchitect, Launch: 1})
	if told := namings(t, pool, tree); timesNamed(told, ask) != 1 {
		t.Fatalf("after the architect's ready %s was told %q, want %s named once: the ready's catch-up replaces the adoption's",
			tree, told, ask)
	}
	if issue, claimTree := keptOwner(t, pool, ask); issue != queued || claimTree != tree {
		t.Fatalf("%s stands under %q, claimed by a row of tree %q; want it under %s, claimed by %s's catch-up until published",
			ask, issue, claimTree, queued, tree)
	}
}

// keptOwner reads the kept row of ref: the issue it stands under, and the tree of the issue of the
// outbox row that claims it ("" when nothing claims it, "gone" when the row no longer stands).
func keptOwner(t *testing.T, pool *pgxpool.Pool, ref string) (issue, claimTree string) {
	t.Helper()
	err := pool.QueryRow(context.Background(), `select kept.issue, coalesce(claimed.tree, '')
		from parked_decisions kept
		left join outbox claimer on claimer.id = kept.claimed_by
		left join issues claimed on claimed.key = claimer.issue
		where kept.ref = $1`, ref).Scan(&issue, &claimTree)
	if errors.Is(err, pgx.ErrNoRows) {
		return "gone", "gone"
	}
	if err != nil {
		t.Fatalf("read the kept row of %s: %v", ref, err)
	}
	return issue, claimTree
}
