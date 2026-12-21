package admit

import (
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A re-admitted orphan carries its run with its plan (record.Store.CarryPlan, carried), and the
// carry copies the run's attestations to the new generation with its tasks. So a done task that
// implements and tests its own work keeps its own evidence there, and an open task whose
// attestation reaches it through a tester that read both finishes at the hand-over's settle.
//
// Seeded at generation 1 of child, an attesting run in implementing under a root that lingers: t
// implements, passed at head-t, the read of its own head standing; u implements and tests its own
// work, done at head-u; v tests t and u, passed, its join and its passes of them at their passed
// heads; r implements and runs; m merges and waits on v and r. Where the subtest carries it, u's own
// test passed u at head-u. The hand-over that admits the orphan again is the real fact. The control
// seeds no own evidence of u, which no writer of Go leaves on a done u: t then stays passed after the
// hand-over's settle, and nothing is started, joined or read for it.
func TestAReadmittedOrphanKeepsTheOwnEvidenceOfItsDoneImplementer(t *testing.T) {
	t.Parallel()
	for _, own := range []bool{true, false} {
		name := "u's own evidence is carried"
		if !own {
			name = "control: u holds no own evidence"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			const root, child, repo, artifact = "LEGION-208", "LEGION-209", "acme/widgets", "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26"
			until := fixedNow.Add(time.Hour)
			parent := root
			version := record.PlanVersion{Issue: child, Generation: 1, Version: 1, ArtifactID: "artifact-plan-209", Source: record.PlanSourceOwner,
				GivenBy: "legion-legion-legion-208-architect", GivenAt: fixedNow.Add(-time.Hour)}
			tasks := []record.PlanTask{
				{Issue: child, Generation: 1, Task: "t", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting},
				{Issue: child, Generation: 1, Task: "u", PlanVersion: 1, BlockText: "Build and test the gear.", State: record.TaskWaiting},
				{Issue: child, Generation: 1, Task: "r", PlanVersion: 1, BlockText: "Build the frame.", State: record.TaskWaiting},
				{Issue: child, Generation: 1, Task: "v", PlanVersion: 1, BlockText: "Test the widget and the gear.", Needs: []string{"t", "u"},
					State: record.TaskWaiting},
				{Issue: child, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Merge the work.", Needs: []string{"v", "r"}, Merges: true,
					State: record.TaskWaiting},
			}
			steps := []record.PlanStep{
				{Issue: child, Generation: 1, Task: "t", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-t"},
				{Issue: child, Generation: 1, Task: "u", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-u"},
				{Issue: child, Generation: 1, Task: "u", Position: 2, Role: "tester", Type: "testing", Agent: "test-u"},
				{Issue: child, Generation: 1, Task: "r", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-r"},
				{Issue: child, Generation: 1, Task: "v", Position: 1, Role: "tester", Type: "testing", Agent: "test-v"},
				{Issue: child, Generation: 1, Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-m"},
			}
			evidence := []record.Attestation{
				{Issue: child, Generation: 1, Task: "t", Attester: "v", Position: 1, Entry: 1, Attempt: 1, SourceHead: "head-t", ReadHead: "head-v",
					Verdict: "pass"},
				{Issue: child, Generation: 1, Task: "u", Attester: "v", Position: 1, Entry: 1, Attempt: 1, SourceHead: "head-u", ReadHead: "head-v",
					Verdict: "pass"},
			}
			if own {
				evidence = append(evidence, record.Attestation{Issue: child, Generation: 1, Task: "u", Attester: "u", Position: 2, Entry: 1,
					SourceHead: "head-u", ReadHead: "head-u", Verdict: "pass"})
			}
			// Seeded.
			inTx(t, pool, func(tx pgx.Tx) {
				for _, err := range []error{
					seedPut(ctx, tx, records, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
						Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
					recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: child, Repo: repo, DefaultBranch: "main", GitHubRepo: repo,
						Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
						Rank: "B", LastDispatchSeq: 1}),
					records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 2, ApprovedVersion: new(2)}),
					records.PutPlan(ctx, tx, version, tasks, steps),
					records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
					records.MarkRunStarted(ctx, tx, child, 1, root, fixedNow.Add(-2*time.Hour), true),
				} {
					if err != nil {
						t.Fatal(err)
					}
				}
				for _, at := range []struct {
					task     string
					position int
					state    record.TaskState
				}{{"t", 1, record.TaskPassed}, {"u", 2, record.TaskDone}, {"v", 1, record.TaskPassed}, {"r", 1, record.TaskRunning}} {
					if err := records.MoveTask(ctx, tx, storedTaskID(t, tx, records, child, 1, at.task),
						record.TaskPlace{Kind: record.PlaceStep, Position: at.position}, at.state); err != nil {
						t.Fatal(err)
					}
				}
				for _, id := range []string{"t", "u", "v"} {
					if err := records.SetPassedHead(ctx, tx, child, 1, id, "head-"+id); err != nil {
						t.Fatal(err)
					}
				}
				for _, a := range evidence {
					if err := records.PutAttestation(ctx, tx, a); err != nil {
						t.Fatal(err)
					}
				}
				stored, err := records.Plan(ctx, tx, child, 1)
				if err != nil {
					t.Fatal(err)
				}
				seededEvidence, err := records.Attestations(ctx, tx, child, 1)
				if err != nil {
					t.Fatal(err)
				}
				compared, ready := stored.ReadInputs("t", seededEvidence)
				if !ready {
					t.Fatal("the inputs a read of t's head compares are not ready")
				}
				for id, inputs := range map[string]map[string]string{
					"t": {record.HeadReadKey("t"): "head-t", record.ReadInputsKey("t"): record.ReadInputsDigest(compared)},
					"u": {record.HeadReadKey("u"): "head-u"},
					"v": {"t": "head-t", "u": "head-u"},
				} {
					if err := records.SetJoinedHeads(ctx, tx, child, 1, id, "head-"+id, inputs); err != nil {
						t.Fatal(err)
					}
				}
				seeded, err := records.Issue(ctx, tx, child)
				if err != nil || seeded == nil {
					t.Fatalf("read the child's seeded record: %+v, %v", seeded, err)
				}
				if err := seedIssueAt(ctx, tx, records, *seeded, phase.Implementing); err != nil {
					t.Fatal(err)
				}
			})

			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: 2, Type: "issue.updated",
				Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
			if got := issue(t, pool, child); got.Tree != child || got.Generation != 2 {
				t.Fatalf("handed-over child = %s generation %d, want its own tree at generation 2", got.Tree, got.Generation)
			}

			var carried *record.StoredPlan
			var attested []record.Attestation
			inTx(t, pool, func(tx pgx.Tx) {
				var err error
				if carried, err = records.Plan(ctx, tx, child, 2); err != nil || carried == nil {
					t.Fatalf("the plan of %s at generation 2 = %+v, %v; want the carried plan", child, carried, err)
				}
				if attested, err = records.Attestations(ctx, tx, child, 2); err != nil {
					t.Fatal(err)
				}
			})
			var starts, joins, reads int
			for _, e := range effects(t, pool) {
				if e.issue != child {
					continue
				}
				switch p := e.payload.(type) {
				case record.SuperviseRequest:
					if p.Op == "start" && p.PlanTask == "t" && p.Generation == 2 {
						starts++
					}
				case record.TaskBranch:
					if p.Task == "t" && p.Generation == 2 && p.ReadAttestations {
						reads++
					} else if p.Task == "t" && p.Generation == 2 {
						joins++
					}
				}
			}
			taskT, _ := carried.TaskOf("t")
			taskU, _ := carried.TaskOf("u")
			taskV, _ := carried.TaskOf("v")
			t.Logf("generation 2 after the hand-over: t = %s at %+v pass %d; u = %s at %+v; v = %s at %+v wait %q; evidence %+v; "+
				"t's starts %d, joins %d, reads %d", taskT.State, taskT.Place, taskT.Counts.Pass, taskU.State, taskU.Place,
				taskV.State, taskV.Place, taskV.StepWait, attested, starts, joins, reads)
			ownCarried := false
			for _, a := range attested {
				if a.Task == "u" && a.Attester == "u" && a.Position == 2 && a.SourceHead == "head-u" && a.Verdict == "pass" {
					ownCarried = true
				}
			}
			if taskU.State != record.TaskDone {
				t.Fatalf("u at generation 2 is %s, want carried done", taskU.State)
			}
			if own {
				if !ownCarried {
					t.Fatalf("generation 2 holds evidence %+v, want u's own pass of u at head-u carried", attested)
				}
				if taskT.State != record.TaskDone {
					t.Fatalf("t at generation 2 is %s at %+v, want done: its attestation reaches u through v, and u covers itself", taskT.State, taskT.Place)
				}
				return
			}
			if ownCarried {
				t.Fatalf("generation 2 holds u's own evidence %+v, which the control seeds none of", attested)
			}
			if taskT.State != record.TaskPassed || taskT.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) || taskT.Counts.Pass != 0 ||
				starts != 0 || joins != 0 || reads != 0 {
				t.Fatalf("with u uncovered, t at generation 2 is %s at %+v pass %d, with %d starts, %d joins and %d reads; want it passed at step 1 with none",
					taskT.State, taskT.Place, taskT.Counts.Pass, starts, joins, reads)
			}
		})
	}
}
