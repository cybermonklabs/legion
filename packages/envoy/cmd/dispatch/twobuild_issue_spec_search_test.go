//go:build twobuild

// The issue spec table's roll (migration 20261220105300) on the database both builds share
// (twobuild_harness_test.go holds the harness both builds start with).

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Before the cutover an issue row stays whole, so the previous build, which reads issues.search
// alone, finds an issue it created by a word the issue's spec alone holds once this tree's owed
// worker has written the issue's row (RunIssueSearchOwedWorker). A row whose whole vector passes
// the single-row bound is the exception: this tree's boot narrows it before it serves, so no write
// of it by either build enters its whole vector, and the previous build's related check answers no
// issue hit of it by its spec's words while it serves (its spec document still names it as owner),
// the miss this release accepts. A process of a build before this one registers no row of
// server_process_issue_spec_search, so while it serves the cutover is not set, the fill done or not
// (processes.EarlierIssueSpecSearch); once it stops, this tree's passes set it and queue the
// narrowed issue for its search row again, and this tree's search finds both issues as issue hits
// by their specs, and its related check names both. In CI's same-build job the previous build is
// this tree, which registers: there the cutover is set while both serve.
func TestTheIssueSpecCutoverWaitsForThePreviousBuildWhichFindsAnIssueByItsSpecBeforeIt(t *testing.T) {
	builds := newTwoBuilds(t)
	ctx := context.Background()
	database := builds.database
	// The lane database's later boot (migrateInOrderOverSeededRows) served with no process of the
	// previous build beside it, so its passes set the cutover; a rollout's first process of this tree
	// boots beside the previous build's. issue-search-widen takes the database back to whole rows,
	// and clearing its refusal, as a release does, leaves the cutover to the processes started here.
	for step := 0; ; step++ {
		got, err := database.StepIssueSearchWiden(ctx, func(context.Context, store.Queryer) (bool, error) { return false, nil })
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
	project := uniqueProjectKey(t, "SPEC")
	previous.createProject(t, project, "Issue spec roll")
	key, _ := previous.createIssueIn(t, project, "Tide tables", "The rhumb lines of the Tyrrhenian portolan cross at Capo Testa.")
	var spec strings.Builder
	spec.WriteString("The astrolabe hangs by the chart table.")
	for i := range store.IssueSearchWholeRewriteBound {
		fmt.Fprintf(&spec, " w%dx", i)
	}
	wide, _ := previous.createIssueIn(t, project, "Chart room", spec.String())
	for _, statement := range []string{
		`update issues set search = issue_search_vector(key, title, issue_embedding_spec(key)) where key = $1`,
		`delete from issue_search_owed where issue_key = $1`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, wide); err != nil {
			t.Fatalf("store %s whole, as the previous build's release left it: %v", wide, err)
		}
	}
	narrowed := func() bool {
		t.Helper()
		var head bool
		if err := database.Pool.QueryRow(ctx, `select i.search = issue_head_vector(i.key, i.title)
			from issues i join issue_spec_search s on s.issue_key = i.key and s.search is not null where i.key = $1`, wide).Scan(&head); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read %s's row: %v", wide, err)
		}
		return head
	}
	current := builds.startCurrent(t, nil)
	if !narrowed() {
		t.Fatalf("this tree serves with %s, over the single-row bound, whole: a status write of it enters its whole vector", wide)
	}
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

	// read answers the issue hits (kind issue) of the answer at path and whether any item names
	// issue, as an issue hit or as the owner of a document hit: a spec's own words find its document
	// on every build, and that hit names the issue as its owner.
	read := func(p *dispatchProcess, path, issue string) (hit, named bool) {
		t.Helper()
		answer := p.send(t, http.MethodGet, path, "", asUser(dispatchTestLogin))
		if answer.status != http.StatusOK {
			return false, false
		}
		var page struct{ Results, Related []struct{ Kind, ID string } }
		if err := json.Unmarshal(answer.body, &page); err != nil {
			t.Fatalf("read the answer of %s: %v", path, err)
		}
		hit = slices.ContainsFunc(append(page.Results, page.Related...), func(item struct{ Kind, ID string }) bool {
			return item.Kind == "issue" && item.ID == issue
		})
		return hit, strings.Contains(string(answer.body), `"`+issue+`"`)
	}
	finds := func(p *dispatchProcess, word, issue string) bool {
		t.Helper()
		hit, _ := read(p, "/api/v1/search?q="+word+"&keywords_only=true&kind=issue", issue)
		return hit
	}
	relates := func(p *dispatchProcess, word, issue string) (hit, named bool) {
		t.Helper()
		return read(p, "/api/v1/projects/"+project+"/related?title="+word, issue)
	}
	testwait.Eventually(t, "the "+builds.previousName()+"'s search to find "+key+" by its spec's word", func() bool { return finds(previous, "portolan", key) })
	if hit, _ := relates(previous, "astrolabe", wide); earlier && hit {
		t.Errorf("the %s's related check finds %s, narrowed at this tree's boot, by its spec's word; want the miss this release accepts", builds.previousName(), wide)
	}
	for _, write := range []string{`{"title":"Chart room drawer"}`, `{"status":"in_progress"}`} {
		if answer := previous.send(t, http.MethodPatch, "/api/v1/issues/"+wide, write, asUser(dispatchTestLogin)); answer.status != http.StatusOK {
			t.Fatalf("the %s's write %s of %s answered %d: %s", builds.previousName(), write, wide, answer.status, answer.body)
		}
		if !narrowed() {
			t.Errorf("the %s's write %s of %s left its row whole; want its head kept", builds.previousName(), write, wide)
		}
	}

	if earlier {
		testwait.Eventually(t, "the fill of the issue spec rows", func() bool { filled, _ := state(); return filled })
		testwait.Span(t, 3*time.Second, "a step of this tree's passes runs at once after the fill's last batch and finds the earlier build serving; nothing of the passes shows that step")
		if _, cut := state(); cut {
			t.Fatalf("the cutover was set while the %s serves", builds.previousName())
		}
	} else {
		testwait.Until(t, "the cutover beside a previous build that registers", func() (bool, bool) { _, cut := state(); return cut, cut })
	}

	stop(t, previous)
	// A step of the passes that found the previous build serving runs again after a minute
	// (issueSpecSearchWaitRetry), so the cutover may follow its stop by more than Eventually's minute.
	testwait.Until(t, "the cutover once the "+builds.previousName()+" stopped", func() (bool, bool) { _, cut := state(); return cut, cut })
	for word, issue := range map[string]string{"portolan": key, "astrolabe": wide} {
		testwait.Eventually(t, "this tree's search and related check to find "+issue+" by its spec's word after the cutover", func() bool {
			_, named := relates(current, word, issue)
			return finds(current, word, issue) && named
		})
	}
}
