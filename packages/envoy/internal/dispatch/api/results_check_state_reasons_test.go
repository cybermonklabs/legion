package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const (
	noNewReasonHead       = "1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
	noNewReasonUnheaded   = "2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
	noNewReasonMergedHead = "3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
	noNewReasonMerge      = "4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d"
	noNewReasonOnMain     = "5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d"
	noNewReasonOtherHead  = "6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d"
)

var noNewReasonChecks = checkStatesTwoChecks + "\n" +
	checkStatesBlock("k5", `when="after_merge"`, "Production answers at the merged commit.")

func noNewReasonRead(t *testing.T, rig *checkStatesRig, issue string) map[string]displaymodel.CheckBlock {
	t.Helper()
	body, _, err := rig.served.readIssueChecks(t.Context(), issue, "", nil, nil, nil)
	if err != nil {
		t.Fatalf("setup: the read of %s on the server with a GitHub App: %v; GitHub took %v", issue, err, rig.github.logged())
	}
	checks := map[string]displaymodel.CheckBlock{}
	for _, check := range body.Checks {
		checks[check.BlockID] = check
	}
	return checks
}

// TestTheCheckStateEventNeverCarriesANewReason: two issues share a Verification document with the
// before_merge checks k1 and k2 and the after_merge check k5. The first issue's open pull request
// #70 heads H, and k1 holds a pass at H and a pass at U, a commit no stored pull request heads and
// no write recorded. The second issue's open pull request #72 heads H2, where k1 passes; its #71
// merged into main at M, Dispatch holds main as the default branch and holds that main has X, k5
// holds a pass at X, no row says whether X holds M, and the hour's 60 sends of the
// results_comparison share are spent. A read on the server with a GitHub App gives the first
// issue's k1 the pass_stands reason not_recorded and places the second issue's X unknown for
// comparison_budget_spent, with no request to GitHub. The settle both issues then owe publishes at
// least one check.state_changed event for each, and each event's reason is "", fail, no_result,
// pass_and_fail or read_failed, the only reasons the daemon's intake accepts. It pins that the new
// reasons stay off the event: it fails at a settler that copies a check's pass_stands reason, or a
// result's commit_stands reason, into the event.
func TestTheCheckStateEventNeverCarriesANewReason(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, noNewReasonChecks)
	ctx, pool, unrecorded := t.Context(), rig.database.Pool, rig.issue
	pushHead(t, rig.database, ciJobRepository, 70, "", noNewReasonHead, unrecorded, time.Now())
	eachHeadResult(t, rig.handler, unrecorded, "k1", "tester", "pass", noNewReasonHead)
	eachHeadResult(t, rig.handler, unrecorded, "k1", "tester", "pass", noNewReasonUnheaded)

	spent := rig.fileIssue(t, "A change merged into main")
	rig.upload(t, spent, noNewReasonChecks)
	pushHead(t, rig.database, ciJobRepository, 72, "", noNewReasonOtherHead, spent, time.Now())
	eachHeadResult(t, rig.handler, spent, "k1", "tester", "pass", noNewReasonOtherHead)
	mergedAt := time.Now().Add(-time.Hour)
	if err := delivery.UpsertPullRequestHead(ctx, pool, nil, delivery.PullRequestHead{
		Repo: ciJobRepository, Number: 71, HeadSHA: noNewReasonMergedHead, HeadRef: "legion/merged", BaseRef: "main",
		State: "merged", IssueKey: &spent, AttributionSource: "title", AttributionComplete: true, Title: "A change",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", ciJobRepository, 71), EventAt: &mergedAt, CheckedAt: &mergedAt,
		MergeCommitSHA: noNewReasonMerge, MergedAt: &mergedAt,
	}); err != nil {
		t.Fatalf("store the merge of #71 into main at %.7s: %v", noNewReasonMerge, err)
	}
	if err := delivery.RecordDefaultBranch(ctx, pool, ciJobRepository, "main", time.Now(), "pull_request"); err != nil {
		t.Fatalf("store main as the default branch of %s: %v", ciJobRepository, err)
	}
	if err := delivery.RecordCommitOnBranch(ctx, pool, ciJobRepository, "main", noNewReasonOnMain, true, "", time.Now()); err != nil {
		t.Fatalf("store that main holds %.7s: %v", noNewReasonOnMain, err)
	}
	atX := eachHeadResult(t, rig.handler, spent, "k5", "tester", "pass", noNewReasonOnMain)
	share := &delivery.SendAllowance{Pool: pool, Name: delivery.ResultsComparisonAllowance, PerHour: delivery.ResultsComparisonSendsPerHour}
	for send := range 60 {
		if err := share.Permit(ctx); err != nil {
			t.Fatalf("spend send %d of the results_comparison share: %v", send+1, err)
		}
	}

	var setup []string
	if stands := noNewReasonRead(t, rig, unrecorded)["k1"].PassStands; stands.Reason != "not_recorded" {
		setup = append(setup, fmt.Sprintf("%s: k1's pass_stands is %q (reason %q), want the reason \"not_recorded\"", unrecorded, stands.Answer, stands.Reason))
	}
	placed := false
	for _, result := range noNewReasonRead(t, rig, spent)["k5"].Results {
		if result.ID != atX {
			continue
		}
		placed = true
		if result.CommitStands == nil {
			setup = append(setup, fmt.Sprintf("%s: k5's pass at %.7s carries no commit_stands, want \"unknown\" (reason \"comparison_budget_spent\")", spent, noNewReasonOnMain))
		} else if result.CommitStands.Answer != "unknown" || result.CommitStands.Reason != "comparison_budget_spent" {
			setup = append(setup, fmt.Sprintf("%s: k5's pass at %.7s stands %q (reason %q), want \"unknown\" (reason \"comparison_budget_spent\")",
				spent, noNewReasonOnMain, result.CommitStands.Answer, result.CommitStands.Reason))
		}
	}
	if !placed {
		setup = append(setup, fmt.Sprintf("%s: k5 holds no result %s at %.7s", spent, atX, noNewReasonOnMain))
	}
	if len(setup) > 0 {
		t.Fatalf("setup: the reads on the server with a GitHub App do not make both new causes; GitHub took %v:\n%s",
			rig.github.logged(), strings.Join(setup, "\n"))
	}

	rig.owe(t, unrecorded)
	rig.owe(t, spent)
	events := settleOwed(t, rig)
	for _, issue := range []string{unrecorded, spent} {
		if !slices.ContainsFunc(events, func(event checkStatesEvent) bool { return event.Issue == issue }) {
			t.Errorf("the settle published no check.state_changed event for %s, so none of its reasons was checked; it published %v", issue, eventLines(events))
		}
	}
	accepted := []string{"", "fail", "no_result", "pass_and_fail", "read_failed"}
	for _, event := range events {
		if !slices.Contains(accepted, event.Payload.Reason) {
			t.Errorf("the check.state_changed event of seq %d (%s) carries the reason %q, which the daemon's intake refuses; it takes only %q: %s",
				event.Seq, event.line(), event.Payload.Reason, accepted, event.Raw)
		}
	}
}
