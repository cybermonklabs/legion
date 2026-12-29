package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	settlerPartBranch  = "legion/ACME-1-a"
	settlerWholeBranch = "legion/ACME-1"
)

var settlerApplicabilityChecks = checkStatesBlock("p", ciCheckOrdinary+` branches="`+settlerPartBranch+`"`, "The part passes.") + "\n" +
	checkStatesBlock("w", ciCheckOrdinary, "The remaining branches pass.") + "\n" +
	checkStatesBlock("r", ciCheckOrdinary+` ci_repo="acme/other"`, "The other repository passes.")

func writeSettlerBranchHead(t *testing.T, rig *checkStatesRig, repo string, number int, branch, before, head string, at time.Time) {
	t.Helper()
	request := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadRef: branch, HeadSHA: head, BaseRef: "main", State: "open",
		IssueKey: &rig.issue, AttributionSource: "title", AttributionComplete: true, Title: "A change",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &at, FromEvent: true, Before: before,
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, request); err != nil {
		t.Fatalf("write %s#%d at %s: %v", repo, number, head, err)
	}
}

func requireSettlerCheckSet(t *testing.T, rig *checkStatesRig, head string, want ...string) {
	t.Helper()
	var got []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select checks from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3`, rig.issue, ciJobRepository, head).Scan(&got); err != nil {
		t.Fatalf("read checks at %s: %v", head, err)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("checks at %s = %v, want %v", head, got, want)
	}
}

func requireNoSettlerState(t *testing.T, rig *checkStatesRig, head, check string) {
	t.Helper()
	if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, head, check); held {
		t.Fatalf("unexpected state of %s at %s: %+v", check, head, row)
	}
}

func TestTheSettlerGivesEachHeadOnlyTheChecksThatApplyToIt(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, settlerApplicabilityChecks)
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p")
	requireSettlerCheckSet(t, rig, formerB, "w")
	requireNoSettlerState(t, rig, formerA, "w")
	requireNoSettlerState(t, rig, formerB, "p")
	requireNoSettlerState(t, rig, formerA, "r")
	requireNoSettlerState(t, rig, formerB, "r")
	storedResult(t, rig, "r", "tester", "pass", formerB, ciJobRepository)
	writeSettlerBranchHead(t, rig, "acme/other", 3, settlerWholeBranch, "", formerB, formerSecond(0))
	settleOwed(t, rig)
	if row, held := publishedRow(t, rig.database, rig.issue, "acme/other", formerB, "r"); !held || row.state != "no" || row.reason != "no_result" {
		t.Fatalf("other-repository check with only a primary-repository pass = %+v, held %v, want no/no_result", row, held)
	}
	storedResult(t, rig, "r", "tester", "pass", formerB, "acme/other")
	settleOwed(t, rig)
	if row, held := publishedRow(t, rig.database, rig.issue, "acme/other", formerB, "r"); !held || row.state != "yes" {
		t.Fatalf("other-repository check with its own pass = %+v, held %v, want yes", row, held)
	}

	rig.upload(t, rig.issue, settlerApplicabilityChecks+"\n"+
		checkStatesBlock("later", ciCheckOrdinary+` when="after_merge" branches="legion/ACME-1-later"`, "The release passes."))
	writeSettlerBranchHead(t, rig, ciJobRepository, 4, "legion/ACME-1-later", "", formerC, formerSecond(0))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerC)
	requireNoSettlerState(t, rig, formerC, "w")
}

func TestTheSettlerKeepsAFormerHeadToItsPullRequestsChecks(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, settlerApplicabilityChecks)
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	settleOwed(t, rig)
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, formerB, formerC, formerSecond(10))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerB, "w")
	requireSettlerCheckSet(t, rig, formerC, "w")
	requireNoSettlerState(t, rig, formerB, "p")
	requireNoSettlerState(t, rig, formerB, "r")
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerPartBranch, formerC, formerD, formerSecond(20))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerB, "p")
	requireSettlerCheckSet(t, rig, formerC, "p")
	requireNoSettlerState(t, rig, formerB, "w")
}

func TestTheSettlerKeepsAKnownForkOffTheTargetsBranches(t *testing.T) {
	t.Parallel()
	text := checkStatesBlock("p1", ciCheckOrdinary+` branches="`+settlerPartBranch+`"`, "The part passes.") + "\n" +
		checkStatesBlock("w1", ciCheckOrdinary, "The remaining branches pass.")
	rig := newCheckStatesRig(t, text)
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerPartBranch, "", formerB, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerPartBranch, formerB, formerC, formerSecond(10))
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $1, false from pull_request_heads where repo = $2 and number = 2`,
		rig.issue, ciJobRepository); err != nil {
		t.Fatal(err)
	}
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p1")
	requireSettlerCheckSet(t, rig, formerC, "w1")
	requireSettlerCheckSet(t, rig, formerB, "w1")
}

func TestTheSettlerRefreshesScopeWhenAForkClaimOverridesTheWindow(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("part", ciCheckOrdinary+` branches="`+settlerPartBranch+`"`, "Check the part.")+"\n"+
		checkStatesBlock("whole", ciCheckOrdinary, "Check the other branches."))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerPartBranch, "", formerB, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerPartBranch, formerB, formerC, formerSecond(10))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerC, "part")
	requireSettlerCheckSet(t, rig, formerB, "part")

	rig.exec(t, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, ciJobRepository, formerA)
	rig.exec(t, `insert into pull_request_window_facts (repo, number, head_sha, cross_repository)
		values ($1, 2, $2, true)`, ciJobRepository, formerC)
	consumeScopeMarksAsTheOlderPublisher(t, rig)
	rig.settler.pass(t.Context())
	requireSettlerCheckSet(t, rig, formerC, "whole")
	requireSettlerCheckSet(t, rig, formerB, "whole")

	rig.exec(t, `delete from merge_window_repositories where repo = $1`, ciJobRepository)
	rig.settler.pass(t.Context())
	requireSettlerCheckSet(t, rig, formerC, "part")
	requireSettlerCheckSet(t, rig, formerB, "part")
	rig.exec(t, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, ciJobRepository, formerA)
	rig.settler.pass(t.Context())
	requireSettlerCheckSet(t, rig, formerC, "whole")
	requireSettlerCheckSet(t, rig, formerB, "whole")

	rig.exec(t, `insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, $1, true from pull_request_heads where repo = $2 and number = 2`,
		rig.issue, ciJobRepository)
	consumeScopeMarksAsTheOlderPublisher(t, rig)
	rig.settler.pass(t.Context())
	requireSettlerCheckSet(t, rig, formerC, "part")
	requireSettlerCheckSet(t, rig, formerB, "part")
}

func TestScopePublicationDoesNotWaitForTheNextHeadWrite(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("part", ciCheckOrdinary+` branches="`+settlerPartBranch+`"`, "Check the part.")+"\n"+
		checkStatesBlock("whole", ciCheckOrdinary, "Check the other branches."))
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "part")

	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerWholeBranch, "", formerA, formerSecond(10))
	next, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer next.Rollback(t.Context())
	rig.settler.hooks.afterCompute = func(_ string) {
		rig.settler.hooks.afterCompute = nil
		tag, err := next.Exec(t.Context(), `update pull_request_heads set head_ref = $3
			where repo = $1 and number = 1 and head_sha = $2`, ciJobRepository, formerA, settlerPartBranch)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("start one later branch write: %s (%v)", tag, err)
		}
	}
	// The head writer can still need the issue event lock before committing.
	// Publication must not wait for that writer while holding this lock.
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := rig.settler.settleRound(ctx, rig.issue); err != nil {
		t.Fatalf("publish the committed branch scope while the next head write is open: %v", err)
	}
	requireSettlerCheckSet(t, rig, formerA, "whole")
	if err := next.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	consumeScopeMarksAsTheOlderPublisher(t, rig)
	rig.settler.pass(t.Context())
	requireSettlerCheckSet(t, rig, formerA, "part")
}

func TestTheSettlerRepairsNewAndFormerPullMembershipAfterAnOlderPublish(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("proof", ciCheckOrdinary, "Check the change."))
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	settleOwed(t, rig)
	requireNumbers := func(want ...int) {
		t.Helper()
		var scope *workflowstore.PublishedPullChecks
		if err := rig.database.Pool.QueryRow(t.Context(), `select pull_checks from check_state_sets
			where issue_key = $1 and repo = $2 and head_sha = $3`,
			rig.issue, ciJobRepository, formerA).Scan(&scope); err != nil {
			t.Fatal(err)
		}
		if scope == nil {
			t.Fatal("no published scope for the shared head")
		}
		var numbers []int
		for _, pull := range scope.Pulls {
			if pull.Repository != ciJobRepository || !slices.Equal(pull.Checks, []string{"proof"}) {
				t.Fatalf("incorrect scope at the shared head: %+v", pull)
			}
			numbers = append(numbers, pull.Number)
		}
		if !slices.Equal(numbers, want) {
			t.Fatalf("scope at the shared head names pulls %v, want %v", numbers, want)
		}
	}
	oldPublish := func(numbers ...int) {
		t.Helper()
		// The old writer can change pull membership without changing the
		// verdicts, event cursor, or the scope column it does not know.
		rig.exec(t, `update check_state_sets set pull_requests = $4
			where issue_key = $1 and repo = $2 and head_sha = $3`,
			rig.issue, ciJobRepository, formerA, numbers)
		consumeScopeMarksAsTheOlderPublisher(t, rig)
		rig.settler.pass(t.Context())
		requireNumbers(numbers...)
	}
	requireNumbers(1)
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerA, formerSecond(0))
	oldPublish(1, 2)
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(10))
	oldPublish(1)
	rig.exec(t, `insert into pull_request_former_heads (repo, number, head_sha, event_at) values ($1, 2, $2, $3)`,
		ciJobRepository, formerA, formerSecond(20))
	oldPublish(1, 2)
	rig.exec(t, `delete from pull_request_former_heads where repo = $1 and number = 2 and head_sha = $2`, ciJobRepository, formerA)
	oldPublish(1)
}

func TestTheSettlerUnionsTheChecksOfPullRequestsAtOneCommit(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, settlerApplicabilityChecks)
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerA, formerSecond(0))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p", "w")
	requireNoSettlerState(t, rig, formerA, "r")
	for _, check := range []string{"p", "w"} {
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, formerA, check); !held || row.state != "no" || row.reason != "no_result" {
			t.Fatalf("state of %s at shared head = %+v, held %v, want no/no_result", check, row, held)
		}
	}
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, formerA, formerB, formerSecond(10))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p", "w")
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, formerA, formerC, formerSecond(20))
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p", "w")
}

func TestTheSettlerRefreshesScopeWhenTheCheckUnionDoesNotChange(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("p", ciCheckOrdinary+` branches="`+settlerPartBranch+`"`, "Check the part."))
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerA, formerSecond(0))
	requireScope := func(checked, empty int) {
		t.Helper()
		requireSettlerCheckSet(t, rig, formerA, "p")
		var scope *workflowstore.PublishedPullChecks
		var seq int64
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select pull_checks, event_seq from check_state_sets where issue_key = $1 and repo = $2 and head_sha = $3`,
			rig.issue, ciJobRepository, formerA).Scan(&scope, &seq); err != nil {
			t.Fatal(err)
		}
		if scope == nil || scope.EventSeq != seq || seq == 0 || scope.VerificationVersion < 1 || len(scope.Pulls) != 2 {
			t.Fatalf("published scope does not identify the current check set: %+v at %d", scope, seq)
		}
		for _, input := range scope.Pulls {
			switch input.Number {
			case checked:
				if input.Repository != ciJobRepository || input.Branch != settlerPartBranch || !slices.Equal(input.Checks, []string{"p"}) {
					t.Fatalf("pull %d does not own the required check: %+v", checked, input)
				}
			case empty:
				if input.Repository != ciJobRepository || input.Branch != settlerWholeBranch || input.Checks == nil || len(input.Checks) != 0 {
					t.Fatalf("pull %d has no known empty scope: %+v", empty, input)
				}
			default:
				t.Fatalf("unexpected pull in the scope: %+v", input)
			}
		}
	}
	settleOwed(t, rig)
	requireScope(1, 2)
	// A previous image's published set has all existing verdicts but no
	// applicability. The normal repair must refresh it without a new mark.
	rig.exec(t, `update check_state_sets set pull_checks = null where issue_key = $1`, rig.issue)
	if ran, failed, _ := rig.settler.settle(t.Context(), rig.issue); !ran || failed {
		t.Fatalf("repair of a previous image's unscoped publication: ran=%t failed=%t", ran, failed)
	}
	requireScope(1, 2)
	// An older publisher can also update the containing set without replacing
	// the scope. Its new event cursor makes the old scope inapplicable.
	rig.exec(t, `update check_state_sets set event_seq = event_seq + 1 where issue_key = $1`, rig.issue)
	if ran, failed, _ := rig.settler.settle(t.Context(), rig.issue); !ran || failed {
		t.Fatalf("repair after older-image publication: ran=%t failed=%t", ran, failed)
	}
	requireScope(1, 2)
	// Change only applicability. A synthetic former-head observation would
	// refresh the set even if the branch-change wake were missing.
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerWholeBranch, "", formerA, formerSecond(10))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerPartBranch, "", formerA, formerSecond(10))
	settleOwed(t, rig)
	requireScope(2, 1)

	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(20))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerA, formerSecond(20))
	consumeScopeMarksAsTheOlderPublisher(t, rig)
	rig.settler.pass(t.Context())
	requireScope(1, 2)

	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerWholeBranch, "", formerA, formerSecond(30))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerPartBranch, "", formerA, formerSecond(30))
	rig.settler.hooks.afterCompute = func(_ string) {
		rig.settler.hooks.afterCompute = nil
		writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(40))
		writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerA, formerSecond(40))
		consumeScopeMarksAsTheOlderPublisher(t, rig)
	}
	settleOwed(t, rig)
	requireScope(1, 2)
}

func TestTheSettlerRefreshesScopeAfterAVerificationProseEdit(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, "Read the introduction.\n\n"+checkStatesBlock("p", ciCheckOrdinary, "Check the change."))
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	requireVersion := func(want int) {
		t.Helper()
		var scope *workflowstore.PublishedPullChecks
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select pull_checks from check_state_sets where issue_key = $1 and repo = $2 and head_sha = $3`,
			rig.issue, ciJobRepository, formerA).Scan(&scope); err != nil {
			t.Fatal(err)
		}
		if scope == nil || scope.VerificationVersion != want || len(scope.Pulls) != 1 || !slices.Equal(scope.Pulls[0].Checks, []string{"p"}) {
			t.Fatalf("check scope after Verification version %d: %+v", want, scope)
		}
	}
	settleOwed(t, rig)
	requireVersion(1)
	editToVersion(t, rig.handler, rig.verification, 2, map[string]any{
		"op": "replace", "find": "Read the introduction.", "with": "Read the description.",
	})
	awaitSettledDocuments(t, rig.database)
	settleOwed(t, rig)
	requireVersion(2)

	editToVersion(t, rig.handler, rig.verification, 3, map[string]any{
		"op": "replace", "find": "Read the description.", "with": "Read the summary.",
	})
	awaitSettledDocuments(t, rig.database)
	consumeScopeMarksAsTheOlderPublisher(t, rig)
	rig.settler.pass(t.Context())
	requireVersion(3)
}

// TestTheSettlerRepairsLinkedPullMembershipAfterAnOlderPublish changes which pull requests at one
// head in another repository are the issue's, with the check union and its verdicts unchanged.
// Pull 1 is attributed to the issue. Pull 2 counts only while the issue's link admits it, that is
// while the issue does not resolve to the linked repository.
func TestTheSettlerRepairsLinkedPullMembershipAfterAnOlderPublish(t *testing.T) {
	t.Parallel()
	const linked = "acme/other"
	const linkedProject = "LINK"
	link := func(number int) string { return fmt.Sprintf("https://github.com/%s/pull/%d", linked, number) }
	rig := newCheckStatesRig(t, checkStatesBlock("proof", ciCheckOrdinary, "Check the change."))
	other := rig.fileIssue(t, "Another change at the same commit")
	storeOpenHead := func(number int, issue any) {
		t.Helper()
		rig.exec(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
			values ($1, $2, $3, $4, 'main', 'open', $5, now(), now())`, linked, number, formerA, settlerWholeBranch, issue)
	}
	writeSettlerBranchHead(t, rig, linked, 1, settlerPartBranch, "", formerA, formerSecond(0))
	storeOpenHead(2, nil)
	rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, rig.issue, link(2))
	settleOwed(t, rig)

	own := workflowstore.PullCheckScope{Repository: linked, Number: 1, Branch: settlerPartBranch, Checks: []string{"proof"}}
	admitted := workflowstore.PullCheckScope{Repository: linked, Number: 2, Branch: settlerWholeBranch, Checks: []string{"proof"}}
	moved := workflowstore.PullCheckScope{Repository: linked, Number: 3, Branch: settlerWholeBranch, Checks: []string{"proof"}}
	// Each read also requires that the settle consumed every scope mark, so the next step's
	// mark can only come from the next step's write.
	requirePulls := func(step string, want ...workflowstore.PullCheckScope) {
		t.Helper()
		var scope *workflowstore.PublishedPullChecks
		if err := rig.database.Pool.QueryRow(t.Context(), `select pull_checks from check_state_sets
			where issue_key = $1 and repo = $2 and head_sha = $3`, rig.issue, linked, formerA).Scan(&scope); err != nil {
			t.Fatalf("%s: read the scope at the shared head: %v", step, err)
		}
		if scope == nil || !slices.EqualFunc(scope.Pulls, want, func(a, b workflowstore.PullCheckScope) bool {
			return a.Repository == b.Repository && a.Number == b.Number && a.Branch == b.Branch && slices.Equal(a.Checks, b.Checks)
		}) {
			t.Fatalf("%s: scope at the shared head = %+v, want pulls %+v", step, scope, want)
		}
		if scopeMarked(t, rig) {
			t.Fatalf("%s: the settle left a scope mark", step)
		}
	}
	oldPublish := func(step string, want ...workflowstore.PullCheckScope) {
		t.Helper()
		numbers := make([]int, 0, len(want))
		for _, pull := range want {
			numbers = append(numbers, pull.Number)
		}
		// The older writer stores the new membership at the same event_seq and no scope.
		rig.exec(t, `update check_state_sets set pull_requests = $4
			where issue_key = $1 and repo = $2 and head_sha = $3`, rig.issue, linked, formerA, numbers)
		consumeScopeMarksAsTheOlderPublisher(t, rig)
		rig.settler.pass(t.Context())
		requirePulls(step, want...)
	}
	requirePulls("the issue's link admits pull 2", own, admitted)

	rig.exec(t, `update issues set repo = $2 where key = $1`, rig.issue, linked)
	oldPublish("the issue's repository becomes the linked one", own)
	rig.exec(t, `update issues set repo = null where key = $1`, rig.issue)
	oldPublish("the issue's repository is cleared", own, admitted)

	setDefaultRepository(t, rig.handler, ciJobProject, linked)
	oldPublish("the project's default repository becomes the linked one", own)
	setDefaultRepository(t, rig.handler, ciJobProject, ciJobRepository)
	oldPublish("the project's default repository is restored", own, admitted)

	parent := rig.fileIssue(t, "A parent in the linked repository")
	rig.exec(t, `update issues set repo = $2 where key = $1`, parent, linked)
	rig.exec(t, `update issues set parent_key = $2 where key = $1`, rig.issue, parent)
	oldPublish("the issue moves under a parent in the linked repository", own)
	rig.exec(t, `update issues set repo = null where key = $1`, parent)
	oldPublish("the parent's repository is cleared", own, admitted)

	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": linkedProject, "name": "Linked project"}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", linkedProject, response.Code, response.Body.String())
	}
	setDefaultRepository(t, rig.handler, linkedProject, linked)
	rig.exec(t, `alter table issues disable trigger issues_key_has_project_prefix`)
	rig.exec(t, `update issues set project_key = $2 where key = $1`, rig.issue, linkedProject)
	oldPublish("the issue moves to a project whose default is the linked repository", own)
	rig.exec(t, `update issues set project_key = $2 where key = $1`, rig.issue, ciJobProject)
	oldPublish("the issue moves back to its project", own, admitted)
	rig.exec(t, `alter table issues enable always trigger issues_key_has_project_prefix`)

	rig.exec(t, `delete from issue_external_links where issue_key = $1`, rig.issue)
	oldPublish("the link is deleted", own)
	rig.exec(t, `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, rig.issue, link(2))
	oldPublish("the link is inserted again", own, admitted)
	rig.exec(t, `update issue_external_links set url = $2 where issue_key = $1`, rig.issue, link(3))
	oldPublish("the link names a pull request with no head", own)
	rig.exec(t, `update issue_external_links set url = $2 where issue_key = $1`, rig.issue, link(2))
	oldPublish("the link names pull 2 again", own, admitted)

	storeOpenHead(3, other)
	settleOwed(t, rig)
	requirePulls("pull 3 opens at the shared head for another issue", own, admitted)
	rig.exec(t, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, linked, 3, rig.issue)
	oldPublish("only the issue of pull 3 changes", own, admitted, moved)
	rig.exec(t, `delete from pull_request_heads where repo = $1 and number = 2`, linked)
	oldPublish("the head row of pull 2 is deleted", own, moved)

	rig.exec(t, `insert into pull_request_window_facts (repo, number, head_sha, cross_repository)
		values ($1, 1, $2, true)`, linked, formerA)
	settleOwed(t, rig)
	requirePulls("a window fact counts only with its window repository", own, moved)
	rig.exec(t, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, linked, formerB)
	fork := own
	fork.Branch = ""
	oldPublish("the window repository makes pull 1 a fork", fork, moved)
}

// TestTheSettlerRepairsTheVerificationVersionAfterAnOlderPublish changes which Verification
// version the scope selects, with the same checks and verdicts, so an older publisher writes no
// set and clears the Verification stamp it reads.
func TestTheSettlerRepairsTheVerificationVersionAfterAnOlderPublish(t *testing.T) {
	t.Parallel()
	check := checkStatesBlock("p", ciCheckOrdinary, "Check the change.")
	rig := newCheckStatesRig(t, "Read the introduction.\n\n"+check)
	publishGatedSteps(t, rig.handler, ciJobProject, []string{})
	approveVersion(t, rig.handler, rig.verification, "alice", 1)
	rig.upload(t, rig.issue, "Read the description.\n\n"+check)
	writeSettlerBranchHead(t, rig, ciJobRepository, 1, settlerPartBranch, "", formerA, formerSecond(0))
	settleOwed(t, rig)
	requireVersion := func(step string, want int) {
		t.Helper()
		var scope *workflowstore.PublishedPullChecks
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select pull_checks from check_state_sets where issue_key = $1 and repo = $2 and head_sha = $3`,
			rig.issue, ciJobRepository, formerA).Scan(&scope); err != nil {
			t.Fatalf("%s: read the scope: %v", step, err)
		}
		if scope == nil || scope.VerificationVersion != want || len(scope.Pulls) != 1 || !slices.Equal(scope.Pulls[0].Checks, []string{"p"}) {
			t.Fatalf("%s: scope = %+v, want Verification version %d with check p", step, scope, want)
		}
		if scopeMarked(t, rig) {
			t.Fatalf("%s: the settle left a scope mark", step)
		}
	}
	oldPublish := func(step string, want int) {
		t.Helper()
		consumeScopeMarksAsTheOlderPublisher(t, rig)
		rig.settler.pass(t.Context())
		requireVersion(step, want)
	}
	requireVersion("an ungated root issue uses its newest version", 2)

	publishGatedSteps(t, rig.handler, ciJobProject, []string{model.GatedStepSpec})
	oldPublish("the project starts to require approval", 1)
	publishGatedSteps(t, rig.handler, ciJobProject, []string{})
	oldPublish("the project stops requiring approval", 2)

	parent := rig.fileIssue(t, "The parent of the change")
	rig.exec(t, `update issues set parent_key = $2 where key = $1`, rig.issue, parent)
	oldPublish("the issue becomes a child, so its approval applies", 1)
	approveVersion(t, rig.handler, rig.verification, "alice", 2)
	oldPublish("the newest version is approved", 2)
	if review := reviewDocument(t, rig.handler, rig.verification, "alice", "changes_requested", "Keep the introduction."); review.Version != 2 {
		t.Fatalf("changes were requested on version %d, want 2", review.Version)
	}
	oldPublish("changes are requested on the newest version", 1)
}

func consumeScopeMarksAsTheOlderPublisher(t *testing.T, rig *checkStatesRig) {
	t.Helper()
	// The older publisher deletes the exact ordinary marks it read. When the
	// union and its verdicts match, that transaction does not advance event_seq.
	// It also clears the Verification stamps it read. It does not know the scope
	// marks, so the change must have left one.
	tag, err := rig.database.Pool.Exec(t.Context(), `delete from check_states_owed where issue_key = $1`, rig.issue)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("the older publisher had no ordinary wake to consume: %s (%v)", tag, err)
	}
	rig.exec(t, `update check_state_serials set basis_owed = null, parent_verification_owed = null, verification_serial = serial
		where issue_key = $1 and (basis_owed is not null or parent_verification_owed is not null)`, rig.issue)
	if !scopeMarked(t, rig) {
		t.Fatal("no scope mark is left after the older publisher consumed the ordinary wake")
	}
}

func scopeMarked(t *testing.T, rig *checkStatesRig) bool {
	t.Helper()
	var marked bool
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select exists (select from check_state_pull_scope_owed where issue_key = $1)`, rig.issue).Scan(&marked); err != nil {
		t.Fatalf("read the scope marks of %s: %v", rig.issue, err)
	}
	return marked
}

// The fork's #70 and the parent's #70 at one commit are one subject, published under the commit's
// repository, the fork: the fork's own head on its part branch takes p, and the parent's, whose
// head is the fork's (in_repo false), takes w, the check no branch rule keeps off it.
func TestTheSettlerUnionsChecksOfParentAndForkPullRequestsWithTheSameNumber(t *testing.T) {
	t.Parallel()
	const parent = "acme-upstream/widgets"
	rig := newCheckStatesRig(t, settlerApplicabilityChecks)
	writeSettlerBranchHead(t, rig, ciJobRepository, 70, settlerPartBranch, "", formerA, formerSecond(0))
	writeSettlerBranchHead(t, rig, parent, 70, settlerWholeBranch, "", formerA, formerSecond(10))
	rig.exec(t, `update pull_request_heads set read_via = $1, head_repo = $1, head_repo_id = 4242 where repo = $2 and number = 70`, ciJobRepository, parent)

	heads, err := rig.settler.heads.HeadsAttributedTo(t.Context(), rig.database.Pool, rig.issue, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(heads) != 2 || heads[0].Repo != parent || heads[0].HeadRepo != ciJobRepository || heads[1].Repo != ciJobRepository ||
		heads[0].ApplicabilityBranch() != "" || heads[1].ApplicabilityBranch() != settlerPartBranch {
		t.Fatalf("attributed heads = %+v, want the newer parent row (its head the fork's, no branch of its own) followed by the fork row", heads)
	}
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerA, "p", "w")
	var atParent int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from check_state_sets
		where issue_key = $1 and repo = $2 and head_sha = $3`, rig.issue, parent, formerA).Scan(&atParent); err != nil {
		t.Fatalf("read checks at the parent's key: %v", err)
	}
	if atParent != 0 {
		t.Fatalf("the settler publishes %d check sets at (%s, %.7s), want none: the head is named by its commit repository", atParent, parent, formerA)
	}
}

func TestTheSettlerPassesNoCheckWhoseCIRepoIsNoRepository(t *testing.T) {
	t.Parallel()
	verification := checkStatesBlock("c", ciCheckOrdinary+` ci_repo="`+ciJobRepository+`"`, "The ordinary check passes.") + "\n" +
		checkStatesBlock("job", ciCheckOrdinary+` ci_repo="`+ciJobRepository+`" ci_check="`+checkStatesJob+`"`, "CI passes.")
	rig := newCheckStatesRig(t, verification)
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	storedResult(t, rig, "c", "tester", "pass", formerB, "")
	rig.ci.webhook(ciJobRepository, formerB, checkStatesJob, 200, "completed", "success", "2026-12-01T09:00:00Z")
	settleOwed(t, rig)
	for _, check := range []string{"c", "job"} {
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, formerB, check); !held || row.state != "yes" {
			t.Fatalf("valid-scope control %s = %+v, held %v, want yes", check, row, held)
		}
	}

	_, _, deps := newTestServer(t, testServerOptions{store: rig.database, browserPeers: true, settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	writeBrowserDocument(t, documents, rig.verification, strings.ReplaceAll(verification, `ci_repo="`+ciJobRepository+`"`, `ci_repo="acme/.."`))
	rig.settler.docs = documents
	storedResult(t, rig, "c", "reviewer", "fail", formerB, "")
	rig.owe(t, rig.issue)
	settleOwed(t, rig)
	requireSettlerCheckSet(t, rig, formerB, "c", "job")
	for _, check := range []string{"c", "job"} {
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, formerB, check); !held || row.state != "no" || row.reason != "no_result" || row.ciCase != "" {
			t.Fatalf("invalid-scope state %s = %+v, held %v, want no/no_result with no CI evidence", check, row, held)
		}
	}
}

// TestASettleThatCannotReadTheIssuesRepositoryPublishesNothing: c names a ci_repo, and its pass
// names no repository, so it counts through the issue's own. A settle whose read of that repository
// fails publishes nothing and leaves the pass standing, and the settle after it publishes nothing
// either. It fails where the failed read is taken as an issue with no repository: c publishes no
// for no_result, and yes again at the next settle.
func TestASettleThatCannotReadTheIssuesRepositoryPublishesNothing(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("c", ciCheckOrdinary+` ci_repo="`+ciJobRepository+`"`, "The ordinary check passes."))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	storedResult(t, rig, "c", "tester", "pass", formerB, "")
	settleOwed(t, rig)
	wantPass := func(what string) {
		t.Helper()
		if row, held := publishedRow(t, rig.database, rig.issue, ciJobRepository, formerB, "c"); !held || row.state != "yes" {
			t.Fatalf("%s: c is published as %+v (held=%t), want yes", what, row, held)
		}
	}
	wantPass("before the failed read")

	refused := &failingStatement{marker: "with recursive subjects as (select $1::text as key), " + refs.IssueRepoTerms}
	served, _ := newSettlerServer(t, storetest.TracedStore(t, rig.database, refused))
	settler := rig.settlerOf(t, served.deps, "the settler whose repository read fails", checkStatesHooks{})
	rig.owe(t, rig.issue)
	after := lastEventID(t, rig.database)
	ran, failed, _ := settler.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue)
	if refused.failed.Load() == 0 {
		t.Fatal("the settle sent no read of the issue's repository")
	}
	if events := checkStateEventsAfter(t, rig.database, after); !ran || !failed || len(events) != 0 {
		t.Fatalf("the settle whose repository read failed: ran=%t failed=%t events=%v; want a failed settle that publishes nothing", ran, failed, events)
	}
	wantPass("after the failed read")

	rig.exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.issue)
	if events := settleOwed(t, rig); len(events) != 0 {
		t.Fatalf("the settle after the failed one published %v, want nothing", events)
	}
	wantPass("once the repository is read again")
}

// TestASettleWaitsForTheRetryOfAFailedRead: a failed read set the issue's mark to a later time, and
// the issue also has something to publish. A process that listed the issue before that takes its turn
// and reads nothing until then. It fails where the settle looks only at what is left to publish.
func TestASettleWaitsForTheRetryOfAFailedRead(t *testing.T) {
	t.Parallel()
	rig := newCheckStatesRig(t, checkStatesBlock("c", ciCheckOrdinary, "The ordinary check passes."))
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	settleOwed(t, rig)
	rig.owe(t, rig.issue)
	rig.exec(t, `update check_states_owed set failures = 1, due_at = now() + interval '1 hour' where issue_key = $1`, rig.issue)
	rig.exec(t, `update check_state_serials set basis_owed = pg_current_xact_id() where issue_key = $1`, rig.issue)
	reads, marks := 0, marksHeld(t, rig.database, rig.issue)
	other := rig.settlerOf(t, rig.served.deps, "another process", checkStatesHooks{afterMarks: func(string) { reads++ }})
	ran, failed, owed := other.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue)
	left := marksHeld(t, rig.database, rig.issue)
	if !ran || failed || owed || reads != 0 || len(marks) != 1 || len(left) != 1 || left[0].id != marks[0].id || !left[0].dueAt.Equal(marks[0].dueAt) {
		t.Fatalf("a settle inside the retry wait: ran=%t failed=%t owed=%t, %d reads, the marks %+v; want a turn that reads nothing and leaves %+v", ran, failed, owed, reads, left, marks)
	}
	listed := func() bool {
		t.Helper()
		issues, err := other.owedIssues(poolguard.WithTransactionTracking(t.Context()))
		if err != nil {
			t.Fatalf("list the issues that are due: %v", err)
		}
		return slices.Contains(issues, rig.issue)
	}
	if listed() {
		t.Fatal("a pass takes up the issue inside its retry wait")
	}
	rig.exec(t, `update check_states_owed set due_at = now() where issue_key = $1`, rig.issue)
	if !listed() {
		t.Fatal("a pass leaves out the issue at its retry time")
	}
	if ran, failed, _ := other.settle(poolguard.WithTransactionTracking(t.Context()), rig.issue); !ran || failed || reads == 0 {
		t.Fatalf("the settle at the retry time: ran=%t failed=%t, %d reads; want one that reads", ran, failed, reads)
	}
}

// TestASettleOfAnIssueWhoseParentsAreTooDeepPublishes: no read of the repository of an issue whose
// parent chain passes the cap can succeed, so the settle goes on without one. The issue's passed
// check is published, and no mark waits for a retry. It fails where that read counts as a failed one.
func TestASettleOfAnIssueWhoseParentsAreTooDeepPublishes(t *testing.T) {
	t.Parallel()
	const first, ancestors = 1000, refs.IssueDepthCap + 1
	rig := newCheckStatesRig(t, checkStatesBlock("c", ciCheckOrdinary, "The ordinary check passes."))
	rig.exec(t, `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select $1 || '-' || n, $1, n, 'Ancestor ' || n, case when n > $2 then $1 || '-' || (n - 1) end,
			'{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series($2::int, $2::int + $3::int - 1) n order by n`, ciJobProject, first, ancestors)
	rig.exec(t, `update issues set parent_key = $2 where key = $1`, rig.issue, fmt.Sprintf("%s-%d", ciJobProject, first+ancestors-1))
	if _, err := refs.IssueRepository(t.Context(), rig.database.Pool, rig.issue); !errors.Is(err, refs.ErrIssueRepoTooDeep) {
		t.Fatalf("precondition: the repository of an issue with %d ancestors is read with %v, want %v", ancestors, err, refs.ErrIssueRepoTooDeep)
	}
	writeSettlerBranchHead(t, rig, ciJobRepository, 2, settlerWholeBranch, "", formerB, formerSecond(0))
	storedResult(t, rig, "c", "tester", "pass", formerB, "")
	settleOwed(t, rig)
	wantPublished(t, "the issue whose parents are too deep", rig, "c", ciJobRepository, formerB, routeYes)
	if left := marksOf(t, rig.database, rig.issue); left != 0 {
		t.Fatalf("the settle left %d marks, want none", left)
	}
}
