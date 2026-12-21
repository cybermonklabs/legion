package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The launch fixtures use a root and one child.
const (
	startsRoot  = "LEGION-720"
	startsChild = "LEGION-721"
	startsDoc   = "artifact-720"
)

// Dispatch knows about a draft whose digest is still outstanding.
func startsNotStanding() dispatch.Approval {
	return dispatch.Approval{IssueKey: startsRoot, State: "approved", Version: new(3), LatestVersion: 5, DigestOwed: new(true),
		By: dispatch.Actor{Kind: "user", ID: "alice"}}
}

// standingDispatch supplies an approved document to design-news tests.
type standingDispatch struct {
	dispatch.Client
	t testing.TB
}

func (standingDispatch) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{State: "approved", DigestOwed: new(false), By: dispatch.Actor{Kind: "user", ID: "alice"}}, nil
}

func (d standingDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "standingDispatch", key, id)
}

// startsDispatch records approval reads so a launch cannot silently keep consulting Dispatch.
type startsDispatch struct {
	dispatch.Client
	mu     sync.Mutex
	read   int
	answer func(ctx context.Context, artifactID string) (dispatch.Approval, error)
	t      testing.TB
}

func (d *startsDispatch) Approval(ctx context.Context, artifactID string) (dispatch.Approval, error) {
	d.mu.Lock()
	d.read++
	answer := d.answer
	d.mu.Unlock()
	return answer(ctx, artifactID)
}

func (d *startsDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "startsDispatch", key, id)
}

// reads is how many approval reads the fake has answered.
func (d *startsDispatch) reads() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.read
}

func (d *startsDispatch) answers(approval dispatch.Approval) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.answer = func(context.Context, string) (dispatch.Approval, error) { return approval, nil }
}

type startsRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	records record.Store
	client  *startsDispatch
	runner  *outbox
	rt      *fake.Runtime
	clock   time.Time
}

func newStartsRig(t *testing.T, steps []record.DesignStep, gate *record.DesignGate) *startsRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	r := &startsRig{t: t, ctx: context.Background(), pool: pool, records: records, client: &startsDispatch{}, rt: rt,
		clock: time.Now().UTC()}
	r.runner = &outbox{log: quietLogger(), dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, dispatch: r.client,
		trees: outboxTreeStore(t, pool, startsRoot), tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), gatedSteps: steps, notices: &holderPublisher{},
		now: func() time.Time { return r.clock },
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return r.clock },
	}
	parent := startsRoot
	for _, issue := range []record.Issue{
		{Key: startsRoot, Tree: startsRoot, Rank: "U"},
		{Key: startsChild, Tree: startsRoot, Parent: &parent, Rank: "V"},
	} {
		issue.Repo, issue.DefaultBranch, issue.GitHubRepo, issue.Project = "acme/widgets", "main", "acme/widgets", "LEGION"
		issue.Title, issue.Phase, issue.Generation, issue.Status = issue.Key, phase.Planning, 1, "in_progress"
		putOutboxIssue(t, pool, records, issue)
	}
	if gate != nil {
		putOutboxGate(t, pool, records, *gate)
	}
	// The holders took version 4, so a merger's start is owed no news.
	putOutboxTold(t, pool, records, startsRoot, map[record.DesignStep]int{record.DesignStepSpec: 4})
	return r
}

func startsGate() *record.DesignGate {
	return &record.DesignGate{Issue: startsRoot, Step: record.DesignStepSpec, ArtifactID: startsDoc, LatestVersion: 4, ApprovedVersion: new(4),
		ApprovedMark: record.EventMark{Seq: 7, At: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}}
}

func closedGate() *record.DesignGate {
	gate := startsGate()
	gate.LatestVersion = 5
	return gate
}

func (r *startsRig) moves(key string, at phase.Phase, role claim.Role, from phase.Phase) {
	r.t.Helper()
	issue := *readIssue(r.t, r.pool, key)
	issue.Phase = at
	putOutboxIssue(r.t, r.pool, r.records, issue)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role}); err != nil {
			return err
		}
		_, err := recordtest.SeedEntry(ctx, tx, r.records, key, role, record.RunEntry{Entry: 1, Task: "Work it.", From: from}, r.clock)
		return err
	}); err != nil {
		r.t.Fatalf("record the %s row of %s: %v", role, key, err)
	}
}

func phaseStart(role claim.Role, at phase.Phase) record.SuperviseRequest {
	return record.SuperviseRequest{Op: "start", Tree: startsRoot, Role: role, Generation: 1, Phase: at, Entry: 1, Task: "Work it."}
}

func (r *startsRig) firstPhase(key string) record.SuperviseRequest {
	r.moves(key, phase.Planning, claim.RolePlanner, phase.Admitted)
	return phaseStart(claim.RolePlanner, phase.Planning)
}

func (r *startsRig) merger() record.SuperviseRequest {
	issue := *readIssue(r.t, r.pool, startsRoot)
	issue.Phase, issue.Status = phase.Merging, "retro"
	putOutboxIssue(r.t, r.pool, r.records, issue)
	return record.SuperviseRequest{Op: "start", Tree: startsRoot, Role: claim.RoleMerger, Generation: 1, Phase: phase.Merging, Task: "Merge it."}
}

func (r *startsRig) execute(key string, start record.SuperviseRequest) error {
	r.t.Helper()
	return r.runner.execute(r.ctx, mustOutboxRow(r.t, key, start, r.clock))
}

func (r *startsRig) spawns() int { return len(r.rt.CallsOf("Spawn")) }

// releasedMergerOf creates the merger's claim on issue as an idle release left it: suspended with
// the source `released`, its session intact, and nothing but a wake to bring its pod back. The
// claim's row goes into trees too, the store the runner reads, as a daemon's supervisor writes the
// row of every claim it holds (supervisor.Create, store.Store.AdmitClaim): a delivery wake takes
// nothing for a claim the record holds no row of (store.Store.TakeDeliveryWake), and the rig's
// supervisor writes its claims to a store of its own (outboxClaimStore).
func releasedMergerOf(t *testing.T, sup *supervisor, trees *store.Store, issue string) *supervise.Machine {
	t.Helper()
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleMerger),
		Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleMerger, Generation: 1, ServingGeneration: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
		Session: "ses-merger", SessionFile: t.TempDir() + "/session.jsonl"}, "")
	if err != nil {
		t.Fatalf("create the released merger's claim on %s: %v", issue, err)
	}
	if held := machine.Claim(); !held.Released() {
		t.Fatalf("the merger of %s is %s by %s, want it released", issue, held.State, held.SuspendedBy)
	}
	if err := trees.PutClaim(context.Background(), machine.Claim()); err != nil {
		t.Fatalf("record the released merger's claim on %s: %v", issue, err)
	}
	return machine
}

func (r *startsRig) recordWorkStart(key string) {
	r.t.Helper()
	seedDesignReport(r.t, r.pool, key, 1)
}

func TestTheFirstWorkerNeedsNoLegacyRegistrationWhereApprovalIsOff(t *testing.T) {
	t.Parallel()
	r := newStartsRig(t, nil, nil)
	r.client.answers(startsNotStanding())
	r.recordWorkStart(startsRoot)
	start := r.firstPhase(startsChild)
	if err := r.execute(startsChild, start); !errors.Is(err, wait.ErrWaiting) || r.spawns() != 0 {
		t.Fatalf("launch with only the root's design report: %v, spawns: %d; want a wait and no spawn", err, r.spawns())
	}
	r.recordWorkStart(startsChild)
	if err := r.execute(startsChild, start); err != nil || r.spawns() != 1 {
		t.Fatalf("launch with approved design not required: %v, spawns: %d", err, r.spawns())
	}
	if r.client.reads() != 0 {
		t.Fatalf("approval off, but the worker launch read approval %d times", r.client.reads())
	}
}
