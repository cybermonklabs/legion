//go:build e2e

package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const statesMergedHeadGroup = "merged-head-ci"

var statesMergedHeadRows = []string{"merge-keeps", "redelivery", "unmerged-close", "rerun-after-merge", "rerun-as-github-sends", "unheld-commit", "restart", "record-expired"}

func init() {
	registerStatesCase(statesCase{Name: statesMergedHeadGroup, Order: 15, Bound: 15 * time.Minute, Repo: liveRepo, Run: (*statesProof).mergedHeadCI})
}

const statesLintJob = "acme-lint"

const statesOtherSpelling = "Acme/Widgets"

const statesDeliveryDurable = "delivery-events"

const statesNotifications = "ENVOY_NOTIFICATIONS"

type mergedHeadRun struct {
	a, b           statesPull
	unit, lint     statesRun
	merged         statesPull
	mergeDelivery  string
	keptAtMerge    []keptRow
	keptBeforeStop []keptRow
}

type keptRow struct {
	repo, checkKey, name, checkRunID, status, conclusion, url, appID, observedAt, pullRequest, source, writtenAt string
}

func (k keptRow) String() string {
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%s|%s|#%s|%s|%s", k.repo, k.checkKey, k.name, k.checkRunID, k.status, k.conclusion,
		k.url, k.appID, k.observedAt, k.pullRequest, k.source, k.writtenAt)
}

type recordRun struct {
	name, checkRunID, status, conclusion, url, appID, observedAt string
}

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

func sha256Head(issue, word string) string {
	sum := sha256.Sum256([]byte(issue + " " + word))
	return hex.EncodeToString(sum[:])
}

func mergedHeadRunOf(name, status, conclusion string) statesRun {
	statesRunIDs++
	run := statesRun{id: statesRunIDs, name: name, status: status, conclusion: conclusion, startedAt: time.Now().Add(-time.Minute)}
	if status == "completed" {
		run.completedAt = time.Now()
	}
	return run
}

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
	m.merged.updatedAt, m.merged.state, m.merged.merged, m.merged.mergedAt = time.Now(), "closed", true, time.Now()
	r.github.pull(m.merged)
	m.mergeDelivery = "merged-head-" + randomSuffix(r.t)
	merging := time.Now()
	r.listener.postAs("pull_request", m.mergeDelivery, pullRequestHook("closed", m.merged, ""))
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
	r.listener.postAs("pull_request", m.mergeDelivery, pullRequestHook("closed", m.merged, ""))
	r.awaitIntakeIdle("same-delivery")
	time.Sleep(statesHold)
	again := r.subjectMessages(m.a.number)
	if _, after := r.keptRuns(head); after != raw {
		r.fail("no-row-changed", "the closed delivery %s again changed the rows at H:\n%s\nwant\n%s", m.mergeDelivery, indent(after), indent(raw))
	}
	r.note("read back: the closed delivery %s posted again under its own id: the stream holds %d envelopes of #%d before and %d after, Dispatch claimed it %d times, and no row at H changed",
		m.mergeDelivery, stored, m.a.number, again, r.claims(m.mergeDelivery))

	resent := "merged-head-" + randomSuffix(r.t)
	r.listener.postAs("pull_request", resent, pullRequestHook("closed", m.merged, ""))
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
	closed.updatedAt, closed.state = time.Now(), "closed"
	r.github.pull(closed)
	delivery := "merged-head-" + randomSuffix(r.t)
	r.listener.postAs("pull_request", delivery, pullRequestHook("closed", closed, ""))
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

func (r *statesProof) psql(query string) (string, error) {
	command := exec.CommandContext(testwait.Context(r.t), "psql", "-X", "-q", "-A", "-t", "-F", "|", "-v", "ON_ERROR_STOP=1", "-d", r.dispatch.database, "-c", query)
	command.WaitDelay = time.Second
	out, err := command.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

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

func (r *statesProof) headRow(number int) (state, head string) {
	raw, err := r.psql(fmt.Sprintf(`select state, head_sha from pull_request_heads where lower(repo) = lower('%s') and number = %d`, liveRepo, number))
	if err != nil {
		r.fail("psql", "psql could not read the head row of #%d: %v: %s", number, err, raw)
	}
	state, head, _ = strings.Cut(raw, "|")
	return state, head
}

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

func (r *statesProof) awaitClaim(delivery, assertion string) {
	deadline := time.Now().Add(statesWait)
	for r.claims(delivery) == 0 {
		if time.Now().After(deadline) {
			r.fail(assertion, "Dispatch claimed no effect of the delivery %s within %s", delivery, statesWait)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func (r *statesProof) awaitSettlement(number int, from time.Time, assertion string) statesSettlement {
	r.t.Helper()
	deadline := from.Add(statesWait)
	for {
		if settled := r.bus.settlementsOf(number, from); len(settled) > 0 && !settled[0].at.After(deadline) {
			return settled[0]
		}
		if time.Now().After(deadline) {
			r.fail(assertion, "the listener published no settlement of #%d within %s of %s", number, statesWait, from.UTC().Format("15:04:05.000"))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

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

func (r *statesProof) subjectMessages(number int) uint64 {
	owner, name, _ := strings.Cut(liveRepo, "/")
	subject := fmt.Sprintf("notifications.github.%s.%s.pr.%d", owner, name, number)
	info, err := r.bus.js.StreamInfo(statesNotifications, &nats.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		r.t.Fatalf("read the stream %s: %v", statesNotifications, err)
	}
	return info.State.Subjects[subject]
}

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

func recordRunAbove(a, b recordRun) bool {
	ai, _ := strconv.ParseUint(a.checkRunID, 10, 64)
	bi, _ := strconv.ParseUint(b.checkRunID, 10, 64)
	if ai != bi {
		return ai > bi
	}
	return a.observedAt > b.observedAt
}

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

func rowIn(row keptRow, rows []keptRow) bool {
	for _, held := range rows {
		if held == row {
			return true
		}
	}
	return false
}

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

func indent(text string) string {
	if text == "" {
		return "      (no row)"
	}
	return "      " + strings.ReplaceAll(text, "\n", "\n      ")
}
