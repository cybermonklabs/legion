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
// (costLogin) on the fourth shape of read_cost_test.go (seedReadCostHistory), an issue whose seven
// documents by mallory hold 50,000 blocks with pointers, beside the person's own document and 200
// comments, a shape the read answered REFERENCES_TIMEOUT on at every reading at main 049e1bb1. Each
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
// 300 ms and p99 at most 1 s. The base arm is the check's negative control and is held to nothing:
// the run prints whether it fails the same rule, and a base arm that passes it means the run proves
// nothing of this build's change.
func TestTheBacklinksReadAnswersTheHistoryReader(t *testing.T) {
	if os.Getenv(historyReaderCostEnv) != "1" {
		t.Skipf("set %s=1 to run it: it builds the base commit, writes 50,000 blocks into each of two databases and takes 400 timed readings", historyReaderCostEnv)
	}
	listener := costEnvoy(t)
	listener.Accept(true)
	head, base := startCostArms(t, listener.URL)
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

	shapes := map[*costArm]*readCostShape{}
	for _, arm := range arms {
		arm.server.call(t, http.MethodPost, "/api/v1/projects",
			`{"key":"`+readCostProject+`","name":"The read-cost corpora"}`, http.StatusCreated)
		shapes[arm] = seedReadCostHistory(t, arm)
		seedHistoryReaderPrivateProject(t, arm, shapes[arm].issue)
	}
	for _, arm := range arms {
		costBlockIndexDrained(t, arm, historyReaderIndexWait)
		arm.vacuumAnalyze(t)
		t.Logf("%s: the issue %s; the database holds %d document block(s), %d block reference(s) and %d comment(s)",
			arm.name, shapes[arm].issue,
			arm.count(t, `select count(*) from document_blocks`),
			arm.count(t, `select count(*) from block_refs`),
			arm.count(t, `select count(*) from comments`))
	}
	for _, arm := range arms {
		defer costHoldBlockIndex(t, arm)()
	}

	statuses := map[*costArm]map[string]int{head: {}, base: {}}
	const read = "GET /api/v1/issues/{key}/references"
	taken := costInterleaved(t, read, shapes[head].name, costReadReadings, arms, func(arm *costArm, run int) time.Duration {
		reading, answer := arm.timedAnswer(t, http.MethodGet, "/api/v1/issues/"+shapes[arm].issue+"/references", "")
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

	passes := func(arm *costArm) (bool, string) {
		reading := taken[arm]
		ok := statuses[arm]["200"] == len(reading.runs) && reading.percentile(0.95) <= historyReaderP95 && reading.p99() <= historyReaderP99
		return ok, fmt.Sprintf("%s (%s): statuses %s; p50 %.1f ms, p95 %.1f ms, p99 %.1f ms over %d readings",
			arm.name, commits[arm], statusCounts(statuses[arm]), costMilliseconds(reading.p50()),
			costMilliseconds(reading.percentile(0.95)), costMilliseconds(reading.p99()), len(reading.runs))
	}
	headPasses, headLine := passes(head)
	basePasses, baseLine := passes(base)
	t.Log(headLine)
	t.Log(baseLine)
	rule := fmt.Sprintf("every reading 200 with no %s, p95 at most %s and p99 at most %s", historyReaderTimeout, historyReaderP95, historyReaderP99)
	if basePasses {
		t.Logf("the negative control does not hold: %s passes the rule (%s), so this run proves nothing of this build's change", base.name, rule)
	} else {
		t.Logf("the negative control holds: %s fails the rule (%s)", base.name, rule)
	}
	if !headPasses {
		t.Errorf("%s fails the rule (%s): %s", head.name, rule, headLine)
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
