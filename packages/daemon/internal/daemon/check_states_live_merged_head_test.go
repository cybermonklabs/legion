//go:build e2e

package daemon

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// The case group merged-head-ci: Dispatch keeps the CI runs of each merged pull request's final
// head in its table ci_merged_head_runs (INFRA-3663, W2-R1), from the listener's CI record of that
// head, through the real listener's GitHub webhook route and the real envoy-dispatch's delivery
// intake. Every GitHub delivery is posted to the listener, signed; every row of the table is read
// with psql from Dispatch's own database. The group files no issue: its pull requests name none.
//
//   - merge-keeps: #a opens at H, a commit of 64 hexadecimal digits as a SHA-256 repository names
//     one (sha256Head). acme-unit's terminal success, under acme/widgets, and acme-lint's
//     terminal failure, under Acme/Widgets, reach the listener, which records them under the two
//     spellings (record-held) and settles #a. While #a is open Dispatch keeps nothing at H
//     (open-keeps-nothing). GitHub then holds #a merged, and its closed delivery (merged true, at H)
//     reaches the listener: Dispatch stores #a merged at H and keeps one row per run name at H, each
//     the run the record holds under its two keys folded (rows-equal-record), written by the merge
//     of #a (rows-written).
//   - redelivery: the same closed delivery, under the same delivery id, reaches the listener again,
//     and then the same body under a new delivery id, which Dispatch's head write claims
//     (redelivery-reached-dispatch): no row of H changes, written_at included (no-row-changed).
//   - unmerged-close: #b opens at H2, acme-unit's terminal success there is recorded and settled, and
//     #b closes with merged false: Dispatch stores #b closed and keeps nothing at H2
//     (unmerged-keeps-nothing).
//   - rerun-after-merge: acme-unit is rerun at H after the merge. While the rerun goes on the record
//     holds it and no row moves (no-move-without-settlement); its terminal success reaches the
//     listener, which settles #a, and acme-unit's row moves to the rerun, written by the settlement,
//     while acme-lint's row stays as it was (row-moves-to-rerun). Its check_run deliveries list #a,
//     as the rig's checkRunHook lists every pull request.
//   - rerun-as-github-sends: acme-lint, which failed at the merge, is rerun at H after the merge and
//     passes, and its terminal delivery is posted as GitHub sends a check run of a merged pull
//     request's head: GitHub lists only open pull requests on a check run ("Pull requests that are
//     open with a head_sha or head_branch that matches the check", GitHub's REST description of
//     check-run.pull_requests; on cybermonklabs/legion the check runs of merged #10019's head list
//     none, those of open #10024's head list #10024), so pull_requests is empty and the check
//     suite's head_branch is #a's branch. The listener writes such a delivery onto every record it
//     holds of that commit (INFRA-3663 W2-L, cistore's RecordHeld), which re-arms #a's record and
//     settles it, and the settlement moves acme-lint's row to the rerun's success
//     (row-moves-to-rerun).
//   - unheld-commit: the same delivery at H3, a commit no pull request of the run heads, with the
//     branch merged-head/c: the listener makes no record there (no-record-at-the-commit), since a
//     record keyed by no pull request could never settle on a pull request's subject, and it
//     settles nothing (no-settlement).
//   - restart: Dispatch is stopped and started again on its database: every row reads as before
//     (rows-survive-restart).
//   - record-expired: the record of #a at H leaves the bucket at its age limit
//     (statesRecordLifetime): every row reads as before (rows-outlive-record).

// statesMergedHeadGroup is the group's name, which CHECK_STATES_E2E_CASES names it by.
const statesMergedHeadGroup = "merged-head-ci"

// statesMergedHeadRows is the rows of the group, in the order a run makes them.
var statesMergedHeadRows = []string{"merge-keeps", "redelivery", "unmerged-close", "rerun-after-merge", "rerun-as-github-sends", "unheld-commit", "restart", "record-expired"}

// statesLintJob is the second CI job of merge-keeps, recorded under the second spelling.
const statesLintJob = "acme-lint"

// statesOtherSpelling is liveRepo as a webhook may spell it, which keys a second record of a head.
const statesOtherSpelling = "Acme/Widgets"

// statesDeliveryDurable is Dispatch's durable of GitHub envelopes on statesNotifications
// (bus.DispatchDeliveryDurable), which this module cannot import.
const statesDeliveryDurable = "delivery-events"

// statesNotifications is the stream the listener stores GitHub envelopes on (bus.Stream).
const statesNotifications = "ENVOY_NOTIFICATIONS"

// mergedHeadRun is what the group drives: its two pull requests, their heads, and the runs and
// delivery ids it posted.
type mergedHeadRun struct {
	a, b           statesPull
	unit, lint     statesRun
	merged         statesPull
	mergeDelivery  string
	keptAtMerge    []keptRow
	keptBeforeStop []keptRow
}

// keptRow is one row of ci_merged_head_runs as psql prints it.
type keptRow struct {
	repo, checkKey, name, checkRunID, status, conclusion, url, appID, observedAt, pullRequest, source, writtenAt string
}

func (k keptRow) String() string {
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%s|#%s|%s|%s", k.repo, k.checkKey, k.name, k.checkRunID, k.status, k.conclusion,
		k.url, k.appID, k.observedAt, k.pullRequest, k.source, k.writtenAt)
}

// recordRun is one check of the CI record as the listener wrote it.
type recordRun struct {
	name, checkRunID, status, conclusion, url, appID, observedAt string
}

// mergedHeadCI makes the group: every row, in statesMergedHeadRows, each after the one before
// whatever it did, and the group's own line.
func (r *statesProof) mergedHeadCI() {
	started := time.Now()
	fmt.Printf("== %s\n", statesMergedHeadGroup)
	base, err := strconv.ParseInt(randomSuffix(r.t)[:5], 16, 64)
	if err != nil {
		r.t.Fatal(err)
	}
	if statesRunIDs == 0 {
		statesRunIDs = base * 100
	}
	word := r.cfg.Project + "-merged-head"
	opened := time.Now().Add(-2 * time.Minute)
	m := &mergedHeadRun{
		a: statesPull{number: int(base) + 1, head: sha256Head(word, "H"), branch: "merged-head/a", title: "A merged head keeps its CI runs", updatedAt: opened},
		b: statesPull{number: int(base) + 2, head: headCommit(word, "H2"), branch: "merged-head/b", title: "An unmerged close keeps no CI runs", updatedAt: opened},
	}
	r.note("pull requests #%d at H %.12s and #%d at H2 %.12s on %s", m.a.number, m.a.head, m.b.number, m.b.head, liveRepo)
	rows := map[string]func(){
		"merge-keeps":           func() { r.mergeKeeps(m) },
		"redelivery":            func() { r.mergedRedelivery(m) },
		"unmerged-close":        func() { r.unmergedClose(m) },
		"rerun-after-merge":     func() { r.rerunAfterMerge(m) },
		"rerun-as-github-sends": func() { r.rerunAsGitHubSends(m) },
		"unheld-commit":         func() { r.unheldCommit(m) },
		"restart":               func() { r.keptAcrossRestart(m) },
		"record-expired":        func() { r.keptPastRecord(m) },
	}
	failed := len(r.failed)
	for _, name := range statesMergedHeadRows {
		r.row(name, rows[name])
	}
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesMergedHeadGroup, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesMergedHeadGroup, int(time.Since(started).Seconds()))
}

// sha256Head is the commit a SHA-256 repository names for word of this run: 64 lower-case
// hexadecimal digits, as GitHub writes a commit of such a repository, where headCommit writes the
// 40 of a SHA-1 repository's. #a's merged head H is one, so the group holds a 64-digit head through
// the listener's record, its held write and Dispatch's kept rows.
func sha256Head(issue, word string) string {
	sum := sha256.Sum256([]byte(issue + " " + word))
	return hex.EncodeToString(sum[:])
}

// mergedHeadRunOf is a new check run of name, in status, with conclusion where it is completed.
func mergedHeadRunOf(name, status, conclusion string) statesRun {
	statesRunIDs++
	run := statesRun{id: statesRunIDs, name: name, status: status, conclusion: conclusion, startedAt: time.Now().Add(-time.Minute)}
	if status == "completed" {
		run.completedAt = time.Now()
	}
	return run
}

// mergeKeeps is the row merge-keeps (the group's comment).
func (r *statesProof) mergeKeeps(m *mergedHeadRun) {
	from := time.Now()
	pull, head := m.a, m.a.head
	r.github.pull(pull)
	r.listener.post("pull_request", pullRequestHook("opened", pull, ""))
	m.unit = mergedHeadRunOf(statesCIJob, "completed", "success")
	m.lint = mergedHeadRunOf(statesLintJob, "completed", "failure")
	r.github.holds(head, m.unit, m.lint)
	r.listener.post("check_run", checkRunHook("completed", pull, head, m.unit))
	lint := checkRunHook("completed", pull, head, m.lint)
	lint["repository"] = statesRepository(statesOtherSpelling)
	r.listener.post("check_run", lint)
	r.note("opened #%d at H %.12s; posted %s's terminal success (check run %d) under %s and %s's terminal failure (check run %d) under %s",
		pull.number, head, statesCIJob, m.unit.id, liveRepo, statesLintJob, m.lint.id, statesOtherSpelling)
	record, keys := r.awaitRecord(pull.number, head, "record-held", func(runs map[string]recordRun, keys []string) bool {
		return len(runs) == 2 && len(keys) == 2
	})
	r.note("read back: the CI record's bucket holds #%d at H under %s: %s", pull.number, strings.Join(keys, " and "), recordLines(record))
	r.awaitSettlement(pull.number, from, "open-settled")
	r.awaitIntakeIdle("open-settled")
	if kept, raw := r.keptRuns(head); len(kept) != 0 {
		r.fail("open-keeps-nothing", "Dispatch keeps %d runs of #%d at H while #%d is open:\n%s", len(kept), pull.number, pull.number, raw)
	}
	r.note("read back: the listener settled #%d while it is open; ci_merged_head_runs holds no row at H", pull.number)

	m.merged = pull
	m.merged.updatedAt, m.merged.closed, m.merged.merged, m.merged.mergedAt = time.Now(), true, true, time.Now()
	r.github.pull(m.merged)
	m.mergeDelivery = "merged-head-" + randomSuffix(r.t)
	merging := time.Now()
	r.postAs("pull_request", m.mergeDelivery, pullRequestHook("closed", m.merged, ""))
	r.note("GitHub holds #%d merged at H; posted its closed delivery %s (merged true, head %.12s)", pull.number, m.mergeDelivery, head)
	r.awaitKept(head, "rows-written", func(kept []keptRow) bool { return len(kept) == 2 })
	r.awaitIntakeIdle("rows-written")
	state, stored := r.headRow(pull.number)
	if state != "merged" || stored != head {
		r.fail("rows-written", "Dispatch stores #%d %s at %.12s, want merged at H %.12s", pull.number, state, stored, head)
	}
	kept, raw := r.keptRuns(head)
	r.note("psql, ci_merged_head_runs at H, %s after the closed delivery (repo|check_key|name|check_run_id|status|conclusion|url|app_id|observed_at|pull_request|source|written_at):\n%s",
		time.Since(merging).Round(time.Millisecond), indent(raw))
	record, keys = r.recordRuns(pull.number, head)
	r.wantRowsEqualRecord("rows-equal-record", kept, record, keys, pull.number, "merge")
	m.keptAtMerge = kept
	r.note("read back: Dispatch stores #%d merged at H, and keeps one row per run name there, each the run the record holds under %s, written by the merge of #%d",
		pull.number, strings.Join(keys, " and "), pull.number)
}

// mergedRedelivery is the row redelivery (the group's comment).
func (r *statesProof) mergedRedelivery(m *mergedHeadRun) {
	head := m.a.head
	if m.mergeDelivery == "" {
		r.fail("merged", "merge-keeps posted no merge, so there is nothing to deliver again")
	}
	before, raw := r.keptRuns(head)
	if len(before) == 0 {
		r.fail("merged", "ci_merged_head_runs holds no row at H to compare a redelivery with")
	}
	stored := r.subjectMessages(m.a.number)
	r.postAs("pull_request", m.mergeDelivery, pullRequestHook("closed", m.merged, ""))
	r.awaitIntakeIdle("same-delivery")
	time.Sleep(statesHold)
	again := r.subjectMessages(m.a.number)
	if _, after := r.keptRuns(head); after != raw {
		r.fail("no-row-changed", "the closed delivery %s again changed the rows at H:\n%s\nwant\n%s", m.mergeDelivery, indent(after), indent(raw))
	}
	r.note("read back: the closed delivery %s posted again under its own id: the stream holds %d envelopes of #%d before and %d after, Dispatch claimed it %d times, and no row at H changed",
		m.mergeDelivery, stored, m.a.number, again, r.claims(m.mergeDelivery))

	resent := "merged-head-" + randomSuffix(r.t)
	r.postAs("pull_request", resent, pullRequestHook("closed", m.merged, ""))
	r.awaitClaim(resent, "redelivery-reached-dispatch")
	r.awaitIntakeIdle("redelivery-reached-dispatch")
	time.Sleep(statesHold)
	_, after := r.keptRuns(head)
	if after != raw {
		r.fail("no-row-changed", "the closed delivery of #%d again under %s changed the rows at H:\n%s\nwant\n%s", m.a.number, resent, indent(after), indent(raw))
	}
	r.note("read back: the same closed delivery under a new id %s reached Dispatch, whose head write claimed it (%d claims); psql reads every row at H as before, written_at included:\n%s",
		resent, r.claims(resent), indent(after))
}

// unmergedClose is the row unmerged-close (the group's comment).
func (r *statesProof) unmergedClose(m *mergedHeadRun) {
	from := time.Now()
	pull, head := m.b, m.b.head
	r.github.pull(pull)
	r.listener.post("pull_request", pullRequestHook("opened", pull, ""))
	run := mergedHeadRunOf(statesCIJob, "completed", "success")
	r.github.holds(head, run)
	r.listener.post("check_run", checkRunHook("completed", pull, head, run))
	r.awaitRecord(pull.number, head, "record-held", func(runs map[string]recordRun, _ []string) bool { return len(runs) == 1 })
	r.awaitSettlement(pull.number, from, "open-settled")
	closed := pull
	closed.updatedAt, closed.closed = time.Now(), true
	r.github.pull(closed)
	delivery := "merged-head-" + randomSuffix(r.t)
	r.postAs("pull_request", delivery, pullRequestHook("closed", closed, ""))
	r.awaitClaim(delivery, "close-reached-dispatch")
	r.awaitIntakeIdle("close-reached-dispatch")
	time.Sleep(statesHold)
	if state, stored := r.headRow(pull.number); state != "closed" || stored != head {
		r.fail("close-stored", "Dispatch stores #%d %s at %.12s, want closed at H2 %.12s", pull.number, state, stored, head)
	}
	if kept, raw := r.keptRuns(head); len(kept) != 0 {
		r.fail("unmerged-keeps-nothing", "the close of #%d, which was not merged, kept %d runs at H2:\n%s", pull.number, len(kept), indent(raw))
	}
	r.note("read back: #%d's record holds acme-unit's run %d at H2; its close (merged false, delivery %s) reached Dispatch, which stores #%d closed at H2 and keeps no row there",
		pull.number, run.id, delivery, pull.number)
}

// rerunAfterMerge is the row rerun-after-merge (the group's comment).
func (r *statesProof) rerunAfterMerge(m *mergedHeadRun) {
	head := m.a.head
	before, raw := r.keptRuns(head)
	if len(before) != 2 {
		r.fail("merged", "ci_merged_head_runs holds %d rows at H, want the merge's two:\n%s", len(before), indent(raw))
	}
	from := time.Now()
	rerun := mergedHeadRunOf(statesCIJob, "in_progress", "")
	r.github.holds(head, rerun, m.lint)
	r.listener.post("check_run", checkRunHook("created", m.merged, head, rerun))
	r.awaitRecord(m.a.number, head, "record-rerun", func(runs map[string]recordRun, _ []string) bool {
		return runs[statesCIJob].checkRunID == strconv.FormatInt(rerun.id, 10)
	})
	r.awaitIntakeIdle("no-move-without-settlement")
	time.Sleep(statesHold)
	if _, now := r.keptRuns(head); now != raw {
		r.fail("no-move-without-settlement", "the rerun %d in progress, with no settlement, moved the rows at H:\n%s\nwant\n%s", rerun.id, indent(now), indent(raw))
	}
	r.note("posted %s's rerun %d at H in progress after the merge; the record holds it, %d settlements of #%d came, and no row at H moved",
		statesCIJob, rerun.id, len(r.bus.settlementsOf(m.a.number, from)), m.a.number)

	done := rerun
	done.status, done.conclusion, done.completedAt = "completed", "success", time.Now()
	r.github.holds(head, done, m.lint)
	terminal := time.Now()
	r.listener.post("check_run", checkRunHook("completed", m.merged, head, done))
	settled := r.awaitSettlement(m.a.number, terminal, "settled")
	kept := r.awaitKept(head, "row-moves-to-rerun", func(kept []keptRow) bool {
		for _, row := range kept {
			if row.name == statesCIJob && row.checkRunID == strconv.FormatInt(done.id, 10) && row.status == "completed" {
				return true
			}
		}
		return false
	})
	r.awaitIntakeIdle("row-moves-to-rerun")
	kept, raw = r.keptRuns(head)
	r.note("psql, ci_merged_head_runs at H after the rerun's settlement (%s after its terminal delivery):\n%s",
		settled.at.Sub(terminal).Round(time.Millisecond), indent(raw))
	record, keys := r.recordRuns(m.a.number, head)
	for _, row := range kept {
		switch row.name {
		case statesCIJob:
			if row.conclusion != "success" || row.source != "settlement" || row.pullRequest != strconv.Itoa(m.a.number) {
				r.fail("row-moves-to-rerun", "acme-unit's row at H is %s, want the rerun %d's success written by the settlement of #%d", row, done.id, m.a.number)
			}
			want := record[row.checkKey]
			if row.checkRunID != want.checkRunID || row.observedAt != want.observedAt || row.url != want.url || row.appID != want.appID {
				r.fail("row-moves-to-rerun", "acme-unit's row at H is %s, want the record's %+v (keys %s)", row, want, strings.Join(keys, ", "))
			}
		case statesLintJob:
			if !rowIn(row, before) {
				r.fail("row-moves-to-rerun", "acme-lint's row at H changed at the settlement: %s, want it as the merge kept it:\n%s", row, indent(raw))
			}
		}
	}
	r.note("read back: the listener settled #%d on %s; acme-unit's row moved to the rerun %d, written by the settlement, and acme-lint's row is as the merge kept it",
		m.a.number, settled.subject, done.id)
}

// rerunAsGitHubSends is the row rerun-as-github-sends (the group's comment).
func (r *statesProof) rerunAsGitHubSends(m *mergedHeadRun) {
	head := m.a.head
	before, raw := r.keptRuns(head)
	lintBefore, kept := keptRow{}, false
	for _, row := range before {
		if row.name == statesLintJob {
			lintBefore, kept = row, true
		}
	}
	if !kept {
		r.fail("merged", "ci_merged_head_runs holds no acme-lint row at H to rerun:\n%s", indent(raw))
	}
	rerun := mergedHeadRunOf(statesLintJob, "completed", "success")
	r.github.holds(head, rerun)
	body := checkRunHook("completed", m.merged, head, rerun)
	object := body["check_run"].(map[string]any)
	object["pull_requests"] = []any{}
	object["check_suite"] = map[string]any{"id": rerun.id + 1_000_000, "head_branch": m.a.branch, "head_sha": head}
	terminal := time.Now()
	r.listener.post("check_run", body)
	r.note("posted %s's rerun %d at H after the merge, passing, as GitHub sends a check run of a merged pull request's head: pull_requests [], check_suite.head_branch %s; the row kept at the merge is run %s, %s",
		statesLintJob, rerun.id, m.a.branch, lintBefore.checkRunID, lintBefore.conclusion)
	want := strconv.FormatInt(rerun.id, 10)
	deadline := time.Now().Add(statesWait)
	// The kept row and the driver's own read of the settlement off the bus are two observers of
	// one settlement, neither ordered after the other, so the row waits for both.
	for {
		rows, now := r.keptRuns(head)
		settled := r.bus.settlementsAt(head, terminal)
		for _, row := range rows {
			if row.name != statesLintJob || row.checkRunID != want || row.conclusion != "success" {
				continue
			}
			if row.source != "settlement" || row.pullRequest != strconv.Itoa(m.a.number) {
				r.fail("row-moves-to-rerun", "acme-lint's row at H is %s, want the rerun %d's success written by a settlement of #%d", row, rerun.id, m.a.number)
			}
			if len(settled) > 0 {
				r.note("read back: the listener settled #%d on %s, naming H, and acme-lint's row at H moved to the rerun %d, written by the settlement:\n%s",
					m.a.number, settled[0].subject, rerun.id, indent(now))
				return
			}
		}
		if time.Now().After(deadline) {
			record, keys := r.recordRuns(m.a.number, head)
			r.fail("row-moves-to-rerun", "%s after the rerun's terminal delivery acme-lint's row at H is not both the rerun %d's success and named by a settlement of H (%d settlements naming H since the delivery; the row kept at the merge was run %s %s); "+
				"the CI record of #%d at H holds %s under %v; psql reads:\n%s",
				statesWait, rerun.id, len(settled), lintBefore.checkRunID, lintBefore.conclusion, m.a.number, recordLines(record), keys, indent(now))
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// unheldCommit is the row unheld-commit (the group's comment).
func (r *statesProof) unheldCommit(m *mergedHeadRun) {
	head := sha256Head(r.cfg.Project+"-merged-head", "H3")
	if keys := r.recordKeysAt(m.a.head); len(keys) == 0 {
		r.fail("no-record-at-the-commit", "the CI record's bucket holds no key at H %.12s, so a reading of none at H3 would say nothing", m.a.head)
	}
	from := time.Now()
	run := mergedHeadRunOf(statesCIJob, "completed", "success")
	r.github.holds(head, run)
	body := checkRunHook("completed", m.merged, head, run)
	object := body["check_run"].(map[string]any)
	object["pull_requests"] = []any{}
	object["check_suite"] = map[string]any{"id": run.id + 1_000_000, "head_branch": "merged-head/c", "head_sha": head}
	r.listener.post("check_run", body)
	r.note("posted %s's run %d at H3 %.12s as GitHub sends a check run that names no pull request, its check suite's head_branch merged-head/c: no pull request of this run heads H3",
		statesCIJob, run.id, head)
	time.Sleep(statesHold)
	if keys := r.recordKeysAt(head); len(keys) != 0 {
		r.fail("no-record-at-the-commit", "the CI record's bucket holds %v at H3 %.12s, want no record: a delivery that names no pull request makes none",
			keys, head)
	}
	if settled := r.bus.settlementsAt(head, from); len(settled) != 0 {
		r.fail("no-settlement", "the listener published %d settlements naming H3 in the %s after the delivery there: %+v", len(settled), statesHold, settled)
	}
	r.note("read back: %s after the delivery the CI record's bucket holds no key at H3, and the listener published no settlement naming H3",
		statesHold)
}

// recordKeysAt is every key of the CI record's bucket that ends in head: each record of that
// commit, under any spelling of the repository and any pull request.
func (r *statesProof) recordKeysAt(head string) []string {
	all, err := r.ciRecords.Keys()
	if err != nil && !errors.Is(err, nats.ErrNoKeysFound) {
		r.t.Fatalf("list the CI record's keys: %v", err)
	}
	var keys []string
	for _, key := range all {
		if strings.HasSuffix(key, head) {
			keys = append(keys, key)
		}
	}
	return keys
}

// keptAcrossRestart is the row restart (the group's comment).
func (r *statesProof) keptAcrossRestart(m *mergedHeadRun) {
	head := m.a.head
	before, raw := r.keptRuns(head)
	if len(before) == 0 {
		r.fail("merged", "ci_merged_head_runs holds no row at H to read across a restart")
	}
	m.keptBeforeStop = before
	r.dispatch.stop()
	r.note("stopped Dispatch")
	r.dispatch.start()
	r.note("started Dispatch again on its database and its broker")
	r.awaitIntakeIdle("rows-survive-restart")
	if _, after := r.keptRuns(head); after != raw {
		r.fail("rows-survive-restart", "the rows at H after Dispatch's restart:\n%s\nwant\n%s", indent(after), indent(raw))
	}
	r.note("psql, ci_merged_head_runs at H after the restart, as before it:\n%s", indent(raw))
}

// keptPastRecord is the row record-expired (the group's comment).
func (r *statesProof) keptPastRecord(m *mergedHeadRun) {
	head := m.a.head
	before, raw := r.keptRuns(head)
	if len(before) == 0 {
		r.fail("merged", "ci_merged_head_runs holds no row at H to read once its record expired")
	}
	deadline := time.Now().Add(statesRecordLifetime + statesWait)
	for {
		if _, keys := r.recordRuns(m.a.number, head); len(keys) == 0 {
			break
		}
		if time.Now().After(deadline) {
			r.fail("record-expired", "the CI record of #%d at H was still in the bucket %s after the row began", m.a.number, statesRecordLifetime+statesWait)
		}
		time.Sleep(2 * time.Second)
	}
	r.note("read back: the CI record's bucket holds no record of #%d at H (age limit %s)", m.a.number, statesRecordLifetime)
	if _, after := r.keptRuns(head); after != raw {
		r.fail("rows-outlive-record", "the rows at H once the record expired:\n%s\nwant\n%s", indent(after), indent(raw))
	}
	r.note("psql, ci_merged_head_runs at H once the record expired, as before:\n%s", indent(raw))
}

// postAs sends one GitHub webhook delivery of event to the listener under the delivery id
// delivery, signed with the run's secret as GitHub signs it, and requires its 200, as
// statesListener.post does for a delivery id of its own.
func (r *statesProof) postAs(event, delivery string, body map[string]any) {
	t := r.t
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s delivery: %v", event, err)
	}
	mac := hmac.New(sha256.New, []byte(statesWebhookSecret))
	mac.Write(encoded)
	request, err := http.NewRequest(http.MethodPost, r.listener.base+"/webhook/github", bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		t.Fatalf("post the %s delivery %s to the Envoy listener: %v", event, delivery, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the Envoy listener answered the %s delivery %s %d %s, want 200", event, delivery, response.StatusCode, answer)
	}
}

// psql runs query on Dispatch's own database with psql, unaligned, tuples only, fields split by |.
func (r *statesProof) psql(query string) (string, error) {
	command := exec.Command("psql", "-X", "-q", "-A", "-t", "-F", "|", "-v", "ON_ERROR_STOP=1", "-d", r.dispatch.database, "-c", query)
	out, err := command.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// keptRuns is every row ci_merged_head_runs holds at head, read with psql, in check key order, and
// psql's own text of them. A failed read ends the row.
func (r *statesProof) keptRuns(head string) ([]keptRow, string) {
	raw, err := r.psql(fmt.Sprintf(`select repo, check_key, name, check_run_id, status, conclusion, url, app_id, observed_at, pull_request, source,
		to_char(written_at at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')
		from ci_merged_head_runs where head_sha = '%s' order by check_key`, head))
	if err != nil {
		r.fail("psql", "psql could not read ci_merged_head_runs at %.12s: %v: %s", head, err, raw)
	}
	var rows []keptRow
	for _, line := range strings.Split(raw, "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "|")
		if len(f) != 12 {
			r.fail("psql", "psql printed a row of ci_merged_head_runs with %d fields, want 12: %q", len(f), line)
		}
		rows = append(rows, keptRow{repo: f[0], checkKey: f[1], name: f[2], checkRunID: f[3], status: f[4], conclusion: f[5], url: f[6],
			appID: f[7], observedAt: f[8], pullRequest: f[9], source: f[10], writtenAt: f[11]})
	}
	return rows, raw
}

// awaitKept waits up to statesWait for the rows at head to hold what want asks, and ends the row at
// assertion, naming what psql read, where they do not.
func (r *statesProof) awaitKept(head, assertion string, want func([]keptRow) bool) []keptRow {
	deadline := time.Now().Add(statesWait)
	for {
		kept, raw := r.keptRuns(head)
		if want(kept) {
			return kept
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "within %s ci_merged_head_runs at %.12s holds:\n%s", statesWait, head, indent(raw))
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// headRow is the state and head Dispatch's pull_request_heads holds of liveRepo's pull request
// number, read with psql.
func (r *statesProof) headRow(number int) (state, head string) {
	raw, err := r.psql(fmt.Sprintf(`select state, head_sha from pull_request_heads where lower(repo) = lower('%s') and number = %d`, liveRepo, number))
	if err != nil {
		r.fail("psql", "psql could not read the head row of #%d: %v: %s", number, err, raw)
	}
	state, head, _ = strings.Cut(raw, "|")
	return state, head
}

// claims is how many effects Dispatch's applied_deliveries holds of delivery.
func (r *statesProof) claims(delivery string) int {
	raw, err := r.psql(fmt.Sprintf(`select count(*) from applied_deliveries where delivery_id like '%%%s%%'`, delivery))
	if err != nil {
		r.fail("psql", "psql could not read applied_deliveries: %v: %s", err, raw)
	}
	count, err := strconv.Atoi(raw)
	if err != nil {
		r.fail("psql", "psql read applied_deliveries' count as %q", raw)
	}
	return count
}

// awaitClaim waits up to statesWait for Dispatch's head write to claim delivery
// (applied_deliveries), which it does once the envelope reached its delivery intake.
func (r *statesProof) awaitClaim(delivery, assertion string) {
	deadline := time.Now().Add(statesWait)
	for r.claims(delivery) == 0 {
		if time.Now().After(deadline) {
			r.fail(assertion, "Dispatch claimed no effect of the delivery %s within %s", delivery, statesWait)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// awaitIntakeIdle waits up to statesWait until Dispatch's delivery durable holds no envelope it
// has not been sent and none it has not acknowledged: every envelope stored by then is handled,
// and none is handed back.
func (r *statesProof) awaitIntakeIdle(assertion string) {
	deadline := time.Now().Add(statesWait)
	last := ""
	for {
		info, err := r.bus.js.ConsumerInfo(statesNotifications, statesDeliveryDurable)
		if err == nil && info.NumPending == 0 && info.NumAckPending == 0 {
			return
		}
		if err != nil {
			last = err.Error()
		} else {
			last = fmt.Sprintf("%d pending, %d unacknowledged, %d redelivered", info.NumPending, info.NumAckPending, info.NumRedelivered)
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "Dispatch's durable %s did not handle every envelope within %s: %s", statesDeliveryDurable, statesWait, last)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// awaitSettlement waits up to statesWait for the listener's settlement of pull request number at
// or after from, and ends the row at assertion where none comes.
func (r *statesProof) awaitSettlement(number int, from time.Time, assertion string) statesSettlement {
	deadline := time.Now().Add(statesWait)
	for {
		if settled := r.bus.settlementsOf(number, from); len(settled) > 0 {
			return settled[0]
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "the listener published no settlement of #%d within %s", number, statesWait)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// subjectMessages is how many envelopes of liveRepo's pull request number the notification stream
// holds (`notifications.github.<owner>.<name>.pr.<n>`).
func (r *statesProof) subjectMessages(number int) uint64 {
	owner, name, _ := strings.Cut(liveRepo, "/")
	subject := fmt.Sprintf("notifications.github.%s.%s.pr.%d", owner, name, number)
	info, err := r.bus.js.StreamInfo(statesNotifications, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		r.t.Fatalf("read the stream %s: %v", statesNotifications, err)
	}
	return info.State.Subjects[subject]
}

// recordRuns is the CI record of pull request number at head under every key of the bucket that
// holds it (each spelling of the repository), folded as the settler folds the keys: of two copies
// of a check, the higher check run id, then the later observed_at. keys is the keys read.
func (r *statesProof) recordRuns(number int, head string) (map[string]recordRun, []string) {
	all, err := r.ciRecords.Keys()
	if err != nil && !errors.Is(err, nats.ErrNoKeysFound) {
		r.t.Fatalf("list the CI record's keys: %v", err)
	}
	suffix := fmt.Sprintf(".pr%d.%s", number, head)
	folded := map[string]recordRun{}
	var keys []string
	for _, key := range all {
		if !strings.HasSuffix(key, suffix) {
			continue
		}
		entry, err := r.ciRecords.Get(key)
		if errors.Is(err, nats.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			r.t.Fatalf("read the CI record %s: %v", key, err)
		}
		var record struct {
			Checks map[string]struct {
				Name       string          `json:"name"`
				CheckRunID json.RawMessage `json:"check_run_id"`
				URL        string          `json:"url"`
				Status     string          `json:"status"`
				Conclusion string          `json:"conclusion"`
				ObservedAt string          `json:"observed_at"`
				AppID      string          `json:"app_id"`
			} `json:"checks"`
		}
		if err := json.Unmarshal(entry.Value(), &record); err != nil {
			r.t.Fatalf("decode the CI record %s: %v", key, err)
		}
		keys = append(keys, key)
		for checkKey, check := range record.Checks {
			run := recordRun{name: check.Name, checkRunID: strings.Trim(string(check.CheckRunID), `"`), status: check.Status,
				conclusion: check.Conclusion, url: check.URL, appID: check.AppID, observedAt: check.ObservedAt}
			if held, ok := folded[checkKey]; !ok || recordRunAbove(run, held) {
				folded[checkKey] = run
			}
		}
	}
	sort.Strings(keys)
	return folded, keys
}

// recordRunAbove is whether a ranks above b: the higher check run id, then the later observed_at.
func recordRunAbove(a, b recordRun) bool {
	ai, _ := strconv.ParseUint(a.checkRunID, 10, 64)
	bi, _ := strconv.ParseUint(b.checkRunID, 10, 64)
	if ai != bi {
		return ai > bi
	}
	return a.observedAt > b.observedAt
}

// awaitRecord waits up to statesWait for the record of pull request number at head to hold what
// want asks, and ends the row at assertion where it does not.
func (r *statesProof) awaitRecord(number int, head, assertion string, want func(map[string]recordRun, []string) bool) (map[string]recordRun, []string) {
	deadline := time.Now().Add(statesWait)
	for {
		runs, keys := r.recordRuns(number, head)
		if want(runs, keys) {
			return runs, keys
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "within %s the CI record of #%d at %.12s holds %s under the keys %v", statesWait, number, head, recordLines(runs), keys)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// wantRowsEqualRecord ends the row at assertion unless kept holds one row for each check of record,
// and nothing else, each the record's run, written by pull request number through source.
func (r *statesProof) wantRowsEqualRecord(assertion string, kept []keptRow, record map[string]recordRun, keys []string, number int, source string) {
	if len(kept) != len(record) {
		r.fail(assertion, "%d rows are kept at the head, want the record's %d (keys %s): %s", len(kept), len(record), strings.Join(keys, ", "), recordLines(record))
	}
	for _, row := range kept {
		want, ok := record[row.checkKey]
		if !ok || row.name != want.name || row.checkRunID != want.checkRunID || row.status != want.status || row.conclusion != want.conclusion ||
			row.url != want.url || row.appID != want.appID || row.observedAt != want.observedAt ||
			row.pullRequest != strconv.Itoa(number) || row.source != source || !strings.EqualFold(row.repo, liveRepo) {
			r.fail(assertion, "the row %s is not the record's run %+v (held %t), written by #%d through %s", row, want, ok, number, source)
		}
	}
}

// rowIn is whether rows holds row, every field alike.
func rowIn(row keptRow, rows []keptRow) bool {
	for _, held := range rows {
		if held == row {
			return true
		}
	}
	return false
}

// recordLines is runs, one check per part, for a line.
func recordLines(runs map[string]recordRun) string {
	var parts []string
	for key, run := range runs {
		parts = append(parts, fmt.Sprintf("%s: run %s %s/%s app %q at %s", key, run.checkRunID, run.status, run.conclusion, run.appID, run.observedAt))
	}
	sort.Strings(parts)
	if len(parts) == 0 {
		return "no run"
	}
	return strings.Join(parts, "; ")
}

// indent is text with each line indented under a note.
func indent(text string) string {
	if text == "" {
		return "      (no row)"
	}
	return "      " + strings.ReplaceAll(text, "\n", "\n      ")
}
