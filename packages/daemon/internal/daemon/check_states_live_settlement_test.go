//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire"
)

// The group missed-delivery: the real listener, which runs with no ENVOY_CI_VERIFY, settles no head
// whose GitHub Actions suite is short of a run whose delivery it missed, and settles it once
// Dispatch's repair answer for that run reaches it through its durable listener-ci-repairs. One row,
// missed-delivery:
//
//   - #n opens at H; the run posts two of a suite's three check runs, completed, and the suite's
//     completed delivery, which counts three (latest_check_runs_count), and withholds the third run;
//   - no settlement of #n comes in two minutes, well past the listener's five-second debounce
//     (short-held);
//   - the run publishes the third run's repair answer on the repository's repair subject, as
//     Dispatch's read of the suite's newest-attempt runs publishes it (reason suite_short, attempt 1);
//   - the CI record holds all three runs, and one settlement of #n follows (settled-whole).

// statesMissedDeliveryGroup is the group's name, which CHECK_STATES_E2E_CASES names it by.
const statesMissedDeliveryGroup = "missed-delivery"

// statesShortHold is how long missed-delivery watches for a settlement that must not come.
const statesShortHold = 2 * time.Minute

// missedDelivery makes the group: its one row and the group's own line.
func (r *statesProof) missedDelivery() {
	started := time.Now()
	fmt.Printf("== %s\n", statesMissedDeliveryGroup)
	failed := len(r.failed)
	r.row("missed-delivery", r.missedDeliveryRow)
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesMissedDeliveryGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesMissedDeliveryGroup, int(time.Since(started).Seconds()))
}

// missedDeliveryRow is the row missed-delivery (the group's comment).
func (r *statesProof) missedDeliveryRow() {
	base, err := strconv.ParseInt(randomSuffix(r.t)[:5], 16, 64)
	if err != nil {
		r.t.Fatal(err)
	}
	if statesRunIDs == 0 {
		statesRunIDs = base * 100
	}
	word := r.cfg.Project + "-missed-delivery"
	pull := statesPull{number: int(base) + 3, head: headCommit(word, "H"), branch: "missed-delivery/a",
		title: "A head short of a run settles once the run's repair answer comes", updatedAt: time.Now().Add(-2 * time.Minute)}
	head := pull.head
	statesRunIDs++
	suite := statesRunIDs * 10
	runs := []statesRun{
		mergedHeadRunOf("acme-build", "completed", "success"),
		mergedHeadRunOf("acme-lint", "completed", "success"),
		mergedHeadRunOf("acme-test", "completed", "success"),
	}
	from := time.Now()
	r.github.pull(pull)
	r.github.holds(head, runs...)
	r.listener.post("pull_request", pullRequestHook("opened", pull, ""))
	for _, run := range runs[:2] {
		r.listener.post("check_run", inSuite(checkRunHook("completed", pull, head, run), suite))
	}
	r.listener.post("check_suite", completedSuiteHook(pull, head, suite, len(runs)))
	r.note("opened #%d at H %.12s; posted check runs %d and %d of suite %d and the suite's completion counting %d runs; withheld check run %d",
		pull.number, head, runs[0].id, runs[1].id, suite, len(runs), runs[2].id)
	record, keys := r.awaitRecord(pull.number, head, "short-recorded", func(held map[string]recordRun, keys []string) bool {
		return len(held) == 2
	})
	r.note("read back: the CI record holds #%d at H under %s: %s", pull.number, strings.Join(keys, " and "), recordLines(record))
	held := time.Now().Add(statesShortHold)
	for time.Now().Before(held) {
		if settled := r.bus.settlementsOf(pull.number, from); len(settled) > 0 {
			r.fail("short-held", "the listener published %d settlements of #%d while its suite held 2 of its 3 runs, the first at %s",
				len(settled), pull.number, settled[0].at.UTC().Format(time.RFC3339Nano))
			return
		}
		time.Sleep(time.Second)
	}
	r.note("read back: no settlement of #%d in %s while suite %d held 2 of its 3 runs", pull.number, statesShortHold, suite)

	answered := time.Now()
	subject := r.publishRepairAnswer(head, suite, runs[2])
	r.note("published check run %d's repair answer (reason suite_short, attempt 1) on %s", runs[2].id, subject)
	record, keys = r.awaitRecord(pull.number, head, "settled-whole", func(held map[string]recordRun, keys []string) bool {
		return len(held) == 3
	})
	r.note("read back: the CI record holds #%d at H under %s: %s", pull.number, strings.Join(keys, " and "), recordLines(record))
	settlement := r.awaitSettlement(pull.number, answered, "settled-whole")
	r.note("read back: the listener settled #%d at %s, %s after the repair answer was published",
		pull.number, settlement.at.UTC().Format(time.RFC3339Nano), settlement.at.Sub(answered).Round(time.Millisecond))
}

// inSuite is hook, a check_run delivery, with its run in the check suite suite.
func inSuite(hook map[string]any, suite int64) map[string]any {
	hook["check_run"].(map[string]any)["check_suite"] = map[string]any{"id": suite}
	return hook
}

// completedSuiteHook is GitHub Actions' check_suite completed delivery of suite at pull's head,
// counting runs check runs in its newest attempt.
func completedSuiteHook(pull statesPull, head string, suite int64, runs int) map[string]any {
	return map[string]any{
		"action": "completed",
		"check_suite": map[string]any{
			"id": suite, "head_sha": head, "head_branch": pull.branch, "status": "completed", "conclusion": "success",
			"updated_at": time.Now().UTC().Format(time.RFC3339), "latest_check_runs_count": runs,
			"app":           map[string]any{"id": 15368, "slug": "github-actions"},
			"pull_requests": []any{map[string]any{"number": pull.number, "head": map[string]any{"ref": pull.branch, "sha": head}, "base": map[string]any{"ref": "main"}}},
		},
		"repository": statesRepositoryHook(),
		"sender":     map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// publishRepairAnswer publishes, on the repository's repair subject of the run's broker, the answer
// Dispatch's read of suite's newest-attempt runs publishes for run (contracts.GithubCIRepairEnvelope,
// reason suite_short, attempt 1), and answers the subject.
func (r *statesProof) publishRepairAnswer(head string, suite int64, run statesRun) string {
	owner, name, _ := strings.Cut(liveRepo, "/")
	subject := fmt.Sprintf("notifications.github.%s.%s.ci.repair", owner, name)
	readAt := time.Now().UTC()
	body := statesRunObject(head, run)
	body["check_suite"] = map[string]any{"id": suite}
	payload, err := json.Marshal(map[string]any{
		"repair": true, "kind": "check_run", "repo": liveRepo, "object_id": run.id, "object_name": "", "attempt": 1,
		"need": "3", "head_sha": head, "reason": "suite_short", "boundary": 1, "boundary_epoch": 1,
		"read_at": readAt.Format(time.RFC3339Nano), "status": 200, "phase": "object", "too_large": false,
		"listing_last": true, "listing_result": "changed", "body": body,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	id := fmt.Sprintf("repair:check_run:%s:%d:%d", liveRepo, run.id, readAt.UnixNano())
	envelope, err := json.Marshal(listenerwire.Envelope{
		EventID: "missed-delivery-" + randomSuffix(r.t), Source: "dispatch-repair", SourceEventID: id, Topic: subject,
		DedupeKey: id, IssuedAt: readAt.UnixMilli(), PayloadSummary: fmt.Sprintf("repair check_run %s %d suite_short status 200 attempt 1", liveRepo, run.id),
		Payload: string(payload), TraceID: "missed-delivery",
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.bus.js.Publish(subject, envelope); err != nil {
		r.fail("answer-published", "publish the repair answer on %s: %v", subject, err)
	}
	return subject
}
