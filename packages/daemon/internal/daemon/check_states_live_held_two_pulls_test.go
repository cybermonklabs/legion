//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The case held-two-pulls: one commit H4, of 64 hexadecimal digits as a SHA-256 repository names
// one (sha256Head), is the head of two pull requests, #c and #d, and the listener holds one record
// of each under a different spelling of the repository: #c's under acme/widgets and #d's under
// Acme/Widgets. Both merge at H4. acme-unit, which failed at H4, is then rerun and passes, and its
// terminal delivery is posted as GitHub sends a check run of a commit whose pull requests are all
// closed: pull_requests is empty, and the delivery spells the repository a third way,
// ACME/widgets.
//
//   - two-records: #c's and #d's records are made by deliveries that list them, under their own
//     spelling: the bucket holds exactly those two keys at H4 (records-made), and each is settled
//     (settled).
//   - both-merged: #c and #d close merged at H4, and Dispatch keeps acme-unit's failure at H4
//     (kept-at-merge).
//   - rerun-reaches-both: the delivery that names no pull request goes onto both records: each
//     holds the rerun (both-records), the bucket still holds exactly the two keys at H4 (no-record-made),
//     the listener settles #c and #d, each settlement naming H4 (both-settled), and Dispatch's row of
//     acme-unit at H4 moves to the rerun's success, written by a settlement of #c or #d
//     (row-moves-to-rerun).
//   - suite-reaches-both: a completed check_suite of GitHub Actions at H4 whose pull_requests is
//     empty and whose head_branch is #c's branch goes onto both records too: each holds the suite,
//     completed, success, listing no pull request (both-suites), and the listener settles #c and
//     #d again, each settlement naming H4 (suite-settled).
//   - held-after-restart: the listener is killed and started again, and the moment its /healthz
//     answers healthy a new run at H4 that names no pull request is posted: the listener answers
//     it 200 only once it reached the records, so both records hold the run (both-after-restart)
//     and both pull requests are settled again (settled-after-restart), where a copy that had not
//     read the bucket yet would answer 200 having written nothing.
//
// The counts come from the rig's own reads: the bucket's keys and records, the settlements the
// driver read off the broker, and psql's read of ci_merged_head_runs.

// statesHeldTwoPullsCase is the case's name, which CHECK_STATES_E2E_CASES names it by.
const statesHeldTwoPullsCase = "held-two-pulls"

// statesThirdSpelling is a third spelling of liveRepo, which the rerun's delivery carries.
const statesThirdSpelling = "ACME/widgets"

// heldTwoPullsRun is what the case drives.
type heldTwoPullsRun struct {
	c, d     statesPull
	head     string
	failed   statesRun
	mergedAt []keptRow
}

// heldTwoPulls makes the case: every row, each after the one before whatever it did.
func (r *statesProof) heldTwoPulls() {
	started := time.Now()
	fmt.Printf("== %s\n", statesHeldTwoPullsCase)
	base, err := strconv.ParseInt(randomSuffix(r.t)[:5], 16, 64)
	if err != nil {
		r.t.Fatal(err)
	}
	if statesRunIDs == 0 {
		statesRunIDs = base * 100
	}
	word := r.cfg.Project + "-held-two-pulls"
	opened := time.Now().Add(-2 * time.Minute)
	head := sha256Head(word, "H4")
	m := &heldTwoPullsRun{
		head: head,
		c:    statesPull{number: int(base) + 11, head: head, branch: "held-two/c", title: "The first pull request of H4", updatedAt: opened},
		d:    statesPull{number: int(base) + 12, head: head, branch: "held-two/d", title: "The second pull request of H4", updatedAt: opened},
	}
	r.note("pull requests #%d and #%d both at H4 %s on %s", m.c.number, m.d.number, head, liveRepo)
	failed := len(r.failed)
	r.row("two-records", func() { r.heldTwoRecords(m) })
	r.row("both-merged", func() { r.heldBothMerged(m) })
	r.row("rerun-reaches-both", func() { r.heldRerunReachesBoth(m) })
	r.row("suite-reaches-both", func() { r.heldSuiteReachesBoth(m) })
	r.row("held-after-restart", func() { r.heldAfterRestart(m) })
	if len(r.failed) > failed {
		fmt.Printf("FAIL %s: the rows %s failed\n", statesHeldTwoPullsCase, strings.Join(r.failed[failed:], ", "))
		return
	}
	fmt.Printf("ok %s (%ds)\n", statesHeldTwoPullsCase, int(time.Since(started).Seconds()))
}

// heldTwoRecords is the row two-records (the case's comment).
func (r *statesProof) heldTwoRecords(m *heldTwoPullsRun) {
	from := time.Now()
	r.github.pull(m.c)
	r.github.pull(m.d)
	r.listener.post("pull_request", pullRequestHook("opened", m.c, ""))
	r.listener.post("pull_request", pullRequestHook("opened", m.d, ""))
	m.failed = mergedHeadRunOf(statesCIJob, "completed", "failure")
	r.github.holds(m.head, m.failed)
	r.listener.post("check_run", checkRunHook("completed", m.c, m.head, m.failed))
	other := checkRunHook("completed", m.d, m.head, m.failed)
	other["repository"] = statesRepository(statesOtherSpelling)
	r.listener.post("check_run", other)
	r.note("posted %s's failure (check run %d) at H4 listing #%d under %s, and listing #%d under %s",
		statesCIJob, m.failed.id, m.c.number, liveRepo, m.d.number, statesOtherSpelling)
	for _, pull := range []statesPull{m.c, m.d} {
		r.awaitRecord(pull.number, m.head, "records-made", func(runs map[string]recordRun, keys []string) bool {
			return len(keys) == 1 && runOf(runs, statesCIJob).checkRunID == strconv.FormatInt(m.failed.id, 10)
		})
	}
	keys := r.recordKeysAt(m.head)
	if !heldTwoKeys(keys, m) {
		r.fail("records-made", "the CI record's bucket holds %v at H4, want exactly #%d's under %s and #%d's under %s", keys, m.c.number, liveRepo, m.d.number, statesOtherSpelling)
	}
	r.note("read back: the CI record's bucket holds exactly %s at H4", strings.Join(keys, " and "))
	r.awaitSettlement(m.c.number, from, "settled")
	r.awaitSettlement(m.d.number, from, "settled")
	r.awaitIntakeIdle("settled")
	r.note("read back: the listener settled #%d and #%d", m.c.number, m.d.number)
}

// heldBothMerged is the row both-merged (the case's comment).
func (r *statesProof) heldBothMerged(m *heldTwoPullsRun) {
	for _, pull := range []statesPull{m.c, m.d} {
		merged := pull
		merged.updatedAt, merged.closed, merged.merged, merged.mergedAt = time.Now(), true, true, time.Now()
		r.github.pull(merged)
		delivery := "held-two-" + randomSuffix(r.t)
		r.listener.postAs("pull_request", delivery, pullRequestHook("closed", merged, ""))
		r.awaitClaim(delivery, "kept-at-merge")
	}
	kept := r.awaitKept(m.head, "kept-at-merge", func(kept []keptRow) bool {
		return len(kept) == 1 && kept[0].checkRunID == strconv.FormatInt(m.failed.id, 10) && kept[0].conclusion == "failure"
	})
	r.awaitIntakeIdle("kept-at-merge")
	for _, pull := range []statesPull{m.c, m.d} {
		if state, stored := r.headRow(pull.number); state != "merged" || stored != m.head {
			r.fail("kept-at-merge", "Dispatch stores #%d %s at %s, want merged at H4 %s", pull.number, state, stored, m.head)
		}
	}
	m.mergedAt = kept
	_, raw := r.keptRuns(m.head)
	r.note("psql, ci_merged_head_runs at H4 after both merges:\n%s", indent(raw))
}

// heldRerunReachesBoth is the row rerun-reaches-both (the case's comment).
func (r *statesProof) heldRerunReachesBoth(m *heldTwoPullsRun) {
	if len(m.mergedAt) != 1 {
		r.fail("merged", "both-merged kept %d rows at H4, want acme-unit's failure", len(m.mergedAt))
	}
	rerun := mergedHeadRunOf(statesCIJob, "completed", "success")
	r.github.holds(m.head, rerun)
	body := checkRunHook("completed", m.c, m.head, rerun)
	object := body["check_run"].(map[string]any)
	object["pull_requests"] = []any{}
	object["check_suite"] = map[string]any{"id": rerun.id + 1_000_000, "head_branch": m.c.branch, "head_sha": m.head}
	body["repository"] = statesRepository(statesThirdSpelling)
	terminal := time.Now()
	r.listener.post("check_run", body)
	want := strconv.FormatInt(rerun.id, 10)
	r.note("posted %s's rerun %d at H4 %s after both merges, passing, as GitHub sends it: pull_requests [], check_suite.head_branch %s, repository %s",
		statesCIJob, rerun.id, m.head, m.c.branch, statesThirdSpelling)
	deadline := time.Now().Add(statesWait)
	for {
		cRuns, cKeys := r.recordRuns(m.c.number, m.head)
		dRuns, dKeys := r.recordRuns(m.d.number, m.head)
		keys := r.recordKeysAt(m.head)
		settled := r.bus.settlementsAt(m.head, terminal)
		numbers := settlementNumbers(settled)
		rows, raw := r.keptRuns(m.head)
		row := keptRowOf(rows, statesCIJob)
		reached := runOf(cRuns, statesCIJob).checkRunID == want && runOf(dRuns, statesCIJob).checkRunID == want
		bothSettled := slices.Contains(numbers, m.c.number) && slices.Contains(numbers, m.d.number)
		moved := row.checkRunID == want && row.conclusion == "success"
		if reached && bothSettled && moved {
			if !heldTwoKeys(keys, m) {
				r.fail("no-record-made", "the CI record's bucket holds %v at H4 after the rerun, want exactly #%d's and #%d's records", keys, m.c.number, m.d.number)
			}
			for _, number := range numbers {
				if number != m.c.number && number != m.d.number {
					r.fail("both-settled", "a settlement naming H4 is of #%d, want only #%d and #%d: %+v", number, m.c.number, m.d.number, settled)
				}
			}
			if row.source != "settlement" || (row.pullRequest != strconv.Itoa(m.c.number) && row.pullRequest != strconv.Itoa(m.d.number)) {
				r.fail("row-moves-to-rerun", "acme-unit's row at H4 is %s, want the rerun %d's success written by a settlement of #%d or #%d", row, rerun.id, m.c.number, m.d.number)
			}
			r.note("read back: #%d's record (%s) and #%d's record (%s) hold the rerun %d; the bucket holds %d keys at H4; %d settlements name H4, of %v; psql, ci_merged_head_runs at H4:\n%s",
				m.c.number, strings.Join(cKeys, ","), m.d.number, strings.Join(dKeys, ","), rerun.id, len(keys), len(settled), numbers, indent(raw))
			return
		}
		if time.Now().After(deadline) {
			assertion := "row-moves-to-rerun"
			switch {
			case !reached:
				assertion = "both-records"
			case !bothSettled:
				assertion = "both-settled"
			}
			r.fail(assertion, "%s after the rerun's terminal delivery: #%d's record (%v) holds %s, #%d's record (%v) holds %s; the bucket holds %v at H4; %d settlements name H4, of %v; psql reads:\n%s",
				statesWait, m.c.number, cKeys, recordLines(cRuns), m.d.number, dKeys, recordLines(dRuns), keys, len(settled), numbers, indent(raw))
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// heldAfterRestart is the row held-after-restart (the case's comment).
func (r *statesProof) heldAfterRestart(m *heldTwoPullsRun) {
	r.listener.kill()
	r.listener.start()
	healthy := time.Now()
	run := mergedHeadRunOf("acme-restart", "completed", "success")
	body := checkRunHook("completed", m.c, m.head, run)
	object := body["check_run"].(map[string]any)
	object["pull_requests"] = []any{}
	object["check_suite"] = map[string]any{"id": run.id + 1_000_000, "head_branch": m.c.branch, "head_sha": m.head}
	r.listener.post("check_run", body)
	answered := time.Now()
	r.note("killed the listener and started it again; %s after its /healthz answered healthy it answered 200 to acme-restart's run %d at H4, which names no pull request",
		answered.Sub(healthy).Round(time.Millisecond), run.id)
	want := strconv.FormatInt(run.id, 10)
	deadline := time.Now().Add(statesWait)
	for {
		cRuns, cKeys := r.recordRuns(m.c.number, m.head)
		dRuns, dKeys := r.recordRuns(m.d.number, m.head)
		numbers := settlementNumbers(r.bus.settlementsAt(m.head, healthy))
		reached := runOf(cRuns, "acme-restart").checkRunID == want && runOf(dRuns, "acme-restart").checkRunID == want
		settled := slices.Contains(numbers, m.c.number) && slices.Contains(numbers, m.d.number)
		if reached && settled {
			r.note("read back: #%d's record (%s) and #%d's record (%s) hold acme-restart's run %d; settlements naming H4 since the restart: %v",
				m.c.number, strings.Join(cKeys, ","), m.d.number, strings.Join(dKeys, ","), run.id, numbers)
			return
		}
		if time.Now().After(deadline) {
			assertion := "settled-after-restart"
			if !reached {
				assertion = "both-after-restart"
			}
			r.fail(assertion, "%s after the delivery: #%d's record (%v) holds %s, #%d's record (%v) holds %s; settlements naming H4 since the restart: %v",
				statesWait, m.c.number, cKeys, recordLines(cRuns), m.d.number, dKeys, recordLines(dRuns), numbers)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// heldSuiteReachesBoth is the row suite-reaches-both (the case's comment).
func (r *statesProof) heldSuiteReachesBoth(m *heldTwoPullsRun) {
	statesRunIDs++
	suite := strconv.FormatInt(statesRunIDs+2_000_000, 10)
	body := map[string]any{
		"action": "completed",
		"check_suite": map[string]any{
			"id": statesRunIDs + 2_000_000, "head_sha": m.head, "head_branch": m.c.branch,
			"status": "completed", "conclusion": "success", "updated_at": time.Now().UTC().Format(time.RFC3339),
			"app":           map[string]any{"id": 15368, "slug": "github-actions"},
			"pull_requests": []any{},
		},
		"repository": statesRepositoryHook(),
		"sender":     map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
	terminal := time.Now()
	r.listener.post("check_suite", body)
	r.note("posted a completed check_suite %s of GitHub Actions at H4 after both merges, as GitHub sends it: pull_requests [], head_branch %s", suite, m.c.branch)
	deadline := time.Now().Add(statesWait)
	for {
		held := map[string]heldSuite{}
		keys := r.recordKeysAt(m.head)
		for _, key := range keys {
			held[key] = r.suiteAt(key, suite)
		}
		numbers := settlementNumbers(r.bus.settlementsAt(m.head, terminal))
		reached := len(keys) == 2
		for _, s := range held {
			reached = reached && s.Status == "completed" && s.Conclusion == "success" && s.NoPullRequest
		}
		settled := slices.Contains(numbers, m.c.number) && slices.Contains(numbers, m.d.number)
		if reached && settled {
			if !heldTwoKeys(keys, m) {
				r.fail("both-suites", "the CI record's bucket holds %v at H4 after the suite, want exactly #%d's and #%d's records", keys, m.c.number, m.d.number)
			}
			r.note("read back: both records of H4 hold the suite %s (%+v); settlements naming H4 since the suite: %v", suite, held, numbers)
			return
		}
		if time.Now().After(deadline) {
			assertion := "suite-settled"
			if !reached {
				assertion = "both-suites"
			}
			r.fail(assertion, "%s after the suite's delivery the records at H4 hold %+v (keys %v); settlements naming H4 since the suite: %v",
				statesWait, held, keys, numbers)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

// heldSuite is one check suite of a CI record as the listener wrote it.
type heldSuite struct {
	Status        string `json:"status"`
	Conclusion    string `json:"conclusion"`
	NoPullRequest bool   `json:"no_pull_request"`
}

// suiteAt is the suite id the CI record under key holds, the zero suite where it holds none.
func (r *statesProof) suiteAt(key, id string) heldSuite {
	entry, err := r.ciRecords.Get(key)
	if err != nil {
		return heldSuite{}
	}
	var record struct {
		Suites map[string]heldSuite `json:"suites"`
	}
	if err := json.Unmarshal(entry.Value(), &record); err != nil {
		r.t.Fatalf("decode the CI record %s: %v", key, err)
	}
	return record.Suites[id]
}

// heldTwoKeys is whether keys is exactly #c's record at H4 under liveRepo and #d's under
// statesOtherSpelling.
func heldTwoKeys(keys []string, m *heldTwoPullsRun) bool {
	owner, name, _ := strings.Cut(liveRepo, "/")
	otherOwner, otherName, _ := strings.Cut(statesOtherSpelling, "/")
	want := []string{
		fmt.Sprintf("%s.%s.pr%d.%s", owner, name, m.c.number, m.head),
		fmt.Sprintf("%s.%s.pr%d.%s", otherOwner, otherName, m.d.number, m.head),
	}
	got := slices.Clone(keys)
	slices.Sort(got)
	slices.Sort(want)
	return slices.Equal(got, want)
}

// runOf is the run of name among runs, the zero run where none is named so.
func runOf(runs map[string]recordRun, name string) recordRun {
	for _, run := range runs {
		if run.name == name {
			return run
		}
	}
	return recordRun{}
}

// keptRowOf is the row of name among rows, the zero row where none is named so.
func keptRowOf(rows []keptRow, name string) keptRow {
	for _, row := range rows {
		if row.name == name {
			return row
		}
	}
	return keptRow{}
}

// settlementNumbers is each pull request number settled, once, in the order first read.
func settlementNumbers(settled []statesSettlement) []int {
	var numbers []int
	for _, settlement := range settled {
		if !slices.Contains(numbers, settlement.number) {
			numbers = append(numbers, settlement.number)
		}
	}
	return numbers
}
