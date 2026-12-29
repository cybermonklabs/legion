package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func retroRecordsOf(t *testing.T, pool *store.Pool, records record.Store) *retroOutboxRig {
	return &retroOutboxRig{t: t, ctx: context.Background(), pool: pool, records: records}
}

type stoppedRecord struct{ *releaseRecord }

func (s stoppedRecord) ProjectReleaseStopSet(context.Context, string) ([]store.ProjectReleaseClaim, error) {
	return s.stop, nil
}

func TestAProjectReleaseSaysTheNextBootStartsAClaimOnlyWhereTheBootDoes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root, retro, closed := retroRunningTree(), retroClosedChild(), retroClosedChild()
	closed.Key, closed.Title = "LEGION-210", "another child"
	checked := closed
	checked.Key, checked.Title = "LEGION-216", "a child with an open production check"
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
	}{{root, true}, {retro, false}, {closed, false}, {queued, false}, {member, false}, {orphan, false}, {checked, true}} {
		issue := stopped.issue
		putOutboxIssue(t, pool, records, issue)
		token, session := mustClaimToken(t, issue.Key, claim.RoleImplementer), "ses_implementer_"+issue.Key
		if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
			Role: claim.RoleImplementer, Generation: 1, Session: session, State: supervise.StateQueued, ProjectReleaseStopped: true}); err != nil {
			t.Fatal(err)
		}
		stop = append(stop, store.ProjectReleaseClaim{Token: token, Tree: issue.Tree, Issue: issue.Key, Role: claim.RoleImplementer,
			Session: session, State: supervise.StateWorking})
		starts[token], of[token] = stopped.starts, issue.Title
	}
	retroRecordsOf(t, pool, records).openRetroAfterClose(retro, mustClaimToken(t, retro.Key, claim.RoleImplementer))

	putProductionCheck(t, pool, records, openCheck(checked, "a1b2c3d4"))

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

func TestTheNextBootStartsTheRetrosAgentAProjectReleaseStoppedForItsReport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		ended         bool
		custodyBefore bool
		custodyAfter  bool
		namedRetros   bool
		legacyRow     bool
		endInOutbox   bool
		endAtPodGate  bool
		firstNative   bool
	}{
		{name: "the retro is open at the boot"},
		{name: "the retro ended before the boot", ended: true},
		{name: "native custody held before boot", custodyBefore: true},
		{name: "native custody reserved after boot", custodyAfter: true},
		{name: "two retros share the claim", namedRetros: true},
		{name: "the original older unnamed start belongs to the architect", legacyRow: true},
		{name: "the kept retro ends during the outbox pod read", namedRetros: true, endInOutbox: true},
		{name: "the kept retro ends while its process waits at the pod gate", namedRetros: true, endAtPodGate: true},
		{name: "first native reservation wins before the start row", namedRetros: true, firstNative: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := retroClosedChild()
			initialIssue := closed
			if tc.firstNative {
				initialIssue.Phase, initialIssue.Status, initialIssue.HandedOver = phase.Implementing, "in_progress", true
			}
			r := newRetroOutboxRig(t, []record.Issue{retroRunningTree(), initialIssue})
			r.sup.deps.TaskClaim = r.st.HasTaskClaim
			role := claim.RoleImplementer
			if tc.legacyRow {
				role = claim.RoleArchitect
			}
			machine, token := r.claimOf(closed, role, supervise.StateQueued)
			var firstSlot dispatch.WorkflowTaskSlot
			var firstSelection dispatch.WorkflowSnapshot
			if tc.firstNative {
				firstSlot, firstSelection = selectNativeBeforeRetroClose(t, r, initialIssue, role)
				check := openCheck(closed, "a1b2c3d4")
				check.Role, check.Generation, check.LookOpen = role, closed.Generation, false
				putProductionCheck(t, r.pool, r.records, check)
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `update issues set phase = $2, status = $3 where key = $1`,
						closed.Key, closed.Phase, closed.Status); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `delete from slots where issue = $1`, closed.Key)
					return err
				}); err != nil {
					t.Fatalf("record the close and release its slot after native task selection: %v", err)
				}
			}
			var planTask string
			var run uint64
			switch {
			case tc.namedRetros:
				run, planTask = closed.Generation, "z"
				if tc.endInOutbox || tc.endAtPodGate {
					planTask = "a"
				}
				openReleaseStoppedTaskRetros(t, r, closed, token, "a", "z")
			case tc.legacyRow:
				older := closed
				older.Generation--
				run = r.openRetroAfterClose(older, token)
				putReleaseStoppedLegacyRetroPlan(t, r, closed, run, token)
			default:
				run = r.openRetroAfterClose(closed, token)
			}
			initial := record.SuperviseRequest{Op: "start", Tree: closed.Tree, Role: claim.RoleImplementer,
				Generation: closed.Generation, RetroRun: run, PlanTask: planTask, Task: retroTaskLine(closed)}
			if tc.legacyRow {
				initial.Claim, initial.Generation = token, run
			}
			first := mustOutboxRow(t, closed.Key, initial, time.Now())
			first.ID = 77
			if err := r.runner.execute(r.ctx, first); err != nil {
				t.Fatalf("the retro start = %v, want the agent resumed", err)
			}
			bringUp(r.ctx, t, machine, token)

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
			before := machine.Claim()
			if p := before.Pending; p == nil || p.ID != "outbox:77" || uint64(p.RetroRun) != run ||
				p.PlanTask != planTask || before.Session != retroAgentSession {
				t.Fatalf("the released claim kept delivery %+v and session %q, want outbox:77 for run %d task %q in %q",
					p, before.Session, run, planTask, retroAgentSession)
			}
			var originalRow int64
			if tc.legacyRow {
				if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					retro, err := r.records.RetroOfAgent(ctx, tx, closed.Key, run, token)
					if err != nil {
						return err
					}
					if retro == nil || !retro.Legacy || !retro.Open() || retro.Task != "projected" {
						return fmt.Errorf("the older unnamed retro projects to %+v, want open legacy task projected", retro)
					}
					originalRow, err = r.records.EnqueueID(ctx, tx, first)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.custodyAfter || tc.endInOutbox || tc.firstNative {
				if _, err := r.pool.Exec(r.ctx, `select setval(pg_get_serial_sequence('outbox', 'id'), $1, true)`, before.LastStartRow); err != nil {
					t.Fatalf("place boot rows after the already recorded start: %v", err)
				}
			}
			var native store.SavedTaskLaunch
			if tc.custodyBefore {
				native = reserveReleaseStoppedNativeLaunch(t, r, closed.Key, token)
			}

			stored, err := testpg.ClaimSnapshot(r.ctx, r.st, "legion")
			if err != nil {
				t.Fatalf("read the stored claims: %v", err)
			}
			restarted := newSupervisor(r.ctx, r.st, "legion", "LEGION", t.TempDir(), quietLogger())
			restarted.deps = r.sup.deps
			if tc.endAtPodGate {
				restarted.deps.PodStarts = supervise.NewPodStarts(stillClock{})
			}
			t.Cleanup(restarted.stop)
			if _, err := restarted.restore(r.ctx, stored); err != nil {
				t.Fatalf("restore the stored claims: %v", err)
			}
			again, found := restarted.Machine(token)
			if !found {
				t.Fatalf("the restarted daemon holds no claim %s", token)
			}
			beforeMemory := again.Claim()
			beforeSaved, found, err := r.st.ReadClaim(r.ctx, token)
			if err != nil || !found {
				t.Fatalf("read released claim before boot: found %v, %v", found, err)
			}
			r.sup, r.runner.supervisor = restarted, restarted
			cfg := testConfig(t)
			cfg.Project, cfg.AdmissionCap = "LEGION", 2
			log := quietLogger()
			engine, admission, handlers := composeWorkflow(r.records, cfg, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, workflowtest.Core, time.Now, log)
			boot := &workflowRuntime{pool: r.pool, records: r.records, engine: engine, admission: admission,
				handlers: handlers, projectID: "legion", dispatchProject: "LEGION", bootStore: r.st, log: log}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			for _, id := range []int64{1, 1, 2} {
				boot.runBooted(ctx, id)
				if err := ctx.Err(); err != nil {
					t.Fatalf("the actual daemon boot handlers did not settle for boot %d: %v", id, err)
				}
				source, event := boot.bootFact(id)
				if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
					seen, err := r.records.Processed(ctx, tx, source, event)
					if err != nil {
						return err
					}
					if !seen {
						return fmt.Errorf("no durable fact for %s", event)
					}
					return nil
				}); err != nil {
					t.Fatalf("read the committed actual boot: %v", err)
				}
			}
			t.Logf("RETRO_ACTUAL_BOOT_APPLIED issue=%s run=%d ended=%t facts=2 replay=1", closed.Key, run, tc.ended)
			rows, err := r.runner.listDue(r.ctx, closed.Key, []record.OutboxKind{record.OutboxKindSupervise}, time.Now())
			if err != nil {
				t.Fatalf("list the closed issue's rows: %v", err)
			}
			if tc.custodyBefore || tc.name == "the retro is open at the boot" {
				stopped := store.ProjectReleaseClaim{Token: token, Tree: closed.Tree, Issue: closed.Key, Role: role,
					Session: beforeSaved.Session, State: supervise.StateWorking}
				leaves, err := r.runner.bootLeaves(r.ctx, []store.ProjectReleaseClaim{stopped})
				if err != nil {
					t.Fatal(err)
				}
				if _, ok := leaves[token]; !ok {
					t.Fatalf("the release made no prediction for %s", token)
				}
				_, waits, err := r.runner.bootStartComing(r.ctx, supervise.ClaimView{Claim: beforeSaved})
				if err != nil {
					t.Fatal(err)
				}
				if bootStarts := len(rows) != 0; !leaves[token] != bootStarts || waits != bootStarts {
					t.Errorf("release predicts start %t and delivery waits %t, actual retrospective boot starts %t", !leaves[token], waits, bootStarts)
				}
			}
			unchanged := func() {
				t.Helper()
				assertReleaseStoppedRetroUnchanged(t, r, again, beforeMemory, beforeSaved)
				if native.BindingID != "" {
					got, err := r.st.ReadTaskLaunch(r.ctx, native.TaskLaunch, native.TeamRun)
					if err != nil || !reflect.DeepEqual(got, native) {
						t.Errorf("the native launch proof after the boot start = %+v, %v; want the original %+v", got, err, native)
					}
				}
			}
			if tc.custodyBefore {
				unchanged()
				if len(rows) != 0 {
					t.Fatalf("boot queued %+v for a released retrospective with native custody, want no start", rows)
				}
				return
			}
			if tc.legacyRow {
				unchanged()
				if len(rows) != 1 || rows[0].ID != originalRow {
					t.Fatalf("two boot facts left %+v, want only original row %d for the older retrospective of task projected", rows, originalRow)
				}
				got, err := record.DecodeOutboxPayload(rows[0])
				if err != nil || !reflect.DeepEqual(got, initial) {
					t.Fatalf("the original row payload = %+v, %v; want %+v", got, err, initial)
				}
				return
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
				start.RetroRun != run || start.PlanTask != planTask || start.Task != "" || start.Phase != "" || !start.RuleResume {
				t.Fatalf("the boot's start of the closed issue = %+v, want the implementer's start of retro run %d task %q with no task text and no phase, marked ruleResume",
					decoded, run, planTask)
			}
			if tc.custodyAfter {
				native = reserveReleaseStoppedNativeLaunch(t, r, closed.Key, token)
			}
			var podReads int
			if tc.endInOutbox {
				restarted.deps.Runtime = releaseStoppedRetroPodRead{Runtime: r.rt, read: func() {
					podReads++
					if podReads == 1 {
						endReleaseStoppedTaskRetro(t, r, record.TaskRetroKey{Issue: closed.Key, Generation: run, Task: planTask})
					}
				}}
			}
			if tc.firstNative {
				r.runner.records = &reserveNativeDuringRetroRead{
					Store: r.records,
					key:   record.TaskRetroKey{Issue: closed.Key, Generation: run, Task: planTask},
					reserve: func() {
						native = firstReservationDuringRetroStart(t, r, boot, token, firstSlot, firstSelection)
					},
				}
			}
			var holder *supervise.Machine
			var holderToken claim.Token
			if tc.endAtPodGate {
				holder, holderToken = r.claimOfSession(closed, claim.RoleTester, supervise.StateQueued, "ses_tester")
				if err := holder.Handle(r.ctx, supervise.RequestSpawn{Claim: holderToken}); err != nil {
					t.Fatalf("start the tester that takes the issue pod's load gate: %v", err)
				}
				holder.Wait()
				if holder.Claim().Locator == nil {
					t.Fatal("the tester never started to load its session in the issue pod")
				}
			}

			if err := r.runner.execute(r.ctx, rows[0]); err != nil {
				t.Fatalf("the boot's start of the retro's agent = %v, want it resumed", err)
			}
			if tc.endAtPodGate {
				waiting := again.View()
				if waiting.State != supervise.StateLaunching || waiting.Claim.Locator != nil {
					t.Fatalf("the retrospective did not park at the pod gate: %+v", waiting)
				}
				assertReleaseStoppedRetroCalls(t, r, token)
				endReleaseStoppedTaskRetro(t, r, record.TaskRetroKey{Issue: closed.Key, Generation: run, Task: planTask})
				if err := holder.Handle(r.ctx, supervise.RequestEnd{Claim: holderToken, Reason: "release the pod start gate"}); err != nil {
					t.Fatalf("end the tester holding the pod start gate: %v", err)
				}
				testwait.Eventually(t, "the retrospective to leave the pod start gate", func() bool {
					view := again.View()
					return view.State == supervise.StateQueued || view.Claim.Locator != nil
				})
				again.Wait()
				got := again.Claim()
				if got.State != supervise.StateQueued || got.Locator != nil || got.Session != before.Session ||
					got.Pending == nil || got.Pending.ID != before.Pending.ID || got.Pending.PlanTask != planTask {
					t.Fatalf("the ended retrospective left state %s, locator %+v, session %q and pending %+v; want queued without a process with the original session and delivery",
						got.State, got.Locator, got.Session, got.Pending)
				}
				assertReleaseStoppedRetroCalls(t, r, token)
				return
			}
			if tc.firstNative {
				if native.BindingID == "" {
					t.Fatal("the first native reservation did not commit during the final legacy retrospective read")
				}
				unchanged()
				return
			}
			if tc.custodyAfter || tc.endInOutbox {
				if tc.endInOutbox && podReads == 0 {
					t.Fatal("the boot start did not reach the pod read where its exact retro ends")
				}
				unchanged()
				return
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
			want := intake.RetroReport{Issue: closed.Key, Claim: token, Generation: run, Task: planTask,
				PlanRating: &record.PlanRating{Rating: 4, Reason: "The plan named the tests the change needed."}}
			if got := r.facts.facts(); len(got) != 1 || !reflect.DeepEqual(got[0], intake.Fact(want)) {
				t.Fatalf("facts after the report = %+v, want the one report %+v", got, want)
			}
			t.Logf("RETRO_ACTUAL_BOOT_RESUMED issue=%s run=%d row=%d task=%s resumes=%d spawns=%d reports=1",
				closed.Key, run, rows[0].ID, r.promptsOf(token)[1].DeliveryID, resumes, spawns)
		})
	}
}

func putReleaseStoppedLegacyRetroPlan(t *testing.T, r *retroOutboxRig, issue record.Issue, run uint64, owner claim.Token) {
	t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: issue.Key, Generation: run, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: owner, GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: issue.Key, Generation: run, Task: "projected", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskDone}
		step := record.PlanStep{Issue: issue.Key, Generation: run, Task: task.Task, Position: 1, Role: "implementer", Type: "implementation"}
		return r.records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, []record.PlanStep{step}))
	}); err != nil {
		t.Fatalf("store the older retro's plan with one task: %v", err)
	}
}

func openReleaseStoppedTaskRetros(t *testing.T, r *retroOutboxRig, issue record.Issue, token claim.Token, tasks ...string) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, now.Add(-time.Hour), true); err != nil {
			return err
		}
		if err := r.records.MarkRetroStarted(ctx, tx, issue.Key, issue.Generation, now.Add(-time.Minute)); err != nil {
			return err
		}
		for _, task := range tasks {
			key := record.TaskRetroKey{Issue: issue.Key, Generation: issue.Generation, Task: task}
			if err := r.records.OpenTaskRetro(ctx, tx, key, issue.Tree, now.Add(-time.Minute), now, token, 0); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("open both pending task retros of %s: %v", issue.Key, err)
	}
}

func endReleaseStoppedTaskRetro(t *testing.T, r *retroOutboxRig, key record.TaskRetroKey) {
	t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, ended, err := r.records.EndTaskRetro(ctx, tx, key, time.Now().UTC(), record.RetroOutcomePassed, record.RetroEndReport)
		if err == nil && !ended {
			return fmt.Errorf("task %q's retrospective was not open", key.Task)
		}
		return err
	}); err != nil {
		t.Fatalf("end the exact retrospective after its first outbox check: %v", err)
	}
}

type releaseStoppedRetroPodRead struct {
	*fake.Runtime
	read func()
}

func (r releaseStoppedRetroPodRead) PodLacks(string, claim.Agent, claim.Role) (string, runtime.PodLack) {
	r.read()
	return "", runtime.PodLack{}
}

type reserveNativeDuringRetroRead struct {
	record.Store
	key     record.TaskRetroKey
	reads   int
	reserve func()
}

func (r *reserveNativeDuringRetroRead) RetroOfTask(ctx context.Context, tx pgx.Tx, key record.TaskRetroKey) (*record.RunRetro, error) {
	retro, err := r.Store.RetroOfTask(ctx, tx, key)
	if key == r.key && err == nil && retro != nil && retro.Open() {
		r.reads++
		if r.reads == 3 {
			r.reserve()
		}
	}
	return retro, err
}

func selectNativeBeforeRetroClose(t *testing.T, r *retroOutboxRig, issue record.Issue, role claim.Role) (dispatch.WorkflowTaskSlot, dispatch.WorkflowSnapshot) {
	t.Helper()
	if known := readIssue(t, r.pool, issue.Key); known == nil || !record.InWorkflow(*known) || known.Status != "in_progress" {
		t.Fatalf("the native selection has no open admitted issue: %+v", known)
	}
	if _, err := r.pool.Exec(r.ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue.Key); err != nil {
		t.Fatalf("admit the open issue before its native selection: %v", err)
	}
	const task, attempt = "native-work", "8ddb4ba0-996b-4149-9683-e951080ca2e8"
	take, err := r.st.ReserveTaskTake(r.ctx, issue.Key, task, 1)
	if err != nil {
		t.Fatalf("reserve the native task take on the open issue: %v", err)
	}
	team, err := store.ReadTaskTeam(r.ctx, r.pool, issue.Project, issue.Key, take.TeamRun)
	if err != nil || !team.Admitted || team.Tree != issue.Tree {
		t.Fatalf("the native take's executing issue is not admitted in tree %s: %+v (%v)", issue.Tree, team, err)
	}
	if err := r.st.RecordTaskTake(r.ctx, take, attempt); err != nil {
		t.Fatalf("commit the current native task take on the open issue: %v", err)
	}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: attempt, LaunchReady: true, ReadinessRevision: 1}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue.Key, Project: issue.Project, Open: true, Status: issue.Status,
		Attempts: []dispatch.WorkflowAttempt{{ID: attempt, TaskKey: task, TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: task, Role: string(role), Agent: string(role)}}}}
	return slot, snapshot
}

func firstReservationDuringRetroStart(t *testing.T, r *retroOutboxRig, boot *workflowRuntime, token claim.Token,
	slot dispatch.WorkflowTaskSlot, snapshot dispatch.WorkflowSnapshot,
) store.SavedTaskLaunch {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, found, err := r.st.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt); found || err != nil {
		t.Fatalf("the selected native attempt already has a launch before the final retrospective read: found=%t %v", found, err)
	}
	if held, found, err := r.st.ReadClaim(ctx, token); err != nil || !found || !held.ProjectReleased() || supervise.ClaimOver(&held) {
		t.Fatalf("the open production check must keep the exact released claim available for selection: found=%t state=%s release=%t over=%t error=%v",
			found, held.State, held.ProjectReleased(), held.Over, err)
	}
	if allowed, err := boot.taskLaunchAllowed(ctx, snapshot.Issue); err != nil || !allowed {
		t.Fatalf("the selected issue is launchable before the attempted reservation: allowed=%t error=%v", allowed, err)
	}
	client := &taskConfirmationTestClient{team: slot.TeamRun, acceptedRevision: slot.ReadinessRevision}
	boot.dispatch, boot.outbox = client, r.runner
	if err := boot.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatalf("reserve the first launch through the native selected-task entry point: %v", err)
	}
	launch, found, err := r.st.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, slot.Attempt)
	if err != nil || !found || launch.Claim != token || launch.Launch != 1 || launch.BindingID == "" ||
		launch.ProcessGeneration != 0 || launch.ProcessLocator != nil || launch.Session != "" || launch.EndedAt != nil || client.confirmations != 0 {
		t.Fatalf("native selection did not commit its first unstarted launch for the exact released claim: %+v, found=%t confirmations=%d error=%v",
			launch, found, client.confirmations, err)
	}
	t.Logf("RETRO_FIRST_NATIVE_RESERVATION issue=%s attempt=%s launch=%d claim=%s", snapshot.Issue, slot.Attempt, launch.Launch, token)
	return launch
}

func reserveReleaseStoppedNativeLaunch(t *testing.T, r *retroOutboxRig, issue string, token claim.Token) store.SavedTaskLaunch {
	t.Helper()
	const task, attempt = "native-work", "8ddb4ba0-996b-4149-9683-e951080ca2e8"
	take, err := r.st.ReserveTaskTake(r.ctx, issue, task, 1)
	if err != nil {
		t.Fatalf("reserve the native task take: %v", err)
	}
	if err := r.st.RecordTaskTake(r.ctx, take, attempt); err != nil {
		t.Fatalf("confirm the native task take: %v", err)
	}
	launch, err := r.st.ReserveTaskLaunch(r.ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: 1}, take.TeamRun, token)
	if err != nil || launch.Claim != token || launch.BindingID == "" {
		t.Fatalf("save native custody of %s: launch %+v, %v", token, launch, err)
	}
	held, err := r.st.HasTaskClaim(r.ctx, token)
	if err != nil || !held {
		t.Fatalf("read native custody of %s: held %v, %v", token, held, err)
	}
	return launch
}

func assertReleaseStoppedRetroUnchanged(t *testing.T, r *retroOutboxRig, machine *supervise.Machine, beforeMemory, beforeSaved supervise.Claim) {
	t.Helper()
	machine.Wait()
	saved, found, err := r.st.ReadClaim(r.ctx, beforeSaved.Token)
	if err != nil || !found {
		t.Fatalf("read the released claim %s: found %v, %v", beforeSaved.Token, found, err)
	}
	for _, c := range []struct {
		where       string
		got, before supervise.Claim
	}{{"in memory", machine.Claim(), beforeMemory}, {"in storage", saved, beforeSaved}} {
		got, before := c.got, c.before
		if got.LastStartRow != before.LastStartRow || !got.ProjectReleased() || got.Session != before.Session ||
			!reflect.DeepEqual(got.Pending, before.Pending) || got.Generation != before.Generation ||
			!reflect.DeepEqual(got.Locator, before.Locator) || !got.ProcessEndedAt().Equal(before.ProcessEndedAt()) {
			t.Errorf("the released claim %s has start row %d, state %s, release mark %t, pending %+v, session %q, generation %d, locator %+v, ended %v; want row %d, queued with the release mark, pending %+v, session %q, generation %d, locator %+v, ended %v",
				c.where, got.LastStartRow, got.State, got.ProjectReleaseStopped, got.Pending, got.Session, got.Generation, got.Locator, got.ProcessEndedAt(),
				before.LastStartRow, before.Pending, before.Session, before.Generation, before.Locator, before.ProcessEndedAt())
		}
	}
	assertReleaseStoppedRetroCalls(t, r, beforeSaved.Token)
}

func assertReleaseStoppedRetroCalls(t *testing.T, r *retroOutboxRig, token claim.Token) {
	t.Helper()
	var resumes, spawns int
	for _, call := range r.rt.Calls() {
		if call.Spec.Claim != token {
			continue
		}
		switch call.Method {
		case "Resume":
			resumes++
		case "Spawn":
			spawns++
		}
	}
	if resumes != 1 || spawns != 0 || len(r.promptsOf(token)) != 1 || len(r.facts.facts()) != 0 {
		t.Errorf("the original session has %d resumes, %d spawns, %d prompts and %d facts, want 1 resume, 0 spawns, 1 prompt and 0 facts",
			resumes, spawns, len(r.promptsOf(token)), len(r.facts.facts()))
	}
}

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

func releaseStoppedClaimOf(r *retroOutboxRig, issue record.Issue, role claim.Role) (*supervise.Machine, claim.Token) {
	r.t.Helper()
	token := mustClaimToken(r.t, issue.Key, role)
	machine, _, err := createPinnedForTest(r.t, r.sup, r.ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, TreeEpoch: 1,
		Issue: issue.Key, Role: role, Generation: 1, State: supervise.StateQueued, ProjectReleaseStopped: true,
		Session: retroAgentSession, SessionFile: sessionFileOf(retroAgentSession)})
	if err != nil {
		r.t.Fatalf("record the %s of %s the project release stopped: %v", role, issue.Key, err)
	}
	r.sup.deps.Conns.(*fake.Conns).Register(token, fake.NewConn())
	return machine, token
}

func TestProjectReleaseOnlyWaitsForAQueuedRootRetroWake(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		queued bool
		fenced bool
	}{
		{name: "a listener can wake the architect later"},
		{name: "the listener already queued its wake", queued: true},
		{name: "a later stop fences the queued wake", queued: true, fenced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			architect, token := releaseStoppedClaimOf(r, root, claim.RoleArchitect)
			r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
			before := architect.Claim()
			if !before.ProjectReleased() || before.Pending != nil || before.Locator != nil {
				t.Fatalf("the root architect before the boot is %+v, want the released original with no pending delivery", before)
			}
			listener := r.wakeEngine()
			wake := func() {
				applyFact(t, r.pool, "listener", "finding-of-"+root.Key, intake.ListenerWake{Kind: intake.ListenerWakeRole,
					Role: string(token), At: time.Now(), Report: "finding-of-" + root.Key}, listener)
			}
			if tc.queued {
				wake()
			}
			rows := func() []record.OutboxRow {
				t.Helper()
				queued, err := r.runner.listDue(r.ctx, root.Key, []record.OutboxKind{record.OutboxKindSupervise}, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				return queued
			}
			if tc.fenced {
				starts := rows()
				if len(starts) != 1 {
					t.Fatalf("the listener queued %d wakes before the stop, want one", len(starts))
				}
				if err := store.TransactScoped(r.ctx, r.pool, "fence the queued wake", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
					return store.RecordClaimStartStop(ctx, tx, token, starts[0].ID)
				}); err != nil {
					t.Fatal(err)
				}
				stored, found, err := r.st.ReadClaim(r.ctx, token)
				if err != nil || !found || !stored.ProjectReleased() || stored.StoppedStartRow != starts[0].ID {
					t.Fatalf("the stored released claim after the stop is %+v, found=%t, err=%v; want wake row %d fenced", stored, found, err, starts[0].ID)
				}
			}
			wantStart := tc.queued && !tc.fenced
			stopped := store.ProjectReleaseClaim{Token: token, Tree: root.Tree, Issue: root.Key,
				Role: claim.RoleArchitect, Session: before.Session, State: supervise.StateWorking}
			leaves, err := r.runner.bootLeaves(r.ctx, []store.ProjectReleaseClaim{stopped})
			if err != nil {
				t.Fatal(err)
			}
			if left, ok := leaves[token]; !ok || left == wantStart {
				t.Errorf("release predicts the root architect starts %t, want %t; found a prediction %t", !left, wantStart, ok)
			}
			_, waits, err := r.runner.bootStartComing(r.ctx, supervise.ClaimView{Claim: before})
			if err != nil {
				t.Fatal(err)
			}
			if waits != wantStart {
				t.Errorf("delivery waits for the root architect's boot start %t, want %t", waits, wantStart)
			}

			cfg := testConfig(t)
			cfg.Project, cfg.AdmissionCap = "LEGION", 2
			log := quietLogger()
			engine, admission, handlers := composeWorkflow(r.records, cfg, workflow.Config{Project: "LEGION", Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour}, workflowtest.Core, time.Now, log)
			boot := &workflowRuntime{pool: r.pool, records: r.records, engine: engine, admission: admission,
				handlers: handlers, projectID: "legion", dispatchProject: "LEGION", bootStore: r.st, log: log}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			boot.runBooted(ctx, 1)
			if err := ctx.Err(); err != nil {
				t.Fatalf("the daemon boot did not finish: %v", err)
			}
			source, event := boot.bootFact(1)
			if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				seen, err := r.records.Processed(ctx, tx, source, event)
				if err != nil {
					return err
				}
				if !seen {
					return fmt.Errorf("no durable fact for %s", event)
				}
				return nil
			}); err != nil {
				t.Fatalf("read the committed boot: %v", err)
			}
			if !tc.queued {
				if got := rows(); len(got) != 0 || !architect.Claim().ProjectReleased() {
					t.Fatalf("the boot without a queued wake left %+v and architect %+v, want no start and the release unchanged", got, architect.Claim())
				}
				wake()
			}
			starts := rows()
			if len(starts) != 1 {
				t.Fatalf("the real listener wake left %+v, want one exact wake row", starts)
			}
			payload, err := record.DecodeOutboxPayload(starts[0])
			if err != nil {
				t.Fatal(err)
			}
			start, ok := payload.(record.SuperviseRequest)
			if !ok || !start.RetroWake || start.Tree != root.Tree || start.Role != claim.RoleArchitect || start.WakeDetail != string(token) {
				t.Fatalf("queued wake = %+v, want the original root architect named %s", payload, token)
			}
			if err := r.runner.execute(r.ctx, starts[0]); err != nil {
				t.Fatalf("apply the actual listener wake: %v", err)
			}
			architect.Wait()
			got := architect.Claim()
			if tc.fenced {
				if !got.ProjectReleased() || got.Session != before.Session || got.Locator != nil || got.Pending != nil || got.LastStartRow != before.LastStartRow {
					t.Fatalf("the architect after executing the fenced wake is %+v, want the stopped original", got)
				}
				t.Logf("the outbox discarded listener wake %d and kept the original root architect released", starts[0].ID)
				return
			}
			if got.ProjectReleased() || got.Session != before.Session || got.Pending == nil || !got.Pending.RetroWake() || got.LastStartRow != starts[0].ID {
				t.Fatalf("the root architect after its exact wake = %+v, want old session %s started by row %d", got, before.Session, starts[0].ID)
			}
			relaunchedInItsSession(t, r.rt, token)
		})
	}
}
