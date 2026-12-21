package admit

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The tree a linger hands a child of over in these tests (dispatch://INFRA-3320, R2 and R8): the
// old root LEGION-208, done with its linger ended, whose spec step rests on the approval of
// LEGION-100, the ancestor, and LEGION-209, the child the hand-over makes a root of its own.
const (
	carryRoot     = "LEGION-208"
	carryChild    = "LEGION-209"
	carryAncestor = "LEGION-100"
	carryRootDoc  = "artifact-208"
	carryBasisDoc = "artifact-100"
)

// carryRegisteredAt is the daemon's own time of the old root's registration on the basis.
var carryRegisteredAt = time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)

// carryBasis is a person's approval of version 3 of LEGION-100's primary document, as the old
// root's registration recorded it.
func carryBasis() record.GateBasis {
	return record.GateBasis{Issue: carryAncestor, ArtifactID: carryBasisDoc, Version: 3,
		Approval: record.EventMark{Seq: 40, At: time.Date(2026, 9, 22, 10, 0, 0, 0, time.UTC)}, Approver: "user:alice",
		Serves: []string{"dispatch://LEGION-100/spec#b-r1@v3"}, Reason: "LEGION-208 delivers r1 of LEGION-100.",
		Session: "session-architect", RegisteredAt: carryRegisteredAt}
}

// carriedOnBasis is the old root's spec step open at version 4 on carryBasis, keeping apart the
// person's approval of version 2 of its own document.
func carriedOnBasis() record.DesignGate {
	return record.OpenOnBasis(record.DesignGate{Issue: carryRoot, ArtifactID: carryRootDoc, LatestVersion: 4,
		ApprovedVersion: new(2), ApprovedMark: record.EventMark{Seq: 9, At: time.Date(2026, 9, 20, 0, 0, 0, 0, time.UTC)}}, carryBasis())
}

// seedCarry records the old root done with its linger ended, with the view fact its own spec
// registration wrote, its child mid-merge in its tree with the hand-over fence that the linger's
// expiry wrote, each of gates as a row of the old root, and the ancestor as seed records it.
func seedCarry(t *testing.T, pool *pgxpool.Pool, ancestor func(context.Context, pgx.Tx, *record.Postgres) error, gates ...record.DesignGate) {
	t.Helper()
	// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
	until := fixedNow.Add(-time.Hour)
	parent := carryRoot
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		puts := []error{
			seedPut(ctx, tx, records, record.Issue{Key: carryRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: carryRoot, Project: testProject, Title: carryRoot, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until,
				ViewOf: carryAncestor}),
			seedPut(ctx, tx, records, record.Issue{Key: carryChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: carryRoot, Project: testProject, Title: carryChild, Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "retro",
				Rank: "B", LastDispatchSeq: 1}),
			records.PutPullRequest(ctx, tx, record.PullRequest{Issue: carryChild, Repo: "acme/widgets", Number: 42, Branch: "legion/" + carryChild,
				HeadSHA: "head-42", Generation: 1, State: record.PullRequestOpen}),
			records.PutHandover(ctx, tx, record.Handover{Issue: carryChild, Tree: carryRoot, Generation: 1}),
		}
		for _, gate := range gates {
			puts = append(puts, records.PutGate(ctx, tx, gate))
		}
		if ancestor != nil {
			puts = append(puts, ancestor(ctx, tx, records))
		}
		for _, put := range puts {
			if put != nil {
				t.Fatalf("seed the lingering tree: %v", put)
			}
		}
	})
}

// handOver applies the daemon's own todo of the child, which the linger's hand-over writes, and
// fails the test unless the child became a root of its own at generation 2.
func handOver(t *testing.T, pool *pgxpool.Pool, admission *Admission) {
	t.Helper()
	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: carryChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: carryChild, Parent: carryRoot, Rank: "B", HandedOver: true, DaemonActor: true}, admission.engine)
	if got := issue(t, pool, carryChild); got.Tree != carryChild || got.Generation != 2 {
		t.Fatalf("the handed-over child = %#v, want its own tree at generation 2", got)
	}
}

// A carried hand-over moves all checks of its run, including a recorded pass and a closed
// not_run that still holds the close. A generation-zero check belongs to no carried run.
func TestACarriedHandOverKeepsItsOpenProductionChecksInTheClose(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	opened := fixedNow.Add(-time.Minute).Truncate(time.Microsecond)
	merge := record.Merge{Number: 42, SHA: "carried-merge", Base: "main", Repo: "acme/widgets", MergedAt: opened}
	seedCarry(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		issue, err := records.Issue(ctx, tx, carryChild)
		if err != nil {
			return err
		}
		issue.Status = "testing"
		if err := seedIssueAt(ctx, tx, records, *issue, phase.Verifying); err != nil {
			return err
		}
		if _, err := records.PutMergeSnapshot(ctx, tx, carryChild, merge); err != nil {
			return err
		}
		for i, generation := range []uint64{1, 1, 1, 0, 1} {
			check := record.ProductionCheck{Issue: carryChild, Project: testProject, Tree: carryRoot, Generation: generation,
				Repo: merge.Repo, Number: merge.Number + i, MergeSHA: merge.SHA, Role: claim.RoleTester,
				OpenedAt: opened.Add(time.Duration(i) * time.Second), BoundAt: opened.Add(time.Hour), Looks: 1, LookOpen: true}
			if i != 0 {
				check.MergeSHA = "earlier-merge"
			}
			if i == 2 {
				check.ClosedAt, check.Outcome, check.LookOpen = &opened, record.CheckRecorded, false
			}
			if i == 4 {
				check.ClosedAt, check.Outcome, check.LookOpen = &opened, record.CheckNotRun, false
			}
			if err := records.PutProductionCheck(ctx, tx, check); err != nil {
				return err
			}
		}
		return nil
	})
	handOver(t, pool, admission)
	admitted := issue(t, pool, carryChild)
	if admitted.Phase != phase.Verifying || admitted.Merge.SHA != merge.SHA {
		t.Fatalf("carried issue = %+v, want to retain verifying and its merge", admitted)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := t.Context(), record.NewStore()
		checks, err := records.ProductionChecksOf(ctx, tx, carryChild, admitted.Generation)
		if err != nil {
			t.Fatal(err)
		}
		if len(checks) != 4 || !checks[0].OpenedAt.Equal(opened) || checks[0].Tree != carryChild || checks[1].Tree != carryChild {
			t.Fatalf("checks of the carried generation = %+v, want all four checks in the new tree", checks)
		}
		for _, c := range checks[:2] {
			if !c.Open() || !c.LookOpen || c.Looks != 1 {
				t.Fatalf("carried check = %+v, want look 1 still open", c)
			}
		}
		facts := record.CloseFacts{Merge: admitted.Merge, Generation: admitted.Generation, Production: checks, ProductionOn: true}
		wait := record.CloseWaitOf(facts)
		if wait.Production != record.ProductionOpen {
			t.Fatalf("production term = %q, want the carried checks to hold the close", wait.Production)
		}
		for i, outcome := range map[int]record.CheckOutcome{2: record.CheckRecorded, 4: record.CheckNotRun} {
			closed, err := records.ProductionCheckAt(ctx, tx, carryChild, opened.Add(time.Duration(i)*time.Second))
			if err != nil || closed == nil || closed.Generation != admitted.Generation || closed.Outcome != outcome || closed.Tree != carryChild {
				t.Fatalf("closed check at opening %d = %+v, %v, want %s in the carried generation", i, closed, err, outcome)
			}
		}
		for i := range facts.Production[:2] {
			facts.Production[i].ClosedAt, facts.Production[i].Outcome = &opened, record.CheckRecorded
		}
		if wait := record.CloseWaitOf(facts); wait.Production != record.ProductionNotRun {
			t.Fatalf("production term after both open checks pass = %q, want the carried not_run to hold", wait.Production)
		}
		facts.Production[3].Outcome = record.CheckRecorded
		if wait := record.CloseWaitOf(facts); wait.Production != "" {
			t.Fatalf("production term after the carried not_run also passes = %q, want no production hold", wait.Production)
		}
		legacy, err := records.ProductionCheckAt(ctx, tx, carryChild, opened.Add(3*time.Second))
		if err != nil || legacy == nil || legacy.Generation != 0 || legacy.Tree != carryRoot {
			t.Fatalf("unbound legacy check = %+v, %v, want it unchanged", legacy, err)
		}
	})
}

// mirrorAncestor records what Dispatch last showed of the ancestor in the daemon's mirror.
func mirrorAncestor(status string) func(context.Context, pgx.Tx, *record.Postgres) error {
	return func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutDispatchIssue(ctx, tx, record.DispatchReading{Key: carryAncestor, Project: testProject, Seq: 5,
			Status: record.Carry(status), Parent: record.Carry(""), Blockers: record.Carry[[]string](nil)})
	}
}

// recordAncestor records the ancestor as the root of a tree of its own standing in at, as the
// daemon writes Dispatch's status for that phase, and mirrors that status.
func recordAncestor(at phase.Phase, status string) func(context.Context, pgx.Tx, *record.Postgres) error {
	return func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := seedPut(ctx, tx, records, record.Issue{Key: carryAncestor, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Tree: carryAncestor, Project: testProject, Title: carryAncestor, Phase: at, Generation: 1, Status: status, DispatchStatus: status,
			Rank: "A", HandedOver: true, LastDispatchSeq: 5}); err != nil {
			return err
		}
		return mirrorAncestor(status)(ctx, tx, records)
	}
}

// childGates is every gate the child holds after the carry, by step.
func childGates(t *testing.T, pool *pgxpool.Pool) map[record.DesignStep]record.DesignGate {
	t.Helper()
	var gates map[record.DesignStep]record.DesignGate
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if gates, err = record.NewStore().GatesOf(context.Background(), tx, carryChild); err != nil {
			t.Fatalf("read the child's gates: %v", err)
		}
	})
	return gates
}

type carryState struct{}

func (carryState) State(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	state, err := projection.Project(ctx, projection.Inputs{Tx: tx, Store: record.NewStore(), Project: testProject, Now: fixedNow})
	return state, nil, err
}

// Record is the state's record of one issue, answered as State answers the whole state.
func (s carryState) Record(ctx context.Context, tx pgx.Tx, _ string, _ *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	return s.State(ctx, tx)
}

func (carryState) ObservedState(ctx context.Context, tx pgx.Tx) (api.State, []supervise.Claim, error) {
	observed, err := projection.Observe(ctx, projection.ObservedInputs{Tx: tx, Store: record.NewStore(), Project: testProject, Now: fixedNow})
	return observed, nil, err
}

// Claim answers no claim: the state this source answers holds none.
func (carryState) Claim(context.Context, pgx.Tx, claim.Token) (supervise.Claim, bool, error) {
	return supervise.Claim{}, false, nil
}

func assertNoServedGates(t *testing.T, pool *pgxpool.Pool, steps []record.DesignStep) {
	t.Helper()
	const operator = "operator-bearer-for-admit-tests"
	handler := api.NewServer("127.0.0.1", 8437, api.Options{Steps: steps, State: carryState{}, StateTransactions: pool, OperatorToken: operator}).Handler
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/legion/v1/state", nil)
	request.Header.Set("Authorization", "Bearer "+operator)
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("state = %d, want 200; body %s", recorder.Code, recorder.Body)
	}
	var state struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &state); err != nil {
		t.Fatalf("decode the state %s: %v", recorder.Body, err)
	}
	child, listed := state.Issues[carryChild]
	if !listed {
		t.Fatalf("the state is missing %s: %s", carryChild, recorder.Body)
	}
	for _, field := range []string{"designGate", "gatedSteps"} {
		if value, present := child[field]; present {
			t.Errorf("the state serves %s's historical %s: %s", carryChild, field, value)
		}
	}
}

// The new tree resumes its own work without acquiring the ancestor's approval or the old root's documents.
func TestAHandOverResumesTheMergerWithoutCopyingTheAncestorBasis(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		ancestor func(context.Context, pgx.Tx, *record.Postgres) error
	}{
		{name: "the ancestor implements in a tree of its own", ancestor: recordAncestor(phase.Implementing, "in_progress")},
		{name: "the ancestor is in no tree the daemon records", ancestor: mirrorAncestor("in_progress")},
		{name: "the daemon knows nothing of the ancestor"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			old := carriedOnBasis()
			seedCarry(t, pool, tc.ancestor, old)

			handOver(t, pool, admission)

			if gates := childGates(t, pool); len(gates) != 0 {
				t.Fatalf("the replacement root's legacy gates = %#v, want none", gates)
			}
			if gate := storedGate(t, pool, carryRoot); gate == nil || !gate.OnBasis() || gate.Basis.Issue != carryAncestor ||
				gate.ApprovedVersion == nil || *gate.ApprovedVersion != 4 {
				t.Fatalf("the old root's legacy gate = %#v, want its basis and approved version left intact", gate)
			}
			assertNoServedGates(t, pool, admission.engine.GatedSteps())
			inTx(t, pool, func(tx pgx.Tx) {
				handed, err := record.NewStore().HandedOverRoot(context.Background(), tx, carryChild)
				if err != nil || handed == nil || handed.Generation != 2 || handed.GateCarried {
					t.Fatalf("the handed-over root = %#v, %v; want generation 2 without a copied gate", handed, err)
				}
			})

			if got := issue(t, pool, carryChild).ViewOf; got != "" {
				t.Fatalf("the child's view fact = %q, want none: the old root's view fact is of its own documents", got)
			}
			var mergerTasks []string
			for _, start := range startsOf(t, pool, carryChild) {
				if start.role == claim.RoleMerger {
					mergerTasks = append(mergerTasks, start.task)
				}
			}
			// The carried pull request #42 is the merger's own task's, which a resume names, and the
			// carry writes no view sentence, so the task names no ancestor.
			want := "Working copy: branch legion/" + carryChild + ".\nContinue " + carryChild + ". Issue: " + carryChild + ". Phase: merging. Pull request: acme/widgets#42. Resume the existing phase work."
			if len(mergerTasks) != 1 || mergerTasks[0] != want || strings.Contains(mergerTasks[0], carryAncestor) {
				t.Fatalf("the carried merger's tasks = %q, want one resuming merging that names no %s: %q", mergerTasks, carryAncestor, want)
			}
		})
	}
}
