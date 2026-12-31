//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func exerciseRetainedNativeReassessment(t *testing.T, r *ownerStepsRig, client *dispatch.HTTPClient,
	github *doneByChecksGitHub, plan *dispatch.WorkflowPlan, before record.ProductionCheck, originalTester claim.Token) {
	t.Helper()
	checks := &doneByChecksRig{stepRecordsRig: r.stepRecordsRig, standIn: github}
	work := &tasksRig{ownerStepsRig: r, ended: map[claim.Token]bool{}}
	var implementation, testingTask string
	for _, task := range plan.Tasks {
		switch claim.Role(task.Role) {
		case claim.RoleImplementer:
			if implementation != "" {
				t.Fatalf("the retained plan splits into more than one implementation: %+v", plan.Tasks)
			}
			implementation = task.ID
		case claim.RoleTester:
			if testingTask != "" {
				t.Fatalf("the retained plan splits into more than one testing task: %+v", plan.Tasks)
			}
			testingTask = task.ID
		}
	}
	if implementation == "" || testingTask == "" || implementation == testingTask {
		t.Fatalf("the retained plan did not continue as two distinct native roles: %+v", plan.Tasks)
	}
	r.number++
	// The integrated base (275c9ba9) published GitHub's opened event of this pull request and waited
	// for the daemon's processed_events row of it. The all-tree has no GitHub consumer (4e533335; the
	// intake keeps legion-go-<project>-github only as an old consumer name to delete) and reads no
	// pull request (d7a83bf7), so that row is never written. A native task's pull request is
	// Dispatch's, and the scratch Dispatch of TestRetainedReassessmentFromTheReleasedPlanWriter reads
	// GitHub through this stand-in (DISPATCH_GITHUB_API_BASE); an implementer's typed report names
	// only its commit (TestPlanWithLoneImplementerRuns submits one with no pull request at all). So
	// the stand-in holds the pull request open for Dispatch's reads, and no daemon-side event is
	// published or awaited.
	github.open(r.number, claim.IssueBranch(r.key), stepRecordsHead)
	implementer, implementationStart := takeTypedPlanTask(work, implementation)
	submitTypedPlanReport(t, client, implementer, implementationStart, report.Facts{
		Summary: "Implemented the retained task.",
		Commit:  stepRecordsHead,
		Body:    `{"summary":"Implemented the retained task."}`,
	})

	var tester *stepClaimant
	var start reportTaskIdentity
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the original issue's native tester to take its later task", func() bool {
		work.attach()
		for _, worker := range r.claims {
			if worker.issue != r.key || worker.role != claim.RoleTester {
				continue
			}
			select {
			case prompt := <-worker.prompts:
				prefix, tail, ok := strings.Cut(prompt.Message, "\n\nTask report identity: ")
				if !ok || !strings.Contains(prefix, " of "+r.key+" as tester.") {
					continue
				}
				if err := json.Unmarshal([]byte(tail), &start); err != nil || start.Phase != phase.Testing ||
					start.Run == "" || start.Launch == 0 || start.BindingID == "" {
					t.Fatalf("the native tester prompt did not carry exact testing launch custody: %+v: %v", start, err)
				}
				tester = worker
				return true
			default:
			}
		}
		return false
	})
	readClaim := func() supervise.Claim {
		t.Helper()
		worker, found, err := r.st.ReadClaim(t.Context(), tester.token)
		if err != nil || !found {
			t.Fatalf("read the native tester's durable claim: found %t, %v", found, err)
		}
		return worker
	}
	started := readClaim()
	if started.Pending == nil || started.Pending.TaskLaunch == nil || started.Pending.TaskLaunch.Attempt != start.Run ||
		started.Pending.TaskLaunch.Launch != start.Launch || started.Pending.ID != start.BindingID ||
		started.Locator == nil || started.Session != tester.session {
		t.Fatalf("the native tester did not take the exact launch: %+v, prompt %+v", started, start)
	}
	oldAttempt, found := taskAttemptOf(readTypedPlan(t, client, r.key), start.Run)
	if !found || oldAttempt.Definition.Role != string(claim.RoleTester) || len(oldAttempt.Launches) != 1 ||
		oldAttempt.Launches[0].Number != start.Launch || oldAttempt.Launches[0].Session != tester.session {
		t.Fatalf("Dispatch did not retain the same testing worker: %+v", oldAttempt)
	}
	if testKey := oldAttempt.Definition.ID; testKey != testingTask {
		t.Fatalf("the later tester took task %q, want the imported testing task %q", testKey, testingTask)
	}
	r.rt.ScriptProbeOf(tester.token, fake.ProbeResult{Kind: runtime.Gone})
	tester.closeConn()
	tester.waitState(supervise.StateFailed)
	checks.awaitProcessed("task-launch-failed", start.BindingID)
	failed := readClaim()
	if failed.Pending == nil || failed.Pending.TaskLaunch == nil || *failed.Pending.TaskLaunch != *started.Pending.TaskLaunch ||
		failed.Pending.ID != start.BindingID || !failed.Pending.Interrupted || failed.ProcessEnded.Generation != started.Generation ||
		failed.ProcessEnded.Incarnation != started.Locator.Incarnation {
		t.Fatalf("the failed native tester lost the taken task or exact process end: %+v", failed)
	}
	if after := readProductionCheck(t, r.st.Pool(), r.records, r.key); !reflect.DeepEqual(after, before) {
		t.Fatalf("the native task failure changed the pending reassessment: before %+v, after %+v", before, after)
	}

	var wakeID int64
	if err := r.st.Pool().QueryRow(t.Context(), `update outbox set next_at = now()
		where issue = $1 and kind = 'check_wake' and (payload->>'look')::int = $2
			and (payload->>'openedAt')::timestamptz = $3 and (payload->>'wakeAt')::timestamptz = $4 returning id`,
		r.key, before.Looks, before.OpenedAt, before.WakeAt).Scan(&wakeID); err != nil {
		t.Fatalf("release the exact old pending reassessment wake: %v", err)
	}
	checks.awaitProcessed("outbox", fmt.Sprintf("check-wake:%s:%d", r.key, wakeID))
	var look record.ProductionCheck
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the original assessment to open look two with a new ID", func() bool {
		look = readProductionCheck(t, r.st.Pool(), r.records, r.key)
		return look.Open() && look.LookOpen && look.Looks == 2 && look.OpenedAt.Equal(before.OpenedAt) &&
			look.LookID != "" && look.LookID != before.LookID && look.MergeSHA == before.MergeSHA
	})
	production := r.worker(claim.RoleTester)
	if production.token != originalTester || production.token == tester.token {
		t.Fatalf("the wake did not target the original production tester %s: got %s, native tester %s",
			originalTester, production.token, tester.token)
	}
	prompt, received := production.receiveWithin(stepRecordsWait, checks.relaunched)
	if !received || prompt.DeliveryID == "" {
		t.Fatalf("the original tester did not receive a delivery for look %d", look.Looks)
	}
	opened, openedErr := checkOpenedAt(prompt.Message)
	lookID, idErr := lookIDOf(prompt.Message)
	if openedErr != nil || idErr != nil || !opened.Equal(before.OpenedAt) || lookID != look.LookID {
		t.Fatalf("the original worker received another assessment: opened %s, look %s, want %s/%s; decode errors %v, %v",
			opened, lookID, before.OpenedAt, look.LookID, openedErr, idErr)
	}
	production.answer()
	production.send(shimwire.AgentStart{DeliveryID: prompt.DeliveryID})
	var confirmed supervise.Claim
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond,
		"the original tester to confirm this exact reassessment delivery", func() bool {
			var found bool
			var err error
			confirmed, found, err = r.st.ReadClaim(t.Context(), originalTester)
			if err != nil || !found {
				t.Fatalf("read the old tester: found %t, %v", found, err)
			}
			return confirmed.State == supervise.StateWorking && confirmed.Pending != nil &&
				confirmed.Pending.ID == prompt.DeliveryID && !confirmed.Pending.ConfirmedAt.IsZero()
		})
	pending := confirmed.Pending
	if pending.TaskLaunch != nil || pending.LookID != lookID || pending.LookID == before.LookID ||
		pending.CheckLook.Look != look.Looks || !pending.CheckLook.OpenedAt.Equal(opened) {
		t.Fatalf("the original tester confirmed a different delivery: %+v; previous look %s, current look %s",
			pending, before.LookID, lookID)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the delivered reassessment start to clear its queue row", func() bool {
		var remains bool
		err := r.st.Pool().QueryRow(t.Context(), `select exists(select 1 from outbox
			where issue = $1 and kind = 'supervise' and 'outbox:' || id::text = $2)`, r.key, prompt.DeliveryID).Scan(&remains)
		if err != nil {
			t.Fatal(err)
		}
		return !remains
	})
	t.Logf("REASSESSMENT_WAKE_DELIVERED issue=%s tester=%s delivery=%s look=%s confirmed=%s",
		r.key, originalTester, prompt.DeliveryID, lookID, pending.ConfirmedAt.UTC().Format(time.RFC3339Nano))
	if now := readClaim(); now.State != failed.State || now.Generation != failed.Generation || !reflect.DeepEqual(now.Pending, failed.Pending) {
		t.Fatalf("the production-check wake restarted or changed the failed native tester: before %+v, after %+v", failed, now)
	}
	latest, found := taskAttemptOf(readTypedPlan(t, client, r.key), start.Run)
	if !found || latest.Current != oldAttempt.Current || len(latest.Launches) != len(oldAttempt.Launches) || latest.Report != nil {
		t.Fatalf("the production-check wake changed the original testing attempt: %+v", latest)
	}
	t.Logf("REASSESSMENT_NATIVE_FAILURE_KEPT issue=%s binding=%s check=%s look=%s", r.key, start.BindingID, before.LookID, look.LookID)
}
