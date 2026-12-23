//go:build testhooks

package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Hold the parent's owner lock so the test can distinguish a repair that blocks startup from
// one that happens to finish before the first request reaches the server.
func TestTheServerAnswersOnlyAfterTheParentStatusRepair(t *testing.T) {
	t.Parallel()
	database := closeOverAnOpenIssue(t)
	holder := lockIssue(t, database, "ACME-1")
	process := startRepairBoot(t, database, repairBootListed)
	asker := askDuringRepairBoot(t, process)
	testwait.Eventually(t, "the boot repair to wait for ACME-1's owner lock", func() bool {
		requireRepairBootRunning(t, process)
		_, answers := asker.state()
		if len(answers) > 0 {
			var status string
			if err := holder.QueryRow(t.Context(), `select status from issues where key = 'ACME-1'`).Scan(&status); err != nil {
				t.Fatalf("read ACME-1: %v", err)
			}
			t.Fatalf("GET %s answered %d before the repair acquired ACME-1's owner lock; ACME-1 is %s, want in_progress before serving",
				answers[0].path, answers[0].status, status)
		}
		waiting, err := storetest.SessionsBehind(t.Context(), database, holder, api.IssuePatchApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		return len(waiting) > 0
	})
	asker.waitUnanswered(t, process, "requests sent while the repair waits for the owner lock")

	released := time.Now()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release ACME-1's owner lock: %v", err)
	}
	answers := asker.untilAnswered(t, process)
	for _, answer := range answers {
		if answer.at.Before(released) {
			t.Errorf("GET %s was answered %s before the repair could store its reopen: %d %s",
				answer.path, released.Sub(answer.at), answer.status, answer.body)
		}
	}
	read := answers[slices.IndexFunc(answers, func(answer repairBootAnswer) bool { return answer.path == repairBootAsked[1] })]
	var issue struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(read.body, &issue); err != nil || read.status != http.StatusOK || issue.Status != "in_progress" {
		t.Errorf("the first answer of GET %s is %d %s (%v), want ACME-1 in_progress", read.path, read.status, read.body, err)
	}
	requireRepairBootIssues(t, database, repairBootRepaired())
	requireRepairBootComments(t, database, "ACME-1")
	if !strings.Contains(process.Output.String(), "reopened=1") {
		t.Errorf("the boot logged no count of one reopened issue:\n%s", process.Output.String())
	}
	requireRepairRule(t, process, true)
	stopRepairBoot(t, process)

	before := repairBootIssueRecord(t, database)
	restarted := startRepairBoot(t, database, repairBootListed)
	restarted.waitHealthy(t)
	if after := repairBootIssueRecord(t, database); after != before {
		t.Errorf("the second boot changed the repaired tree:\nbefore %s\nafter  %s", before, after)
	}
	stopRepairBoot(t, restarted)
}

func TestAStopDuringParentStatusRepairExitsCleanly(t *testing.T) {
	t.Parallel()
	database := closeOverAnOpenIssue(t)
	holder := lockIssue(t, database, "ACME-1")
	process := startRepairBoot(t, database, repairBootListed)
	testwait.Eventually(t, "the boot repair to wait for ACME-1's owner lock", func() bool {
		requireRepairBootRunning(t, process)
		waiting, err := storetest.SessionsBehind(t.Context(), database, holder, api.IssuePatchApplicationName, store.OwnerLockStatement)
		if err != nil {
			t.Fatal(err)
		}
		return len(waiting) > 0
	})
	stopRepairBoot(t, process)
	requireRepairBootIssues(t, database, repairBootLoaded())
}
