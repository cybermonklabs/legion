package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestRevAMovedWorkerWhoseLaunchHoldsItsSessionResumesOnceTheOldTreeLetsTheSandboxGo(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]error{
		"another tree holds the Sandbox": runtime.ErrPreviousTreeInUse,
		"the launch names a left tree":   runtime.ErrLaunchOfLeftTree,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const session, generation, oldTree = "ses-implementer", 3, "LEGION-200"
			p := newImportedBehindRelaunch(t, oldTree, session, generation, func(c *supervise.Claim) { c.State = supervise.StateQueued })
			p.sup.deps.Runtime = podWithoutTheWorkersLauncher{p.rt}
			if err := p.importWorkflow(); err != nil {
				t.Fatalf("import the task workflow: %v", err)
			}
			imported := p.launched()
			if imported.Session != session || imported.ProcessGeneration != 0 || imported.ProcessLocator != nil {
				t.Fatalf("the import recorded %+v", imported)
			}
			if _, err := p.st.Pool().Exec(p.ctx, `update issues set tree = key, parent = null where key = $1`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
			if _, err := p.st.OpenTreeLifecycle(p.ctx, p.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			held := fake.SpawnResult{Err: fmt.Errorf("launch the worker: %w", refusal)}
			p.rt.ScriptResume(held, held)
			m, unpin, found, err := p.sup.MachineOf(p.ctx, p.worker)
			if err != nil || !found {
				t.Fatalf("load the worker: found %t, %v", found, err)
			}
			t.Cleanup(unpin)

			p.deliverSettled()
			for tries := 1; tries <= 2; tries++ {
				m.Wait()
				row, c := p.launched(), m.Claim()
				t.Logf("after refusal %d: resumes %d, claim %s in tree %s at generation %d with session %q and %d charged; launch %d at generation %d, session %q, process %v, ended %v",
					tries, len(p.rt.CallsOf("Resume")), c.State, c.Tree, c.Generation, c.Session, c.Budgets.LaunchFailures,
					row.Launch, row.ProcessGeneration, row.Session, row.ProcessLocator, row.EndedAt)
				if len(p.rt.CallsOf("Resume")) != tries || row.ProcessGeneration != 0 || row.Session != session || row.EndedAt != nil ||
					c.State != supervise.StateQueued || c.Tree != custodyTestIssue || c.Session != session || c.Budgets.LaunchFailures != 0 {
					t.Fatalf("after refusal %d the launch = %+v and the claim = %+v\n%s", tries, row, c, p.logs.String())
				}
				p.nextPacedRead(p.dispatch.asked())
			}
			m.Wait()
			conn := fake.NewConn()
			p.conns.Register(p.worker, conn)
			p.sayReady(p.worker, m)
			m.Wait()
			p.deliverSettled()
			m.Wait()
			resumes, spawns := p.rt.CallsOf("Resume"), p.rt.CallsOf("Spawn")
			if len(resumes) != 3 || len(spawns) != 0 || resumes[2].Spec.Tree != custodyTestIssue {
				t.Fatalf("%d resumes and %d spawns, the last in tree %s; want the third resume in tree %s", len(resumes), len(spawns), resumes[len(resumes)-1].Spec.Tree, custodyTestIssue)
			}
			if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != imported.BindingID {
				t.Fatalf("the resumed agent was sent %+v, want delivery %s once", prompts, imported.BindingID)
			}
			row := p.launched()
			t.Logf("served: launch %d at generation %d in session %q, process %v", row.Launch, row.ProcessGeneration, row.Session, row.ProcessLocator)
			if row.TaskLaunch != imported.TaskLaunch || row.Session != session || row.EndedAt != nil || row.ProcessGeneration != m.Claim().Generation {
				t.Fatalf("the served launch is %+v, want launch %d in session %s", row, imported.Launch, session)
			}
		})
	}
}
