package daemon

import (
	"context"
	"encoding/json"
	"math/big"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A waiter held at the flow limit before the boot's rename pass moves its repository onto the new
// name is still the same hold at the next pass: state serves the first hold's time, and the history
// keeps its one first-hold entry under the old name.
func TestFlowRenameKeepsTheFirstHoldOfAWaiterHeldAcrossIt(t *testing.T) {
	t.Parallel()
	const project, root, waiter = "LEGION", "LEGION-701", "LEGION-702"
	ctx := pg.InClass(t.Context(), pg.ClassFacts)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	first := time.Date(2026, 11, 12, 9, 30, 0, 0, time.UTC)
	var clock atomic.Pointer[time.Time]
	clock.Store(&first)
	now := func() time.Time { return *clock.Load() }
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: servedRepositories{renameFrom: "main", renameTo: "main"},
		RepositoryRenames: transferredLegion, Steps: config.DesignGateOff.Steps(), Clock: now}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 8, project, quietLogger())
	admission.UseClock(now)
	github := newTransferredGitHub(t)
	var logged syncBuffer
	w := renameRuntime(t, pool, github.apps, github.url, &logged)
	w.defaultBranches = newDefaultBranches(github.apps, w.repositories, github.url, defaultBranchTTL, time.Now)
	targets := flowTargetHours(config.Config{Project: project, RepositoryRenames: transferredLegion,
		Projects: map[string]config.Project{project: {FlowTargetHours: map[string]*big.Rat{renameFrom: big.NewRat(24, 1)}}}})
	admission.UseFlowTargets(targets, w.flowReadingReasons)

	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		running := record.Issue{Key: root, Tree: root, Project: project, Title: "root", Phase: phase.Implementing, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
			Repo: renameFrom, DefaultBranch: "main", GitHubRepo: renameFrom}
		if _, err := seedIssueAt(ctx, tx, records, running, phase.Implementing); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: root, Index: 0, AdmittedAt: first}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, project, root)
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into flow_runs (project, issue, began_at, began_by) values ($1, $2, $3, 'admission')`,
			project, root, first.Add(-time.Hour)); err != nil {
			return err
		}
		return recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: waiter, Tree: waiter, Project: project, Title: "waiter",
			Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true, LastDispatchSeq: 1,
			Repo: renameFrom, GitHubRepo: renameFrom, DefaultBranch: "main"})
	}); err != nil {
		t.Fatal(err)
	}
	seedFixtureRank(t, pool, project, nil, []string{waiter}, nil)
	pass := func(id string) {
		t.Helper()
		if _, err := intake.ApplyFact(ctx, pool, "flow-test", id, intake.ProjectResumed{}, engine, admission); err != nil {
			t.Fatal(err)
		}
	}
	state := &stateRig{pool: pool, records: record.NewStore()}
	state.records.PublishState(stateTestRun, nil)
	state.serveState(t, source{runtime: "tmux", admissionCap: 8, startedAt: first, now: now,
		flowReasons: w.flowReadingReasons, flowTargets: targets, stateRun: stateTestRun})
	holds := func() []servedFlowReadEntry {
		t.Helper()
		var holds []servedFlowReadEntry
		for _, entry := range servedFlowEntriesByIssue(t, state)[waiter] {
			if entry.Kind == "hold" {
				holds = append(holds, entry)
			}
		}
		return holds
	}
	wantFirst := servedFlowEntry{Kind: "hold", Issue: waiter, Repo: renameFrom, InFlight: 1, TargetHours: "24", Limit: "1"}

	pass("before-rename")
	if since := servedFlowSince(t, state, renameFrom); since == nil || !since.Equal(first) {
		t.Fatalf("before the rename: %s's hold since %v, want %s: the assertions below would prove nothing", renameFrom, since, first)
	}
	if got := holds(); len(got) != 1 || got[0].servedFlowEntry != wantFirst || !got[0].At.Equal(first) {
		t.Fatalf("before the rename: %s's hold entries %+v, want one %+v at %s: the assertions below would prove nothing", waiter, got, wantFirst, first)
	}

	w.renameAtBoot(t.Context(), fake.NewRuntime())
	if names := storedRepositoryNames(t, pool, waiter); !namedAll(names, renameTo) {
		t.Fatalf("after the rename pass: %s's stored names %v, want each on %s\n%s", waiter, names, renameTo, logged.String())
	}
	later := first.Add(10 * time.Minute)
	clock.Store(&later)
	pass("after-rename")

	if started := flowCorrectionStart(t, pool, waiter); started != 0 {
		t.Fatalf("after the rename: %s started as run %d, want it still held at %s's flow limit of one", waiter, started, renameTo)
	}
	if since := servedFlowSince(t, state, renameTo); since == nil || !since.Equal(first) {
		t.Errorf("after the rename: %s's hold since %v, want %s, the first hold of the hold the rename did not interrupt", renameTo, since, first)
	}
	if got := holds(); len(got) != 1 || got[0].servedFlowEntry != wantFirst || !got[0].At.Equal(first) {
		t.Errorf("after the rename: %s's hold entries %+v, want only the first, %+v at %s: the rename did not interrupt the hold", waiter, got, wantFirst, first)
	}
}

func servedFlowSince(t *testing.T, state *stateRig, repo string) *time.Time {
	t.Helper()
	var served struct {
		Admission struct {
			Flow struct {
				Repositories []struct {
					Repo    string     `json:"repo"`
					Holding bool       `json:"holding"`
					Since   *time.Time `json:"since"`
				} `json:"repositories"`
			} `json:"flow"`
		} `json:"admission"`
	}
	body := state.getState(t)
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode legion state --json %s: %v", body, err)
	}
	for _, reading := range served.Admission.Flow.Repositories {
		if reading.Repo == repo {
			if !reading.Holding {
				t.Fatalf("%s's reading in legion state --json is not holding: %s", repo, body)
			}
			return reading.Since
		}
	}
	t.Fatalf("legion state --json has no reading of %s: %s", repo, body)
	return nil
}
