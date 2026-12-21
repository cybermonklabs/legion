package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The workflow's answer to whether a claim still works its issue's current run, which decides
// whether its background work holds another claim's adoption of the issue's working copy
// (workflowRuntime.worksCurrentRun, supervisor.claimBackgroundWork), is read from the claim's own
// run at the issue's run (openStepRun). A worker works the run while it works an open step of it,
// and not once the issue has moved past that step, whether to its next phase or to a new run. The
// architect works its issue in every phase, and a claim on an issue the daemon does not record is
// not the workflow's, so both answer yes.
func TestWorksCurrentRunAnswersFromTheClaimsOpenStep(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-211"
	seed := func(at phase.Phase, run uint64) {
		t.Helper()
		putOutboxIssue(t, pool, records, record.Issue{
			Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: "LEGION",
			Title: "works its run", Phase: at, Generation: run, Status: "in_progress", Rank: "00000",
		})
	}
	works := (&workflowRuntime{pool: pool, records: records}).worksCurrentRun
	ask := func(issue string, role claim.Role, want bool, when string) {
		t.Helper()
		got, err := works(context.Background(), supervise.Claim{Token: mustClaimToken(t, issue, role), Project: "legion",
			Issue: issue, Role: role})
		if err != nil {
			t.Fatalf("worksCurrentRun(%s's %s) %s: %v", issue, role, when, err)
		}
		if got != want {
			t.Fatalf("worksCurrentRun(%s's %s) %s = %v, want %v", issue, role, when, got, want)
		}
	}

	seed(phase.Implementing, 2)
	seedEntryRun(t, pool, key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement the plan."}, time.Time{})
	ask(key, claim.RoleImplementer, true, "while it implements")
	ask(key, claim.RoleTester, false, "before any step of it runs")
	ask(key, claim.RoleArchitect, true, "in implementing")
	ask("LEGION-999", claim.RoleImplementer, true, "on an issue the workflow never recorded")

	seed(phase.Testing, 2)
	ask(key, claim.RoleImplementer, false, "once the issue reached testing")
	ask(key, claim.RoleTester, true, "while it tests")

	seed(phase.Planning, 3)
	ask(key, claim.RoleImplementer, false, "once the issue moved to its next run")
	ask(key, claim.RoleTester, false, "once the issue moved to its next run")
	ask(key, claim.RolePlanner, true, "while it plans the next run")
	ask(key, claim.RoleArchitect, true, "in the next run")
}

// seedRunIssue seeds key standing at phase at of run, through records (putOutboxIssue): a seed
// again of an issue the test seeded before moves it there.
func seedRunIssue(t *testing.T, pool *store.Pool, records record.Store, key string, at phase.Phase, run uint64) {
	t.Helper()
	putOutboxIssue(t, pool, records, record.Issue{
		Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: key, Project: "LEGION",
		Title: "works its run", Phase: at, Generation: run, Status: "in_progress", Rank: "00000",
	})
}

// openRetroBesideMerge opens the retro beside the merge of run under token's claim, as the move
// into merging opens it under the claim of the agent of the task's last implementation step
// (workflow's openRetroOn, startStep): a run at the default task's retro place, open until the
// retro reports, its bound ends it, or a return or a next change stops it.
func openRetroBesideMerge(t *testing.T, pool *store.Pool, records record.Store, key string, run uint64, token claim.Token) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		id, err := recordtest.TaskOf(ctx, tx, records, key, run, planwords.DefaultTask)
		if err != nil {
			return err
		}
		started := time.Now().UTC().Truncate(time.Microsecond)
		_, err = records.StartRun(ctx, tx, id, record.TaskPlace{Kind: record.PlaceRetro}, record.RunStart{Claim: token, StartedAt: started,
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: planwords.DefaultTask, Kind: record.PlaceRetro, Role: string(claim.RoleImplementer),
					Agent: string(token), Generation: run, StartedAt: &started}
			}})
		return err
	}); err != nil {
		t.Fatalf("open the implementer's retro beside the merge of %s: %v", key, err)
	}
}

// A worker in its retro, beside the merge or after it, has handed off its work on the issue's
// working copy: the retro's task names no phase and adopts no copy. So the workflow answers that
// it works no current run while its retro run is open (workflowRuntime.worksCurrentRun), and its
// background work holds no other claim's adoption; the merger, whose step is open, still works the
// run. The fault: the implementer's open retro run read as work of the current run, so its job
// held the merger's task for as long as the retro stood, up to the retro's bound.
func TestWorksCurrentRunAnswersNoForAWorkerInItsRetro(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-212"
	works := (&workflowRuntime{pool: pool, records: records}).worksCurrentRun
	implementer := mustClaimToken(t, key, claim.RoleImplementer)
	ask := func(role claim.Role, want bool, when string) {
		t.Helper()
		got, err := works(context.Background(), supervise.Claim{Token: mustClaimToken(t, key, role), Project: "legion", Issue: key, Role: role})
		if err != nil {
			t.Fatalf("worksCurrentRun(%s) %s: %v", role, when, err)
		}
		if got != want {
			t.Fatalf("worksCurrentRun(%s) %s = %v, want %v", role, when, got, want)
		}
	}

	seedRunIssue(t, pool, records, key, phase.Implementing, 2)
	seedEntryRun(t, pool, key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement the plan."}, time.Time{})
	ask(claim.RoleImplementer, true, "while it implements")
	seedRunIssue(t, pool, records, key, phase.Merging, 2)
	ask(claim.RoleImplementer, false, "at merging, before its retro beside the merge opens")
	ask(claim.RoleMerger, true, "at merging")
	openRetroBesideMerge(t, pool, records, key, 2, implementer)
	ask(claim.RoleImplementer, false, "at merging, while its retro beside the merge is open")
	ask(claim.RoleMerger, true, "at merging, beside the implementer's retro")
}

// The merger's task adopts the working copy the issue's roles share, and waits while another claim
// that still works the issue's current run reports background work running there
// (claimBackgroundWork), as the workflow reads that claim's run from the record
// (workflowRuntime.worksCurrentRun, wired here as the daemon wires it). The issue stands at
// merging, and the implementer's session reports a job of its own running in that copy.
//
// While the implementer's retro beside the merge is open, the merger's task goes at once: a worker
// in its retro has handed off its work on the copy. The control: where the record holds the
// implementer at an open step of the run that is not its retro, its job holds the merger's task
// until the session reports nothing running. The fault: the implementer's job held the merger's
// task for as long as its retro stood.
func TestAMergersTaskWaitsForNoJobOfTheImplementerInItsRetro(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		retro bool
	}{
		{name: "the implementer is in its retro beside the merge", retro: true},
		{name: "the implementer still works an open step that is not its retro"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			const key = "LEGION-209"
			rig := newBackgroundRig(t)
			rig.sup.worksCurrentRun = (&workflowRuntime{pool: pool, records: records}).worksCurrentRun
			seedRunIssue(t, pool, records, key, phase.Implementing, 2)
			seedEntryRun(t, pool, key, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: "Implement the plan."}, time.Time{})
			if tc.retro {
				seedRunIssue(t, pool, records, key, phase.Merging, 2)
				openRetroBesideMerge(t, pool, records, key, 2, rig.implementer)
			}
			mergerConn := fake.NewConn()
			merger, merging := rig.ready(claim.RoleMerger, mergerConn)
			launch := rig.writing.Claim().Generation
			rig.clock.advance(time.Minute)
			rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"async-job"}})
			rig.clock.advance(time.Minute)

			adopted := rig.adoptions()
			if err := merging.Handle(rig.ctx, supervise.RequestDeliver{Claim: merger, Task: "merge the branch", ID: "outbox:30",
				Phase: phase.Merging, Generation: 2}); err != nil {
				t.Fatalf("deliver the merger's task: %v", err)
			}
			testwait.Returns(t, "the merger's machine's decisions in flight to end", merging.Wait)
			if !tc.retro {
				if prompts := mergerConn.Prompts(); len(prompts) != 0 {
					t.Fatalf("the merger was prompted %+v while the implementer, at an open step of the run, reported its job running; want its task held", prompts)
				}
				if got := rig.adoptions(); got != adopted {
					t.Fatalf("adoptions = %d while the implementer's job ran, want the %d made before", got, adopted)
				}
				rig.clock.advance(time.Minute)
				rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now()})
				if err := merging.Handle(rig.ctx, supervise.IssueTurnEnded{Claim: merger}); err != nil {
					t.Fatalf("wake the merger: %v", err)
				}
				testwait.Returns(t, "the merger's machine's decisions in flight to end", merging.Wait)
			}
			if prompts := mergerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "merge the branch" {
				t.Fatalf("the merger was prompted %+v, want its task once", prompts)
			}
			if made := rig.rt.CallsOf("AdoptWorkingCopy"); len(made) != adopted+1 || made[adopted].Identity.Name != "legion-merger[bot]" {
				t.Fatalf("adoptions = %+v, want one more, for the merger's App", made)
			}
		})
	}
}

// The daemon's boot hands its supervisor the workflow's answer to whether a claim still works its
// issue's current run (plan.worksCurrentRun, set from workflowRuntime.worksCurrentRun in run, and
// supervisor.worksCurrentRun, set from the plan in openSupervision). Without it the supervisor
// reads every claim as working, and the background work of a worker whose step has ended holds
// every later phase task of its issue again. The other tests of that rule set the answer on the
// supervisor themselves, so only a booted daemon shows the wiring: its supervisor answers no for
// the implementer of an issue that stands admitted, which works no step, and yes for its architect.
func TestTheBootHandsTheSupervisorTheWorkflowsAnswerToWhetherAClaimWorksItsRun(t *testing.T) {
	t.Parallel()
	_, cfg, o, _ := startedAgainDaemon(t)
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	key := cfg.Project + "-1"
	seedWorkflowTree(t, cfg.PostgresDSN, project, startedAgainIssue(cfg, key, key, phase.Admitted))
	supervisors := make(chan *supervisor, 1)
	o.supervising = func(s *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
		supervisors <- s
	}
	startDaemon(t, cfg, o)
	sup := testwait.Receive(t, "the booted daemon's supervisor", supervisors)
	if sup.worksCurrentRun == nil {
		t.Fatal("the booted daemon's supervisor holds no answer to whether a claim works its issue's current run")
	}
	for _, tc := range []struct {
		role claim.Role
		want bool
	}{
		{role: claim.RoleImplementer, want: false},
		{role: claim.RoleArchitect, want: true},
	} {
		token, err := claim.NewToken(project, key, tc.role)
		if err != nil {
			t.Fatal(err)
		}
		got, err := sup.worksCurrentRun(context.Background(), supervise.Claim{Token: token, Project: project, Issue: key, Role: tc.role})
		if err != nil {
			t.Fatalf("the booted supervisor's worksCurrentRun(%s): %v", tc.role, err)
		}
		if got != tc.want {
			t.Fatalf("the booted supervisor's worksCurrentRun(%s) of %s standing admitted = %v, want %v", tc.role, key, got, tc.want)
		}
	}
}
