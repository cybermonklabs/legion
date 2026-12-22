package daemon

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// An architect start waiting across a linger cannot create its claim until the tree runs again.
// Re-admission resumes only existing claims, so finishing the waiting row would lose this start.
func TestAChildsArchitectFirstStartWaitsForItsTreeToRunAgain(t *testing.T) {
	t.Parallel()
	t.Run("a reopen inside the linger", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		parkTheRootBeforeTheChildsRowsRun(rig)

		called := len(rig.rt.Calls())
		reopenTheRoot(rig)
		wantTheWaitingStartToAct(rig, token, called)
		reportReopenedDesigns(rig)
	})

	t.Run("a request's next change, reopened inside the linger", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		startTheRequestedChange(rig)
		parkTheRoot(rig)

		called := len(rig.rt.Calls())
		reopenTheRoot(rig)
		wantLingerChildPlanning(rig)
		wantTheWaitingStartToAct(rig, token, called)
	})

	t.Run("a linger that has run out", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		rig.written("release", childAt("todo", 2))
		rig.apply("root-parked", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog", HandedOver: true,
			Title: "root", Rank: "U"})
		// The linger's deadline is moved into the past before the outbox runs the child's rows: the
		// tree still lingers (record.Issue.Lingers), and its linger no longer runs.
		root := readIssue(t, rig.pool, doorRoot)
		if root == nil || !root.Lingers() {
			t.Fatalf("the parked root = %+v, want its tree lingering", root)
		}
		expired := time.Now().Add(-time.Minute)
		root.LingerUntil = &expired
		if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			return recordtest.WriteIssue(ctx, tx, rig.records, *root)
		}); err != nil {
			t.Fatalf("expire the root's linger without moving its tasks: %v", err)
		}
		rig.drain()
		if attempts := architectStartAttempts(rig); attempts == 0 {
			t.Fatal("the outbox never tried the start of the child's architect after the linger ran out")
		}
		if _, found := rig.sup.Machine(token); found {
			t.Fatal("the child got an architect claim while its tree lingers past its deadline, want its start waiting with no claim created")
		}

		called := len(rig.rt.Calls())
		reopenTheRoot(rig)
		wantTheWaitingStartToAct(rig, token, called)
		reportReopenedDesigns(rig)
	})

	t.Run("a re-admitted root waiting for its slot", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		parkTheRootBeforeTheChildsRowsRun(rig)

		// Three other trees run, each root at work in a slot, which fills the rig's admission cap of
		// three: the park gave back the slots of the root and the child.
		var held int
		if err := rig.pool.QueryRow(rig.ctx, `select count(*) from slots`).Scan(&held); err != nil || held != 0 {
			t.Fatalf("the parked tree holds %d slots (%v), want the park to have given back every one", held, err)
		}
		others, ranks := []string{"LEGION-20", "LEGION-21", "LEGION-22"}, []string{"W", "X", "Y"}
		for i, key := range others {
			rig.put(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: key,
				Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: ranks[i], HandedOver: true, LastDispatchSeq: 1})
			openTree(t, rig.pool, "LEGION", key)
		}
		holdSlot(t, rig.pool, others...)

		called := len(rig.rt.Calls())
		rig.apply("root-todo", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", HandedOver: true,
			Title: "root", Rank: "U"})
		if root := readIssue(t, rig.pool, doorRoot); root.Lingers() || root.Status != "todo" || root.Phase != phase.Admitted {
			t.Fatalf("the root after its todo under a full cap = %s at %s lingering until %v, want it re-admitted and waiting in the line at admitted in todo",
				root.Status, root.Phase, root.LingerUntil)
		}
		// The start runs again on its backoff (fault.Backoff) while the root waits: it is
		// drained until at least one more attempt has run, and none of them created the claim.
		before := architectStartAttempts(rig)
		testwait.Eventually(t, "another attempt of the waiting start of the child's architect while its root waits for a slot", func() bool {
			rig.drain()
			return architectStartAttempts(rig) > before
		})
		if _, found := rig.sup.Machine(token); found {
			t.Fatal("the child got an architect claim while its re-admitted root waits for a slot, want its start waiting until the tree is opened")
		}
		if launches := launchesSince(rig.rt, token, called); len(launches) != 0 {
			t.Fatalf("the child's architect was launched %+v while its root waits for a slot, want no launch", launches)
		}

		// A person parks one of the other trees, which gives its slot back: the same fact's
		// admission pass promotes the waiting root, which opens its tree again.
		rig.apply("other-parked", intake.DispatchIssue{Key: others[0], ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", HandedOver: true,
			Title: others[0], Rank: "W"})
		if root := readIssue(t, rig.pool, doorRoot); root.Status != "in_progress" {
			t.Fatalf("the root after a slot came free stands %s at %s, want it promoted in_progress", root.Status, root.Phase)
		}
		wantTheWaitingStartToAct(rig, token, called)
	})
}

func TestAChildsDesignStartWaitsWhenItsTaskTextChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, task string
		design     bool
		wantStarts int
	}{
		{"design start without a label", "Prepare the child's design.", true, 1},
		{"ordinary start with a label", "Design report: an earlier task is quoted here.", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newChildArchitectRig(t)
			token := mustClaimToken(t, doorChild, claim.RoleArchitect)
			rig.written("release", childAt("todo", 2))
			if got := rig.architectStarts(doorChild); got != 1 {
				t.Fatalf("release queued %d starts of the child's architect, want one design start", got)
			}
			var rowID int64
			err := rig.pool.QueryRow(rig.ctx, `update outbox
				set payload = jsonb_set(case when $3::boolean then payload else payload - 'childDesign' end,
					'{task}', to_jsonb($2::text))
				where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = 'architect'
				returning id`, doorChild, tc.task, tc.design).Scan(&rowID)
			if err != nil {
				t.Fatalf("rewrite the queued task of the child's architect: %v", err)
			}

			rig.apply("root-parked", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
				Status: "backlog", HandedOver: true, Title: "root", Rank: "U"})
			rig.drain()
			if _, found := rig.sup.Machine(token); found {
				t.Fatal("the child got an architect claim while its root lingers")
			}
			if got := rig.architectStarts(doorChild); got != tc.wantStarts {
				t.Fatalf("the lingering tree has %d queued child architect starts, want %d", got, tc.wantStarts)
			}
			if tc.design {
				var tried bool
				if err := rig.pool.QueryRow(rig.ctx, `select attempts > 0 from outbox where id = $1`, rowID).Scan(&tried); err != nil || !tried {
					t.Fatalf("the original design start %d was not tried and left queued during linger: %v", rowID, err)
				}
				called := len(rig.rt.Calls())
				reopenTheRoot(rig)
				wantTheWaitingStartToAct(rig, token, called)
			}
		})
	}
}

func TestATreeReopeningKeepsItsChildsOpenNextChangeDesignReport(t *testing.T) {
	t.Parallel()
	rig := newChildArchitectRig(t)
	startTheRequestedChange(rig)
	parkTheRoot(rig)
	before := readIssue(t, rig.pool, doorChild)
	if !record.OnNextChange(*before) || !before.WorkStart.ReportedByArchitect() {
		t.Fatalf("the child before reopening the tree = %+v, want an open next change with its design receipt", before)
	}

	rig.apply("root-todo", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", HandedOver: true,
		Title: "root", Rank: "U"})

	root := readIssue(t, rig.pool, doorRoot)
	if root.Generation != 2 || root.Readmitted() == nil {
		t.Fatalf("the root after reopening = %+v, want re-admission at generation 2", root)
	}
	after := readIssue(t, rig.pool, doorChild)
	if after.NextChange != before.NextChange || !record.OnNextChange(*after) || after.WorkStart == nil || *after.WorkStart != *before.WorkStart {
		t.Fatalf("the child after reopening the tree has change %d at generation %d and receipt %+v, want its open change %d and original receipt %+v",
			after.NextChange, after.Generation, after.WorkStart, before.NextChange, before.WorkStart)
	}
}

// A start queued for news alone (record.SuperviseRequest.News) of a child's own architect has the
// shape of that architect's first start: the architect's role on a child, with no phase and no
// task. It is no first start (childArchitectFirstStart). It carries news to a claim that already
// holds its role, and one that reaches no claim finishes, since the start that creates or revives
// the claim carries the news. So while the child's tree does not run it never waits on its backoff
// as the first start does (startRoot). Under a lingering tree it finishes as every start of a
// member of that tree does. Under a re-admitted root waiting in the line for its tree to be opened,
// it finishes as a news-only start that reaches no claim (newsOnlyRefusal). Neither creates the
// child's architect claim. Read as a first start, each returns the wait instead.
func TestANewsOnlyStartOfAChildsArchitectWithNoClaimFinishesWhileItsTreeDoesNotRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		root func(*record.Issue)
		// readmitted clears the root's design gate, as a re-admission clears it with the rest of
		// the generation (admit's readmit), so the root's record says its tree has not run.
		readmitted bool
		says       string
	}{
		{"a lingering tree", func(root *record.Issue) {
			until := time.Now().Add(time.Hour)
			root.Phase, root.Status, root.LingerUntil = phase.Done, "backlog", &until
		}, false, "outbox start of a member of a lingering tree; finished without acting"},
		{"a re-admitted root waiting in the line", func(root *record.Issue) {
			root.Phase, root.Status = phase.Admitted, "todo"
		}, true, "outbox news-only start reaches no claim; finished without acting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newChildArchitectRig(t)
			var logged testlog.Buffer
			// The outbox reads the line under the design-gate steps the daemon gates, as the daemon
			// wires it (startRoot).
			rig.runner.log, rig.runner.gatedSteps = slog.New(slog.NewTextHandler(&logged, nil)), config.DesignGateRootIssues.Steps()
			root := readIssue(t, rig.pool, doorRoot)
			tc.root(root)
			rig.put(*root, rig.member(doorChild, doorRoot, phase.Accepting, "needs_review", "V"))
			if tc.readmitted {
				if _, err := rig.pool.Exec(rig.ctx, `delete from design_gates where issue = $1`, doorRoot); err != nil {
					t.Fatalf("clear the design gate of the re-admitted %s: %v", doorRoot, err)
				}
				// A setup guard: the case is the root waiting in the line, or it tests nothing.
				if !record.QueuedRoot(*root, treelifecycle.Lifecycle{}, record.TreeGate{Steps: rig.runner.gatedSteps}) {
					t.Fatalf("the re-admitted root %+v with no gate does not wait in the line, want it waiting (record.QueuedRoot)", root)
				}
			}
			row, err := record.NewOutboxRow(doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
				Generation: 1, News: true}, time.Now())
			if err != nil {
				t.Fatalf("build the news-only start of %s's architect: %v", doorChild, err)
			}

			if err := rig.runner.execute(rig.ctx, row); err != nil {
				t.Fatalf("the news-only start of %s's architect, with no claim, under %s = %v, want it finished without acting", doorChild, tc.name, err)
			}
			if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
				t.Fatalf("the news-only start of %s's architect created its claim, want none created", doorChild)
			}
			if !strings.Contains(logged.String(), tc.says) {
				t.Fatalf("the outbox logged %q, want %q", logged.String(), tc.says)
			}
		})
	}
}

// parkTheRootBeforeTheChildsRowsRun is the child released, then its root moved out of the workflow
// before the outbox runs the child's rows, and those rows drained (parkTheRoot).
func parkTheRootBeforeTheChildsRowsRun(rig *childArchitectRig) {
	rig.t.Helper()
	rig.written("release", childAt("todo", 2))
	child := readIssue(rig.t, rig.pool, doorChild)
	if child == nil {
		rig.t.Fatal("release left no child to prepare")
	}
	for _, start := range startRequestsOf(rig.t, rig.pool, doorChild) {
		if start.Role != claim.RoleArchitect {
			continue
		}
		if !start.ChildDesign || !childArchitectFirstStart(*child, start) {
			rig.t.Fatalf("child architect start = %+v, want its design start fenced as a first start", start)
		}
		parkTheRoot(rig)
		return
	}
	rig.t.Fatal("release queued no child architect to prepare its design")
}

// parkTheRoot is the root moved out of the workflow before the outbox runs the rows the child's
// first phase start queued, and those rows drained: the tree lingers, and the start of the child's
// architect waits with no claim created.
func parkTheRoot(rig *childArchitectRig) {
	rig.t.Helper()
	rig.apply("root-parked", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog", HandedOver: true,
		Title: "root", Rank: "U"})
	rig.drain()
	if _, found := rig.sup.Machine(mustClaimToken(rig.t, doorChild, claim.RoleArchitect)); found {
		rig.t.Fatal("the lingering tree's child got an architect claim, want its start waiting with no claim created")
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		rig.t.Fatalf("the lingering tree's outbox left %d starts of the child's architect queued, want its first start waiting", starts)
	}
}

// startTheRequestedChange is a person's todo on the child, merged and waiting in verifying under
// the running root: a request for new work, which starts the child's next change where it stands
// (workflow's requestDoor) and, with a slot free, its first phase in the same fact. That phase
// start queues the one start of the child's own architect with the request's task (workflow's
// requestedTask), since the open change carries the request, and the outbox has not run it yet.
// The outbox reads that start as the architect's first start (childArchitectFirstStart): its task
// holds the request's instruction (workflow.RequestInstructionLabel), and the child stands on its
// next change.
func startTheRequestedChange(rig *childArchitectRig) {
	rig.t.Helper()
	rig.put(rig.member(doorChild, doorRoot, phase.Verifying, "testing", "V"))
	seedDesignReport(rig.t, rig.pool, doorChild, 1)
	rig.apply("child-requested", intake.DispatchIssue{Key: doorChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo",
		Title: doorChild, Parent: doorRoot, Rank: "V"})
	child := readIssue(rig.t, rig.pool, doorChild)
	if !record.OnNextChange(*child) || child.Phase != phase.Planning || child.Tree != doorRoot {
		rig.t.Fatalf("the requested child = %s in the tree of %s at generation %d with change %d open, want its next change open in planning in the tree of %s",
			child.Phase, child.Tree, child.Generation, child.NextChange, doorRoot)
	}
	var architect []record.SuperviseRequest
	for _, start := range startRequestsOf(rig.t, rig.pool, doorChild) {
		if start.Role == claim.RoleArchitect {
			architect = append(architect, start)
		}
	}
	if len(architect) != 1 {
		rig.t.Fatalf("the queued starts of %s's architect = %+v, want the one its first phase start queued", doorChild, architect)
	}
	start := architect[0]
	if !strings.Contains(start.Task, workflow.RequestInstructionLabel) {
		rig.t.Fatalf("the start of %s's architect carries the task %q, want the request's, which holds %q", doorChild, start.Task, workflow.RequestInstructionLabel)
	}
	if !childArchitectFirstStart(*child, start) {
		rig.t.Fatalf("the start of %s's architect %+v on its change %d is no first start of that architect, want the outbox to read it as one",
			doorChild, start, child.NextChange)
	}
}

// reopenTheRoot is the person setting the root back to todo, which re-admits it and, with a slot
// free, opens its tree again with the child in it.
func reopenTheRoot(rig *childArchitectRig) {
	rig.t.Helper()
	rig.apply("root-todo", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", HandedOver: true,
		Title: "root", Rank: "U"})
}

func reportReopenedDesigns(rig *childArchitectRig) {
	rig.t.Helper()
	child := readIssue(rig.t, rig.pool, doorChild)
	if child.Phase != phase.Admitted || child.WorkStart != nil || child.Tree != doorRoot {
		rig.t.Fatalf("the child after reopening its tree = %s with receipt %+v in %s, want admitted without a report in %s",
			child.Phase, child.WorkStart, child.Tree, doorRoot)
	}
	registerApprovedDesign(rig.t, rig.pool, doorRoot, rig.handlers...)
	reportDesign(rig.t, rig.pool, doorRoot, rig.handlers...)
	reportDesign(rig.t, rig.pool, doorChild, rig.handlers...)
	wantLingerChildPlanning(rig)
}

func wantLingerChildPlanning(rig *childArchitectRig) {
	rig.t.Helper()
	if got := readIssue(rig.t, rig.pool, doorChild); got.Phase != phase.Planning || got.Tree != doorRoot {
		rig.t.Fatalf("the child after the root's reopen = %s in the tree of %s, want planning in the tree of %s", got.Phase, got.Tree, doorRoot)
	}
}

// wantTheWaitingStartToAct is the waiting start of the child's architect run once its tree runs
// again: it spawns one fresh claim (token) among the runtime's calls after its first called, and
// the booted architect is told the child (wantChildsArchitectToldItsIssues). The start runs again
// on its backoff (fault.Backoff), a few seconds after its last attempt, so the outbox is
// drained until that attempt has come and gone.
func wantTheWaitingStartToAct(rig *childArchitectRig, token claim.Token, called int) {
	rig.t.Helper()
	testwait.Eventually(rig.t, "the waiting start of the child's architect to run once the tree runs again", func() bool {
		rig.drain()
		return rig.architectStarts(doorChild) == 0
	})
	launches := launchesSince(rig.rt, token, called)
	if len(launches) != 1 || launches[0].Method != "Spawn" {
		rig.t.Fatalf("the tree running again launched the child's architect %+v, want one spawn of a fresh claim", launches)
	}
	rig.wantChildsArchitectToldItsIssues([]string{doorChild})
}

// architectStartAttempts is how many times the outbox has tried the one queued start of the
// child's architect, failing the test when none is queued: the start finished or acted.
func architectStartAttempts(rig *childArchitectRig) int {
	rig.t.Helper()
	var attempts int
	if err := rig.pool.QueryRow(rig.ctx, `select attempts from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, doorChild).Scan(&attempts); err != nil {
		rig.t.Fatalf("read the attempts of the queued start of %s's architect, want one start waiting: %v", doorChild, err)
	}
	return attempts
}
