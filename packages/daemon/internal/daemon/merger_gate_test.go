package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/wait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestTheMergersStartWaitsWhileItsTreesDesignGateIsClosed(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "a reviewed root", Phase: phase.Merging, Generation: 1, Status: "retro"}
	putOutboxIssue(t, pool, records, issue)
	approved := 3
	putOutboxGate(t, pool, records, record.DesignGate{Issue: issue.Key, ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: &approved})
	putOutboxTold(t, pool, records, issue.Key, map[record.DesignStep]int{record.DesignStepSpec: 3})
	putOutboxChanges(t, pool, records, record.VersionPair{ArtifactID: "artifact-208", From: 3, To: 4})
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, dispatch: standingDispatch{},
		trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		gatedSteps: config.DesignGateRootIssues.Steps(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleMerger,
		Generation: issue.Generation, Phase: phase.Merging, Task: "Merge it."}, time.Now())

	err := runner.execute(context.Background(), row)
	if !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the merger's start under a closed gate = %v, want it held (wait.ErrWaiting)", err)
	}
	if spawns := len(runtime.CallsOf("Spawn")); spawns != 0 {
		t.Fatalf("the runtime spawned %d sessions while the gate was closed, want none", spawns)
	}

	approvedNow := 4
	putOutboxGate(t, pool, records, record.DesignGate{Issue: issue.Key, ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: &approvedNow})

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the merger's start once the gate opened = %v, want it run", err)
	}
	if spawns := len(runtime.CallsOf("Spawn")); spawns != 1 {
		t.Fatalf("the runtime spawned %d sessions once the gate opened, want the merger's one", spawns)
	}
}

func TestTheMergersStartRunsOnceItsStepOpensOnABasis(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "a root that is a view", Phase: phase.Merging, Generation: 1, Status: "retro"}
	putOutboxIssue(t, pool, records, issue)
	personal := 3
	closed := record.DesignGate{Issue: issue.Key, Step: record.DesignStepSpec, ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: &personal,
		ApprovedMark: record.EventMark{Seq: 7, At: time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)}}
	putOutboxGate(t, pool, records, closed)
	putOutboxTold(t, pool, records, issue.Key, map[record.DesignStep]int{record.DesignStepSpec: 3})
	putOutboxChanges(t, pool, records, record.VersionPair{ArtifactID: "artifact-208", From: 3, To: 4})
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup,
		trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		gatedSteps: config.DesignGateRootIssues.Steps(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleMerger,
		Generation: issue.Generation, Phase: phase.Merging, Task: "Merge it."}, time.Now())

	if err := runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the merger's start under the closed step = %v, want it held (wait.ErrWaiting)", err)
	}
	if spawns := len(runtime.CallsOf("Spawn")); spawns != 0 {
		t.Fatalf("the runtime spawned %d sessions while the step was closed, want none", spawns)
	}

	opened := record.OpenOnBasis(closed, record.GateBasis{Issue: "LEGION-100", ArtifactID: "artifact-100", Version: 5,
		Approval: record.EventMark{Seq: 40, At: time.Date(2026, 11, 14, 9, 0, 0, 0, time.UTC)}, Approver: "user:alice",
		Serves: []string{"dispatch://LEGION-100/spec#b-p2@v5"}, Reason: "The checks serve P2.", Session: "ses-architect",
		RegisteredAt: time.Date(2026, 11, 14, 10, 0, 0, 0, time.UTC)})
	if !opened.OnBasis() || !record.GateOpen(opened) {
		t.Fatalf("the step the basis opened = %+v, want it open on the basis", opened)
	}
	putOutboxGate(t, pool, records, opened)

	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the merger's start once the step opened on the basis = %v, want it run", err)
	}
	if spawns := len(runtime.CallsOf("Spawn")); spawns != 1 {
		t.Fatalf("the runtime spawned %d sessions once the step opened on the basis, want the merger's one", spawns)
	}
}

func TestTheMergersStartWaitsWhileItsTreesRegisteredVerificationDocumentIsClosed(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "a reviewed root", Phase: phase.Merging, Generation: 1, Status: "retro"}
	putOutboxIssue(t, pool, records, issue)
	putOutboxGate(t, pool, records, record.DesignGate{Issue: issue.Key, Step: record.DesignStepSpec, ArtifactID: "artifact-208",
		LatestVersion: 4, ApprovedVersion: new(4)})
	putOutboxGate(t, pool, records, record.DesignGate{Issue: issue.Key, Step: record.DesignStepCriteria, ArtifactID: "artifact-208-verification",
		LatestVersion: 2, ApprovedVersion: new(1)})
	putOutboxTold(t, pool, records, issue.Key, map[record.DesignStep]int{record.DesignStepSpec: 4, record.DesignStepCriteria: 1})
	putOutboxChanges(t, pool, records, record.VersionPair{ArtifactID: "artifact-208-verification", From: 1, To: 2})
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, dispatch: standingDispatch{},
		trees: outboxTreeStore(t, pool, issue.Tree), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		gatedSteps: config.DesignGateRootIssues.Steps(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleMerger,
		Generation: issue.Generation, Phase: phase.Merging, Task: "Merge it."}, time.Now())

	if err := runner.execute(context.Background(), row); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the merger's start under a closed Verification document = %v, want it held (wait.ErrWaiting)", err)
	}
	if spawns := len(runtime.CallsOf("Spawn")); spawns != 0 {
		t.Fatalf("the runtime spawned %d sessions while the Verification document was closed, want none", spawns)
	}

	putOutboxGate(t, pool, records, record.DesignGate{Issue: issue.Key, Step: record.DesignStepCriteria, ArtifactID: "artifact-208-verification",
		LatestVersion: 2, ApprovedVersion: new(2)})
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the merger's start once the Verification document is approved = %v, want it run", err)
	}
	if spawns := len(runtime.CallsOf("Spawn")); spawns != 1 {
		t.Fatalf("the runtime spawned %d sessions once the Verification document was approved, want the merger's one", spawns)
	}
}

func putOutboxGate(t *testing.T, pool *store.Pool, records record.Store, gate record.DesignGate) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGate(context.Background(), tx, gate)
	}); err != nil {
		t.Fatalf("put the design gate of %s: %v", gate.Issue, err)
	}
}

func putOutboxTold(t *testing.T, pool *store.Pool, records record.Store, issue string, versions map[record.DesignStep]int) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.RaiseTold(context.Background(), tx, issue, record.AudienceHolder, "", raisedTo(versions), time.Now().UTC())
	}); err != nil {
		t.Fatalf("record what %s's holder took: %v", issue, err)
	}
}

func putOutboxChanges(t *testing.T, pool *store.Pool, records record.Store, pair record.VersionPair) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutDesignChanges(context.Background(), tx, record.DesignChanges{VersionPair: pair, State: record.DesignChangesRead,
			Sections: []record.SectionChange{{Heading: "Design", Change: "changed"}}, ReadAt: time.Now().UTC()})
	}); err != nil {
		t.Fatalf("record the change set of %+v: %v", pair, err)
	}
}
