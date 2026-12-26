package api

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

var wholeCommitListDowns = []string{
	"migrations/20261224055605_pull_request_heads_read_failed.down.sql",
	"migrations/20261224055604_pull_request_incomplete_stamp.down.sql",
	"migrations/20261224055603_delivery_pull_requests_whole_read.down.sql",
	"migrations/20261224055602_pull_request_heads_whole_read.down.sql",
	"migrations/20261224055601_commit_pull_reads_whole_answer.down.sql",
}

func rollBackTheWholeCommitList(t *testing.T, database *store.Store) {
	t.Helper()
	for _, name := range wholeCommitListDowns {
		down, err := fs.ReadFile(store.Migrations(), name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, step := range pgmigrate.Statements(string(down)) {
			if _, err := database.Pool.Exec(context.Background(), step); err != nil {
				t.Fatalf("roll the schema back before 20261224055601: %s: %s: %v", name, step, err)
			}
		}
	}
}

func seedBeforeTheMigration(t *testing.T, database *store.Store, statement string, args ...any) {
	t.Helper()
	ctx := context.Background()
	rollBackTheWholeCommitList(t, database)
	if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
		t.Fatalf("write as the release before the migration: %v", err)
	}
	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("migrate over the rows the release before wrote: %v", err)
	}
}

func seedCutListHead(t *testing.T, database *store.Store, number int, head, issue string) {
	t.Helper()
	seedBeforeTheMigration(t, database, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule)
		values ($1, $2::integer, $3, 'legion/x', 'main', 'open', $4, 'commit_message', 'Tidy the build',
			'https://github.com/' || $1 || '/pull/' || $2::integer::text, '2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z', 14)`,
		parityRepo, number, head, issue)
}

func storedCredit(t *testing.T, database *store.Store, number int) (issue string, proven bool) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(issue_key, ''), attribution_complete and attribution_whole_read_at is not null
		from pull_request_heads where repo = $1 and number = $2`, parityRepo, number).Scan(&issue, &proven); err != nil {
		t.Fatalf("read the credit of %s#%d: %v", parityRepo, number, err)
	}
	return issue, proven
}

func seedCutListMerge(t *testing.T, database *store.Store, number int, head, merge, issue string) {
	t.Helper()
	seedBeforeTheMigration(t, database, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at)
		values ($1, $2::integer, $3, 'legion/x', 'main', 'merged', $4, 'commit_message', 'Tidy the build',
			'https://github.com/' || $1 || '/pull/' || $2::integer::text, '2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z', 14,
			$5, '2026-10-19T12:00:00Z')`,
		parityRepo, number, head, issue, merge)
}

func cutListHistory(newest, older string) func(i int) string {
	return func(i int) string {
		switch {
		case i == 10:
			return "Start the work\n\nDispatch: " + older
		case i >= 50:
			return "Go on with the work\n\nDispatch: " + newest
		}
		return "Go on with the work"
	}
}

func answersHistoryAt(rig *discoveryRig, head, merge string, message func(i int) string, compared *discoveryAnswer) {
	commits := make([]map[string]any, 300)
	for i := range commits {
		sha := fmt.Sprintf("c6%038x", i)
		if i == len(commits)-1 {
			sha = head
		}
		commits[i] = map[string]any{"sha": sha, "commit": map[string]any{"message": message(i)}}
	}
	pull := map[string]any{
		"number": 62, "title": "Tidy the build", "body": "", "html_url": "https://github.com/" + parityRepo + "/pull/62",
		"state": "open", "merged": false, "updated_at": "2026-11-05T07:15:08Z", "commits": len(commits),
		"head": map[string]any{"ref": "legion/x", "sha": head, "repo": map[string]any{"full_name": parityRepo}},
		"base": map[string]any{"ref": "main", "sha": longHistoryBase, "repo": map[string]any{"full_name": parityRepo}},
	}
	if merge != "" {
		pull["state"], pull["merged"], pull["merged_at"], pull["merge_commit_sha"] = "closed", true, "2026-10-19T12:00:00Z", merge
	}
	rig.github.answer(messagesKey(parityRepo, 62), discoveryAnsweredJSON(commits[50:]))
	rig.github.answer(parityPull+" of "+parityRepo, discoveryAnsweredJSON(pull))
	if compared == nil {
		whole := discoveryAnsweredJSON(map[string]any{"status": "ahead", "total_commits": len(commits), "commits": commits})
		compared = &whole
	}
	rig.github.answer(parityCompare+" of "+parityRepo, *compared)
}

const (
	afterMergePass   = "k4's pass at the merge commit"
	defaultMergePass = "k5's pass at the merge commit"
)

// TestARowCreditedFromACutListIsNeverTrusted checks open and merged rows after a writer reads
// their history. Results use the corrected credit or show that the comparison is not known.
func TestARowCreditedFromACutListIsNeverTrusted(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	head := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	newRow := func(t *testing.T, project string) (*discoveryRig, string) {
		t.Helper()
		rig := newDiscoveryRig(t, appKey, project)
		other := issueInRepository(t, rig.stack.rig.handler, project+"O", parityRepo, "Work an older commit names").Key
		rig.upload(t, parityBeforeMergeCheck)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		seedCutListHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue)
		return rig, other
	}
	refresh := func(t *testing.T, rig *discoveryRig, comparisons int) {
		t.Helper()
		before := rig.github.snapshot()
		ctx := delivery.WithReadID(t.Context(), "history-writer")
		fact := delivery.MissingFact{Kind: delivery.FactPullRequest, Repo: parityRepo, Number: 62}
		if err := rig.served.factReads().Resolve(ctx, fact); err != nil {
			t.Fatalf("store the pull request's attribution: %v", err)
		}
		wantAsked(t, rig.github.since(before), parityCompare+" of "+parityRepo, comparisons)
	}
	readStored := func(t *testing.T, rig *discoveryRig, caller discoveryCaller) issueResults {
		t.Helper()
		read, asked := rig.read(t, caller, "the results read after the writer runs")
		if len(asked) != 0 {
			t.Errorf("the results read asked GitHub %v, want nothing", asked)
		}
		return read
	}
	wantCredit := func(t *testing.T, rig *discoveryRig, want string, complete bool) {
		t.Helper()
		if issue, proven := storedCredit(t, rig.stack.rig.database, 62); issue != want || proven != complete {
			t.Errorf("#62 credits %q, proven %t, want %s, proven %t", issue, proven, want, complete)
		}
	}

	t.Run("a whole history read credits the other issue", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newRow(t, "UPA")
			rig.answersLongHistory(cutListHistory(rig.issue, other), nil)
			refresh(t, rig, 1)
			read := readStored(t, rig, caller)
			if nothing := checkOf(t, read, "k1").ComparedNothing; nothing != model.ReasonNoPullRequestOrBranch {
				t.Errorf("k1 compares with nothing for %q, want %q: the issue holds no head once the whole history credits %s", nothing, model.ReasonNoPullRequestOrBranch, other)
			}
			rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
			wantPass(t, read, "k1", model.PassStandsNo)
			wantCredit(t, rig, other, true)
		})
	})

	t.Run("a comparison that fails at every try leaves the head not known", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newRow(t, "UPB")
			rig.answersLongHistory(cutListHistory(rig.issue, other), &discoveryBadGateway)
			refresh(t, rig, pageAttempts)
			read := readStored(t, rig, caller)
			wantCredit(t, rig, rig.issue, false)
			wantComparedWith(t, read, "k1", head)
			rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
			wantPass(t, read, "k1", model.PassStandsUnknown, head+": unknown (read_failed)")
		})
	})

	t.Run("the other issue uses the corrected credit", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newRow(t, "UPD")
			view := *rig
			view.issue, view.ids, view.names = other, map[string]string{}, map[string]string{}
			view.upload(t, parityBeforeMergeCheck)
			view.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.namesUnattributedPull()
			rig.answersLongHistory(cutListHistory(rig.issue, other), nil)
			before := rig.github.snapshot()
			fact := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: unheadedCommit}
			if err := rig.served.factReads().Resolve(t.Context(), fact); err != nil {
				t.Fatalf("store the pull requests of %.7s: %v", unheadedCommit, err)
			}
			written := rig.github.since(before)
			wantAsked(t, written, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, written, parityCompare+" of "+parityRepo, 1)
			read := readStored(t, &view, caller)
			view.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+head)
			wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
			wantCredit(t, rig, other, true)
		})
	})

	newMerge := func(t *testing.T, project string) (*discoveryRig, string) {
		t.Helper()
		rig := newDiscoveryRig(t, appKey, project)
		other := issueInRepository(t, rig.stack.rig.handler, project+"O", parityRepo, "Work an older commit names").Key
		rig.upload(t, ciCheckBlock("c1", ciCheckKept)+"\n"+afterMergeAndDefaultChecks)
		seedCutListMerge(t, rig.stack.rig.database, 62, unheadedCommit, mergeCommit, rig.issue)
		rig.record(t, afterMergePass, "k4", "pass", mergeCommit)
		rig.record(t, defaultMergePass, "k5", "pass", mergeCommit)
		rig.stack.record.webhook(parityRepo, unheadedCommit, ciCheckRun, 11, "completed", "success", ciRunCompletedAt)
		return rig, other
	}

	t.Run("a merged row whose whole history credits the other issue is no merge of the issue", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newMerge(t, "UPM")
			answersHistoryAt(rig, unheadedCommit, mergeCommit, cutListHistory(rig.issue, other), nil)
			refresh(t, rig, 1)
			if err := delivery.RecordDefaultBranch(t.Context(), rig.stack.rig.database.Pool, parityRepo, "main", rig.clock.now(), "repository_read"); err != nil {
				t.Fatalf("store the default branch for %s: %v", parityRepo, err)
			}
			read := readStored(t, rig, caller)
			if nothing := checkOf(t, read, "k4").ComparedNothing; nothing != model.ReasonNotMerged {
				t.Errorf("k4 compares with nothing for %q, want %q: the issue holds no merge once the whole history credits %s", nothing, model.ReasonNotMerged, other)
			}
			wantComparedWith(t, read, "k5", "branch main")
			rig.wantStands(t, read, "k5", defaultMergePass, model.CommitAtBasis+" branch main")
			c1 := checkOf(t, read, "c1")
			if c1.ComparedNothing != model.ReasonNoPullRequestOrBranch {
				t.Errorf("c1 compares with nothing for %q, want %q: the issue holds no head", c1.ComparedNothing, model.ReasonNoPullRequestOrBranch)
			}
			if c1.CI == nil || c1.CI.State != model.CIStateNoResult || c1.CI.Case != ciCaseNoHead {
				t.Errorf("c1's CI is %+v, want %s for %s: the merged head is the other issue's", c1.CI, model.CIStateNoResult, ciCaseNoHead)
			}
			wantCredit(t, rig, other, true)
		})
	})

	t.Run("a merged row whose comparison fails at every try leaves the merge and the head not known", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newMerge(t, "UPN")
			answersHistoryAt(rig, unheadedCommit, mergeCommit, cutListHistory(rig.issue, other), &discoveryBadGateway)
			refresh(t, rig, pageAttempts)
			read := readStored(t, rig, caller)
			wantCredit(t, rig, rig.issue, false)
			for check, result := range map[string]string{"k4": afterMergePass, "k5": defaultMergePass} {
				if nothing := checkOf(t, read, check).ComparedNothing; nothing != model.ReasonReadFailed {
					t.Errorf("%s compares with nothing for %q, want %q: the issue's merges are not known", check, nothing, model.ReasonReadFailed)
				}
				rig.wantStands(t, read, check, result, notKnownResult)
				wantPass(t, read, check, notKnownPass)
			}
			wantComparedWith(t, read, "c1", head)
			wantPass(t, read, "c1", model.PassStandsUnknown, head+": unknown (read_failed)")
			if c1 := checkOf(t, read, "c1"); c1.CI == nil || c1.CI.State != model.CIStateUnread || c1.CI.Case != ciCaseReadFailed {
				t.Errorf("c1's CI is %+v, want %s for %s, whatever the run at the head says", c1.CI, model.CIStateUnread, ciCaseReadFailed)
			}
		})
	})
}

// TestAReadUsesTheStoredAttributionOfAnotherIssuesFormerHead checks both caller types after
// a writer credits a head to this issue instead of the issue the cut commit list named.
func TestAReadUsesTheStoredAttributionOfAnotherIssuesFormerHead(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	past := fmt.Sprintf("pull request 62 at %.7s", pastHeadCommit)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiscoveryRig(t, appKey, "UPX")
		other := issueInRepository(t, rig.stack.rig.handler, "UPY", parityRepo, "Work the newest commits name").Key
		rig.upload(t, parityBeforeMergeCheck)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		database := rig.stack.rig.database
		seedCutListHead(t, database, 62, pastHeadCommit, other)
		if issue, proven := storedCredit(t, database, 62); issue != other || proven {
			t.Fatalf("#62 credits %q, proven %t, want %s and unproven before the writer runs", issue, proven, other)
		}
		rig.namesPullPast()
		answersHistoryAt(rig, pastHeadCommit, "", cutListHistory(other, rig.issue), nil)
		before := rig.github.snapshot()
		fact := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: unheadedCommit}
		if err := rig.served.factReads().Resolve(t.Context(), fact); err != nil {
			t.Fatalf("store the pull requests of %.7s: %v", unheadedCommit, err)
		}
		written := rig.github.since(before)
		wantAsked(t, written, pullsKey(parityRepo, unheadedCommit), 1)
		wantAsked(t, written, parityCompare+" of "+parityRepo, 1)
		read, asked := rig.read(t, caller, "the issue's read after the writer stores the attribution")
		if len(asked) != 0 {
			t.Errorf("the results read asked GitHub %v, want nothing", asked)
		}
		wantComparedWith(t, read, "k1", past)
		rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
		wantPass(t, read, "k1", model.PassStandsNo, past+": no (no_result)")
		if issue, proven := storedCredit(t, database, 62); issue != rig.issue || !proven {
			t.Errorf("after the results read, #62 credits %q, proven %t, want %s with its marker", issue, proven, rig.issue)
		}
	})
}

// TestTheFlipOwesTheCreditedIssuesStates: ACME-1's pull request 70, open at formerA and credited to
// it by a commit trailer with a whole read's marker, holds a tester's pass of k1, and the settler
// publishes k1 yes and k2 no there. The migration that takes trust from the rows no whole read
// wrote then runs over the row as the release before left it, complete with no marker: its flip
// marks ACME-1's states owed, and the settle reads the head as a subject no read proved, k1 and k2
// unknown for read_failed, since the settler reads nothing of GitHub.
func TestTheFlipOwesTheCreditedIssuesStates(t *testing.T) {
	t.Parallel()
	r := newSettlingMarksRig(t, 1)
	r.exec(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			event_at, checked_at, attribution_whole_read_at)
		values ($1, 70, $2, 'legion/work', 'main', 'open', 'ACME-1', 'commit_message', now(), now(), clock_timestamp())`,
		marksOwnRepo, formerA)
	eachHeadResult(t, r.handler, "ACME-1", "k1", "tester", "pass", formerA)
	wantEventSet(t, "the pass at the proven head", r.settle(t),
		stateWant{"k1", formerA, "yes", ""}, stateWant{"k2", formerA, "no", "no_result"})
	rollBackTheWholeCommitList(t, r.database)
	before := lastMark(t, r.database)
	if err := r.database.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate over the row the release before left: %v", err)
	}
	requireMarks(t, marksAfter(t, r.database, before), []string{"ACME-1"}, nil)
	wantEventSet(t, "the settle the flip owed", r.settle(t),
		stateWant{"k1", formerA, "unknown", "read_failed"}, stateWant{"k2", formerA, "unknown", "read_failed"})
}

const (
	commitNamingAtMain = "k1 compared with [commit 1111111], pass_stands yes at []: k1's pass at the merged head other_commit; " +
		"k1's pass at the open head at_basis commit 1111111 | " +
		"k4 compared with [commit 1111111], pass_stands no (no_result) at []: k4's pass at the merge commit other_commit | " +
		"k5 compared with [commit 1111111], pass_stands no (no_result) at []: k5's pass at the merge commit other_commit"
	commitNamingGateAtMain = "read true, failing []"
)

// TestACommitNamingReadOfAnUnprovenRowAnswersAsToday: the issue's pull request 41 is open at
// headCommit and its pull request 51 merged at newHeadCommit by mergeCommit, with a time of merge,
// so no merge-time refresh reads it, each credited by a commit trailer, and the issue holds k1's
// passes at both heads and k4's and k5's at the merge commit. A `?at=` read at headCommit, by a
// writer and a read-only caller, and the merge bot gate's read at that head answer exactly as on
// main (commitNamingAtMain, commitNamingGateAtMain) and ask GitHub nothing, no history read among
// it, both before the flip, the rows complete with a whole read's marker, and after it, once the
// migration has run over the rows as the release before left them and neither row is proven.
func TestACommitNamingReadOfAnUnprovenRowAnswersAsToday(t *testing.T) {
	t.Parallel()
	rig := newDiscoveryRig(t, fixtureAppPEM(t), "UPT")
	database := rig.stack.rig.database
	rig.upload(t, parityBeforeMergeCheck+"\n"+afterMergeAndDefaultChecks)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at, attribution_whole_read_at)
		values
			($1, 41, $3, 'legion/x', 'main', 'open', $2, 'commit_message', 'Tidy the build',
				'https://github.com/' || $1 || '/pull/41', '2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z', 14, '', null,
				clock_timestamp()),
			($1, 51, $4, 'legion/y', 'main', 'merged', $2, 'commit_message', 'Start the build',
				'https://github.com/' || $1 || '/pull/51', '2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z', 14, $5,
				'2026-10-19T12:00:00Z', clock_timestamp())`,
		parityRepo, rig.issue, headCommit, newHeadCommit, mergeCommit); err != nil {
		t.Fatalf("store the heads: %v", err)
	}
	writeBranchAnswer(t, database, parityRepo, "main", mergeCommit, true)
	rig.record(t, "k1's pass at the open head", "k1", "pass", headCommit)
	rig.record(t, "k1's pass at the merged head", "k1", "pass", newHeadCommit)
	rig.record(t, afterMergePass, "k4", "pass", mergeCommit)
	rig.record(t, defaultMergePass, "k5", "pass", mergeCommit)
	reads := func(when string) {
		t.Helper()
		for _, caller := range discoveryCallers {
			read, asked := rig.readAt(t, caller, headCommit, "the read at the open head "+when)
			if got := rig.summary(read); got != commitNamingAtMain {
				t.Errorf("the read at the open head %s, by %s, answered\n%s\nwant main's\n%s", when, caller.who, got, commitNamingAtMain)
			}
			if len(asked) != 0 {
				t.Errorf("the read at the open head %s, by %s, asked GitHub %v, want nothing", when, caller.who, asked)
			}
		}
		before := rig.github.snapshot()
		results, err := NewGateReader(rig.served.deps, nil).ResultsAt(t.Context(), rig.issue, headCommit, parityRepo, "main", 41)
		if err != nil {
			t.Fatalf("the gate's read at the open head %s: %v", when, err)
		}
		if got := fmt.Sprintf("read %v, failing %v", results.Read, results.Failing); got != commitNamingGateAtMain {
			t.Errorf("the gate's read at the open head %s answered %s, want main's %s", when, got, commitNamingGateAtMain)
		}
		if asked := rig.github.since(before); len(asked) != 0 {
			t.Errorf("the gate's read at the open head %s asked GitHub %v, want nothing", when, asked)
		}
	}
	reads("before the flip")
	rollBackTheWholeCommitList(t, database)
	if err := database.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate over the rows the release before left: %v", err)
	}
	for _, number := range []int{41, 51} {
		if issue, proven := storedCredit(t, database, number); issue != rig.issue || proven {
			t.Fatalf("after the flip #%d credits %q, proven %v, want %s and unproven", number, issue, proven, rig.issue)
		}
	}
	reads("after the flip")
}

func storeUnprovenHead(t *testing.T, database *store.Store, repo string, number int, state, head, issue string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule)
		values ($1, $2::integer, $3, 'legion/x', 'main', $4, $5, 'commit_message', 'Tidy the build',
			'https://github.com/' || $1 || '/pull/' || $2::integer::text, '2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z', 14)`,
		repo, number, head, state, issue); err != nil {
		t.Fatalf("store the unproven head of %s#%d: %v", repo, number, err)
	}
}

func storeUnprovenParentHead(t *testing.T, database *store.Store, number int, head, issue string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, read_via)
		values ($1, $2::integer, $3, 'legion/x', 'main', 'open', $4, 'commit_message', 'Tidy the build',
			'https://github.com/' || $1 || '/pull/' || $2::integer::text, '2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z', 14, $5)`,
		parityParentRepo, number, head, issue, parityRepo); err != nil {
		t.Fatalf("store the unproven head of %s#%d read via %s: %v", parityParentRepo, number, parityRepo, err)
	}
}

// TestAnUnprovenHeadInALinkedRepositoryLeavesTheOwnRepositorysHeadProven: two pull requests 7, one
// of the issue's own repository and one of parityLinkedRepo, are open at one commit, where k1 holds
// a pass, and only one is proven. The two are two heads: the pass stands at the proven one, which is
// a subject whose pass stands, and only the other reads not known.
//   - The issue's own pull request 7 has a whole read's marker, and the other repository's is
//     credited to the issue by a commit trailer no whole read proved; the read's read again of it
//     finds the App cannot read that repository, so it stays unproven.
//   - The issue links parityLinkedRepo's pull request 7, which the link proves, and a result of that
//     repository is recorded at the commit; the issue's own pull request 7 is credited by a commit
//     trailer no whole read proved, and GitHub answers its read again 500.
func TestAnUnprovenHeadInALinkedRepositoryLeavesTheOwnRepositorysHeadProven(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	t.Run("a pull request of another repository credited by a commit trailer", func(t *testing.T) {
		t.Parallel()
		own := fmt.Sprintf("pull request 7 at %.7s", headCommit)
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "UPL")
			rig.upload(t, parityBeforeMergeCheck)
			rig.record(t, passAtHead, "k1", "pass", headCommit)
			storeParityHead(t, rig.stack.rig.database, 7, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
			storeUnprovenHead(t, rig.stack.rig.database, parityLinkedRepo, 7, "open", headCommit, rig.issue)
			read, _ := rig.read(t, caller, "the read of the two pull requests 7")
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+own)
			wantPass(t, read, "k1", model.PassStandsUnknown, own+": yes", own+" of "+parityLinkedRepo+": unknown (read_failed)")
		})
	})
	t.Run("a pull request the issue links", func(t *testing.T) {
		t.Parallel()
		own := fmt.Sprintf("pull request 7 at %.7s", unheadedCommit)
		linked := own + " of " + parityLinkedRepo
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "UPK")
			rig.upload(t, parityBeforeMergeCheck)
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.stack.github.linksTo(parityLinked{held: []string{unheadedCommit}, states: map[int]string{7: "open"}})
			linkPullRequests(t, rig.stack.rig.handler, rig.issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
			rig.storeHead(t, parityLinkedRepo, 7, "", true)
			storeUnprovenHead(t, rig.stack.rig.database, parityRepo, 7, "open", unheadedCommit, rig.issue)
			rig.spellCommitRepo(t, passAtUnheaded, parityLinkedRepo)
			rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
			read, _ := rig.read(t, caller, "the read of the two pull requests 7")
			rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+linked)
			wantPass(t, read, "k1", model.PassStandsUnknown, linked+": yes", own+": unknown (read_failed)")
		})
	})
}

// TestAForksProvenHeadStandsBesideItsParentsUnprovenHeadOfOneNumber: pull request 7 of the issue's
// repository, a fork, and pull request 7 of the fork's parent, which Dispatch learned through the
// fork (read_via), are open at one commit of the fork, where k1 holds a pass. The fork's own row has
// a whole read's marker; the parent's is credited by a commit trailer no whole read proved, and no
// writer stored a proof of it, so the read answers it from the store and asks GitHub nothing. Both
// rows name the fork as the repository of the head's commit, and only the parent's row is keyed
// under the parent, so the two are two heads: the pass stands at the fork's, a subject whose pass
// stands, and only the parent's subject reads not known. Were the proof keyed by the repository of
// the head's commit, the parent's unproven row would make the fork's head not known too.
func TestAForksProvenHeadStandsBesideItsParentsUnprovenHeadOfOneNumber(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	own := fmt.Sprintf("pull request 7 at %.7s", headCommit)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiscoveryRig(t, appKey, "UPF")
		rig.upload(t, parityBeforeMergeCheck)
		rig.record(t, passAtHead, "k1", "pass", headCommit)
		storeParityHead(t, rig.stack.rig.database, 7, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		storeUnprovenParentHead(t, rig.stack.rig.database, 7, headCommit, rig.issue)
		rig.github.answer(parityPull+" of "+parityParentRepo, discoveryServerError)
		read, asked := rig.read(t, caller, "the read of the fork's and its parent's pull requests 7")
		wantAsked(t, asked, parityPull+" of "+parityParentRepo, 0)
		rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+own)
		wantPass(t, read, "k1", model.PassStandsUnknown, own+": yes", own+" of "+parityParentRepo+": unknown (read_failed)")
	})
}

// TestAnUnprovenRowThisReadDoesNotReadAgainNamesItsStamp: pull request 62 of the issue is credited
// by a commit trailer no whole read proved and holds the stamp of the read that left it so. Where
// this read does not read it again, the cause of 62's history names that read: its id, its moment
// and its error.
//   - Dispatch holds no GitHub App, so no read reads it again. Where 62 is open at unheadedCommit,
//     where k1 holds a pass, k1 reads not known and the cause line names that read. Where 62 merged
//     and m1, an after_merge check, reads the issue's merges, m1 reads not known and the cause line
//     names that read. Where c1, a check CI proves on 62's branch, is read at 62's head, and 63, open
//     on another branch at the same commit, is credited the same way with a stamp of its own, c1's
//     CI is unread and the read writes one cause line for each of the two, naming its own stamp. 63
//     is no basis of c1's comparison, so only c1's read of the check runs names it (ciCauses).
//   - The request ends at its first read of the issue's heads, before the read again begins: the
//     read asks GitHub nothing of 62, and the cause line names that read.
func TestAnUnprovenRowThisReadDoesNotReadAgainNamesItsStamp(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	const by, cause = "the read that left #62 unproven", "the history read stopped"
	row := map[string]any{"repo": parityRepo, "number": float64(62)}
	stampHead := func(t *testing.T, rig *diagnosticsRig, number int, by, cause string) time.Time {
		t.Helper()
		at := rig.clock.now().Add(-10 * time.Minute).Truncate(time.Microsecond)
		if _, err := rig.stack.rig.database.Pool.Exec(t.Context(), `
			update pull_request_heads set attribution_incomplete_by = $3, attribution_incomplete_cause = $4,
				attribution_incomplete_at = $5
			where repo = $1 and number = $2`, parityRepo, number, by, cause, at); err != nil {
			t.Fatalf("stamp #%d with the read that left it unproven: %v", number, err)
		}
		return at
	}
	stamp := func(t *testing.T, rig *diagnosticsRig, state string) time.Time {
		t.Helper()
		storeUnprovenHead(t, rig.stack.rig.database, parityRepo, 62, state, unheadedCommit, rig.issue)
		return stampHead(t, rig, 62, by, cause)
	}
	stamped := func(t *testing.T, rig *diagnosticsRig) time.Time {
		t.Helper()
		rig.upload(t, parityBeforeMergeCheck)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		return stamp(t, rig, "open")
	}
	noApp := func(t *testing.T, project string) *diagnosticsRig {
		t.Helper()
		rig := newDiagnosticsRig(t, appKey, project, func(options *testServerOptions) { options.app = nil })
		if rig.served.deps.GitHub != nil {
			t.Fatal("the fixture holds a GitHub client, want a Dispatch with no GitHub App")
		}
		return rig
	}
	t.Run("no GitHub App", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := noApp(t, "UPS")
			at := stamped(t, rig)
			read, id, lines := rig.readLogged(t, caller, "the read of the unproven row")
			wantNotKnown(t, read, "k1")
			wantEarlier(t, lines, id, causeWant{dependencyHistory, row, errStillUnproven.Error()}, earlierAt(by, at, cause))
		})
	})
	t.Run("no GitHub App, the merge an after_merge check reads", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := noApp(t, "UPU")
			rig.upload(t, parityAfterMergeCheck)
			rig.record(t, "m1's pass on main", "m1", "pass", diagnosticsOnMain)
			at := stamp(t, rig, "merged")
			read, id, lines := rig.readLogged(t, caller, "the read of the unproven merge")
			wantNotKnown(t, read, "m1")
			wantEarlier(t, lines, id, causeWant{dependencyHistory, row, errStillUnproven.Error()}, earlierAt(by, at, cause))
		})
	})
	t.Run("no GitHub App, the heads at the commit a check CI proves is read at", func(t *testing.T) {
		t.Parallel()
		const otherBy, otherCause = "the read that left #63 unproven", "the commit list read failed"
		other := map[string]any{"repo": parityRepo, "number": float64(63)}
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := noApp(t, "UPV")
			rig.upload(t, ciCheckBlock("c1", ciCheckKept+` branches="legion/x"`))
			at := stamp(t, rig, "open")
			database := rig.stack.rig.database
			storeUnprovenHead(t, database, parityRepo, 63, "open", unheadedCommit, rig.issue)
			if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set head_ref = 'legion/y' where repo = $1 and number = 63`, parityRepo); err != nil {
				t.Fatalf("move #63 to the branch legion/y: %v", err)
			}
			otherAt := stampHead(t, rig, 63, otherBy, otherCause)
			read, id, lines := rig.readLogged(t, caller, "the read of the unproven heads at c1's commit")
			if ci := checkOf(t, read, "c1").CI; ci == nil || ci.State != model.CIStateUnread || ci.Case != ciCaseReadFailed {
				t.Fatalf("c1's CI is %+v, want it unread for read_failed", ci)
			}
			wantEarlier(t, lines, id, causeWant{dependencyHistory, row, errStillUnproven.Error()}, earlierAt(by, at, cause))
			wantEarlier(t, lines, id, causeWant{dependencyHistory, other, errStillUnproven.Error()}, earlierAt(otherBy, otherAt, otherCause))
		})
	})
	t.Run("a request that ends before the read again", func(t *testing.T) {
		t.Parallel()
		rig := newDiagnosticsRig(t, appKey, "UPT", nil)
		at := stamped(t, rig)
		ctx, end := context.WithCancel(t.Context())
		defer end()
		rig.served.resultsReadContext = func(ctx context.Context, dependency string) context.Context {
			if dependency != dependencyIssueHeads {
				return ctx
			}
			end()
			return context.WithoutCancel(ctx)
		}
		before, mark := rig.github.snapshot(), rig.logged.Len()
		testwait.Receive(t, "the read its request's end cut", rig.start(t, ctx, discoveryWriter))
		wantAsked(t, rig.github.since(before), parityPull+" of "+parityRepo, 0)
		lines := logtest.JSONLines(t, rig.logged.String()[mark:])
		wantEarlier(t, lines, rig.logID(t, lines), causeWant{dependencyHistory, row, errStillUnproven.Error()}, earlierAt(by, at, cause))
	})
}

// TestAProvenBasisAtACommitWinsOverAnUnprovenOne: k1 holds a pass at unheadedCommit, which heads
// two open pull requests of the issue's repository: 62, credited by a commit trailer no whole read
// proved, whose read again GitHub answers 500, and 41, with a whole read's marker, learned before
// 62, so 62 is the first basis at the commit, as the check names its bases. The pass stands at 41,
// the proven basis, whether the issue's repository resolves or its resolve fails, where no basis can
// be told by its repository.
func TestAProvenBasisAtACommitWinsOverAnUnprovenOne(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	unproven := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	proven := fmt.Sprintf("pull request 41 at %.7s", unheadedCommit)
	for _, row := range []struct {
		name    string
		project string
		resolve func(t *testing.T, rig *diagnosticsRig)
	}{
		{name: "the issue resolves to its repository", project: "UPW", resolve: func(*testing.T, *diagnosticsRig) {}},
		{name: "the resolve of the issue's repository fails", project: "UPV", resolve: loopParentChain},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiagnosticsRig(t, appKey, row.project, nil)
				rig.upload(t, parityBeforeMergeCheck)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				storeUnprovenHead(t, rig.stack.rig.database, parityRepo, 62, "open", unheadedCommit, rig.issue)
				storeParityHead(t, rig.stack.rig.database, 41, unheadedCommit, rig.issue, time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC))
				rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
				row.resolve(t, rig)
				read, _ := rig.read(t, caller, "the read of the two pull requests at one commit")
				wantComparedWith(t, read, "k1", unproven, proven)
				rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+proven)
			})
		})
	}
}

// TestAProvenHeadKeepsTheCIOfItsCommitBesideAnUnprovenOne: c1, a check CI proves, reads the issue's
// two open pull requests at unheadedCommit, where its run passed: 41, with a whole read's marker,
// learned last, and 62, credited by a commit trailer no whole read proved, whose read again GitHub
// answers 500. 41 credits the issue, so c1's CI passes at the commit, and no cause names 41, also
// where 62's row spells the repository in capitals: GitHub reads a repository's name in any case, so
// the two rows are of one repository. The control stores 62 alone: no proven head is at the commit,
// so c1's CI is unread for read_failed, whatever the run says.
func TestAProvenHeadKeepsTheCIOfItsCommitBesideAnUnprovenOne(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, row := range []struct {
		name, project string
		proven        bool
		unprovenRepo  string
		state, ciCase string
	}{
		{name: "a proven and an unproven head at one commit", project: "UPP", proven: true, unprovenRepo: parityRepo, state: model.CIStatePass, ciCase: "success"},
		{name: "the unproven head's row spelling the repository in capitals", project: "UPC", proven: true, unprovenRepo: "Acme/Widgets", state: model.CIStatePass, ciCase: "success"},
		{name: "control: the unproven head alone", project: "UPQ", unprovenRepo: parityRepo, state: model.CIStateUnread, ciCase: ciCaseReadFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiagnosticsRig(t, appKey, row.project, nil)
				rig.upload(t, ciCheckBlock("c1", ciCheckKept))
				storeUnprovenHead(t, rig.stack.rig.database, row.unprovenRepo, 62, "open", unheadedCommit, rig.issue)
				if row.proven {
					storeParityHead(t, rig.stack.rig.database, 41, unheadedCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				}
				rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
				rig.stack.record.webhook(parityRepo, unheadedCommit, ciCheckRun, 11, "completed", "success", ciRunCompletedAt)
				read, logID, lines := rig.readLogged(t, caller, "the read of the heads at one commit")
				if ci := checkOf(t, read, "c1").CI; ci == nil || ci.State != row.state || ci.Case != row.ciCase || ci.Commit != unheadedCommit {
					t.Errorf("c1's CI is %+v, want %s for %s at %s", ci, row.state, row.ciCase, unheadedCommit)
				}
				proven := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(41)}, ""}
				if named := causeLines(lines, logID, proven); len(named) > 0 {
					t.Errorf("the read names a cause of #41, which a whole read proved: %v", named)
				}
			})
		})
	}
}

// TestAnIssueWithNoRepositoryKeepsTwoRepositoriesHeadsApart: no basis names a repository, since the
// issue resolves to no repository or its resolve fails, and k1 holds a pass at unheadedCommit, which
// heads two open pull requests 62 credited to the issue, neither through a link: parityRepo's, with
// a whole read's marker, and parityLinkedRepo's, credited by a commit trailer no whole read proved,
// which the App cannot read again. The two are two heads: the pass stands at the proven one, which
// is a subject whose pass stands, and only the other's subject reads not known.
func TestAnIssueWithNoRepositoryKeepsTwoRepositoriesHeadsApart(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	head := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	for _, row := range []struct {
		name    string
		project string
		plant   func(t *testing.T, rig *diagnosticsRig)
	}{
		{name: "the issue resolves to no repository", project: "UPN", plant: clearRepository},
		{name: "the resolve of the issue's repository fails", project: "UNR", plant: loopParentChain},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiagnosticsRig(t, appKey, row.project, nil)
				rig.upload(t, parityBeforeMergeCheck)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				storeParityHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				storeUnprovenHead(t, rig.stack.rig.database, parityLinkedRepo, 62, "open", unheadedCommit, rig.issue)
				row.plant(t, rig)
				read, _ := rig.read(t, caller, "the read of the two pull requests 62")
				rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+head)
				if got, want := subjectTexts(checkOf(t, read, "k1").PassStands), []string{head + ": unknown (read_failed)", head + ": yes"}; !slices.Equal(got, want) {
					t.Errorf("k1 names the subjects %q, want %q", got, want)
				}
			})
		})
	}
}

// TestAnOlderUnprovenPassDoesNotObscureANewerProvenMergedSubject: the issue merged pull request 62
// at unheadedCommit, credited by a commit trailer no whole read proved, and pull request 61 at
// headCommit, with a whole read's marker, where k1 holds a pass at each head. The newest merge
// decides k1, and the older pass, unproven or not, neither obscures it nor loses its own
// uncertainty; the read asks GitHub nothing of either row.
func TestAnOlderUnprovenPassDoesNotObscureANewerProvenMergedSubject(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, newerUnproven := range []bool{false, true} {
		for _, failAtProven := range []bool{false, true} {
			t.Run(fmt.Sprintf("unproven-newer=%t/fail-at-proven=%t", newerUnproven, failAtProven), func(t *testing.T) {
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := newDiscoveryRig(t, appKey, "OLDER")
					rig.upload(t, parityBeforeMergeCheck)
					rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
					if failAtProven {
						rig.record(t, "failure at the proven head", "k1", "fail", headCommit)
					}
					older, newer := time.Duration(0), time.Hour
					if newerUnproven {
						older, newer = newer, older
					}
					storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue,
						issueMerge{62, unheadedCommit, "work/62", "main", unprovenOlderMerge, true, true, older})
					storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue,
						issueMerge{61, headCommit, "work/61", "main", afterMergeM, true, false, newer})
					rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
					read, asked := rig.read(t, caller, "the read of an unproven pass beside the selected merged subject")
					wantAsked(t, asked, parityPull+" of "+parityRepo, 0)
					check := checkOf(t, read, "k1")
					want, commit := model.PassStandsNo, headCommit
					if newerUnproven {
						want, commit = model.PassStandsUnknown, unheadedCommit
					}
					if check.PassStands.Answer != want || len(check.PassStands.Subjects) != 1 ||
						check.PassStands.Subjects[0].Basis.Commit != commit || check.PassStands.Subjects[0].Answer != want {
						t.Errorf("k1 stands %+v, want %s with sole subject %s", check.PassStands, want, commit)
					}
					for _, result := range check.Results {
						if result.CommitSHA == unheadedCommit && (result.CommitStands == nil || result.CommitStands.Answer != model.CommitUnknown) {
							t.Errorf("the unproven pass stands %+v, want its individual uncertainty retained", result.CommitStands)
						}
					}
				})
			})
		}
	}
}

// TestACIDerivedResultUsesTheProvenForkBasisBesideItsUnprovenParent: pull request 7 of the issue's
// repository, a fork, and pull request 7 of its parent, learned through the fork, are open at one
// commit where c1's run passed. Only the fork's row is proven, whichever Dispatch learned last, so
// the result CI derives names the fork's pull request and never the parent's; the read asks GitHub
// nothing of the parent's row.
func TestACIDerivedResultUsesTheProvenForkBasisBesideItsUnprovenParent(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, parentLast := range []bool{false, true} {
		t.Run(fmt.Sprintf("parent-learned-last=%t", parentLast), func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiagnosticsRig(t, appKey, "FORKCI", nil)
				rig.upload(t, ciCheckBlock("c1", ciCheckKept))
				proven := func() {
					storeParityHead(t, rig.stack.rig.database, 7, unheadedCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				}
				parent := func() {
					storeUnprovenParentHead(t, rig.stack.rig.database, 7, unheadedCommit, rig.issue)
				}
				if parentLast {
					proven()
					parent()
				} else {
					parent()
					proven()
				}
				early, late := rig.clock.now().Add(-2*time.Hour), rig.clock.now().Add(-time.Hour)
				forkAt, parentAt := late, early
				if parentLast {
					forkAt, parentAt = early, late
				}
				if _, err := rig.stack.rig.database.Pool.Exec(t.Context(), `update pull_request_heads
					set event_at = case when repo = $1 then $3::timestamptz else $4::timestamptz end,
					    checked_at = case when repo = $1 then $3::timestamptz else $4::timestamptz end
					where number = 7 and repo in ($1, $2)`, parityRepo, parityParentRepo, forkAt, parentAt); err != nil {
					t.Fatal(err)
				}
				rig.github.answer(parityPull+" of "+parityParentRepo, discoveryServerError)
				rig.stack.record.webhook(parityRepo, unheadedCommit, ciCheckRun, 11, "completed", "success", ciRunCompletedAt)
				read, asked := rig.read(t, caller, "the read of CI shared by a proven fork and unproven parent")
				wantAsked(t, asked, parityPull+" of "+parityParentRepo, 0)
				check := checkOf(t, read, "c1")
				if check.CI == nil || check.CI.State != model.CIStatePass {
					t.Fatalf("CI is %+v, want the shared commit's pass", check.CI)
				}
				if check.PassStands.Answer != model.PassStandsUnknown || len(check.PassStands.Subjects) != 2 {
					t.Fatalf("c1 stands %+v, want two subjects and unknown", check.PassStands)
				}
				for _, subject := range check.PassStands.Subjects {
					want := model.PassStandsYes
					if subject.Basis.Repo == parityParentRepo {
						want = model.PassStandsUnknown
					}
					if subject.Answer != want {
						t.Errorf("subject %+v answers %s, want %s", subject.Basis, subject.Answer, want)
					}
				}
				found := false
				for _, result := range check.Results {
					if result.ID != check.CI.Result {
						continue
					}
					found = true
					standing := result.CommitStands
					if standing == nil || standing.Answer != model.CommitAtBasis || standing.Basis == nil ||
						standing.Basis.PullRequest == nil || *standing.Basis.PullRequest != 7 || standing.Basis.Repo == parityParentRepo {
						t.Errorf("derived result stands %+v, want the proven fork's pull request 7, never the unproven parent's", standing)
					}
				}
				if !found {
					t.Fatalf("CI names derived result %q absent from %+v", check.CI.Result, check.Results)
				}
			})
		})
	}
}

// TestALoneUnprovenParentsCIDetailNamesTheParentPullRequest: the only head at the commit c1's run
// passed at is pull request 7 of the fork's parent, learned through the fork and credited by a
// commit trailer no whole read proved. CI reads unread for read_failed, and its detail names the
// parent's pull request, not a pull request 7 of the fork; the read asks GitHub nothing of the row.
func TestALoneUnprovenParentsCIDetailNamesTheParentPullRequest(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "PARENTCI", nil)
		rig.upload(t, ciCheckBlock("c1", ciCheckKept))
		storeUnprovenParentHead(t, rig.stack.rig.database, 7, unheadedCommit, rig.issue)
		rig.github.answer(parityPull+" of "+parityParentRepo, discoveryServerError)
		rig.stack.record.webhook(parityRepo, unheadedCommit, ciCheckRun, 11, "completed", "success", ciRunCompletedAt)
		read, asked := rig.read(t, caller, "the CI read whose only head is an unproven parent pull request")
		wantAsked(t, asked, parityPull+" of "+parityParentRepo, 0)
		ci := checkOf(t, read, "c1").CI
		if ci == nil || ci.State != model.CIStateUnread || ci.Case != ciCaseReadFailed {
			t.Fatalf("CI is %+v, want unread for read_failed", ci)
		}
		want, wrong := parityParentRepo+"#7", parityRepo+"#7"
		if !strings.Contains(ci.Detail, want) || strings.Contains(ci.Detail, wrong) {
			t.Errorf("CI detail %q must name the parent pull request %s, not the fork's %s", ci.Detail, want, wrong)
		}
	})
}
