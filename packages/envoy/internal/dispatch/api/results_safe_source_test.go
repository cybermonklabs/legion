package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAnIncompleteRowOfASafeSourceIsReadAgain: pull request 62, open at unheadedCommit, where k1
// holds a pass, was read and stored complete, credited to the issue by a GitHub issue its body
// cited, a source no history decides. An edit removes the citation and its history read fails, so
// its incomplete write keeps the issue and the source, github_issue_link. A safe source proves a
// credit only where the write that stored it completed, so 62 is no proven head: the issue's read
// reads it again, GitHub answers the pull request, whose title, body and branch name no issue, and
// 502 at every try of its history, and k1 reads not known, its cause the failed history read of 62,
// for a writer and a read-only caller alike. A read a minute later, whose history read GitHub
// answers with a commit that names no issue, credits 62 to nobody: k1's pass stands at no head of
// the issue and k1 answers no, and the writer stores that credit with its marker.
//
// Control: the safe source proves the incomplete row (headProven without attribution_complete), so
// no read reads 62 again and k1 stands yes there on the citation the edit removed.
func TestAnIncompleteRowOfASafeSourceIsReadAgain(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	head := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	row := map[string]any{"repo": parityRepo, "number": float64(62)}
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "SSC", nil)
		rig.upload(t, parityBeforeMergeCheck)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		database := rig.stack.rig.database
		ctx := context.Background()
		readAt := rig.clock.now().Add(-20 * time.Minute)
		cited := delivery.PullRequestHead{
			Repo: parityRepo, Number: 62, HeadSHA: unheadedCommit, HeadRef: "legion/x", BaseRef: "main", State: "open",
			IssueKey: &rig.issue, AttributionSource: "github_issue_link", AttributionComplete: true, Title: "Tidy the build",
			URL: "https://github.com/" + parityRepo + "/pull/62", EventAt: &readAt, CheckedAt: &readAt,
		}
		if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, cited); err != nil {
			t.Fatalf("store #62 credited by the GitHub issue its body cited: %v", err)
		}
		editedAt := readAt.Add(10 * time.Minute)
		edited := cited
		edited.IssueKey, edited.AttributionSource, edited.AttributionComplete = nil, "none", false
		edited.EventAt, edited.CheckedAt, edited.FromEvent = &editedAt, nil, true
		if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, edited); err != nil {
			t.Fatalf("write the edit of #62 whose history read failed: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			update pull_request_heads set attribution_incomplete_by = 'the delivery of the edit',
				attribution_incomplete_cause = 'the history read answered 502', attribution_incomplete_at = $2
			where repo = $1 and number = 62`, parityRepo, editedAt); err != nil {
			t.Fatalf("stamp the edit of #62 with its delivery: %v", err)
		}
		var source string
		var complete bool
		if err := database.Pool.QueryRow(ctx, `select attribution_source, attribution_complete from pull_request_heads where repo = $1 and number = 62`,
			parityRepo).Scan(&source, &complete); err != nil {
			t.Fatalf("read #62 after the edit: %v", err)
		}
		if issue, _ := storedCredit(t, database, 62); issue != rig.issue || source != "github_issue_link" || complete {
			t.Fatalf("premise: #62 after the edit credits %q by %s, complete %t; want %s by github_issue_link, incomplete", issue, source, complete, rig.issue)
		}

		rig.answersOneCommit("Tidy the build", rig.clock.now().Add(time.Minute))
		rig.github.answer(messagesKey(parityRepo, 62), discoveryBadGateway)
		read, logID, lines := rig.readLogged(t, caller, "the read after the edit, whose history read fails again")
		wantComparedWith(t, read, "k1", head)
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		wantPass(t, read, "k1", model.PassStandsUnknown, head+": unknown (read_failed)")
		wantCause(t, lines, logID, causeWant{dependencyHistory, row, "502"})

		rig.clock.advance(time.Minute)
		rig.answersOneCommit("Tidy the build", rig.clock.now().Add(time.Minute))
		read, _ = rig.read(t, caller, "the read a minute later, whose history read GitHub answers")
		if nothing := checkOf(t, read, "k1").ComparedNothing; nothing != model.ReasonNoPullRequestOrBranch {
			t.Errorf("k1 compares with nothing for %q, want %q: the whole read credits 62 to nobody", nothing, model.ReasonNoPullRequestOrBranch)
		}
		rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
		wantPass(t, read, "k1", model.PassStandsNo)
		issue, proven := storedCredit(t, database, 62)
		if caller == discoveryWriter && (issue != "" || !proven) {
			t.Errorf("the writer's row of #62 credits %q, proven %v, want nobody with its marker", issue, proven)
		}
		if caller == discoveryReadOnly && (issue != rig.issue || proven) {
			t.Errorf("the read-only caller's reads left #62 crediting %q, proven %v, want the row as the edit left it", issue, proven)
		}
	})
}
