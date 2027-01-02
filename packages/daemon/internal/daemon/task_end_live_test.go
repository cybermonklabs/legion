//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The task-end exercise of scripts/e2e/task-end-live.sh (scripts/e2e/docs/task-end-live.md). It
// runs on a copy of the stack built from this checkout: the daemon tests' scratch PostgreSQL, a real
// Dispatch and NATS, and the daemon. The driver plays the root's architect for its plan writes, the
// workers of its tasks, and a person for the stop and the verification. The sidecar reads each
// notice that the listener delivered on the architect's role topic, the topic that the daemon
// publishes a task end to (outbox.go, deliverNotice), and nothing that the daemon wrote but did not
// deliver.
//
// TASK_END_MODE=scratch runs it; without that setting the test skips, and a skip is not a pass.
// TASK_END_CONTROL names one failing control: wrong-topic (the sidecar reads the root's implementer
// topic, which gets no task end) or no-stop (the person never stops s, so the stopped end never
// happens). Each control must fail at a MISSING line.
const (
	taskEndReasonR = "Task r is no longer needed: the task-end exercise removes it."
	taskEndReasonS = "Task s was stopped by a person: the task-end exercise removes it."
	taskEndWindow  = 90 * time.Second
)

// taskEndSeen is one delivered task-finished notice, as the sidecar read it.
type taskEndSeen struct {
	at     time.Time
	task   string
	ended  string
	reason string
	key    string
}

// taskEndWant is one end the fixture drives, and the notice the check requires for it.
type taskEndWant struct {
	step   string
	task   string
	ended  string
	reason string
}

func TestTaskEndLive(t *testing.T) {
	mode, control := os.Getenv("TASK_END_MODE"), os.Getenv("TASK_END_CONTROL")
	if mode == "" {
		t.Skip("TASK_END_MODE is unset: run scripts/e2e/task-end-live.sh; a skip is not a pass")
	}
	if mode != "scratch" {
		t.Fatalf("TASK_END_MODE=%q: this test runs the scratch copy only; scripts/e2e/task-end-live.sh --target deployed drives a deployed stack", mode)
	}
	switch control {
	case "", "wrong-topic", "no-stop":
	default:
		t.Fatalf("TASK_END_CONTROL=%q: want wrong-topic or no-stop", control)
	}
	started := time.Now().UTC()
	r, client := newTypedPlanRig(t)
	recordOutboxWrites(t, r.st.Pool())
	architect := r.worker(claim.RoleArchitect)
	topic := notify.RoleTopicPrefix + string(architect.token)
	observed := topic
	if control == "wrong-topic" {
		observed = notify.RoleTopicPrefix + string(r.tokenOf(r.key, claim.RoleImplementer))
	}
	t.Logf("TASK-END root %s, architect topic %s, sidecar reads %s", r.key, topic, observed)

	// The sidecar: every task-finished notice the listener delivered on the topic it reads.
	seenAt := map[string]time.Time{}
	sidecar := func() []taskEndSeen {
		var seen []taskEndSeen
		for _, entry := range taskFinishedPublishes(t, r.notices.acceptedOn(observed)) {
			var notice record.Notice
			if err := json.Unmarshal([]byte(entry.Payload), &notice); err != nil || notice.TaskFinished == nil {
				t.Fatalf("the sidecar read a task-finished delivery it cannot decode: %q (%v)", entry.Payload, err)
			}
			at, ok := seenAt[entry.DedupeKey]
			if !ok {
				at = time.Now().UTC()
				seenAt[entry.DedupeKey] = at
			}
			seen = append(seen, taskEndSeen{at: at, task: notice.TaskFinished.Task, ended: notice.TaskFinished.Ended,
				reason: notice.Reason, key: entry.DedupeKey})
		}
		return dedupeSeen(seen)
	}
	// await waits, within the window, for the notice of one end, and reports whether it came.
	await := func(want taskEndWant) bool {
		return testwait.Holds(taskEndWindow, 100*time.Millisecond, func() bool {
			return countSeen(sidecar(), want) > 0
		})
	}

	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	w := ":::plan_task{#w role=\"implementer\" merges=\"false\"}\nWrite w.txt and report it.\n:::\n\n"
	s := fmt.Sprintf(":::plan_task{#s role=\"implementer\" needs=%q merges=\"false\"}\nRun until a person stops this task.\n:::\n\n", block+"w")
	rt := fmt.Sprintf(":::plan_task{#r role=\"tester\" needs=%[1]q attests=%[1]q}\nWait for s, then check it.\n:::\n", block+"s")
	artifact := r.document("plan.md", w+s+rt)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register plan version 1 (w, s, r) = %d %s", status, body)
	}
	approveTypedPlan(r)
	t.Logf("TASK-END fixture: spec approved, plan version 1 selected with tasks w, s and r")

	var wants []taskEndWant
	passed := map[string]bool{}

	// W ends done.
	worker, start := takePlanTask(r, client, "w", claim.RoleImplementer)
	head := r.repo.Commit(t, claim.IssueBranch(r.key), map[string]string{"w.txt": "w\n"}, "write w")
	submitTypedPlanReport(t, client, worker, start, report.Facts{Summary: "Wrote w.txt.", Commit: head, Body: `{"summary":"Wrote w.txt."}`})
	worker.endTurn()
	wants = append(wants, taskEndWant{"w passes", "w", "done", ""})
	passed["w passes"] = await(wants[len(wants)-1])

	// S starts, and R waits for it. A later plan version removes R with a reason.
	stopper, running := takePlanTask(r, client, "s", claim.RoleImplementer)
	doc := r.upload("plan.md", w+s, r.live(artifact).Token)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: architect.grant(), Issue: r.key, ArtifactID: doc.id, Version: doc.version,
		Cancellations: []report.PlanTaskCancellation{{Task: "r", Reason: taskEndReasonR}},
	}, false); status != http.StatusOK {
		t.Fatalf("register plan version %d, which removes r = %d %s", doc.version, status, body)
	}
	wants = append(wants, taskEndWant{"plan removes r", "r", "cancelled", taskEndReasonR})
	passed["plan removes r"] = await(wants[len(wants)-1])

	// A person stops S: a close of its release that names its attempt and the team run of it.
	if control != "no-stop" {
		view := readTypedPlan(t, client, r.key)
		slot := typedPlanSlot(t, view, "s")
		attempt := attestationAttempt(t, view, running.Run)
		r.person(http.MethodPost, "/api/v2/issues/"+r.key+"/tasks/"+url.PathEscape(slot.Key)+"/release/close",
			dispatch.TaskReleaseClose{TeamRun: attempt.TeamRun, Attempt: running.Run}, http.StatusOK, nil)
		t.Logf("TASK-END a person closed the release of s: attempt %s, team run %s", running.Run, attempt.TeamRun)
	} else {
		t.Logf("TASK-END control no-stop: nobody closes the release of s")
	}
	stopper.endTurn()
	wants = append(wants, taskEndWant{"person stops s", "s", "stopped", ""})
	passed["person stops s"] = await(wants[len(wants)-1])

	// The verification passes, so the root can close once no task is left.
	const negative = "Remove w.txt so the check cannot find it on the default branch."
	verification := r.document("verification.md", fmt.Sprintf(":::check{#w-file when=\"default_branch\" surface=\"cli\" run=\"git cat-file -e HEAD:w.txt\" negative_control=%q}\nThe default branch holds w.txt.\n:::\n", negative))
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	published := r.repo.Commit(t, "main", map[string]string{"w.txt": "w\n"}, "publish w.txt")
	r.person(http.MethodPost, "/api/v1/issues/"+r.key+"/results", map[string]string{
		"check": "w-file", "verdict": "pass", "commit": published, "observed": "w.txt is on the default branch.", "negative_control": negative,
	}, http.StatusCreated, nil)

	// A later plan version removes S with a reason. The root then closes.
	last := r.upload("plan.md", w, r.live(artifact).Token)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: architect.grant(), Issue: r.key, ArtifactID: last.id, Version: last.version,
		Cancellations: []report.PlanTaskCancellation{{Task: "s", Reason: taskEndReasonS}},
	}, false); status != http.StatusOK {
		t.Fatalf("register plan version %d, which removes s = %d %s", last.version, status, body)
	}
	wants = append(wants, taskEndWant{"plan removes s", "s", "cancelled", taskEndReasonS})
	passed["plan removes s"] = await(wants[len(wants)-1])

	closePath := "/api/v2/issues/" + r.key + "/close"
	var closeState dispatch.CloseState
	closed := testwait.Holds(taskEndWindow, 250*time.Millisecond, func() bool {
		r.person(http.MethodGet, closePath, nil, http.StatusOK, &closeState)
		return closeState.State == "closed"
	})
	// A settle window after the last end: a late or repeated notice shows here.
	time.Sleep(10 * time.Second)
	seen := sidecar()
	written := writtenNotices(t, r.st.Pool(), r.key, taskFinishedKind)
	failures := reportTaskEnds(t, started, r.key, observed, wants, passed, seen, len(written), closed, closeState)
	for _, failure := range failures {
		t.Log(failure)
	}
	if all := r.notices.acceptedOn(observed); len(seen) == 0 && len(all) == 0 {
		t.Fatalf("UNKNOWN: the sidecar observed no notice of any kind on %s; it could not see the ends, so nothing passed", observed)
	}
	if len(failures) > 0 {
		t.Fatalf("FAIL: %s", strings.Join(failures, "; "))
	}
	t.Logf("PASS: one task-finished notice per end, each naming its task and outcome, and the root closed after the removal of s")
}

// dedupeSeen keeps one entry for each delivery key: a listener that answers one publish twice
// (a retry of the same key and bytes) delivered one notice.
func dedupeSeen(seen []taskEndSeen) []taskEndSeen {
	keys := map[string]bool{}
	var kept []taskEndSeen
	for _, entry := range seen {
		if entry.key != "" && keys[entry.key] {
			continue
		}
		keys[entry.key] = true
		kept = append(kept, entry)
	}
	return kept
}

func countSeen(seen []taskEndSeen, want taskEndWant) int {
	count := 0
	for _, entry := range seen {
		if entry.task == want.task && entry.ended == want.ended {
			count++
		}
	}
	return count
}

// reportTaskEnds prints the expected observation as a table and returns each line that failed.
func reportTaskEnds(t *testing.T, started time.Time, root, observed string, wants []taskEndWant, passed map[string]bool,
	seen []taskEndSeen, written int, closed bool, closeState dispatch.CloseState) []string {
	t.Helper()
	var failures []string
	var b strings.Builder
	fmt.Fprintf(&b, "\nTASK-END OBSERVATION root=%s topic=%s since=%s\n", root, observed, started.Format(time.RFC3339))
	fmt.Fprintf(&b, "%-16s %-4s %-10s %-9s %-8s %s\n", "STEP", "TASK", "OUTCOME", "NOTICES", "VERDICT", "REASON")
	for _, want := range wants {
		count := countSeen(seen, want)
		verdict := "ok"
		reason := ""
		for _, entry := range seen {
			if entry.task == want.task && entry.ended == want.ended {
				reason = entry.reason
			}
		}
		switch {
		case count == 0:
			verdict = "MISSING"
		case count > 1:
			verdict = "REPEATED"
		case want.reason != "" && !strings.HasSuffix(reason, want.reason):
			verdict = "REASON"
		case !passed[want.step]:
			verdict = "LATE"
		}
		if verdict != "ok" {
			failures = append(failures, fmt.Sprintf("%s: %s %s %s (%d notices)", verdict, want.task, want.ended, want.step, count))
		}
		fmt.Fprintf(&b, "%-16s %-4s %-10s %-9d %-8s %q\n", want.step, want.task, want.ended, count, verdict, reason)
	}
	for _, entry := range seen {
		expected := false
		for _, want := range wants {
			expected = expected || entry.task == want.task && entry.ended == want.ended
		}
		if !expected {
			failures = append(failures, fmt.Sprintf("UNEXPECTED: %s %s", entry.task, entry.ended))
			fmt.Fprintf(&b, "%-16s %-4s %-10s %-9d %-8s %q\n", "(no such end)", entry.task, entry.ended, 1, "UNEXPECTED", entry.reason)
		}
	}
	rootVerdict := "ok"
	if !closed {
		rootVerdict = "OPEN"
		failures = append(failures, fmt.Sprintf("OPEN: root %s is %s after the removal of s, want closed", root, closeState.State))
	}
	fmt.Fprintf(&b, "%-16s %-4s %-10s %-9s %-8s %q\n", "root closes", "-", closeState.State, "-", rootVerdict, closeState.Disposition)
	fmt.Fprintf(&b, "delivered task-finished notices on the topic: %d; task-finished rows the daemon wrote for the root: %d\n", len(seen), written)
	for _, entry := range seen {
		fmt.Fprintf(&b, "  %s %s %s key=%s reason=%q\n", entry.at.Format(time.RFC3339Nano), entry.task, entry.ended, entry.key, entry.reason)
	}
	t.Log(b.String())
	return failures
}
