//go:build e2e

package daemon

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
)

const statesRetiredReads = "no-ci-results-reads"

var statesRetiredWorkflowRead = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/workflows/(\.github(%2[Ff]|/)workflows(%2[Ff]|/))?ci-results(-push)?\.yaml(/|$)`)

func init() {
	const fastLegacyReconcile = "fast-legacy-ci-reconcile"
	statesStackParts[fastLegacyReconcile] = func(r *statesProof) {
		r.dispatchEnv = append(r.dispatchEnv, "DISPATCH_TEST_CI_RECONCILE_INTERVAL=2s")
	}
	registerStatesCase(statesCase{
		Name: statesRetiredReads, Order: 11, Repo: liveRepo,
		Stack: []string{fastLegacyReconcile},
		Issues: []statesIssueSpec{
			{row: "ci-reconcile", title: "Event-mode repair recovers a lost copy"},
			{row: "legacy-ci-reconcile", title: "Legacy CI reconcile recovers a missed terminal webhook"},
		},
		Run: (*statesProof).retiredWorkflowReads,
	})
}

func (r *statesProof) retiredWorkflowReads() {
	started := time.Now()
	fmt.Printf("== %s\n", statesRetiredReads)
	failed := len(r.failed)
	r.row("reconcile", func() {
		const completed = "dispatch delivery: delivery is not configured"
		passed := strings.Count(r.dispatch.output.String(), completed)
		r.appWait("reconcile", func() (bool, string) {
			current := strings.Count(r.dispatch.output.String(), completed)
			return current > passed, fmt.Sprintf("delivery completed %d passes, want more than %d", current, passed)
		})
		for _, read := range r.github.since(time.Time{}) {
			if statesRetiredWorkflowRead.MatchString(read.path) {
				r.fail("reconcile", "delivery reconcile read a retired workflow: %s", read.path)
			}
		}
	})
	r.row("event", func() {
		issue := r.issues["ci-reconcile"][0]
		head := issue.head("retired-workflows")
		r.appWait("event-intake-ready", func() (bool, string) {
			info, err := r.bus.js.ConsumerInfo(statesNotificationStream, consumernames.DispatchDeliveryDurable)
			return err == nil && info.PushBound, fmt.Sprintf("delivery consumer: %v, %v", info, err)
		})
		for index, row := range []struct{ name, event, branch string }{
			{"ci-results.yaml", "schedule", "main"},
			{"ci-results-push.yaml", "push", "topic"},
		} {
			run := statesRun{id: int64(issue.number)*100 + int64(index), name: row.name, status: "completed", conclusion: "success", startedAt: time.Now().Add(-time.Minute), completedAt: time.Now()}
			delivery := fmt.Sprintf("retired-workflow-%d", run.id)
			object := statesWorkflowRunObject(liveRepo, head, row.branch, run)
			object["path"], object["event"] = ".github/workflows/"+row.name, row.event
			r.listener.postAs("workflow_run", delivery, map[string]any{
				"action": "completed", "workflow_run": object, "repository": statesRepositoryHook(),
				"sender": map[string]any{"login": "fixture", "type": "User"},
			})
			subject := "notifications.github." + strings.ReplaceAll(liveRepo, "/", ".") + ".workflow." + strings.ReplaceAll(row.name, ".", "_") + ".completed"
			message, err := r.bus.js.GetLastMsg(statesNotificationStream, subject)
			if err != nil || !strings.Contains(string(message.Data), delivery) {
				r.fail("event-delivered", "workflow event %s did not reach %s: %v", delivery, subject, err)
			}
			r.appWait("event-delivered", func() (bool, string) {
				info, err := r.bus.js.ConsumerInfo(statesNotificationStream, consumernames.DispatchDeliveryDurable)
				return err == nil && info.AckFloor.Stream >= message.Sequence, fmt.Sprintf("delivery acknowledgment for %s: %v, %v", delivery, info, err)
			})
			if slices.ContainsFunc(r.github.since(time.Time{}), func(read statesLoggedRequest) bool {
				return strings.Contains(read.path, fmt.Sprintf("/actions/runs/%d", run.workflowRunID()))
			}) {
				r.fail("event", "Dispatch read retired workflow run %d after its completed event", run.workflowRunID())
			}
		}
	})
	r.row("ci-reconcile", func() {
		r.note("serving mode: event records")
		issue := r.issues["ci-reconcile"][0]
		head := issue.head("lost-copy")
		pull := r.open(issue, head, time.Now())
		run := statesRun{id: int64(issue.number)*100 + 3, name: statesCIJob, status: "in_progress", startedAt: time.Now().Add(-time.Minute)}
		r.listener.post("check_run", checkRunHook("created", pull, head, run))
		r.ciApplied("ci-reconcile", statesCopyIntake)
		run.status, run.conclusion, run.completedAt = "completed", "success", time.Now()
		r.github.holds(head, run)
		lost := r.loseTerminalCopy(pull, head, run)
		r.awaitReceiptRepair(head, run, lost, "ci-reconcile")
		r.appWait("ci-reconcile", func() (bool, string) {
			var conclusion string
			err := r.dispatchDB.QueryRow(r.t.Context(), `select conclusion from ci_check_runs
				where lower(repo) = $1 and head_sha = $2 and check_run_id = $3`, liveRepo, head, run.id).Scan(&conclusion)
			return err == nil && conclusion == "success", fmt.Sprintf("recovered run %d: conclusion %q, %v", run.id, conclusion, err)
		})
	})
	r.row("legacy-ci-reconcile", r.retiredWorkflowLegacyRepair)
	if len(r.failed) == failed {
		fmt.Printf("ok %s (%ds)\n", statesRetiredReads, int(time.Since(started).Seconds()))
	}
}

func (r *statesProof) retiredWorkflowLegacyRepair() {
	const assertion = "legacy-ci-reconcile"
	issue := r.issues[assertion][0]
	head := issue.head("no-terminal-webhook")
	started := time.Now()
	pull := r.open(issue, head, started.Add(-time.Hour))
	r.appWait("legacy-unread-head", func() (bool, string) {
		var eventAt time.Time
		err := r.dispatchDB.QueryRow(r.t.Context(), `select event_at from pull_request_heads
			where lower(repo) = $1 and number = $2 and head_sha = $3 and state = 'open'`,
			liveRepo, pull.number, head).Scan(&eventAt)
		return err == nil && !eventAt.After(pull.updatedAt),
			fmt.Sprintf("legacy head #%d at %.12s: event at %v, want at or before %v (%v)", pull.number, head, eventAt, pull.updatedAt, err)
	})
	run := statesRun{
		id: int64(issue.number)*100 + 3, name: statesCIJob, status: "completed", conclusion: "success",
		startedAt: started.Add(-time.Minute), completedAt: started,
	}
	r.github.holds(head, run)
	if _, _, found := r.listenerCheck(pull.number, head, run.name); found {
		r.fail(assertion, "check run %d already has a listener record at %.12s", run.id, head)
	}
	r.github.allowLegacyCIHead(head)
	defer r.github.allowLegacyCIHead("")
	from := time.Now()
	r.note("%s", strings.TrimSpace(r.dispatchCommand(assertion, "ci-lane", "legacy")))
	defer r.dispatchCommand(assertion, "ci-lane", "serve", "--generation", "1")
	r.appWait(assertion, func() (bool, string) {
		id, conclusion, found := r.listenerCheck(pull.number, head, run.name)
		wantID := fmt.Sprint(run.id)
		return found && id == wantID && conclusion == "success", fmt.Sprintf("legacy listener record for run %d: id %q, conclusion %q, present %t", run.id, id, conclusion, found)
	})
	path := fmt.Sprintf("/repos/%s/commits/%s/check-runs", liveRepo, head)
	for _, read := range r.github.readsOf(head, from) {
		if read.path == path && read.maker == statesMakerLegacyCI && read.status == 200 {
			r.note("legacy CI reconcile held the terminal run %d at %.12s after %s", run.id, head, read)
			return
		}
	}
	r.fail(assertion, "legacy reconcile stored run %d at %.12s without a read of its head's check runs", run.id, head)
}
