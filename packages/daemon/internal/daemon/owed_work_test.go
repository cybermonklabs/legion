package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
// its open step is relaunched too; and an agent of the issue that has no open step and holds no task
// is not relaunched: its process is let go with its session kept, as the daemon's own suspension.
// A daemon that relaunched every claim of a pod relaunches the third too.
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

	t.Run("idle on its open step", func(t *testing.T) {
		t.Parallel()
		r := rig(t)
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

// A relaunch waits in the rank admission reads of its issue: under priority first, the priority
// Dispatch resolves the issue to (P0 first, an issue of none after P3) and then its board rank;
// under board rank alone, the board rank alone; an issue the record does not hold is unranked.
func TestARelaunchTakesTheRankAdmissionReadsOfItsIssue(t *testing.T) {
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
