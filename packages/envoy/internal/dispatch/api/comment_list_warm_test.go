package api

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"
)

// A starting server builds and keeps the browser's list of each issue with a recent event and
// enough comments, so the first read of that list builds from the kept one and answers what the
// whole build answers. An issue with too few comments, and one with no recent event, are left to
// their first read.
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
	for _, body := range []string{"First.", "Second.", "Third."} {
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
	browser := listReadOptions{trees: true, gzip: true}
	updated, built := served.commentLists.updated.Load(), served.commentLists.built.Load()
	warm := commentListBody(t, listRead(t, handler, target, browser), "GET "+target+" after the warm-up")
	if served.commentLists.updated.Load() == updated || served.commentLists.built.Load() != built {
		t.Fatalf("the first read of %s after the warm-up was built whole, not from the list the warm-up kept", target)
	}
	served.commentLists.forget()
	served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
	whole := commentListBody(t, listRead(t, handler, target, browser), "GET "+target+", built whole")
	if !bytes.Equal(warm, whole) {
		t.Fatalf("the read after the warm-up answers other bytes than the whole build:\n\twarm:  %s\n\twhole: %s", abbreviate(warm), abbreviate(whole))
	}
}
