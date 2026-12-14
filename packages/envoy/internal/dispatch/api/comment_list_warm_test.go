package api

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Warming only the active large issues leaves the small and quiet lists to their first read.
func TestAStartingServerWarmsTheCommentListsOfActiveLargeIssues(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "WARMC")
	handler, served := world.handler, world.served
	comment := func(key, body string) {
		asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body}, "alice")
	}
	large := world.issue
	small := asOfIssue(t, handler, map[string]any{"project": "WARMC", "title": "One comment"}).Key
	quiet := asOfIssue(t, handler, map[string]any{"project": "WARMC", "title": "No recent event"}).Key
	for _, body := range []string{"First.", "Second.", "Third, with <markup> & an ampersand."} {
		comment(large, body)
		comment(quiet, body)
	}
	comment(small, "Only.")
	world.settle(t)
	if _, err := served.deps.Store.Pool.Exec(context.Background(),
		`update issues set last_event_at = now() - interval '2 hours' where key = $1`, quiet); err != nil {
		t.Fatalf("age the quiet issue's newest event: %v", err)
	}

	served.warmCommentLists(t.Context(), commentListWarmPlan{active: time.Hour, minComments: 2, lists: 10})
	for key, want := range map[string]bool{large: true, small: false, quiet: false} {
		kept := served.commentLists.get(commentListKey{owner: key, trees: true}) != nil
		if kept != want {
			t.Fatalf("after the warm-up, the list of %s is kept: %t, want %t", key, kept, want)
		}
	}

	target := commentListOf(large)
	key := commentListKey{owner: large, trees: true}
	warmed := served.commentLists.get(key)
	warm := commentListBody(t, listRead(t, handler, target, browserListRead), "GET "+target+" after the warm-up")
	if !sharesRows(warmed, served.commentLists.get(key)) {
		t.Fatalf("the first read of %s after the warm-up was built whole, not from the list the warm-up kept", target)
	}
	if whole := wholeCommentList(t, served, issueOwner(large), "", true); !bytes.Equal(warm, whole) {
		t.Fatalf("the read after the warm-up answers other bytes than the list read whole:\n\twarm:  %s\n\twhole: %s", abbreviate(warm), abbreviate(whole))
	}
}

// The warm-up counts the issues plan.window at a time, a statement each, every issue once, and
// still picks the largest active lists across all of them, ties by key: here the largest is in the
// last window, so only a pick over every window keeps it, and lists of one keeps it alone.
func TestTheWarmUpCountsTheIssuesInWindowsAndPicksTheLargestOfAll(t *testing.T) {
	t.Parallel()
	statements := &listStatements{}
	world := newTracedListWorld(t, "WARMWIN", statements)
	handler, served := world.handler, world.served
	comments := func(key string, count int) {
		for index := range count {
			asOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": strings.Repeat("A comment. ", index+1)}, "alice")
		}
	}
	issue := func(title string) string {
		return asOfIssue(t, handler, map[string]any{"project": "WARMWIN", "title": title}).Key
	}
	quiet, middle, largest := issue("Quiet"), issue("Middle"), issue("Largest")
	comments(world.issue, 1)
	comments(quiet, 4)
	comments(middle, 3)
	comments(largest, 5)
	world.settle(t)
	ctx := context.Background()
	if _, err := served.deps.Store.Pool.Exec(ctx, `update issues set last_event_at = now() - interval '2 hours' where key = $1`, quiet); err != nil {
		t.Fatalf("age the quiet issue's newest event: %v", err)
	}
	var issues int
	if err := served.deps.Store.Pool.QueryRow(ctx, `select count(*) from issues`).Scan(&issues); err != nil {
		t.Fatalf("count the issues: %v", err)
	}

	statements.take()
	served.warmCommentLists(context.WithValue(t.Context(), countedRead{}, true), commentListWarmPlan{active: time.Hour, minComments: 2, lists: 1, window: 2})
	windows := 0
	for _, statement := range statements.take() {
		if strings.Contains(statement.sql, "from issues i where i.key > $1") {
			windows++
		}
	}
	if want := issues/2 + 1; windows != want {
		t.Fatalf("the warm-up counted %d issues in %d statements, want %d of at most 2 issues each", issues, windows, want)
	}
	for key, want := range map[string]bool{largest: true, middle: false, quiet: false, world.issue: false} {
		if kept := served.commentLists.get(commentListKey{owner: key, trees: true}) != nil; kept != want {
			t.Fatalf("after the warm-up, the list of %s is kept: %t, want %t", key, kept, want)
		}
	}
}
