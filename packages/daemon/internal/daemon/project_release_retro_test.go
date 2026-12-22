package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// retroRecordsOf is the retro rig's record of the runs of the issues in pool, for a test that
// builds no retro rig: its openRetroAfterClose and endRetroAfterClose read nothing of the rig but
// its pool and its records.
func retroRecordsOf(t *testing.T, pool *store.Pool, records record.Store) *retroOutboxRig {
	return &retroOutboxRig{t: t, ctx: context.Background(), pool: pool, records: records}
}

// stoppedRecord is releaseRecord whose stop set a dry run reads too (ProjectReleaseStopSet), where
// releaseRecord's dry run reads none.
type stoppedRecord struct{ *releaseRecord }

func (s stoppedRecord) ProjectReleaseStopSet(context.Context, string) ([]store.ProjectReleaseClaim, error) {
	return s.stop, nil
}

// A project release's line of each claim it stopped says that the next boot starts it only where
// that boot does (writeClaims, outbox.bootLeaves, workflow's startReleaseStopped). Of an issue in
// the workflow that is a claim of a tree that runs (record.RunningRoots): here the implementer of
// a root whose tree the workflow opened. A claim of a tree that does not run is stopped as well,
// and its line says that the next boot does not start it, so the command prints no `(the next boot
// starts it)` for it: here the implementer of a root that waits in the line, re-admitted inside
// its linger while its tree's lifecycle still stands open, which its promotion starts; of a member
// of a root that lingers, which its re-admission starts; and of a member of a root the daemon
// keeps no record of. Of an issue that has left the workflow it is only a claim that issue still
// runs (workflow.OutOfWorkflowStartOf): here the agent of a closed child's open retro after its
// close, which the boot starts again on that retro. Another closed child's implementer, whose
// close owed no retro, is stopped as well, and its line says that the next boot does not start
// it: the boot leaves it to that close. The dry run reads the same rule for the claims a release
// would stop, and says the same of each.
func TestAProjectReleaseSaysTheNextBootStartsAClaimOnlyWhereTheBootDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root, retro, closed := retroRunningTree(), retroClosedChild(), retroClosedChild()
	closed.Key, closed.Title = "LEGION-210", "another child"
	until := time.Now().Add(time.Hour)
	queued := record.Issue{Key: "LEGION-211", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-211", Title: "a root re-admitted inside its linger", Phase: phase.Admitted, Generation: 2, Status: "todo", Rank: "W",
		HandedOver: true}
	lingering := record.Issue{Key: "LEGION-212", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-212", Title: "a closed root that lingers", Phase: phase.Done, Generation: 1, Status: "done", Rank: "X",
		LingerUntil: &until}
	member := record.Issue{Key: "LEGION-213", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: lingering.Key, Parent: record.ParentOf(lingering.Key), Title: "a member of the root that lingers", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "Y"}
	orphan := record.Issue{Key: "LEGION-215", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-214", Parent: record.ParentOf("LEGION-214"), Title: "a member of a root the daemon keeps no record of",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "Z"}
	putOutboxIssue(t, pool, records, lingering)
	for _, tree := range []string{root.Tree, queued.Tree, lingering.Tree} {
		openTree(t, pool, "LEGION", tree)
	}
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{pool: pool, records: records, project: "legion", dispatchProject: "LEGION", now: time.Now, log: quietLogger()}
	var stop []store.ProjectReleaseClaim
	starts, of := map[claim.Token]bool{}, map[claim.Token]string{}
	for _, stopped := range []struct {
		issue  record.Issue
		starts bool
	}{{root, true}, {retro, true}, {closed, false}, {queued, false}, {member, false}, {orphan, false}} {
		issue := stopped.issue
		putOutboxIssue(t, pool, records, issue)
		token, session := mustClaimToken(t, issue.Key, claim.RoleImplementer), "ses_implementer_"+issue.Key
		if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
			Role: claim.RoleImplementer, Generation: 1, Session: session, State: supervise.StateQueued, ProjectReleaseStopped: true}, ""); err != nil {
			t.Fatal(err)
		}
		stop = append(stop, store.ProjectReleaseClaim{Token: token, Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
			Session: session, State: supervise.StateWorking})
		starts[token], of[token] = stopped.starts, issue.Title
	}
	retroRecordsOf(t, pool, records).openRetroAfterClose(retro, mustClaimToken(t, retro.Key, claim.RoleImplementer))

	leaves, err := runner.bootLeaves(ctx, stop)
	if err != nil {
		t.Fatalf("read which claims the next boot leaves: %v", err)
	}
	for _, c := range stop {
		if leaves[c.Token] == starts[c.Token] {
			t.Errorf("bootLeaves leaves the claim of %s (%s): %t, want %t", c.Token, of[c.Token], leaves[c.Token], !starts[c.Token])
		}
	}
	saysEach := func(t *testing.T, lines []api.ReleasedClaim) {
		t.Helper()
		if len(lines) != len(stop) {
			t.Fatalf("the claim lines are %+v, want one for each of the %d claims stopped", lines, len(stop))
		}
		for _, line := range lines {
			if line.Ended != api.ReleasedClaimStopped || line.BootStarts != starts[line.Token] {
				t.Errorf("the line of %s (%s) is %+v, want it ended project_release, which the next boot starts: %t", line.Token, of[line.Token], line,
					starts[line.Token])
			}
		}
	}
	t.Run("the dry run", func(t *testing.T) {
		r := testReleaser(ctx, &projectRelease{}, stoppedRecord{&releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), stop: stop}}, sup,
			&releasePods{})
		r.bootLeaves = runner.bootLeaves
		view, started, err := r.Start(ctx, time.Second, true)
		if err != nil || started || !view.DryRun {
			t.Fatalf("the dry run answered %+v, started %v, %v; want a dry run", view, started, err)
		}
		saysEach(t, view.Result.Claims)
	})
	t.Run("the release", func(t *testing.T) {
		released := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1), stop: stop}
		saysEach(t, runRelease(t, released, sup, &releasePods{}, func(r *projectReleaser) { r.bootLeaves = runner.bootLeaves }).Claims)
	})
}

// A project release while a retro after a close is open stops that retro's agent, and the next
// boot starts it again for its report. The agent was
// sent the retro's task, and the release stopped it before a turn took the task. The next process
// builds the claim from the store, stopped `project_release`, and its boot writes the claim's one
// start: the retro's, naming its run and carrying no task (workflow's startReleaseStopped). The
// outbox's start resumes the claim in the session it kept, the resumed process is sent the retro's
// task the claim kept, and the report its turn makes is taken as that retro's, rated. A retro that
// ended before the boot leaves the closed issue nothing to run: the boot starts nothing of it, and
// the agent stays stopped.
func TestTheNextBootStartsTheRetrosAgentAProjectReleaseStoppedForItsReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ended bool
	}{
		{name: "the retro is open at the boot"},
		{name: "the retro ended before the boot", ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := retroClosedChild()
			r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), closed})
			machine, token := r.claimOf(closed, claim.RoleImplementer, supervise.StateQueued)
			run := r.openRetroAfterClose(closed, token)
			if err := r.runner.execute(r.ctx, retroStart(t, closed, claim.RoleImplementer, run, 77)); err != nil {
				t.Fatalf("the retro start = %v, want the implementer resumed", err)
			}
			bringUp(r.ctx, t, machine, token)

			// The release's stop of the agent, which stands ready with the retro's task sent.
			if err := machine.Handle(r.ctx, supervise.RequestEnd{Claim: token, ProjectRelease: true,
				Reason: "the project release stops it to delete its pod"}); err != nil {
				t.Fatalf("the release's stop of the agent: %v", err)
			}
			machine.Wait()
			if got := machine.Claim(); !got.ProjectReleased() {
				t.Fatalf("the agent after the release's stop is %s (release mark %t), want it queued with the project release's mark", got.State, got.ProjectReleaseStopped)
			}
			if tc.ended {
				r.endRetroAfterClose(closed, run, record.RetroOutcomePassed, record.RetroEndReport)
			}

			// The next process: its supervisor restores the stored claims, and its boot applies.
			stored, err := testpg.ClaimSnapshot(r.ctx, r.st, "legion")
			if err != nil {
				t.Fatalf("read the stored claims: %v", err)
			}
			restarted := newSupervisor(r.ctx, r.st, "legion", "LEGION", t.TempDir(), quietLogger())
			restarted.deps = r.sup.deps
			t.Cleanup(restarted.stop)
			if _, err := restarted.restore(r.ctx, stored); err != nil {
				t.Fatalf("restore the stored claims: %v", err)
			}
			again, found := restarted.Machine(token)
			if !found {
				t.Fatal("the restarted daemon holds no claim of the implementer")
			}
			r.sup, r.runner.supervisor = restarted, restarted
			engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, quietLogger(), workflowtest.Core)
			if _, err := intake.ApplyFact(r.ctx, r.pool, "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			rows, err := r.runner.listDue(r.ctx, closed.Key, []record.OutboxKind{record.OutboxKindSupervise}, time.Now())
			if err != nil {
				t.Fatalf("list the closed issue's rows: %v", err)
			}
			if tc.ended {
				if len(rows) != 0 {
					t.Fatalf("the boot queued %+v for the closed issue, want nothing: no retro of it is open", rows)
				}
				if got := again.Claim(); !got.ProjectReleased() {
					t.Fatalf("the agent after the boot is %s (release mark %t), want it left stopped by the project release", got.State, got.ProjectReleaseStopped)
				}
				return
			}
			if len(rows) != 1 {
				t.Fatalf("the boot queued %+v for the closed issue, want the one start of the retro's agent", rows)
			}
			decoded, err := record.DecodeOutboxPayload(rows[0])
			if err != nil {
				t.Fatal(err)
			}
			if start, ok := decoded.(record.SuperviseRequest); !ok || start.Op != "start" || start.Role != claim.RoleImplementer ||
				start.RetroRun != run || start.Task != "" || start.Phase != "" || !start.RuleResume {
				t.Fatalf("the boot's start of the closed issue = %+v, want the implementer's start of retro run %d with no task and no phase, marked ruleResume",
					decoded, run)
			}

			if err := r.runner.execute(r.ctx, rows[0]); err != nil {
				t.Fatalf("the boot's start of the retro's agent = %v, want it resumed", err)
			}
			if got := again.Claim(); got.State == supervise.StateQueued {
				t.Fatalf("the agent after the boot's start = %s (release mark %t), want it started by row %d", got.State, got.ProjectReleaseStopped, rows[0].ID)
			}
			var resumes, spawns int
			for _, call := range r.rt.Calls() {
				switch {
				case call.Method == "Resume" && call.Spec.Claim == token && call.Spec.ResumeSessionFile == retroAgentSessionFile:
					resumes++
				case call.Method == "Spawn" && call.Spec.Claim == token:
					spawns++
				}
			}
			if resumes != 2 || spawns != 0 {
				t.Fatalf("the runtime resumed the agent %d times in its kept session and spawned it %d times, want it resumed there by the retro's start and again by the boot's",
					resumes, spawns)
			}
			bringUp(r.ctx, t, again, token)
			testwait.Eventually(t, "the retro's task sent again to the resumed process", func() bool { return len(r.promptsOf(token)) == 2 })
			if sent := r.promptsOf(token)[1]; sent.DeliveryID != "outbox:77" || !strings.HasPrefix(sent.Message, retroTaskLine(closed)) {
				t.Fatalf("the resumed process was sent %+v, want the retro's task the claim kept, under outbox:77", sent)
			}
			takeHeldTask(r.ctx, t, again, token)
			if status, body := r.completionRoute()(again, retroReport()); status != http.StatusOK {
				t.Fatalf("the retro's report after the boot = %d %s, want 200", status, body)
			}
			want := intake.RetroReport{Issue: closed.Key, Claim: token, Generation: run,
				PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan named the tests the change needed."}}
			if got := r.facts.facts(); len(got) != 1 || !reflect.DeepEqual(got[0], intake.Fact(want)) {
				t.Fatalf("facts after the report = %+v, want the one report %+v", got, want)
			}
		})
	}
}

// The boot's start of a closed tree root's architect that the project release stopped while its
// tree takes a retro's wake (workflow's startStoppedRetroWake) is of that wake's kind, a role
// message, though no message raised it: it is marked ruleResume and carries no task. The outbox's
// run of it resumes the architect and marks the claim for no message, in the store or in its
// machine, so the resume takes no place in the pacing's message queue
// and is never read as late for a message. The same row without the ruleResume mark, a wake a
// message raised, marks the claim at the row's time. Negative control: the executor marking every
// start of a message's kind marks the claim for the boot's start too.
func TestTheBootsStartOfAReleaseStoppedRootArchitectMarksNoMessage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		ruleResume, marked bool
	}{
		{name: "the boot's start, marked ruleResume", ruleResume: true},
		{name: "the same start without the ruleResume mark", marked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			machine, token := releaseStoppedClaimOf(r, root, claim.RoleArchitect)
			r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
			// The row is created now, as the transaction that queues it creates it
			// (record.OutboxRow.CreatedAt): the moment the executor marks a message's wake at.
			now := time.Now()
			row := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
				Generation: root.Generation, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token), RetroWake: true, RuleResume: tc.ruleResume}, now)
			row.ID, row.CreatedAt = 79, now

			if err := r.runner.execute(r.ctx, row); err != nil {
				t.Fatalf("the start of %s's architect = %v, want it resumed", root.Key, err)
			}
			machine.Wait()
			if got := machine.Claim(); got.State == supervise.StateQueued || got.LastStartRow != 79 {
				t.Fatalf("the architect after row 79 = %s (release mark %t) with last start %d, want it started by row 79", got.State, got.ProjectReleaseStopped, got.LastStartRow)
			}
			stored, err := testpg.ClaimSnapshot(r.ctx, r.st, "legion")
			if err != nil {
				t.Fatalf("read the stored claims: %v", err)
			}
			held := map[string]supervise.Claim{"in the machine": machine.Claim()}
			for _, c := range stored {
				if c.Token == token {
					held["in the store"] = c
				}
			}
			if len(held) != 2 {
				t.Fatalf("the store holds no claim %s", token)
			}
			for where, got := range held {
				if got.MessageMarked() != tc.marked {
					t.Fatalf("%s, the architect after row 79 is marked for a message at %s, want a mark that stands: %t", where, got.MessageMarkAt, tc.marked)
				}
			}
		})
	}
}

// releaseStoppedClaimOf records the queued claim of role on issue that the project release
// stopped: its session kept and the release's mark set (supervise.Claim.ProjectReleased), as
// retroOutboxRig.claimOf records a claim of any other state.
func releaseStoppedClaimOf(r *retroOutboxRig, issue record.Issue, role claim.Role) (*supervise.Machine, claim.Token) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue.Key, role)
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, TreeEpoch: 1,
		Issue: issue.Key, Role: role, Generation: 1, State: supervise.StateQueued, ProjectReleaseStopped: true,
		Session: retroAgentSession, SessionFile: sessionFileOf(retroAgentSession)}, "")
	if err != nil {
		r.t.Fatalf("record the %s of %s the project release stopped: %v", role, issue.Key, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	return machine, token
}
