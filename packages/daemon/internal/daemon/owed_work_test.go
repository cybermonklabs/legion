package daemon

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// endFromOutside reports m's process gone with a pod something outside it ended
// (runtime.PodEndNotOurs), and waits for every decision it starts.
func endFromOutside(t *testing.T, m *supervise.Machine) runtime.Locator {
	t.Helper()
	ended := m.Claim().Locator
	if ended == nil {
		t.Fatalf("%s records no process to end", m.Claim().Token)
	}
	if err := m.Handle(context.Background(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended, Kind: runtime.Gone, At: time.Now(), EndReading: runtime.PodEndNotOurs,
	}}); err != nil {
		t.Fatalf("end the process of %s from outside its pod: %v", m.Claim().Token, err)
	}
	m.Wait()
	return *ended
}

// The acceptance case of the controller rule: an agent killed on an open step is restarted, through
// the daemon's own answer of whether a claim owes work (workflowRuntime.owesWork, as daemon.go wires
// Deps.OwesWork), over the issue's record. A worker whose pod went in a turn of its step's task is
// relaunched on its session and sent that task again; one whose pod went while it waited idle on
// its open step is relaunched too, and so is one that had declared a wait there; and an agent of the
// issue that has no open step and holds no task is not relaunched: its process is let go with its
// session kept, as the daemon's own suspension. A daemon that relaunched every claim of a pod
// relaunches the last too.
func TestAnAgentKilledOnAnOpenStepIsRelaunchedAndGetsItsTask(t *testing.T) {
	t.Parallel()
	rig := func(t *testing.T) *workingCopyRig {
		r := newWorkingCopyRig(t, "kubernetes")
		r.sup.deps.OwesWork = r.workflow.owesWork
		r.launch()
		r.run(r.start("acme/widgets"))
		return r
	}
	relaunched := func(t *testing.T, r *workingCopyRig, ended runtime.Locator) {
		t.Helper()
		if loc := r.machine().Claim().Locator; loc == nil || loc.Incarnation == ended.Incarnation {
			t.Fatalf("the implementer records the process %+v after its pod went, want a relaunch", loc)
		}
		readyClaimOf(t, r.sup, r.token, claim.RoleImplementer)
		r.wait()
	}

	t.Run("in a turn of its task", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		r.prompt(1)
		if err := r.machine().Handle(r.ctx, supervise.StreamTurnStart{Claim: r.token}); err != nil {
			t.Fatal(err)
		}

		relaunched(t, r, endFromOutside(t, r.machine()))

		if again := r.prompt(2); !strings.Contains(again, workingCopyOwnersLine) {
			t.Fatalf("the relaunched implementer was sent %q, want its task again", again)
		}
	})

	idle := func(t *testing.T, r *workingCopyRig) {
		t.Helper()
		sent := r.machine().Claim().Pending
		if sent == nil {
			t.Fatal("the implementer holds no task: the case's own premise")
		}
		for _, ev := range []supervise.Event{
			supervise.StreamTurnStart{Claim: r.token},
			supervise.StreamTurnEnd{Claim: r.token},
			supervise.StreamPromptResult{Claim: r.token, DeliveryID: sent.ID, AgentInvoked: true},
		} {
			if err := r.machine().Handle(r.ctx, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
		if c := r.machine().Claim(); c.State != supervise.StateIdle || c.Pending != nil {
			t.Fatalf("the implementer is %s holding %+v, want idle holding no task: the case's own premise", c.State, c.Pending)
		}
	}

	t.Run("idle on its open step", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		idle(t, r)

		relaunched(t, r, endFromOutside(t, r.machine()))
	})

	// The news that ends a wait comes only from the waiting agent's own session, so a stopped agent
	// would wait out its wake time, up to a day, with its step open.
	t.Run("waiting on its open step", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		idle(t, r)
		c := r.machine().Claim()
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			run, found, err := r.records.RunOfClaim(ctx, tx, workingCopyIssue, 1, r.token)
			if err != nil || !found {
				return fmt.Errorf("the implementer's run: found %t, %w", found, err)
			}
			at := time.Now().UTC()
			return r.records.PutRunWait(ctx, tx, run.Ref, r.token, record.RunWait{ID: "wait-review", WaitingOn: "the reviewer's answer",
				Session: c.Session, TakenEntry: run.Entry.Entry, DeclaredAt: at, WakeAt: at.Add(time.Hour)})
		}); err != nil {
			t.Fatalf("declare the implementer's wait: %v", err)
		}

		relaunched(t, r, endFromOutside(t, r.machine()))
	})

	t.Run("an agent of no open step", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
		token := mustClaimToken(t, workingCopyIssue, claim.RoleReviewer)
		reviewer := launchedClaimAs(t, r.sup, workingCopyIssue, workingCopyIssue, claim.RoleReviewer, "ses-reviewer", token)
		reviewer.Wait()
		launches := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))

		endFromOutside(t, reviewer)

		if got := len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume")); got != launches {
			t.Fatalf("the runtime was asked for %d launches after the reviewer's pod went, want none", got-launches)
		}
		if c := reviewer.Claim(); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByDaemon ||
			c.Locator != nil || c.Session != "ses-reviewer" {
			t.Fatalf("the reviewer is %s by %q at %+v on session %q, want suspended by the daemon with no process and its session kept",
				c.State, c.SuspendedBy, c.Locator, c.Session)
		}
	})
}

// podEndsFromOutside closes c's pane and reports its process gone with a pod something outside the
// daemon ended (runtime.PodEndNotOurs). It answers how many launches of c's claim the runtime had
// made before.
func (r *ownerStepsRig) podEndsFromOutside(c *stepClaimant) int {
	r.t.Helper()
	held := r.d.claim(c.token)
	if held.Locator == nil {
		r.t.Fatalf("%s records no process", c.token)
	}
	before := r.launchCount(c.token, "Spawn") + r.launchCount(c.token, "Resume")
	c.mu.Lock()
	_ = c.sh.conn.Close()
	c.mu.Unlock()
	r.rt.Emit(runtime.Observation{Locator: *held.Locator, Kind: runtime.Gone, At: time.Now(), EndReading: runtime.PodEndNotOurs,
		Detail: "the driver ended the pod from outside"})
	return before
}

// The owner of an issue's acceptance owes work while its tree runs, though it runs no open step
// until the acceptance opens: its acceptance and its notices come to it as notices, and a notice
// starts no stopped agent. The daemon boots whole (run), so the claims are asked through the
// answers its boot wires (openSupervision's Deps.OwesWork and Deps.IssueRank). The booted
// supervisor reads the issue's rank from the record. The owner, idle while the implementer works,
// loses its pod and is relaunched on its own session, and once the implementer completes it is told
// its acceptance (owner-step). The implementer, whose step has ended, then loses its pod and is not
// relaunched: it stands suspended by the daemon with its session kept. A daemon that asked only
// whether the owner runs an open step leaves it suspended, and the owner-step waits; one whose boot
// wired no answer relaunches the implementer.
func TestAnIdleOwnerWhosePodWentIsRelaunchedAndToldItsAcceptance(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var booted atomic.Pointer[supervisor]
	r := seededOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{},
		newStepRecordsGitHub(t))
	r.tune = func(o *overrides) {
		o.supervising = func(s *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			booted.Store(s)
		}
	}
	r.boot()
	r.registerArchitects()
	sup := booted.Load()
	if sup.deps.IssueRank == nil {
		t.Fatal("the booted supervisor reads no rank of an issue (Deps.IssueRank)")
	}
	if rank, err := sup.deps.IssueRank(ctx, r.key); err != nil || !rank.Ranked || rank.Board != readIssue(t, r.st.Pool(), r.key).Rank {
		t.Fatalf("the booted supervisor reads %s's rank as %+v (%v), want it ranked at the board rank the record holds", r.key, rank, err)
	}
	claimOf := func(c *stepClaimant) supervise.Claim {
		t.Helper()
		m, found := sup.Machine(c.token)
		if !found {
			t.Fatalf("the daemon supervises no %s", c.token)
		}
		return m.Claim()
	}

	r.startsImplementing("implementer acceptance:owner", "Build the widget.")
	owner := r.worker(claim.RoleArchitect)
	owner.waitState(supervise.StateIdle)
	if held := claimOf(owner); supervise.HoldsTask(held.Pending) && held.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("the owner holds the task %+v its agent has not confirmed, want none: the case's own premise", held.Pending)
	}
	before := r.podEndsFromOutside(owner)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "a relaunch of the owner after its pod went", func() bool {
		return r.launchCount(owner.token, "Spawn")+r.launchCount(owner.token, "Resume") > before
	})
	r.reattach(owner)

	r.runStep("implementer", answerPass, phase.Accepting)
	r.waitArchitectNotices(r.key, string(record.OwnerStepNotice), 1)

	implementer := r.worker(claim.RoleImplementer)
	before = r.podEndsFromOutside(implementer)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the implementer suspended after its pod went", func() bool {
		return claimOf(implementer).State == supervise.StateSuspended
	})
	if held := claimOf(implementer); held.SuspendedBy != supervise.SuspendedByDaemon || held.Locator != nil || held.Session == "" {
		t.Fatalf("the implementer is suspended by %q at %+v on session %q, want suspended by the daemon with no process and its session kept",
			held.SuspendedBy, held.Locator, held.Session)
	}
	if after := r.launchCount(implementer.token, "Spawn") + r.launchCount(implementer.token, "Resume"); after != before {
		t.Fatalf("the runtime was asked for %d launches of the implementer after its pod went, want none", after-before)
	}
}

// The architect of an issue in the workflow owes work while the issue's tree runs, the tree root's
// own and a child's alike: the child's tree is its root's, whose lifecycle the workflow opened.
// Before that lifecycle opens no architect of the tree owes work, and a child that left the
// workflow owes nothing. A read that took the child's own record for its tree's root, which a
// child never is, answers that the child's architect owes nothing.
func TestAnArchitectOwesWorkWhileItsIssueIsInTheWorkflowAndItsTreeRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	w := &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION"}
	parent := "LEGION-1"
	for _, issue := range []record.Issue{
		{Key: "LEGION-1", Phase: phase.Implementing, Status: "in_progress"},
		{Key: "LEGION-2", Parent: &parent, Phase: phase.Implementing, Status: "in_progress"},
		{Key: "LEGION-3", Parent: &parent, Phase: phase.Implementing, Status: "done"},
	} {
		issue.Tree, issue.Project, issue.Title, issue.Repo, issue.GitHubRepo, issue.DefaultBranch = "LEGION-1", "LEGION", issue.Key, "acme/widgets", "acme/widgets", "main"
		issue.Generation = 1
		putOutboxIssue(t, pool, records, issue)
	}
	owes := func(key string) bool {
		t.Helper()
		got, err := w.owesWork(ctx, supervise.Claim{Token: mustClaimToken(t, key, claim.RoleArchitect), Issue: key, Tree: "LEGION-1",
			Role: claim.RoleArchitect, Generation: 1})
		if err != nil {
			t.Fatalf("read whether the architect of %s owes work: %v", key, err)
		}
		return got
	}
	for _, key := range []string{"LEGION-1", "LEGION-2"} {
		if owes(key) {
			t.Fatalf("the architect of %s owes work before its tree's lifecycle opens, want nothing owed", key)
		}
	}
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", "LEGION-1", treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of LEGION-1: %v", err)
	}

	for key, want := range map[string]bool{"LEGION-1": true, "LEGION-2": true, "LEGION-3": false} {
		if got := owes(key); got != want {
			t.Errorf("the architect of %s owes work: %t, want %t", key, got, want)
		}
	}
}

// A relaunch waits in the priority band of its issue and then at its board rank: under
// priority first, the priority Dispatch resolves the issue to (P0 first, an issue of none after P3)
// and then its board rank; under board rank alone, the board rank alone; an issue the record does
// not hold is unranked.
func TestARelaunchTakesTheBandAndBoardRankOfItsIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	w := &workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION"}
	for _, issue := range []record.Issue{
		{Key: "LEGION-1", Rank: "c", Priority: record.P1},
		{Key: "LEGION-2", Rank: "a", Resolved: record.Resolved{Known: true, Priority: record.P3}},
		{Key: "LEGION-3", Rank: "b"},
	} {
		issue.Tree, issue.Project, issue.Title, issue.Repo, issue.GitHubRepo, issue.DefaultBranch = issue.Key, "LEGION", issue.Key, "acme/widgets", "acme/widgets", "main"
		issue.Phase, issue.Generation, issue.Status = phase.Implementing, 1, "in_progress"
		putOutboxIssue(t, pool, records, issue)
	}
	rank := func(key string) wakepace.Rank {
		t.Helper()
		got, err := w.issueRank(ctx, key)
		if err != nil {
			t.Fatalf("read the rank of %s: %v", key, err)
		}
		return got
	}
	setting := func(s record.RankSetting) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutRankState(ctx, tx, "LEGION", record.RankState{Decision: &record.RankDecision{Project: "LEGION", Setting: s}})
		}); err != nil {
			t.Fatal(err)
		}
	}

	for _, s := range []record.RankSetting{"", record.PriorityFirst} {
		if s != "" {
			setting(s)
		}
		first, second, third := rank("LEGION-1"), rank("LEGION-2"), rank("LEGION-3")
		if first.Compare(second) >= 0 || second.Compare(third) >= 0 {
			t.Fatalf("under %q LEGION-1 (P1) ranks %+v, LEGION-2 (resolved P3) %+v and LEGION-3 (none) %+v; want them in that order", s, first, second, third)
		}
	}
	setting(record.BoardRankAlone)
	if a, b, c := rank("LEGION-2"), rank("LEGION-3"), rank("LEGION-1"); a.Compare(b) >= 0 || b.Compare(c) >= 0 {
		t.Fatalf("under board rank alone LEGION-2 (a) ranks %+v, LEGION-3 (b) %+v and LEGION-1 (c) %+v; want them in that order", a, b, c)
	}
	if missing := rank("LEGION-9"); missing != (wakepace.Rank{}) || missing.Compare(rank("LEGION-1")) <= 0 {
		t.Fatalf("an issue the record does not hold ranks %+v, want unranked, after every ranked issue", missing)
	}
}
