//go:build e2e

package daemon

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/consumernames"
)

const statesRetiredReads = "no-ci-results-reads"

func init() {
	registerStatesCase(statesCase{
		Name: statesRetiredReads, Order: 11, Repo: liveRepo,
		Issues: []statesIssueSpec{{row: "ci-reconcile", title: "CI repair fills a check run whose completion webhook never reaches the listener"}},
		Run:    (*statesProof).retiredWorkflowReads,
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
			if statesCIResultsListing.MatchString(read.path) {
				r.fail("reconcile", "delivery reconcile listed a retired workflow: %s", read.path)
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
			object := statesWorkflowRunObject(head, row.branch, run)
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
		issue := r.issues["ci-reconcile"][0]
		head := issue.head("missing-completion")
		pull := r.open(issue, head, time.Now())
		run := statesRun{id: int64(issue.number)*100 + 3, name: statesCIJob, status: "in_progress", startedAt: time.Now().Add(-time.Minute)}
		r.github.holds(head, run)
		r.listener.post("check_run", checkRunHook("created", pull, head, run))
		r.ciApplied("ci-reconcile", statesCopyIntake)
		run.status, run.conclusion, run.completedAt = "completed", "success", time.Now()
		from := time.Now()
		r.github.holds(head, run)
		r.completeSuite(pull, head, run)
		r.appWait("ci-reconcile", func() (bool, string) {
			var conclusion string
			err := r.dispatchDB.QueryRow(r.t.Context(), `select conclusion from ci_check_runs
				where lower(repo) = $1 and head_sha = $2 and check_run_id = $3`, liveRepo, head, run.id).Scan(&conclusion)
			return err == nil && conclusion == "success", fmt.Sprintf("run %d with no completion webhook: stored conclusion %q, read error %v", run.id, conclusion, err)
		})
		path := fmt.Sprintf("/repos/%s/check-runs/%d", liveRepo, run.id)
		var reads []statesLoggedRequest
		for _, request := range r.github.readsOf(head, from) {
			if request.path == path {
				reads = append(reads, request)
			}
		}
		if len(reads) != 1 || reads[0].maker != statesMakerRepair {
			r.fail("ci-reconcile", "run %d with no completion webhook: want one repair read, got %s", run.id, requestLines(reads))
		}
		r.note("run %d at %.12s reached success without a check-run completion webhook: %s", run.id, head, reads[0])
	})
	if len(r.failed) == failed {
		fmt.Printf("ok %s (%ds)\n", statesRetiredReads, int(time.Since(started).Seconds()))
	}
}
