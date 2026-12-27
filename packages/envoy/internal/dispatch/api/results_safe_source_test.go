package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAnIncompleteRowOfASafeSourceIsReadAgain: a safe source proves a credit only where the write
// that stored it completed. Pull request 62, open at unheadedCommit where k1 holds a pass, was read
// and stored complete, credited to the issue by a GitHub issue its body cited, a source no history
// decides. An edit removes the citation and the delivery that wrote it cannot read the history: that
// incomplete write keeps the issue and the source, github_issue_link, and holds the stamp of the
// read that failed. No credit of such a row stands: k1 reads not known, read_failed, its cause the
// pull request no read has proved, naming that delivery, for a writer and a read-only caller alike.
// Once a writer reads 62 again, through a title, body, branch and history that name no issue, 62
// credits nobody with its marker: k1's pass stands at no head of the issue, k1 answers no, and the
// row stays as that writer left it under either caller's read.
//
// Control: the safe source proves the incomplete row (headProven without attribution_complete), so
// the first read stands k1 yes on the citation the edit removed, where this test wants not known.
func TestAnIncompleteRowOfASafeSourceIsReadAgain(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	head := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	row := map[string]any{"repo": parityRepo, "number": float64(62)}
	const editedBy, editedCause = "the delivery of the edit", "the history read answered 502"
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
			update pull_request_heads set attribution_incomplete_by = $3,
				attribution_incomplete_cause = $4, attribution_incomplete_at = $2
			where repo = $1 and number = 62`, parityRepo, editedAt, editedBy, editedCause); err != nil {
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

		read, logID, lines := readLoggedWithoutGitHub(t, rig, caller, "the read of the row the edit left incomplete")
		wantComparedWith(t, read, "k1", head)
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		wantPass(t, read, "k1", model.PassStandsUnknown, head+": unknown (read_failed)")
		wantEarlier(t, lines, logID, causeWant{dependencyHistory, row, errStillUnproven.Error()}, earlierAt(editedBy, editedAt, "502"))
		if issue, proven := storedCredit(t, database, 62); issue != rig.issue || proven {
			t.Errorf("the read by %s of the incomplete row left #62 crediting %q, proven %v, want the row as the edit left it: %s, unproven",
				caller.who, issue, proven, rig.issue)
		}

		rig.clock.advance(time.Minute)
		rig.answersOneCommit("Tidy the build", rig.clock.now().Add(time.Minute))
		if err := refreshStoredHead(t, rig, parityRepo, 62, "the writer that read #62 again"); err != nil {
			t.Fatalf("read #62 again: %v", err)
		}
		if issue, proven := storedCredit(t, database, 62); issue != "" || !proven {
			t.Fatalf("premise: the writer left #62 crediting %q, proven %v; want nobody with its marker", issue, proven)
		}
		read = readWithoutGitHub(t, rig.discoveryRig, caller, "the read after the writer read #62 again")
		if nothing := checkOf(t, read, "k1").ComparedNothing; nothing != model.ReasonNoPullRequestOrBranch {
			t.Errorf("k1 compares with nothing for %q, want %q: the whole read credits 62 to nobody", nothing, model.ReasonNoPullRequestOrBranch)
		}
		rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
		wantPass(t, read, "k1", model.PassStandsNo)
		if issue, proven := storedCredit(t, database, 62); issue != "" || !proven {
			t.Errorf("the read by %s left #62 crediting %q, proven %v, want the row the writer left: nobody with its marker",
				caller.who, issue, proven)
		}
	})
}
