package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const reopenedTaskTurnEnd = `{"at": "2027-01-02T13:11:24.970711908Z", "died": true, "turn": true, "cause": "the process died: \"gone\"", "reported": false, "taskTurn": true, "generation": 1}`

func TestAnEarlierReleasesStartThatItsPauseEndedStartsOnceWithOneText(t *testing.T) {
	t.Parallel()
	for _, state := range []struct {
		name     string
		reopened bool
	}{{"the message was handed to the process that died", false}, {"the message was confirmed, then opened again when its process died in its turn", true}} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			checkEarlierReleasesStart(t, state.reopened)
		})
	}
}

func checkEarlierReleasesStart(t *testing.T, reopened bool) {
	t.Helper()
	const session = "ses_tester_3_CF0132"
	p := newPacedLaunchRig(t, dispatch.WorkflowTask{ID: "build", Role: "tester", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull},
		func(s *dispatch.WorkflowSnapshot) { s.PullRequests = openPullAt(pacedLaunchHead) })
	worker := mustClaimToken(t, custodyTestIssue, claim.RoleTester)
	recordImportedQueuedStart(t, p.st, worker, claim.RoleTester, p.dispatch.snapshot.Attempts[0].TeamRun)
	holdImportedStarts(p)
	if _, err := p.st.OpenTreeLifecycle(p.ctx, p.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	left := supervise.Claim{Token: worker, Project: p.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
		Role: claim.RoleTester, State: supervise.StateLaunching, Generation: 2, Session: session, SessionFile: "/sessions/tester.jsonl",
		PluginContract: api.DaemonAPIVersion(), PendingCause: supervise.CauseDied}
	left.SessionRun.Backend, left.SessionRun.Role = runtime.BackendOmp, left.Role
	left.Budgets.Deaths = 1
	const words = "Run the exact probes from the earlier release."
	at := time.Now().UTC()
	pending := supervise.Delivery{ID: bootStoreQueuedDelivery, Task: words, Role: left.Role, Phase: phase.Testing,
		Generation: 1, Entry: 7, PlanTask: "build", QueuedAt: at, Prompted: true}
	if reopened {
		if err := json.Unmarshal([]byte(reopenedTaskTurnEnd), &left.EndedWork); err != nil {
			t.Fatal(err)
		}
	} else {
		pending.DeliveredAt, pending.MarkedBy = at, runtime.NewSend(pending.ID).ID
		pending.ShimRecord = supervise.ShimRecord{Known: true, Generation: 1}
	}
	if _, err := p.st.PutClaimAndDelivery(p.ctx, left, pending); err != nil {
		t.Fatal(err)
	}
	stored, found, err := p.st.ReadClaim(p.ctx, worker)
	if err != nil || !found {
		t.Fatalf("read the earlier release's worker: found %t, %v", found, err)
	}
	unfinished, err := p.sup.restore(p.ctx, []supervise.Claim{stored})
	if err != nil || len(unfinished) != 1 || unfinished[0] != worker {
		t.Fatalf("restore = %v, %v, want the one unfinished worker", unfinished, err)
	}
	conn := fake.NewConn()
	p.conns.Register(worker, conn)
	boot := &supervision{supervisor: p.sup, runtime: p.rt, log: quietLogger()}
	if refused := boot.launchUnfinished(p.ctx, waitingLaunches(unfinished)); len(refused) != 0 {
		t.Fatalf("boot held the worker for a proof that its earlier start ended, which the runtime cannot give: %v", refused)
	}
	p.deliverSettled()
	resumes := p.rt.CallsOf("Resume")
	if spawns := p.rt.CallsOf("Spawn"); len(resumes) != 1 || len(spawns) != 0 {
		t.Fatalf("the earlier release's task made %d resumes and %d spawns, want one resume of its worker", len(resumes), len(spawns))
	}
	m, unpin, found, err := p.sup.MachineOf(p.ctx, worker)
	if err != nil || !found {
		t.Fatalf("read the resumed worker: found %t, %v", found, err)
	}
	defer unpin()
	p.sayReady(worker, m)
	m.Wait()
	p.deliverSettled()
	m.Wait()
	resumes = p.rt.CallsOf("Resume")
	if spawns := p.rt.CallsOf("Spawn"); len(resumes) != 1 || len(spawns) != 0 || resumes[0].Spec.Claim != worker || resumes[0].Spec.Session != session {
		t.Fatalf("after its process was ready the task made %d resumes and %d spawns, want the one resume of %s in %s", len(resumes), len(spawns), worker, session)
	}
	launch := p.launch()
	if launch.Attempt != custodyTestAttempt || launch.Claim != worker || launch.Session != session ||
		launch.ProcessGeneration != resumes[0].Spec.Generation || launch.ProcessLocator == nil {
		t.Fatalf("the earlier release's attempt is not bound to the one process: %+v", launch)
	}
	sent := conn.Prompts()
	if len(sent) != 1 || sent[0].DeliveryID != pending.ID || sent[0].Message == words {
		t.Fatalf("the process was sent %+v, want one brief of the attempt under the earlier release's message ID", sent)
	}
	if told := "Your previous turn on this task was interrupted."; reopened && !strings.Contains(sent[0].Message, told) {
		t.Fatalf("the one text does not tell the agent that its turn on the task was cut: %q", sent[0].Message)
	}
}
