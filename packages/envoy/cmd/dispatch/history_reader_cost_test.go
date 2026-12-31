//go:build basebuild

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testbaseline"
)

const (
	historyReaderP95       = 300 * time.Millisecond
	historyReaderP99       = time.Second
	historyReaderIndexWait = 30 * time.Minute
	historyReaderTimeout   = "REFERENCES_TIMEOUT"
	historyReaderCostEnv   = "DISPATCH_HISTORY_READER_COST"
	historyReaderPrivate   = "RPRIV"
	historyReaderPrivates  = 20
)

// TestTheBacklinksReadAnswersTheHistoryReader holds an issue's references read on the shape whose
// blocks most outnumber its links: GET /api/v1/issues/{key}/references read as the person
// (costLogin) on the issue that seedReadCostHistory writes. Seven documents of it, by mallory, hold
// 50,000 blocks with pointers, beside the person's own document and 200 comments. Each
// arm also holds a project the person may not read, whose issue's 20 comments by mallory name the
// issue read, so that each reading applies the access rule to its links: the seed writes the
// project and its links through the arm's API and makes the project private on the arm's database,
// as no route does, and fails unless the person's read of that issue answers 404 on this build's
// arm; the base arm logs its answer, which the base build's own access rule decides.
//
// It starts the two arms (startCostArms): this build and the build of the commit BASELINE_SHA
// names, each on an empty database of its own, seeds the shape through each arm's own API, waits
// for each arm's block index to drain, vacuums and analyses each database, and holds each arm's
// block-index lease while it reads, so no tick of either server runs inside the readings. It takes
// one warm-up reading on each arm that is not counted, then 200 on each, interleaved
// (costInterleaved), keeping each reading's status and time and stopping at no status. The time
// of record is the harness's clock, the server's time plus one loopback round trip.
//
// Production runs with JIT off, so the run needs a Postgres started with `-c jit=off`: it reads
// `show jit` on each arm's database and fails unless it reads off, and sets nothing itself.
//
// It prints, for each arm, the count of each status and the nearest-rank p50, p95 and p99. It fails
// unless every reading of this build's arm answers 200, none REFERENCES_TIMEOUT, with p95 at most
// 300 ms and p99 at most 1 s. The base arm must fail the same rule; otherwise the run records no
// pass, because it proves nothing of this build's change.
func TestTheBacklinksReadAnswersTheHistoryReader(t *testing.T) {
	if os.Getenv(historyReaderCostEnv) != "1" {
		t.Skipf("set %s=1 to run it: it builds the base commit, writes 50,000 blocks into each of two databases and takes 400 timed readings", historyReaderCostEnv)
	}
	head, base := startCostArms(t, costEnvoy(t))
	commits := map[*costArm]string{head: testbaseline.Git(t, ".", "rev-parse", "HEAD"), base: testbaseline.Commit(t)}
	arms := []*costArm{head, base}
	for _, arm := range arms {
		var jit string
		if err := arm.pool.QueryRow(context.Background(), `show jit`).Scan(&jit); err != nil {
			t.Fatalf("%s: show jit: %v", arm.name, err)
		}
		if jit != "off" {
			t.Fatalf("%s: show jit reads %q on its database, want off: start the Postgres with -c jit=off, as production runs", arm.name, jit)
		}
	}

	issues := map[*costArm]string{}
	for _, arm := range arms {
		arm.server.call(t, http.MethodPost, "/api/v1/projects",
			`{"key":"`+readCostProject+`","name":"The read-cost corpora"}`, http.StatusCreated)
		issues[arm] = seedReadCostHistory(t, arm)
		seedHistoryReaderPrivateProject(t, arm, issues[arm])
	}
	for _, arm := range arms {
		costBlockIndexDrained(t, arm, historyReaderIndexWait)
		arm.vacuumAnalyze(t)
		blocks := arm.count(t, `select count(*) from document_blocks b join artifacts a on a.id = b.artifact_id
			where a.issue_key = $1 and a.created_by->>'id' = $2`, issues[arm], readCostOther)
		if blocks < readCostHistoryRows {
			t.Fatalf("%s: the documents of %s hold %d block(s), want %d", arm.name, readCostOther, blocks, readCostHistoryRows)
		}
		t.Logf("%s: the issue %s; the documents of %s hold %d block(s), and the database %d block reference(s) and %d comment(s)",
			arm.name, issues[arm], readCostOther, blocks,
			arm.count(t, `select count(*) from block_refs`),
			arm.count(t, `select count(*) from comments`))
	}
	for _, arm := range arms {
		defer costHoldBlockIndex(t, arm)()
	}

	statuses := map[*costArm]map[string]int{head: {}, base: {}}
	const read = "GET /api/v1/issues/{key}/references"
	taken := costInterleaved(t, read, readCostHistoryShape, costReadReadings, arms, func(arm *costArm, run int) time.Duration {
		reading, answer := arm.timedAnswer(t, http.MethodGet, "/api/v1/issues/"+issues[arm]+"/references", "")
		if run >= 0 {
			status := fmt.Sprint(answer.status)
			if code := answer.code(); answer.status != http.StatusOK && code != "" {
				status += " " + code
			}
			statuses[arm][status]++
		}
		return reading
	})
	costTableOf(t, []costReading{taken[head], taken[base]})

	result := func(arm *costArm) historyReaderArm {
		return historyReaderArm{name: arm.name, commit: commits[arm], reading: taken[arm], statuses: statuses[arm]}
	}
	headResult, baseResult := result(head), result(base)
	t.Log(headResult.line())
	t.Log(baseResult.line())
	if !baseResult.passes() {
		t.Logf("the negative control holds: %s fails the rule (%s)", base.name, historyReaderRule)
	}
	for _, failure := range historyReaderFailures(headResult, baseResult) {
		t.Error(failure)
	}
}

var historyReaderRule = fmt.Sprintf("every reading 200 with no %s, p95 at most %s and p99 at most %s",
	historyReaderTimeout, historyReaderP95, historyReaderP99)

type historyReaderArm struct {
	name, commit string
	reading      costReading
	statuses     map[string]int
}

func (a historyReaderArm) passes() bool {
	return a.statuses["200"] == len(a.reading.runs) && a.reading.percentile(0.95) <= historyReaderP95 && a.reading.p99() <= historyReaderP99
}

func (a historyReaderArm) line() string {
	return fmt.Sprintf("%s (%s): statuses %s; p50 %.1f ms, p95 %.1f ms, p99 %.1f ms over %d readings",
		a.name, a.commit, statusCounts(a.statuses), costMilliseconds(a.reading.p50()),
		costMilliseconds(a.reading.percentile(0.95)), costMilliseconds(a.reading.p99()), len(a.reading.runs))
}

func historyReaderFailures(head, base historyReaderArm) []string {
	var failures []string
	if !head.passes() {
		failures = append(failures, fmt.Sprintf("%s fails the rule (%s): %s", head.name, historyReaderRule, head.line()))
	}
	if base.passes() {
		failures = append(failures, fmt.Sprintf("the negative control does not hold: %s passes the rule (%s), so this run proves nothing of this build's change and records no pass: %s",
			base.name, historyReaderRule, base.line()))
	}
	return failures
}

func TestTheHistoryReaderRunQualifiesOnlyWithAPassingHeadAndAFailingBase(t *testing.T) {
	const headCommit, baseCommit = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	arm := func(name, commit, status string, runs []time.Duration) historyReaderArm {
		return historyReaderArm{name: name, commit: commit, reading: costReading{runs: runs}, statuses: map[string]int{status: len(runs)}}
	}
	headArm := func(status string, runs []time.Duration) historyReaderArm {
		return arm("this build", headCommit, status, runs)
	}
	baseArm := func(status string, runs []time.Duration) historyReaderArm {
		return arm("the base build", baseCommit, status, runs)
	}
	readings := func(p95, p99 time.Duration) []time.Duration {
		return slices.Concat(slices.Repeat([]time.Duration{p95}, 190), slices.Repeat([]time.Duration{p99}, 10))
	}
	timedOut := "503 " + historyReaderTimeout
	passingHead := headArm("200", readings(10*time.Millisecond, 10*time.Millisecond))
	failingBase := baseArm(timedOut, readings(3*time.Second, 3*time.Second))
	for _, test := range []struct {
		name       string
		head, base historyReaderArm
		blamed     []string
	}{
		{name: "a base arm that fails the rule qualifies the run", head: passingHead, base: failingBase},
		{name: "a base arm that passes the rule fails the run", head: passingHead, base: baseArm("200", readings(10*time.Millisecond, 10*time.Millisecond)), blamed: []string{baseCommit}},
		{name: "a head arm at the rule's bounds qualifies the run", head: headArm("200", readings(300*time.Millisecond, time.Second)), base: failingBase},
		{name: "a head arm answering REFERENCES_TIMEOUT fails the run", head: headArm(timedOut, readings(10*time.Millisecond, 10*time.Millisecond)), base: failingBase, blamed: []string{headCommit}},
		{name: "a head arm over the p95 bound fails the run", head: headArm("200", readings(301*time.Millisecond, 301*time.Millisecond)), base: failingBase, blamed: []string{headCommit}},
		{name: "a head arm over the p99 bound fails the run", head: headArm("200", readings(10*time.Millisecond, time.Second+time.Millisecond)), base: failingBase, blamed: []string{headCommit}},
	} {
		t.Run(test.name, func(t *testing.T) {
			failures := historyReaderFailures(test.head, test.base)
			if len(failures) != len(test.blamed) {
				t.Fatalf("failures %q, want one naming each of %q", failures, test.blamed)
			}
			for index, commit := range test.blamed {
				if !strings.Contains(failures[index], commit) {
					t.Errorf("failure %d is %q, want it to name the arm at %s", index, failures[index], commit)
				}
			}
		})
	}
}

func statusCounts(counts map[string]int) string {
	parts := make([]string, 0, len(counts))
	for _, status := range slices.Sorted(maps.Keys(counts)) {
		parts = append(parts, fmt.Sprintf("%s x%d", status, counts[status]))
	}
	return strings.Join(parts, ", ")
}

func seedHistoryReaderPrivateProject(t *testing.T, arm *costArm, issue string) {
	t.Helper()
	arm.server.call(t, http.MethodPost, "/api/v1/projects",
		`{"key":"`+historyReaderPrivate+`","name":"A project the person may not read"}`, http.StatusCreated)
	body, err := json.Marshal(map[string]any{"project": historyReaderPrivate, "title": "Sources the person may not read", "force": true})
	if err != nil {
		t.Fatalf("encode the private project's issue: %v", err)
	}
	created := arm.server.send(t, http.MethodPost, "/api/v1/issues", string(body), asUser(readCostOther))
	var private struct {
		Key string `json:"key"`
	}
	if created.status != http.StatusCreated || json.Unmarshal(created.body, &private) != nil || private.Key == "" {
		t.Fatalf("%s: create an issue of %s as %s: status %d: %s", arm.name, historyReaderPrivate, readCostOther, created.status, created.body)
	}
	for index := range historyReaderPrivates {
		comment, err := json.Marshal(map[string]any{
			"body": fmt.Sprintf("Comment %d of a project the person may not read names dispatch://%s.", index, issue),
		})
		if err != nil {
			t.Fatalf("encode the private project's comment: %v", err)
		}
		if answer := arm.server.send(t, http.MethodPost, "/api/v1/issues/"+private.Key+"/comments", string(comment), asUser(readCostOther)); answer.status != http.StatusCreated {
			t.Fatalf("%s: comment on %s as %s: status %d: %s", arm.name, private.Key, readCostOther, answer.status, answer.body)
		}
	}
	if _, err := arm.pool.Exec(context.Background(), `update projects set owner = $1, visibility = 'private' where key = $2`,
		readCostOther, historyReaderPrivate); err != nil {
		t.Fatalf("%s: make %s private: %v", arm.name, historyReaderPrivate, err)
	}
	answer := arm.server.send(t, http.MethodGet, "/api/v1/issues/"+private.Key, "", asUser(costLogin))
	if arm.head && answer.status != http.StatusNotFound {
		t.Fatalf("%s: the person reads %s of the private project %s: status %d, want 404: %s", arm.name, private.Key, historyReaderPrivate, answer.status, answer.body)
	}
	t.Logf("%s: the person's read of %s answers %d", arm.name, private.Key, answer.status)
	t.Logf("%s: %d comment(s) of %s, of the project %s the person may not read, name %s", arm.name, historyReaderPrivates, private.Key, historyReaderPrivate, issue)
}
