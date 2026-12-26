package api

import (
	"bytes"
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
	if _, err := served.deps.System.Pool.Exec(context.Background(),
		`update issues set last_event_at = now() - interval '2 hours' where key = $1`, quiet); err != nil {
		t.Fatalf("age the quiet issue's newest event: %v", err)
	}
	seedMember(t, served.deps.System, served.deps, "carol", "restricted", "")
	seedExec(t, served.deps.System, "a default assignee whose reads nobody shares", `update projects set default_assignee = 'carol' where key = 'WARMC'`)
	seedExec(t, served.deps.System, "issues that name no assignee", `update issues set assignee = null where project_key = 'WARMC'`)

	served.warmCommentLists(served.lifetime, commentListWarmPlan{active: time.Hour, minComments: 2, lists: 10})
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
	if whole := wholeCommentList(t, served, privateNodeAuthor(), issueOwner(large), "", true); !bytes.Equal(warm, whole) {
		t.Fatalf("the read after the warm-up answers other bytes than the list read whole:\n\twarm:  %s\n\twhole: %s", abbreviate(warm), abbreviate(whole))
	}
}

func TestAWarmedCommentListDoesNotShareItsAuthorsOnlyRows(t *testing.T) {
	t.Parallel()
	world, _ := newAsOfThreadWorld(t, "WPRIV")
	const words = "Words reserved for the assigned writer."
	seedAuthorOnlyComment(t, world.served.deps.System, world.issue, model.Actor{Kind: "user", ID: "alice"}, words)
	world.served.warmCommentLists(world.served.lifetime, commentListWarmPlan{active: time.Hour, minComments: 1, lists: 10})
	if world.served.commentLists.get(commentListKey{owner: world.issue, trees: true}) == nil {
		t.Fatal("the warm-up kept no list, so the reads below meet none")
	}
	target := commentListOf(world.issue)
	alice := commentListBody(t, listRead(t, world.handler, target, browserListRead), "the assigned writer's list")
	if !bytes.Contains(alice, []byte(words)) {
		t.Fatalf("the assigned writer lost her private words: %s", alice)
	}
	bob := commentListBody(t, listRead(t, world.handler, target, listReadOptions{login: "bob", trees: true, gzip: true}), "another person's list")
	if bytes.Contains(bob, []byte(words)) {
		t.Fatalf("another person's response includes the assigned writer's private words: %s", bob)
	}
	world.served.listAnswers = newListAnswerCache(listAnswerCacheBytes)
	again := commentListBody(t, listRead(t, world.handler, target, browserListRead), "the assigned writer after another person's read")
	if !bytes.Contains(again, []byte(words)) {
		t.Fatalf("another person's kept list omitted the assigned writer's private words: %s", again)
	}
}
