package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// results_unproven_test.go holds what a read does with a pull request head or merge a cut commit
// list credited: migration 20261220230601 takes its trust, a read that names no commit reads its
// history again (results_unproven.go), the check states settler reads it not known, and a read
// that names a commit answers from the stored row.

// wholeCommitListDown is the rollback of the migration that takes trust from the rows no whole read
// wrote, which rollBackTheWholeCommitList runs to stand a database where the release before served
// it.
const wholeCommitListDown = "migrations/20261220230601_pull_request_whole_commit_list.down.sql"

// rollBackTheWholeCommitList runs 20261220230601's down file on database, so its schema stands as
// the release before that migration served it.
func rollBackTheWholeCommitList(t *testing.T, database *store.Store) {
	t.Helper()
	down, err := fs.ReadFile(store.Migrations(), wholeCommitListDown)
	if err != nil {
		t.Fatalf("read %s: %v", wholeCommitListDown, err)
	}
	for _, step := range pgmigrate.Statements(string(down)) {
		if _, err := database.Pool.Exec(context.Background(), step); err != nil {
			t.Fatalf("roll the schema back before 20261220230601: %s: %v", step, err)
		}
	}
}

// seedBeforeTheMigration rolls database back before 20261220230601 (rollBackTheWholeCommitList),
// runs statement there, as the release before that migration wrote, and migrates database again,
// as this build's boot does over a deployment that release served.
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

// seedCutListHead stores, before the migration, pull request number of parityRepo open at head,
// credited complete to issue by a commit trailer of the newest 250 commits GitHub listed, as the
// release before stored one, its event and read times a fortnight before every answer of the
// stand-in.
func seedCutListHead(t *testing.T, database *store.Store, number int, head, issue string) {
	t.Helper()
	seedBeforeTheMigration(t, database, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule)
		values ($1, $2::integer, $3, 'legion/x', 'main', 'open', $4, 'commit_message', 'Tidy the build',
			'https://github.com/' || $1 || '/pull/' || $2::integer::text, '2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z', 14)`,
		parityRepo, number, head, issue)
}

// storedCredit is pull request number of parityRepo as database stores its credit: its issue, and
// whether its attribution is complete with the marker a whole read writes.
func storedCredit(t *testing.T, database *store.Store, number int) (issue string, proven bool) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(issue_key, ''), attribution_complete and attribution_whole_read_at is not null
		from pull_request_heads where repo = $1 and number = $2`, parityRepo, number).Scan(&issue, &proven); err != nil {
		t.Fatalf("read the credit of %s#%d: %v", parityRepo, number, err)
	}
	return issue, proven
}

// seedCutListMerge stores, before the migration, pull request number of parityRepo merged into
// main at head by merge commit merge, credited complete to issue by a commit trailer of the newest
// 250 commits GitHub listed, as the release before stored one, with its time of merge, so no
// merge-time refresh reads it, and the yes that release recorded for merge on main; its merge,
// event and read times a fortnight before every answer of the stand-in.
func seedCutListMerge(t *testing.T, database *store.Store, number int, head, merge, issue string) {
	t.Helper()
	seedBeforeTheMigration(t, database, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, merge_commit_sha, merged_at)
		values ($1, $2::integer, $3, 'legion/x', 'main', 'merged', $4, 'commit_message', 'Tidy the build',
			'https://github.com/' || $1 || '/pull/' || $2::integer::text, '2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z', 14,
			$5, '2026-10-19T12:00:00Z')`,
		parityRepo, number, head, issue, merge)
	writeBranchAnswer(t, database, parityRepo, "main", merge, true)
}

// cutListHistory is the message of the i-th of pull request 62's 300 commits: the newest 250
// trailer newest, and the tenth trailers older, which commit order ranks first, so the newest 250
// GitHub lists credit newest and the whole history older.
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

// answersHistoryAt makes GitHub answer pull request 62 of parityRepo, open at head, as a pull
// request of 300 commits from longHistoryBase whose i-th commit's message is message(i): its
// commit list the newest 250, on one page, its read naming the 300, and its comparison compared,
// or the whole history on one page where compared is nil. Where merge is set, the pull request
// merged into main by that merge commit when seedCutListMerge's row says.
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

// The results of the merged row's checks (TestARowCreditedFromACutListIsNeverTrusted): k4's and
// k5's passes at the merge commit.
const (
	afterMergePass   = "k4's pass at the merge commit"
	defaultMergePass = "k5's pass at the merge commit"
)

// TestARowCreditedFromACutListIsNeverTrusted: pull request 62, open at unheadedCommit, was credited
// to the issue before the migration from a commit trailer of the newest 250 commits GitHub listed,
// while an older commit's trailer names another issue. After the migration a read that names no
// commit never takes that credit. Where the issue's read's own read of the whole history answers,
// the credit is the other issue's, so the issue holds no head and its pass at the commit stands at
// another commit: a writer stores the credit and its marker, and a read-only caller answers alike
// and stores nothing. Where the comparison fails at every try, the head stays a basis that reads not
// known: the pass there is unknown for read_failed, and so is the head as a subject. Where GitHub
// refuses the history for good, the writer's row is stamped, a read within an hour reads it again
// nowhere, and the head reads not known. The other issue's read takes the row as unattributed, as
// it takes any incomplete row: it asks GitHub about its own pass's commit, reads the history whole,
// and the head is its own. Where the row is merged, the issue's after-merge and default-branch
// checks and the head a check CI proves read from the merge the read corrects, no merge of the
// issue once the whole history credits the other issue, or read not known where the comparison
// fails, never from the cut list's credit.
func TestARowCreditedFromACutListIsNeverTrusted(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	head := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	newRow := func(t *testing.T, project string) (*discoveryRig, string) {
		t.Helper()
		rig := newDiscoveryRig(t, appKey, project)
		other := issueInRepository(t, rig.stack.rig.handler, project+"O", parityRepo, "Work an older commit names").Key
		rig.upload(t, parityBeforeMergeCheck)
		seedCutListHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		return rig, other
	}

	t.Run("a whole history read credits the other issue", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newRow(t, "UPA")
			rig.answersLongHistory(cutListHistory(rig.issue, other), nil)
			read, asked := rig.read(t, caller, "the read after the migration")
			wantAsked(t, asked, parityCompare+" of "+parityRepo, 1)
			if nothing := checkOf(t, read, "k1").ComparedNothing; nothing != model.ReasonNoPullRequestOrBranch {
				t.Errorf("k1 compares with nothing for %q, want %q: the issue holds no head once the whole history credits %s", nothing, model.ReasonNoPullRequestOrBranch, other)
			}
			rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
			wantPass(t, read, "k1", model.PassStandsNo)
			issue, proven := storedCredit(t, rig.stack.rig.database, 62)
			if caller == discoveryWriter && (issue != other || !proven) {
				t.Errorf("the writer's row of #62 credits %q, proven %v, want %s with its marker", issue, proven, other)
			}
			if caller == discoveryReadOnly && (issue != rig.issue || proven) {
				t.Errorf("the read-only caller's read left #62 crediting %q, proven %v, want the row as the migration left it", issue, proven)
			}
		})
	})

	t.Run("a comparison that fails at every try leaves the head not known", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newRow(t, "UPB")
			rig.answersLongHistory(cutListHistory(rig.issue, other), &discoveryBadGateway)
			read, asked := rig.read(t, caller, "the read whose history read fails")
			wantAsked(t, asked, parityCompare+" of "+parityRepo, pageAttempts)
			wantComparedWith(t, read, "k1", head)
			rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
			wantPass(t, read, "k1", model.PassStandsUnknown, head+": unknown (read_failed)")
		})
	})

	t.Run("a history refused for good is not read again within the hour", func(t *testing.T) {
		t.Parallel()
		rig, other := newRow(t, "UPC")
		tooLong := discoveryAnswered(`{"status":"ahead","total_commits":20000,"commits":[]}`)
		rig.answersLongHistory(cutListHistory(rig.issue, other), &tooLong)
		read, asked := rig.read(t, discoveryWriter, "the read whose history GitHub refuses for good")
		wantAsked(t, asked, parityCompare+" of "+parityRepo, 1)
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		rig.clock.advance(time.Minute)
		read, asked = rig.read(t, discoveryWriter, "the read a minute later")
		wantAsked(t, asked, parityCompare+" of "+parityRepo, 0)
		wantAsked(t, asked, parityPull+" of "+parityRepo, 0)
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		wantPass(t, read, "k1", model.PassStandsUnknown, head+": unknown (read_failed)")
	})

	t.Run("the other issue reads the row as unattributed", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newRow(t, "UPD")
			// view is the rig read as the other issue's: its checks, its results and its reads.
			view := *rig
			view.issue, view.ids, view.names = other, map[string]string{}, map[string]string{}
			view.upload(t, parityBeforeMergeCheck)
			view.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.namesUnattributedPull()
			rig.answersLongHistory(cutListHistory(rig.issue, other), nil)
			read, asked := view.read(t, caller, "the other issue's read after the migration")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, parityCompare+" of "+parityRepo, 1)
			view.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+head)
			wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
			issue, proven := storedCredit(t, rig.stack.rig.database, 62)
			if caller == discoveryWriter && (issue != other || !proven) {
				t.Errorf("the writer's row of #62 credits %q, proven %v, want %s with its marker", issue, proven, other)
			}
			if caller == discoveryReadOnly && (issue != rig.issue || proven) {
				t.Errorf("the read-only caller's read left #62 crediting %q, proven %v, want the row as the migration left it", issue, proven)
			}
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
		rig.stack.github.listsRuns(unheadedCommit, completedRun(11, ciCheckRun, "success"))
		return rig, other
	}

	t.Run("a merged row whose whole history credits the other issue is no merge of the issue", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newMerge(t, "UPM")
			answersHistoryAt(rig, unheadedCommit, mergeCommit, cutListHistory(rig.issue, other), nil)
			read, asked := rig.read(t, caller, "the read after the migration of the merged row")
			wantAsked(t, asked, parityCompare+" of "+parityRepo, 1)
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
			issue, proven := storedCredit(t, rig.stack.rig.database, 62)
			if caller == discoveryWriter && (issue != other || !proven) {
				t.Errorf("the writer's row of #62 credits %q, proven %v, want %s with its marker", issue, proven, other)
			}
			if caller == discoveryReadOnly && (issue != rig.issue || proven) {
				t.Errorf("the read-only caller's read left #62 crediting %q, proven %v, want the row as the migration left it", issue, proven)
			}
		})
	})

	t.Run("a merged row whose comparison fails at every try leaves the merge and the head not known", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newMerge(t, "UPN")
			answersHistoryAt(rig, unheadedCommit, mergeCommit, cutListHistory(rig.issue, other), &discoveryBadGateway)
			read, asked := rig.read(t, caller, "the read whose history read of the merged row fails")
			wantAsked(t, asked, parityCompare+" of "+parityRepo, pageAttempts)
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

// TestUnprovenHeadsOfOneIssueAreReadSideBySide: three heads of one issue, each credited before the
// migration from a cut list, are read again side by side: the stand-in holds each history read
// until all three are under way, and answers each with a commit whose trailer names the issue, or
// with a 502 after 15 seconds, so each head is proven, and a subject where the issue's pass stands,
// only where the read reads them side by side.
func TestUnprovenHeadsOfOneIssueAreReadSideBySide(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	heads := map[int]string{
		62: "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2",
		63: "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3",
		64: "e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4",
	}
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiscoveryRig(t, appKey, "UPS")
		rig.upload(t, parityBeforeMergeCheck)
		var subjects []string
		for number, commit := range heads {
			seedCutListHead(t, rig.stack.rig.database, number, commit, rig.issue)
			rig.record(t, fmt.Sprintf("k1's pass at #%d", number), "k1", "pass", commit)
			subjects = append(subjects, fmt.Sprintf("pull request %d at %.7s: yes", number, commit))
		}
		var mu sync.Mutex
		var once sync.Once
		arrived := map[int]bool{}
		all := make(chan struct{})
		rig.github.holds(func(w http.ResponseWriter, r *http.Request, key string) bool {
			number, _ := strconv.Atoi(r.PathValue("number"))
			commit, held := heads[number]
			if !held {
				return false
			}
			switch {
			case key == parityPull+" of "+parityRepo:
				body, _ := json.Marshal(map[string]any{
					"number": number, "title": "Tidy the build", "body": "", "state": "open", "merged": false,
					"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", parityRepo, number),
					"updated_at": "2026-11-05T07:15:08Z", "commits": 1,
					"head": map[string]any{"ref": "legion/x", "sha": commit, "repo": map[string]any{"full_name": parityRepo}},
					"base": map[string]any{"ref": "main", "sha": longHistoryBase, "repo": map[string]any{"full_name": parityRepo}},
				})
				_, _ = w.Write(body)
				return true
			case strings.HasPrefix(key, "the commit messages of "):
				mu.Lock()
				arrived[number] = true
				if len(arrived) == len(heads) {
					once.Do(func() { close(all) })
				}
				mu.Unlock()
				select {
				case <-all:
				case <-time.After(15 * time.Second):
					discoveryBadGateway.write(w)
					return true
				case <-r.Context().Done():
					return true
				}
				body, _ := json.Marshal([]map[string]any{{"sha": commit, "commit": map[string]any{"message": "Tidy the build\n\nDispatch: " + rig.issue}}})
				_, _ = w.Write(body)
				return true
			}
			return false
		})
		read, _ := rig.read(t, caller, "the read of three unproven heads")
		wantPass(t, read, "k1", model.PassStandsYes, subjects...)
		if caller == discoveryWriter {
			for number := range heads {
				if issue, proven := storedCredit(t, rig.stack.rig.database, number); issue != rig.issue || !proven {
					t.Errorf("the writer's row of #%d credits %q, proven %v, want %s with its marker", number, issue, proven, rig.issue)
				}
			}
		}
	})
}

// TestAReadOfOneIssueResolvesAnUnprovenRowOfAnother: the issue's pass of k1 is at unheadedCommit,
// and pull request 62, open at pastHeadCommit past it, was credited before the migration to
// another issue from a commit trailer of the newest 250 commits GitHub listed, while an older
// commit's trailer names the issue; the release before also recorded its answer about
// unheadedCommit's pull requests as settled, an answer it read from those cut lists. A read of the
// issue, with no read of the other issue before it, asks GitHub about the commit again, reads the
// pull request's whole history once, and answers from the corrected credit: the pull request is
// the issue's head, which the pass does not stand at, so k1 answers no with no result there. A
// writer stores the credit and its marker; a read-only caller answers alike and stores nothing.
func TestAReadOfOneIssueResolvesAnUnprovenRowOfAnother(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	past := fmt.Sprintf("pull request 62 at %.7s", pastHeadCommit)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiscoveryRig(t, appKey, "UPX")
		other := issueInRepository(t, rig.stack.rig.handler, "UPY", parityRepo, "Work the newest commits name").Key
		rig.upload(t, parityBeforeMergeCheck)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		seedBeforeTheMigration(t, rig.stack.rig.database, `
			with head as (
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
					title, url, event_at, checked_at, attribution_rule)
				values ($1, 62, $2, 'legion/x', 'main', 'open', $3, 'commit_message', 'Tidy the build',
					'https://github.com/' || $1 || '/pull/62', '2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z', 14)
				returning 1)
			insert into commit_pull_reads (repo, sha, not_before, answered) values ($1, $4, $5, true)`,
			parityRepo, pastHeadCommit, other, unheadedCommit, rig.clock.now().Add(delivery.CommitPullSettledFor))
		rig.namesPullPast()
		answersHistoryAt(rig, pastHeadCommit, "", cutListHistory(other, rig.issue), nil)
		read, asked := rig.read(t, caller, "the issue's read after the migration")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
		wantAsked(t, asked, parityCompare+" of "+parityRepo, 1)
		wantComparedWith(t, read, "k1", past)
		rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
		wantPass(t, read, "k1", model.PassStandsNo, past+": no (no_result)")
		issue, proven := storedCredit(t, rig.stack.rig.database, 62)
		if caller == discoveryWriter && (issue != rig.issue || !proven) {
			t.Errorf("the writer's row of #62 credits %q, proven %v, want %s with its marker", issue, proven, rig.issue)
		}
		if caller == discoveryReadOnly && (issue != other || proven) {
			t.Errorf("the read-only caller's read left #62 crediting %q, proven %v, want the row as the migration left it", issue, proven)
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

// What a read at headCommit answers over TestACommitNamingReadOfAnUnprovenRowAnswersAsToday's issue
// where no row holds a marker and no migration takes any trust. Read on 2026-12-21 at main
// e8e1d26bdf25, the release before 20261220230601: in a jj workspace at that commit, a test of this
// one's name wrote the same seed rows in that commit's schema, recorded the same results, made the
// same reads and logged their answers, run from packages/envoy with
//
//	DISPATCH_TEST_DATABASE_URL=<a test database> go test -count=1 -v ./internal/dispatch/api \
//		-run '^TestACommitNamingReadOfAnUnprovenRowAnswersAsToday$'
//
// commitNamingAtMain is the `?at=` read of either caller (discoveryRig.summary), and
// commitNamingGateAtMain the merge bot gate's read at the head (GateReader.ResultsAt).
const (
	commitNamingAtMain = "k1 compared with [commit 1111111], pass_stands yes at []: k1's pass at the merged head other_commit; " +
		"k1's pass at the open head at_basis commit 1111111 | " +
		"k4 compared with [commit 1111111], pass_stands no (no_result) at []: k4's pass at the merge commit other_commit | " +
		"k5 compared with [commit 1111111], pass_stands no (no_result) at []: k5's pass at the merge commit other_commit"
	commitNamingGateAtMain = "read true, failing [], CI heads 0"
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
		results, err := NewGateReader(rig.served.deps, nil).ResultsAt(t.Context(), rig.issue, headCommit, parityRepo, "main", 41,
			mergebot.SnapshotChecks{Head: headCommit})
		if err != nil {
			t.Fatalf("the gate's read at the open head %s: %v", when, err)
		}
		if got := fmt.Sprintf("read %v, failing %v, CI heads %d", results.Read, results.Failing, results.CIHeads); got != commitNamingGateAtMain {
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
