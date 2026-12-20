//go:build twobuild

// The issue spec table's roll (migration 20261220105300) on the database both builds share
// (twobuild_harness_test.go holds the harness both builds start with).

package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Before the cutover every issue row stays whole, so the previous build, which reads issues.search
// alone, finds an issue it created by a word the issue's spec alone holds once this tree's owed
// worker has written the issue's row (RunIssueSearchOwedWorker). A process of a build before this
// one registers no row of server_process_issue_spec_search, so while it serves the cutover is not
// set, the fill done or not (processes.EarlierIssueSpecSearch); once it stops, this tree's passes
// set it, and the issue is still found by its spec through this tree's readers. In CI's same-build
// job the previous build is this tree, which registers: there the cutover is set while both serve.
func TestTheIssueSpecCutoverWaitsForThePreviousBuildWhichFindsAnIssueByItsSpecBeforeIt(t *testing.T) {
	builds := newTwoBuilds(t)
	ctx := context.Background()
	database := builds.database
	// The lane database's later boot (migrateInOrderOverSeededRows) served with no process of the
	// previous build beside it, so its passes set the cutover; a rollout's first process of this tree
	// boots beside the previous build's. issue-search-widen takes the database back to whole rows,
	// and clearing its refusal, as a release does, leaves the cutover to the processes started here.
	for step := 0; ; step++ {
		got, err := database.StepIssueSearchWiden(ctx)
		if err != nil && !errors.Is(err, store.ErrIssueSpecSearchBusy) {
			t.Fatalf("widen the lane database's rows: %v", err)
		}
		if got.Done {
			break
		}
		if step > 200 {
			t.Fatal("the widen of the lane database never ended")
		}
	}
	if _, err := database.Pool.Exec(ctx, `update issue_spec_search_state set cut_refused_at = null`); err != nil {
		t.Fatalf("clear the widen's refusal: %v", err)
	}
	previous := builds.startPrevious(t, nil)
	current := builds.startCurrent(t, nil)
	state := func() (filled, cut bool) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select filled_at is not null, cut_at is not null from issue_spec_search_state`).Scan(&filled, &cut); err != nil {
			t.Fatalf("read the issue spec state: %v", err)
		}
		return filled, cut
	}
	earlier, err := processes.EarlierIssueSpecSearch(ctx, database.Pool)
	if err != nil {
		t.Fatalf("read whether an earlier build serves: %v", err)
	}
	t.Logf("the %s registers no issue spec row (an earlier build in the fleet): %t", builds.previousName(), earlier)
	if _, cut := state(); earlier && cut {
		t.Fatalf("the cutover is set while the %s, which reads issues.search alone, serves", builds.previousName())
	}

	project := uniqueProjectKey(t, "SPEC")
	previous.createProject(t, project, "Issue spec roll")
	key, _ := previous.createIssueIn(t, project, "Tide tables", "The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.")
	finds := func(p *dispatchProcess) bool {
		t.Helper()
		answer := p.send(t, http.MethodGet, "/api/v1/search?q=portolan&keywords_only=true", "", asUser(dispatchTestLogin))
		return answer.status == http.StatusOK && strings.Contains(string(answer.body), `"`+key+`"`)
	}
	testwait.Eventually(t, "the "+builds.previousName()+"'s search to find "+key+" by its spec's word", func() bool { return finds(previous) })

	if earlier {
		testwait.Eventually(t, "the fill of the issue spec rows", func() bool { filled, _ := state(); return filled })
		testwait.Span(t, 3*time.Second, "a step of this tree's passes runs at once after the fill's last batch and finds the earlier build serving; nothing of the passes shows that step")
		if _, cut := state(); cut {
			t.Fatalf("the cutover was set while the %s serves", builds.previousName())
		}
	} else {
		testwait.Eventually(t, "the cutover beside a previous build that registers", func() bool { _, cut := state(); return cut })
	}

	stop(t, previous)
	testwait.Eventually(t, "the cutover once the "+builds.previousName()+" stopped", func() bool { _, cut := state(); return cut })
	if !finds(current) {
		t.Fatalf("after the cutover this tree's search does not find %s by its spec's word", key)
	}
}
