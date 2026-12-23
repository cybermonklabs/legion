package admit

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// appliedFactKinds is every fact type the workflow's and admission's entry functions act on, read
// from their source: the cases of the engine's switch (workflow's Engine.apply) and the types
// admission's applyFact asserts. A fact type added to either is in this list the moment it is
// added, so the table below cannot miss it.
func appliedFactKinds(t *testing.T) []string {
	t.Helper()
	kinds := map[string]bool{}
	bySource := map[string]map[string]bool{}
	collect := func(file, receiver, function string) {
		t.Helper()
		if bySource[file] == nil {
			bySource[file] = map[string]bool{}
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", file, err)
		}
		found := false
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != function || fn.Recv == nil || len(fn.Recv.List) != 1 {
				continue
			}
			star, ok := fn.Recv.List[0].Type.(*ast.StarExpr)
			if !ok || star.X.(*ast.Ident).Name != receiver {
				continue
			}
			found = true
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				var types []ast.Expr
				switch node := node.(type) {
				case *ast.CaseClause:
					types = node.List
				case *ast.TypeAssertExpr:
					types = []ast.Expr{node.Type}
				}
				for _, typ := range types {
					if sel, ok := typ.(*ast.SelectorExpr); ok && sel.X.(*ast.Ident).Name == "intake" {
						kinds[sel.Sel.Name] = true
						bySource[file][sel.Sel.Name] = true
					}
				}
				return true
			})
		}
		if !found {
			t.Fatalf("%s has no (*%s).%s: the list of fact kinds is read from it", file, receiver, function)
		}
	}
	collect("../workflow/engine.go", "Engine", "apply")
	collect("admit.go", "operation", "applyFact")
	var list []string
	for kind := range kinds {
		list = append(list, kind)
	}
	sort.Strings(list)
	// Each scan must find exactly its own baseline, including kinds the other scan also finds.
	// Add a new handled kind to its scan's list; remove a deliberately dropped one from that list.
	baselines := map[string]string{
		"../workflow/engine.go": `
			BackwardMove BasePush BasisChangesRead CatchUpApplied CheckBound CheckLookEnded CheckReport
			CheckWakeDue ClaimFailed ClaimLaunched ClaimReady ClaimWriteRefused CloseChecksRead CloseRoot
			ConflictConfirmDone ControllerMemoryGuardKill ControllerTick CutoverMergerRepair DaemonBooted
			DefectReport DefectWithdrawal DispatchApprovalMoved DispatchArtifact DispatchAskClosed
			DispatchAskOpened DispatchAskReply DispatchAskRestored DispatchCheckState DispatchIssue
			DispatchResultChanged
			EntrySweep ForwardMergeComputed GateAboveDispatch GateRegistered GateRequestFound
			LingerExpired ListenerWake MemoryGuardKill MergeQueueReadDone MergeRead MergeSnapshotRead MergeUnread
			OwnersAcceptanceRepair PendingBasisRead PlanGiven PodBackstopDue PullRequestBranchReadDone
			PullRequestChecks PullRequestClosed PullRequestDequeued PullRequestLinkReadDone
			PullRequestMergeStateUnread PullRequestMergeability PullRequestMerged PullRequestMissing
			PullRequestOpened PullRequestReview PullRequestReviewRequests PullRequestDraft PullRequestSynchronized Push
			ReparentRead RestartPhase RetroBoundEnded RetroReport RetryOrEscalate SessionLost
			SessionStoreFault SignOff StackedCarryReadDone TaskJoined TaskStopped VolumeNearFull WaitDeclared WaitDue WaitNews
			WorkerBackgroundStalled WorkerSilent`,
		"admit.go": `
			ChildAdoption ControllerTick DispatchConsumerPosition DispatchIssue EntrySweep ForceStart Handover
			LingerDeadline MergeRead OwedPass SignalDeadline TaskConfirmed`,
	}
	for file, baseline := range baselines {
		actual := bySource[file]
		if len(actual) == 0 {
			t.Fatalf("%s fact-kind scan found no kinds", file)
		}
		known := strings.Fields(baseline)
		for _, kind := range known {
			if !actual[kind] {
				t.Fatalf("%s fact-kind scan lost %s: take it off that scan's baseline only if the handler no longer handles it", file, kind)
			}
		}
		for kind := range actual {
			if !slices.Contains(known, kind) {
				t.Fatalf("%s fact-kind scan found %s, which its baseline lacks: add it", file, kind)
			}
		}
	}
	for file := range bySource {
		if _, ok := baselines[file]; !ok {
			t.Fatalf("%s fact-kind scan has no baseline: add one", file)
		}
	}
	if len(list) < 40 {
		t.Fatalf("read %d fact kinds (%v), want the engine's and admission's whole lists", len(list), list)
	}
	return list
}

// stepPlaces is where each phase stands in the task default, as the records Dispatch receives
// name it: the kind and the place in the task. A phase not here runs no step of the task default.
var stepPlaces = map[phase.Phase]record.StepPlace{
	phase.Planning:     {Task: "default", Kind: "step", Place: 1},
	phase.Implementing: {Task: "default", Kind: "step", Place: 2},
	phase.Testing:      {Task: "default", Kind: "step", Place: 3},
	phase.Reviewing:    {Task: "default", Kind: "step", Place: 4},
	phase.Accepting:    {Task: "default", Kind: "step", Place: 5},
	phase.Retro:        {Task: "default", Kind: "retro", Place: 0},
	phase.Merging:      {Task: "default", Kind: "merge", Place: 0},
}

// standsAt is the place of the step issue stands in, as the end rule states it (workflow's
// standingStep): the step of the phase it stands in (record.StandsAt) on the task default, and none
// for an issue its plan holds, a stopped task's or a parent held for its children, or for a phase
// that runs no step.
func standsAt(issue record.Issue) (record.StepPlace, bool) {
	if issue.Hold != nil && (issue.Hold.Reason == record.HoldTaskStopped || issue.Hold.Reason == record.HoldForChildren) {
		return record.StepPlace{}, false
	}
	place, ok := stepPlaces[record.StandsAt(issue)]
	return place, ok
}

// assertNoRunOpenWhereItsIssueNoLongerStands fails, naming what, for each run the store holds open
// that is over: its issue stands at another place or in another generation, or its tree's run is
// over — the root lingers — and the run is not a merge that can still land in that tree (the
// linger still runs, the pull request is open, or the linger's close handed the member over).
// lingerClosed says the fact closed the linger, which ends its window whatever the clock says.
// It states the end rule itself rather than calling workflow's (runOver, mergeCanLand): a check
// that read the rule it judges would agree with any fault in it. With mergeCanLand made to answer
// true for every merge, this check fails a linger close that leaves a merge open.
func assertNoRunOpenWhereItsIssueNoLongerStands(t *testing.T, pool *pgxpool.Pool, what string, now time.Time, lingerClosed bool) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select issue, task, kind, place, coalesce(record->>'generation', '') from step_starts where run = 'open' order by issue, kind, place`)
	if err != nil {
		t.Fatalf("read the open runs: %v", err)
	}
	type open struct {
		issue      string
		place      record.StepPlace
		generation string
	}
	var runs []open
	for rows.Next() {
		var run open
		if err := rows.Scan(&run.issue, &run.place.Task, &run.place.Kind, &run.place.Place, &run.generation); err != nil {
			t.Fatalf("scan an open run: %v", err)
		}
		runs = append(runs, run)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the open runs: %v", err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		for _, run := range runs {
			stands, err := records.Issue(ctx, tx, run.issue)
			if err != nil {
				t.Fatalf("read %s: %v", run.issue, err)
			}
			if stands == nil {
				t.Errorf("%s: the run of %s at %+v is open, and the issue has no record", what, run.issue, run.place)
				continue
			}
			at := record.StandsAt(*stands)
			if place, ok := standsAt(*stands); !ok || place != run.place || strconv.FormatUint(stands.Generation, 10) != run.generation {
				t.Errorf("%s: the run of %s at %+v of generation %s is open, and the issue stands in %s at generation %d",
					what, run.issue, run.place, run.generation, at, stands.Generation)
				continue
			}
			root, err := records.Issue(ctx, tx, stands.Tree)
			if err != nil {
				t.Fatalf("read the root of %s: %v", run.issue, err)
			}
			if root == nil || !root.Lingers() {
				continue
			}
			mergeCanLand := false
			if stands.Key != root.Key && (stands.Phase == phase.Merging || stands.Phase == phase.Held && stands.Hold != nil && stands.Hold.From == phase.Merging) {
				pr, err := records.PullRequestOnBranch(ctx, tx, stands.Key, claim.IssueBranch(stands.Key))
				if err != nil {
					t.Fatalf("read the pull request of %s: %v", run.issue, err)
				}
				handover, err := records.Handover(ctx, tx, stands.Key)
				if err != nil {
					t.Fatalf("read the hand-over of %s: %v", run.issue, err)
				}
				mergeCanLand = record.Lingering(*root, now) && !lingerClosed || pr != nil && pr.State == record.PullRequestOpen ||
					handover != nil && handover.Tree == root.Tree && handover.Generation == root.Generation
			}
			if !mergeCanLand {
				t.Errorf("%s: the run of %s at %+v is open, and its tree's root %s lingers", what, run.issue, run.place, root.Key)
			}
		}
	})
}

// The end of a step's run reads what the fact changed and no other issue's runs: a fact that takes
// one issue out of its step makes as many statements reading as many rows with 200 runs open in
// the store, each of an issue of its own tree standing in its step, as with 2. The fact ends the
// one run it should, so the measure is of a settle that ran.
func TestTheEndOfARunReadsNoOtherIssuesRuns(t *testing.T) {
	t.Parallel()
	type cost struct{ statements, rows int64 }
	measure := func(t *testing.T, others int) cost {
		t.Helper()
		pool, _, engine := seedFinishingTree(t)
		inTx(t, pool, func(tx pgx.Tx) {
			ctx, records := context.Background(), record.NewStore()
			for i := range others {
				// Each other issue stands in testing as its walk leaves it there (seedPut): its
				// task default at the tester's step, the runs of the steps before ended and the
				// tester's run open.
				key := fmt.Sprintf("LEGION-%d", 6000+i)
				other := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: testProject,
					Title: key, Phase: phase.Testing, Generation: 1, Status: "testing", DispatchStatus: "testing", Rank: "Z", LastDispatchSeq: 1}
				if err := seedPut(ctx, tx, records, other); err != nil {
					t.Fatalf("seed %s: %v", key, err)
				}
			}
		})
		counter := &statementCounter{}
		counted := countedPool(t, pool, counter)
		if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(counted), "dispatch", "park-planning", intake.DispatchIssue{Key: planning, ResolvedRepo: "acme/widgets", Seq: 4,
			Type: "issue.updated", Status: "backlog", Title: planning, Parent: finishedRoot, Rank: "B", HandedOver: true}, engine); err != nil {
			t.Fatalf("park %s: %v", planning, err)
		}
		measured := cost{counter.sent.Load(), counter.rows.Load()}
		assertStepWrites(t, pool, planning, end("stopped", "step", 1, 1, 1))
		var open int
		if err := pool.QueryRow(context.Background(), `select count(*) from step_starts where run = 'open' and issue ~ '^LEGION-6[0-9]{3}$'`).Scan(&open); err != nil || open != others {
			t.Fatalf("open runs of the other issues = %d, %v; want all %d still open", open, err, others)
		}
		return measured
	}
	few, many := measure(t, 2), measure(t, 200)
	if few != many {
		t.Errorf("parking one issue made %d statements reading %d rows with 200 other runs open, and %d reading %d with 2; want as many",
			many.statements, many.rows, few.statements, few.rows)
	}
}

// parkFinishingTree parks the running tree's root, a person's: it leaves the workflow and its
// tree lingers.
func parkFinishingTree(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
	t.Helper()
	apply(t, pool, admission, "root-parked", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
}

// wayOut is a way out of a step that neither the workflow nor admission knows: a handler of its
// own that takes the planning child out of the workflow by a bare write of the rows where it
// stands is computed from, the store's writes and none of the workflow's: its task left where it
// stood, as a leave leaves it (workflow's endTasks), and its record at backlog, its own state
// done, with the copy of its phase done (record.Store.PutStanding).
type wayOut struct{}

func (wayOut) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	records := record.NewStore()
	child, err := records.Issue(ctx, tx, planning)
	if err != nil || child == nil {
		return intake.Result{}, err
	}
	stored, err := records.Plan(ctx, tx, planning, child.Generation)
	if err != nil {
		return intake.Result{}, err
	}
	if stored == nil {
		return intake.Result{}, fmt.Errorf("%s at generation %d has no plan rows, which its seed writes", planning, child.Generation)
	}
	for _, task := range stored.Tasks {
		if err := records.MoveTask(ctx, tx, task.ID, task.Place, record.TaskLeft); err != nil {
			return intake.Result{}, err
		}
	}
	child.OwnState, child.Status = record.IssueDone, "backlog"
	return intake.Result{}, records.PutStanding(ctx, tx, *child, record.PhaseCopy{Phase: phase.Done})
}

// Every way out of a step ends its run, whatever fact takes the issue out and whatever writes it:
// the end follows from the record at the one point every fact passes, not from a call each way
// out must remember. For each kind of fact the workflow and admission apply, on a tree whose
// issues each run a step, no run is left open where its issue no longer stands, nor in a tree whose
// run is over, but for a merge that can still land there. Each row that takes an issue out says
// which, and the row fails when the fact did not take it out, so a row cannot quietly stop testing
// its way out. A row whose fact is no way out, though it acts on an issue standing in a step, says
// which issue it keeps there, and fails when that issue's step moved or its run ended. A kind of
// fact the table has no row for fails by name.
func TestEveryWayOutOfAStepEndsItsRun(t *testing.T) {
	t.Parallel()
	type row struct {
		name   string
		source string
		// arrange brings the running tree to the state the fact applies on.
		arrange func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler)
		fact    intake.Fact
		refused string
		// leaves is the issue the fact takes out of the step it stands in, "" for none.
		leaves string
		// keeps is the issue the fact acts on and leaves in the step it stands in, its run still
		// open, "" for none, and then what the fact must have written on that issue's pull request,
		// nil for nothing to check.
		keeps        string
		then         func(t *testing.T, pr record.PullRequest)
		lingerClosed bool
		// rises is the issue whose generation the fact raises, by a re-admission or a next change
		// it starts, "" for none.
		rises string
	}
	none := func(*testing.T, *pgxpool.Pool, *Admission, intake.Handler) {}
	parked := parkFinishingTree
	closed := closeFinishingTree
	issueFact := func(key, status string) intake.DispatchIssue {
		fact := intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: status, Title: key, Rank: "B", HandedOver: true}
		if key != finishedRoot {
			fact.Parent = finishedRoot
		}
		return fact
	}
	// The closed root holds no merge in its record, so its todo is a request that waits for its
	// merge read (D17): a person's confirmation that its work never merged re-admits it as today,
	// and otherwise the read's answer starts its next change.
	neverMerged := func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
		closed(t, pool, admission, engine)
		confirmNeverMerged(t, pool, finishedRoot)
	}
	waitsForItsRead := func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
		closed(t, pool, admission, engine)
		apply(t, pool, admission, "root-asked-again", issueFact(finishedRoot, "todo"), engine)
		mnwWaits(t, pool, finishedRoot, 1, record.RequesterPerson)
	}
	moves := map[string][]row{
		"DispatchIssue": {
			{name: "a person parks a child", arrange: none, fact: issueFact(planning, "backlog"), leaves: planning},
			{name: "a person parks the root, and its tree lingers", arrange: none, fact: issueFact(finishedRoot, "backlog"), leaves: finishedRoot},
			{name: "a person sets a running child back to todo", arrange: none, fact: issueFact(planning, "todo"), leaves: planning},
			{name: "a person reopens the closed root, and the tree is promoted again", arrange: neverMerged, fact: issueFact(finishedRoot, "todo"), rises: finishedRoot},
		},
		"MergeRead": {{name: "the merge read finds the closed root's merge, and its next change starts", arrange: waitsForItsRead, source: "outbox",
			fact: intake.MergeRead{Issue: finishedRoot, Generation: 1, Merge: record.Merge{Number: 1, Head: "head-1", SHA: "merge-1", Base: "main",
				Repo: "acme/widgets", MergedAt: fixedNow}}, rises: finishedRoot}},
		"BackwardMove": {{name: "the implementer moves its retro back", arrange: none,
			fact: intake.BackwardMove{Issue: inRetro, Requester: claim.RoleImplementer, To: phase.Implementing, Reason: "redo"}, leaves: inRetro}},
		// The route builds each architect's request with its owner and the run it read (api's
		// signOff): here the tree's root architect, and the run the start counted.
		"SignOff": {{name: "the architect accepts a child", arrange: none, fact: intake.SignOff{Issue: inAccepting, By: ownersArchitect(t, finishedRoot), Generation: 1,
			Entry: record.StepEntry{Place: stepPlaces[phase.Accepting], Starts: 1}}, leaves: inAccepting}},
		// A first plan is taken only before the issue's work (workflow's planGiven), so a plan of a
		// child whose step runs is refused, and the child keeps its step. The stop of the task a
		// child of this release runs, the task default its seed wrote as its first step writes it
		// (seedPut), holds the child for the stopped task, which stands in no step.
		"PlanGiven": {{name: "an owner's plan of a child whose work started is refused and keeps its step", arrange: none,
			fact: intake.PlanGiven{Issue: planning, Generation: 1, GivenBy: ownersArchitect(t, finishedRoot), Plan: plan.Plan{ArtifactID: "plan-artifact", Version: 1,
				Tasks: []plan.Task{{ID: "a", Steps: []plan.Step{{Role: "implementer"}}, Text: "Build the widget."}}}}, keeps: planning}},
		"TaskStopped": {{name: "the owner stops the task of a child in planning", arrange: none,
			fact: intake.TaskStopped{Issue: planning, Task: "default", By: ownersArchitect(t, finishedRoot), Generation: 1}, leaves: planning}},
		// Force start grants only a new run, never a restart of a step already running. The
		// running child holds its run permit, as every run in flight does once the project's cutover
		// has run, and this prepared request names its current fences, so the already-started
		// refusal, not stale authorization, is what keeps its step and run open.
		"ForceStart": {{name: "a new-start request on a running child is refused and keeps its step",
			arrange: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, _ intake.Handler) {
				admission.UseForceStart(true)
				inTx(t, pool, func(tx pgx.Tx) {
					if _, _, err := record.NewStore().CutOverRunPermits(t.Context(), tx, testProject, fixedNow); err != nil {
						t.Fatalf("cut over the runs in flight: %v", err)
					}
				})
			},
			fact: intake.ForceStart{Issue: planning, RequestID: "b812db76-195c-432d-a076-389a9ce25b14", Prepared: true,
				Request: &dispatch.ForceStartRequest{RequestID: "b812db76-195c-432d-a076-389a9ce25b14", Issue: planning, Project: testProject,
					LastSeq: 3, Actor: dispatch.ForceStartActor{Kind: "user", ID: "owner@example.test"}, CredentialKind: "cookie",
					Scopes: []string{"force-start"}, CreatedAt: fixedNow.Add(-time.Second), Deadline: fixedNow.Add(time.Minute)},
				Target: intake.ForceStartFence{Present: true, Key: planning, Generation: 1, TreeRun: 1, Tree: finishedRoot, Parent: finishedRoot},
				Root:   intake.ForceStartFence{Present: true, Key: finishedRoot, Generation: 1, TreeRun: 1, Tree: finishedRoot}},
			keeps: planning, refused: "FORCE_START_ALREADY_STARTED"}},
		"PullRequestMerged": {{name: "a member's merge lands while its tree lingers", arrange: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
			seedAwaitingPullRequest(t, pool)
			parked(t, pool, admission, engine)
		}, source: "github", fact: intake.PullRequestMerged{Repo: "acme/widgets", Number: 5, MergeSHA: "merge-5", HeadSHA: "head-5"}, leaves: awaiting}},
		"LingerExpired": {{name: "the linger's close stops a merge that can no longer land", arrange: parked, source: "timer",
			fact: intake.LingerExpired{Issue: finishedRoot, Generation: lingerOfRoot}, lingerClosed: true}},
		// A head that conflicts with its base moves no issue (dispatch://INFRA-4374): the second
		// read that confirms the conflict asks the merger to merge the base forward in merging's
		// step (workflow's mergeForward, which writes no transition), and the one that answers no
		// state releases the first read (workflow's conflictConfirmDone). Neither ends the step's
		// run.
		"PullRequestMergeability": {{name: "a confirmed conflict asks the merge forward and keeps the step", arrange: conflictReadOfAwaiting,
			source: "github", fact: intake.PullRequestMergeability{Repo: "acme/widgets", Number: 5, Base: "main", HeadSHA: "head-5",
				Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty, ReadAt: fixedNow,
				Rules: &record.BaseRules{Required: []string{"ci"}}}, keeps: awaiting, then: func(t *testing.T, pr record.PullRequest) {
				if pr.MergeForward == nil || pr.MergeForward.Head != "head-5" || pr.MergeForward.Phase != phase.Merging {
					t.Fatalf("the merge forward of %s = %+v, want one asked of head-5 in merging", awaiting, pr.MergeForward)
				}
			}}},
		"ConflictConfirmDone": {{name: "a second read that answers no state releases the first and keeps the step", arrange: conflictReadOfAwaiting,
			source: "outbox", fact: intake.ConflictConfirmDone{Issue: awaiting, Repo: "acme/widgets", Number: 5, Head: "head-5", FirstReadAt: awaitingFirstRead}, keeps: awaiting,
			then: func(t *testing.T, pr record.PullRequest) {
				if pr.ConflictRead != nil || pr.MergeForward != nil {
					t.Fatalf("%s's pull request holds first read %+v and merge forward %+v, want the first read released and nothing asked", awaiting, pr.ConflictRead, pr.MergeForward)
				}
			}}},
		// A check's state at a head is held in the record and moves nothing (workflow's
		// checkState), so the child that stands in testing keeps its step and its run.
		"DispatchCheckState": {{name: "a check's state of a child that stands in testing keeps its step", arrange: none,
			source: "dispatch", fact: intake.DispatchCheckState{Key: heldTesting, Mark: record.EventMark{Seq: 4, At: fixedNow}, Repo: "acme/widgets",
				Head: "3333333333333333333333333333333333333333", Checks: []string{"k1"}, Check: "k1", State: "no", Reason: "fail"}, keeps: heldTesting}},
		"ControllerTick": {
			{name: "applied to the running tree", arrange: none, fact: intake.ControllerTick{}},
			// A Dispatch child opened under a member in the middle of its phase holds it: the pass
			// moves it to awaiting_children, which runs no step (dispatch://INFRA-3320 R9).
			{name: "an open child stops a member in the middle of its phase", arrange: func(t *testing.T, pool *pgxpool.Pool, _ *Admission, _ intake.Handler) {
				spMirror(t, pool, "LEGION-777", "todo", planning, 1)
			}, source: "controller", fact: intake.ControllerTick{}, leaves: planning},
		},
	}
	kinds := appliedFactKinds(t)
	for _, kind := range kinds {
		if _, ok := moves[kind]; !ok {
			moves[kind] = []row{{name: "applied to the running tree", arrange: none, fact: zeroFact(t, kind)}}
		}
	}
	for kind := range moves {
		if !slices.Contains(kinds, kind) {
			t.Errorf("the table has a row for %s, which neither the workflow nor admission applies", kind)
		}
	}
	for _, kind := range kinds {
		for _, tc := range moves[kind] {
			t.Run(kind+"/"+tc.name, func(t *testing.T) {
				pool, admission, engine := seedFinishingTree(t)
				tc.arrange(t, pool, admission, engine)
				var before, kept, risen record.Issue
				if tc.leaves != "" {
					before = issue(t, pool, tc.leaves)
				}
				if tc.keeps != "" {
					kept = issue(t, pool, tc.keeps)
				}
				if tc.rises != "" {
					risen = issue(t, pool, tc.rises)
				}
				source := tc.source
				if source == "" {
					source = "api"
				}
				result, err := applyRankedFact(t, context.Background(), pool, source, "the-way-out", tc.fact, engine, admission)
				if err != nil {
					t.Fatalf("apply %s: %v", kind, err)
				}
				if tc.refused != "" && (result.Refusal == nil || result.Refusal.Code != tc.refused) {
					t.Fatalf("%s's refusal = %+v, want %s", kind, result.Refusal, tc.refused)
				}
				if tc.leaves != "" {
					after := issue(t, pool, tc.leaves)
					if at, _ := standsAt(after); at == stepPlaces[record.StandsAt(before)] && after.Generation == before.Generation {
						t.Fatalf("%s left %s in %s at generation %d, want it out of the step it stood in", kind, tc.leaves, record.StandsAt(after), after.Generation)
					}
				}
				if tc.rises != "" {
					if after := issue(t, pool, tc.rises); after.Generation <= risen.Generation {
						t.Fatalf("%s left %s in %s at generation %d, want a generation above %d", kind, tc.rises, after.Phase, after.Generation, risen.Generation)
					}
				}
				if tc.keeps != "" {
					after := issue(t, pool, tc.keeps)
					if record.StandsAt(after) != record.StandsAt(kept) || after.Generation != kept.Generation {
						t.Fatalf("%s moved %s from %s to %s, want it kept in the step it stood in", kind, tc.keeps, record.StandsAt(kept), record.StandsAt(after))
					}
					var open int
					if err := pool.QueryRow(context.Background(), `select count(*) from step_starts where issue = $1 and run = 'open'`, tc.keeps).Scan(&open); err != nil {
						t.Fatalf("read the open runs of %s: %v", tc.keeps, err)
					}
					if open != 1 {
						t.Fatalf("%s left %s with %d open runs, want the run of the step it stands in still open", kind, tc.keeps, open)
					}
					t.Logf("%s kept %s in %s with its run open", kind, tc.keeps, record.StandsAt(after))
					if tc.then != nil {
						inTx(t, pool, func(tx pgx.Tx) {
							pr, err := record.NewStore().PullRequestOnBranch(context.Background(), tx, tc.keeps, claim.IssueBranch(tc.keeps))
							if err != nil || pr == nil {
								t.Fatalf("read the pull request of %s = %v, %v", tc.keeps, pr, err)
							}
							tc.then(t, *pr)
						})
					}
				}
				assertNoRunOpenWhereItsIssueNoLongerStands(t, pool, kind+"/"+tc.name, fixedNow, tc.lingerClosed)
			})
		}
	}
	t.Run("a way out neither the workflow nor admission knows", func(t *testing.T) {
		pool, admission, engine := seedFinishingTree(t)
		if _, err := applyRankedFact(t, context.Background(), pool, "controller", "the-unknown-way-out", intake.ControllerTick{}, engine, admission, wayOut{}); err != nil {
			t.Fatalf("apply the unknown way out: %v", err)
		}
		if got := issue(t, pool, planning); got.Phase != phase.Done {
			t.Fatalf("the unknown way out left %s in %s, want it done", planning, got.Phase)
		}
		assertNoRunOpenWhereItsIssueNoLongerStands(t, pool, "the unknown way out", fixedNow, false)
	})
}

// zeroFact is the zero value of the fact type kind names, for a kind the table applies to the
// running tree as it is: it moves nothing of it, and the tree's runs must stay as they were.
func zeroFact(t *testing.T, kind string) intake.Fact {
	t.Helper()
	for _, fact := range []intake.Fact{
		intake.GateRegistered{}, intake.DispatchArtifact{}, intake.GateAboveDispatch{}, intake.GateRequestFound{},
		intake.CatchUpApplied{}, intake.DispatchAskOpened{}, intake.DispatchAskClosed{}, intake.DispatchAskReply{},
		intake.DispatchApprovalMoved{}, intake.DispatchAskRestored{}, intake.PullRequestOpened{},
		intake.PullRequestSynchronized{}, intake.Push{}, intake.BasePush{}, intake.PullRequestChecks{},
		intake.PullRequestMergeability{}, intake.PullRequestReview{}, intake.PullRequestClosed{}, intake.PullRequestDequeued{},
		intake.PullRequestReviewRequests{}, intake.PullRequestDraft{}, intake.PullRequestMergeStateUnread{},
		intake.MergeQueueReadDone{}, intake.PullRequestLinkReadDone{}, intake.PullRequestBranchReadDone{}, intake.StackedCarryReadDone{}, intake.PullRequestMissing{}, intake.ClaimLaunched{}, intake.ClaimReady{}, intake.ClaimFailed{},
		intake.SessionLost{}, intake.SessionStoreFault{}, intake.ClaimWriteRefused{}, intake.MemoryGuardKill{}, intake.VolumeNearFull{}, intake.RetryOrEscalate{},
		intake.RestartPhase{}, intake.SignOff{}, intake.DaemonBooted{}, intake.CutoverMergerRepair{}, intake.OwnersAcceptanceRepair{},
		intake.CheckReport{}, intake.CheckLookEnded{}, intake.CheckWakeDue{}, intake.CheckBound{}, intake.RetroReport{}, intake.RetroBoundEnded{},
		intake.ListenerWake{}, intake.PodBackstopDue{}, intake.WorkerSilent{}, intake.WorkerBackgroundStalled{},
		intake.ControllerTick{}, intake.SignalDeadline{}, intake.ChildAdoption{}, intake.DispatchConsumerPosition{}, intake.EntrySweep{},
		intake.LingerDeadline{}, intake.OwedPass{},
		// A role's agent taking its task: admission owes a pass for it and moves no phase.
		intake.TaskConfirmed{},
		intake.Handover{}, intake.CloseRoot{}, intake.ControllerMemoryGuardKill{}, intake.PendingBasisRead{},
		intake.BasisChangesRead{}, intake.ReparentRead{}, intake.TaskJoined{}, intake.CloseChecksRead{}, intake.MergeSnapshotRead{}, intake.DispatchResultChanged{},
		// A merge read's end with no answer names no issue here, so it moves nothing.
		intake.MergeUnread{},
		intake.ForwardMergeComputed{},
		// A role's report of a defect and the architect's withdrawal of one, which name no issue
		// here, so each is refused ISSUE_NOT_FOUND and moves nothing: neither call moves a phase.
		intake.DefectReport{}, intake.DefectWithdrawal{},
		// A declared wait that names no run, and the news and the due time of a wait no run of the
		// tree holds, so each moves nothing: a wait's news is read by the issue, the claim and the
		// wait it names (record.RunOfClaimWait), and its due time by the issue and the wait, which
		// the store refuses to read empty (record.RunOfWait).
		intake.WaitDeclared{}, intake.WaitNews{Issue: planning, ID: "no-such-wait"}, intake.WaitDue{Issue: planning, ID: "no-such-wait"},
	} {
		if name := factName(fact); name == kind {
			return fact
		}
	}
	t.Fatalf("the fact kind %s has no row in this test: add one that applies it to an issue that stands in a step", kind)
	return nil
}

// factName is the name of fact's type in package intake.
func factName(fact intake.Fact) string { return reflect.TypeOf(fact).Name() }
