package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

var wholeCommitListDowns = []string{
	"migrations/20261227063659_check_states_attribution_publication.down.sql",
	"migrations/20261227063658_check_states_attribution_repair.down.sql",
	"migrations/20261226211209_pull_request_heads_whole_read_facts.down.sql",
	"migrations/20261226211208_pull_request_heads_read_failed.down.sql",
	"migrations/20261226211207_pull_request_incomplete_stamp.down.sql",
	"migrations/20261226211206_delivery_pull_requests_whole_read.down.sql",
	"migrations/20261226211205_pull_request_heads_whole_read.down.sql",
	"migrations/20261226211204_commit_pull_reads_whole_answer.down.sql",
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
				t.Fatalf("roll the schema back before 20261226211204: %s: %s: %v", name, step, err)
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
	writeBranchAnswer(t, database, parityRepo, "main", merge, true)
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

func newCutListRow(t *testing.T, appKey, project string) (*discoveryRig, string) {
	t.Helper()
	rig := newDiscoveryRig(t, appKey, project)
	other := issueInRepository(t, rig.stack.rig.handler, project+"O", parityRepo, "Work an older commit names").Key
	rig.upload(t, parityBeforeMergeCheck)
	seedCutListHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	return rig, other
}

// TestARowCreditedFromACutListIsNeverTrusted: pull request 62, open at unheadedCommit, was credited
// to the issue before the migration from a commit trailer of the newest 250 commits GitHub listed,
// while an older commit's trailer names another issue. After the migration a read that names no
// commit never takes that credit. Where the issue's read's own read of the whole history answers,
// the credit is the other issue's, so the issue holds no head and its pass at the commit stands at
// another commit: a writer stores the credit and its marker, and a read-only caller answers alike
// and stores nothing.
func TestARowCreditedFromACutListIsNeverTrusted(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, other := newCutListRow(t, appKey, "UPA")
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
}

// TestAnotherIssuesReadTakesARowCreditedFromACutListAsUnattributed: pull request 62, open at
// unheadedCommit, was credited to the issue before the migration from a commit trailer of the
// newest 250 commits GitHub listed, while an older commit's trailer names another issue, which holds
// a pass of k1 at that commit. The other issue's read takes the row as unattributed, as it takes
// any incomplete row: it asks GitHub about its own pass's commit, reads the history whole, and the
// head is its own. A writer stores the credit and its marker; a read-only caller answers alike and
// stores nothing.
func TestAnotherIssuesReadTakesARowCreditedFromACutListAsUnattributed(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	head := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, other := newCutListRow(t, appKey, "UPD")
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
}

// TestARowCreditedFromACutListWhoseHistoryReadFailsReadsNotKnown: pull request 62, open at
// unheadedCommit, was credited to the issue before the migration from a commit trailer of the
// newest 250 commits GitHub listed, while an older commit's trailer names another issue. Where the
// comparison fails at every try, the head stays a basis that reads not known: the pass there is
// unknown for read_failed, and so is the head as a subject. Where GitHub refuses the history for
// good, the writer's row is stamped, a read within an hour reads it again nowhere, and the head
// reads not known.
func TestARowCreditedFromACutListWhoseHistoryReadFailsReadsNotKnown(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	head := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)

	t.Run("a comparison that fails at every try leaves the head not known", func(t *testing.T) {
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, other := newCutListRow(t, appKey, "UPB")
			rig.answersLongHistory(cutListHistory(rig.issue, other), &discoveryBadGateway)
			read, asked := rig.read(t, caller, "the read whose history read fails")
			wantAsked(t, asked, parityCompare+" of "+parityRepo, pageAttempts)
			wantComparedWith(t, read, "k1", head)
			rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
			wantPass(t, read, "k1", model.PassStandsUnknown, head+": unknown (read_failed)")
		})
	})

	t.Run("a history refused for good is not read again within the hour", func(t *testing.T) {
		rig, other := newCutListRow(t, appKey, "UPC")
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
}

func newCutListMerge(t *testing.T, appKey, project string) (*discoveryRig, string) {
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

// TestAMergedRowCreditedFromACutListIsNeverTrusted: pull request 62, merged at unheadedCommit by
// mergeCommit, was credited to the issue before the migration from a commit trailer of the newest
// 250 commits GitHub listed, while an older commit's trailer names another issue. The issue's
// after-merge and default-branch checks and the head a check CI proves read from the merge the read
// corrects: no merge of the issue once the whole history credits the other issue, never the cut
// list's credit. A writer stores the credit and its marker; a read-only caller answers alike and
// stores nothing.
func TestAMergedRowCreditedFromACutListIsNeverTrusted(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, other := newCutListMerge(t, appKey, "UPM")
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
}

// TestAMergedRowCreditedFromACutListWhoseHistoryReadFailsReadsNotKnown: pull request 62, merged at
// unheadedCommit by mergeCommit, was credited to the issue before the migration from a commit
// trailer of the newest 250 commits GitHub listed, while an older commit's trailer names another
// issue. Where the comparison fails at every try, the issue's after-merge and default-branch checks
// read the merge as not known, and c1, a check CI proves, reads the head as not known and its CI as
// unread for read_failed, whatever the run at the head says, never from the cut list's credit.
func TestAMergedRowCreditedFromACutListWhoseHistoryReadFailsReadsNotKnown(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	head := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, other := newCutListMerge(t, appKey, "UPN")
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
	for _, oldSettler := range []bool{false, true} {
		t.Run(fmt.Sprintf("older-settler-consumes-marks=%t", oldSettler), func(t *testing.T) {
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
			if oldSettler {
				r.exec(t, `delete from check_states_owed where issue_key = 'ACME-1'`)
				r.exec(t, `update check_state_serials set basis_owed = null, verification_serial = serial,
					parent_verification_owed = null where issue_key = 'ACME-1'`)
			}
			wantEventSet(t, "the settle the flip owed", r.settle(t),
				stateWant{"k1", formerA, "unknown", "read_failed"}, stateWant{"k2", formerA, "unknown", "read_failed"})
		})
	}
	t.Run("older-settler-overwrites-publication", func(t *testing.T) {
		r := newSettlingMarksRig(t, 1)
		r.exec(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
				event_at, checked_at, attribution_whole_read_at)
			values ($1, 70, $2, 'legion/work', 'main', 'open', 'ACME-1', 'commit_message', now(), now(), clock_timestamp())`,
			marksOwnRepo, formerA)
		eachHeadResult(t, r.handler, "ACME-1", "k1", "tester", "pass", formerA)
		wantEventSet(t, "the pass at the proven head", r.settle(t),
			stateWant{"k1", formerA, "yes", ""}, stateWant{"k2", formerA, "no", "no_result"})
		rollBackTheWholeCommitList(t, r.database)
		if err := r.database.Migrate(context.Background()); err != nil {
			t.Fatalf("migrate over the row the release before left: %v", err)
		}
		wantEventSet(t, "the new settler repairs the publication", r.settle(t),
			stateWant{"k1", formerA, "unknown", "read_failed"}, stateWant{"k2", formerA, "unknown", "read_failed"})
		r.exec(t, `update check_states set state = 'yes', reason = '' where issue_key = 'ACME-1' and check_block_id = 'k1'`)
		r.exec(t, `update check_state_serials set serial = serial + 1, verification_serial = serial + 1 where issue_key = 'ACME-1'`)
		wantEventSet(t, "the publication trigger owes new-semantics repair again", r.settle(t),
			stateWant{"k1", formerA, "unknown", "read_failed"})
	})
	t.Run("late-invalidation-stays-owed", func(t *testing.T) {
		r := newSettlingMarksRig(t, 1)
		r.exec(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
				event_at, checked_at)
			values ($1, 70, $2, 'legion/work', 'main', 'open', 'ACME-1', 'commit_message', now(), now())`,
			marksOwnRepo, formerA)
		r.exec(t, `update pull_request_heads set attribution_complete = false where repo = $1 and number = 70`, marksOwnRepo)
		r.exec(t, `delete from check_states_owed where issue_key = 'ACME-1'`)
		r.exec(t, `insert into check_states_attribution_owed (issue_key) values ('ACME-1')`)
		injected := false
		r.settler.hooks.afterCompute = func(issue string) {
			if issue == "ACME-1" && !injected {
				injected = true
				r.exec(t, `insert into check_states_attribution_owed (issue_key) values ('ACME-1')`)
			}
		}
		defer func() { r.settler.hooks.afterCompute = nil }()
		more, err := r.settler.settleRound(t.Context(), "ACME-1")
		if err != nil || !more {
			t.Fatalf("settleRound answered more=%t, err=%v; want the mark added during compute still owed", more, err)
		}
		var left int
		if err := r.database.Pool.QueryRow(t.Context(), `select count(*) from check_states_attribution_owed where issue_key = 'ACME-1'`).Scan(&left); err != nil || left != 1 {
			t.Fatalf("attribution repair marks left = %d (err %v), want 1", left, err)
		}
	})
	t.Run("already-incomplete-credit-recovers", func(t *testing.T) {
		r := newSettlingMarksRig(t, 1)
		r.exec(t, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
				event_at, checked_at, attribution_whole_read_at)
			values ($1, 70, $2, 'legion/work', 'main', 'open', 'ACME-1', 'commit_message', now(), now(), clock_timestamp())`,
			marksOwnRepo, formerA)
		eachHeadResult(t, r.handler, "ACME-1", "k1", "tester", "pass", formerA)
		wantEventSet(t, "initial published yes", r.settle(t),
			stateWant{"k1", formerA, "yes", ""}, stateWant{"k2", formerA, "no", "no_result"})
		rollBackTheWholeCommitList(t, r.database)
		r.exec(t, `update pull_request_heads set attribution_complete = false where repo = $1 and number = 70`, marksOwnRepo)
		r.exec(t, `delete from check_states_owed where issue_key = 'ACME-1'`)
		if err := r.database.Migrate(context.Background()); err != nil {
			t.Fatalf("migrate over already-incomplete credited row: %v", err)
		}
		r.exec(t, `delete from check_states_owed where issue_key = 'ACME-1'`)
		wantEventSet(t, "already-incomplete credit still repairs", r.settle(t),
			stateWant{"k1", formerA, "unknown", "read_failed"}, stateWant{"k2", formerA, "unknown", "read_failed"})
	})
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
// of the issue's own repository and one of parityLinkedRepo, are open at headCommit, where k1 holds
// a pass. The issue's own pull request 7 has a whole read's marker, and the other repository's is
// credited to the issue by a commit trailer no whole read proved; the read's read again of it finds
// the App cannot read that repository, so it stays unproven. The two are two heads: the pass stands
// at the issue's own pull request, a subject whose pass stands, and only the other reads not known.
func TestAnUnprovenHeadInALinkedRepositoryLeavesTheOwnRepositorysHeadProven(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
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
}

// TestAnUnprovenHeadInTheOwnRepositoryLeavesALinkedHeadProven: two pull requests 7, one of the
// issue's own repository and one of parityLinkedRepo, are open at unheadedCommit, where k1 holds a
// pass. The issue links parityLinkedRepo's pull request 7, which the link proves, and a result of
// that repository is recorded at the commit; the issue's own pull request 7 is credited by a commit
// trailer no whole read proved, and GitHub answers its read again 500. The two are two heads: the
// pass stands at the linked pull request, a subject whose pass stands, and only the issue's own
// pull request reads not known.
func TestAnUnprovenHeadInTheOwnRepositoryLeavesALinkedHeadProven(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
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
}

// TestAForksProvenHeadStandsBesideItsParentsUnprovenHeadOfOneNumber: pull request 7 of the issue's
// repository, a fork, and pull request 7 of the fork's parent, which Dispatch learned through the
// fork (read_via), are open at one commit of the fork, where k1 holds a pass. The fork's own row has
// a whole read's marker; the parent's is credited by a commit trailer no whole read proved, and
// GitHub answers its read again 500. Both rows name the fork as the repository of the head's commit,
// and only the parent's row is keyed under the parent, so the two are two heads: the pass stands at
// the fork's, a subject whose pass stands, and only the parent's subject reads not known. Control:
// the proof keyed by the repository of the head's commit, where the parent's unproven row makes the
// fork's head not known too.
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
		read, _ := rig.read(t, caller, "the read of the fork's and its parent's pull requests 7")
		rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+own)
		wantPass(t, read, "k1", model.PassStandsUnknown, own+": yes", own+" of "+parityParentRepo+": unknown (read_failed)")
	})
}

// TestARefusedUnprovenRowNamesWhatGitHubRefused: pull request 7 of parityLinkedRepo, open at
// headCommit, is credited to the issue by a commit trailer no whole read proved, and the App is not
// installed on that repository. The read's read again of the pull request is refused, so k1, whose
// pass is at that head alone, reads not known, and its cause is the refusal and names the read
// GitHub refused: its log_id, its moment and its error. A writer's read stamps the row with that
// read, so its read a minute later asks GitHub nothing for the row and names the first read; a
// read-only caller's read stores nothing, so its read a minute later reads the row again, is refused
// again and names itself.
func TestARefusedUnprovenRowNamesWhatGitHubRefused(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	refusal := githubapp.ErrNoInstallation.Error()
	linked := map[string]any{"repo": parityLinkedRepo, "number": float64(7)}
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		var recorded logtest.Recorder
		rig := newDiagnosticsRig(t, appKey, "UPR", func(options *testServerOptions) {
			options.logger = slog.New(slog.NewMultiHandler(options.logger.Handler(), &recorded))
		})
		rig.upload(t, parityBeforeMergeCheck)
		rig.record(t, passAtHead, "k1", "pass", headCommit)
		storeUnprovenHead(t, rig.stack.rig.database, parityLinkedRepo, 7, "open", headCommit, rig.issue)

		firstAt := rig.clock.now()
		read, firstID, lines := rig.readLogged(t, caller, "the read whose read again GitHub refuses")
		wantNotKnown(t, read, "k1")
		wantEarlier(t, lines, firstID, causeWant{dependencyPull, linked, ""}, earlierAt(firstID, firstAt, refusal))
		wantCauseIs(t, recorded.Records(), firstID, dependencyPull, githubapp.ErrNoInstallation)

		rig.clock.advance(time.Minute)
		secondAt := rig.clock.now()
		read, secondID, lines := rig.readLogged(t, caller, "the read a minute later")
		wantNotKnown(t, read, "k1")
		if caller == discoveryWriter {
			wantEarlier(t, lines, secondID, causeWant{dependencyPull, linked, ""}, earlierAt(firstID, firstAt, refusal))
		} else {
			wantEarlier(t, lines, secondID, causeWant{dependencyPull, linked, ""}, earlierAt(secondID, secondAt, refusal))
			wantCauseIs(t, recorded.Records(), secondID, dependencyPull, githubapp.ErrNoInstallation)
		}
	})
}

func wantCauseIs(t *testing.T, records []slog.Record, logID, dependency string, target error) {
	t.Helper()
	var errs []error
	for _, record := range records {
		if record.Message != resultsCauseMessage {
			continue
		}
		attrs := map[string]any{}
		record.Attrs(func(attr slog.Attr) bool {
			attrs[attr.Key] = attr.Value.Any()
			return true
		})
		if attrs["log_id"] != logID || attrs["dependency"] != dependency {
			continue
		}
		err, _ := attrs["error"].(error)
		if errors.Is(err, target) {
			return
		}
		errs = append(errs, err)
	}
	t.Errorf("no cause line of log_id %s and the dependency %q has an error that is %v; its lines of that dependency have %v", logID, dependency, target, errs)
}

const (
	stampedBy    = "the read that left #62 unproven"
	stampedCause = "the history read stopped"
)

func stampHead(t *testing.T, rig *diagnosticsRig, number int, by, cause string) time.Time {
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

func storeStampedHead(t *testing.T, rig *diagnosticsRig, state string) time.Time {
	t.Helper()
	storeUnprovenHead(t, rig.stack.rig.database, parityRepo, 62, state, unheadedCommit, rig.issue)
	return stampHead(t, rig, 62, stampedBy, stampedCause)
}

func newNoAppRig(t *testing.T, appKey, project string) *diagnosticsRig {
	t.Helper()
	rig := newDiagnosticsRig(t, appKey, project, func(options *testServerOptions) { options.app = nil })
	if rig.served.deps.GitHub != nil {
		t.Fatal("the fixture holds a GitHub client, want a Dispatch with no GitHub App")
	}
	return rig
}

func storeStampedOpenHead(t *testing.T, rig *diagnosticsRig) time.Time {
	t.Helper()
	rig.upload(t, parityBeforeMergeCheck)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	return storeStampedHead(t, rig, "open")
}

// TestAnUnprovenRowThisReadDoesNotReadAgainNamesItsStamp: pull request 62 of the issue, open at
// unheadedCommit where k1 holds a pass, is credited by a commit trailer no whole read proved and
// holds the stamp of the read that left it so. Dispatch holds no GitHub App, so no read reads it
// again: k1 reads not known, and the cause of 62's history names that read: its id, its moment and
// its error.
func TestAnUnprovenRowThisReadDoesNotReadAgainNamesItsStamp(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	row := map[string]any{"repo": parityRepo, "number": float64(62)}
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newNoAppRig(t, appKey, "UPS")
		at := storeStampedOpenHead(t, rig)
		read, id, lines := rig.readLogged(t, caller, "the read of the unproven row")
		wantNotKnown(t, read, "k1")
		wantEarlier(t, lines, id, causeWant{dependencyHistory, row, errStillUnproven.Error()}, earlierAt(stampedBy, at, stampedCause))
	})
}

// TestARequestThatEndsBeforeTheReadAgainNamesTheUnprovenRowsStamp: pull request 62 of the issue,
// open at unheadedCommit where k1 holds a pass, is credited by a commit trailer no whole read proved
// and holds the stamp of the read that left it so. The request ends at its first read of the
// issue's heads, before the read again begins: the read asks GitHub nothing of 62, and the cause of
// 62's history names that read: its id, its moment and its error.
func TestARequestThatEndsBeforeTheReadAgainNamesTheUnprovenRowsStamp(t *testing.T) {
	t.Parallel()
	row := map[string]any{"repo": parityRepo, "number": float64(62)}
	rig := newDiagnosticsRig(t, fixtureAppPEM(t), "UPT", nil)
	at := storeStampedOpenHead(t, rig)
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
	wantEarlier(t, lines, rig.logID(t, lines), causeWant{dependencyHistory, row, errStillUnproven.Error()}, earlierAt(stampedBy, at, stampedCause))
}

// TestAnAfterMergeCheckOfAnUnprovenMergeNamesItsStamp: pull request 62 of the issue merged, is
// credited by a commit trailer no whole read proved and holds the stamp of the read that left it
// so, and Dispatch holds no GitHub App, so no read reads it again. m1, an after_merge check, reads
// the issue's merges: m1 reads not known, and the cause of 62's history names that read: its id,
// its moment and its error.
func TestAnAfterMergeCheckOfAnUnprovenMergeNamesItsStamp(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	row := map[string]any{"repo": parityRepo, "number": float64(62)}
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newNoAppRig(t, appKey, "UPU")
		rig.upload(t, parityAfterMergeCheck)
		rig.record(t, "m1's pass on main", "m1", "pass", diagnosticsOnMain)
		at := storeStampedHead(t, rig, "merged")
		read, id, lines := rig.readLogged(t, caller, "the read of the unproven merge")
		wantNotKnown(t, read, "m1")
		wantEarlier(t, lines, id, causeWant{dependencyHistory, row, errStillUnproven.Error()}, earlierAt(stampedBy, at, stampedCause))
	})
}

// TestACheckCIProvesNamesTheStampOfEachUnprovenHeadAtItsCommit: pull request 62 of the issue is
// credited by a commit trailer no whole read proved and holds the stamp of the read that left it
// so, and Dispatch holds no GitHub App, so no read reads it again. c1, a check CI proves on 62's
// branch, is read at 62's head, and 63, open on another branch at the same commit, is credited the
// same way with a stamp of its own: c1's CI is unread and the read writes one cause line for each
// of the two, naming its own stamp: its id, its moment and its error. 63 is no basis of c1's
// comparison, so only c1's read of the check runs names it (ciCauses).
func TestACheckCIProvesNamesTheStampOfEachUnprovenHeadAtItsCommit(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	row := map[string]any{"repo": parityRepo, "number": float64(62)}
	const otherBy, otherCause = "the read that left #63 unproven", "the commit list read failed"
	other := map[string]any{"repo": parityRepo, "number": float64(63)}
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newNoAppRig(t, appKey, "UPV")
		rig.upload(t, ciCheckBlock("c1", ciCheckKept+` branches="legion/x"`))
		at := storeStampedHead(t, rig, "open")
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
		wantEarlier(t, lines, id, causeWant{dependencyHistory, row, errStillUnproven.Error()}, earlierAt(stampedBy, at, stampedCause))
		wantEarlier(t, lines, id, causeWant{dependencyHistory, other, errStillUnproven.Error()}, earlierAt(otherBy, otherAt, otherCause))
	})
}

func readProvenAndUnprovenBasesAtOneCommit(t *testing.T, appKey, project string, resolve func(t *testing.T, rig *diagnosticsRig)) {
	t.Helper()
	unproven := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	proven := fmt.Sprintf("pull request 41 at %.7s", unheadedCommit)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, project, nil)
		rig.upload(t, parityBeforeMergeCheck)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		storeUnprovenHead(t, rig.stack.rig.database, parityRepo, 62, "open", unheadedCommit, rig.issue)
		storeParityHead(t, rig.stack.rig.database, 41, unheadedCommit, rig.issue, time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC))
		rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
		resolve(t, rig)
		read, _ := rig.read(t, caller, "the read of the two pull requests at one commit")
		wantComparedWith(t, read, "k1", unproven, proven)
		rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+proven)
	})
}

// TestAProvenBasisAtACommitWinsOverAnUnprovenOne: k1 holds a pass at unheadedCommit, which heads
// two open pull requests of the issue's repository: 62, credited by a commit trailer no whole read
// proved, whose read again GitHub answers 500, and 41, with a whole read's marker, learned before
// 62, so 62 is the first basis at the commit, as the check names its bases. The issue's repository
// resolves, and the pass stands at 41, the proven basis.
func TestAProvenBasisAtACommitWinsOverAnUnprovenOne(t *testing.T) {
	t.Parallel()
	readProvenAndUnprovenBasesAtOneCommit(t, fixtureAppPEM(t), "UPW", func(*testing.T, *diagnosticsRig) {})
}

// TestAProvenBasisAtACommitWinsOverAnUnprovenOneWhereTheRepositoryResolveFails: k1 holds a pass at
// unheadedCommit, which heads two open pull requests of the issue's repository: 62, credited by a
// commit trailer no whole read proved, whose read again GitHub answers 500, and 41, with a whole
// read's marker, learned before 62, so 62 is the first basis at the commit, as the check names its
// bases. The resolve of the issue's repository fails, where no basis can be told by its repository,
// and the pass still stands at 41, the proven basis.
func TestAProvenBasisAtACommitWinsOverAnUnprovenOneWhereTheRepositoryResolveFails(t *testing.T) {
	t.Parallel()
	readProvenAndUnprovenBasesAtOneCommit(t, fixtureAppPEM(t), "UPV", loopParentChain)
}

type ciBesideUnprovenRow struct {
	project       string
	proven        bool
	unprovenRepo  string
	state, ciCase string
}

func readCIBesideAnUnprovenHead(t *testing.T, appKey string, row ciBesideUnprovenRow) {
	t.Helper()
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
}

// TestAProvenHeadKeepsTheCIOfItsCommitBesideAnUnprovenOne: c1, a check CI proves, reads the issue's
// two open pull requests at unheadedCommit, where its run passed: 41, with a whole read's marker,
// learned last, and 62, credited by a commit trailer no whole read proved, whose read again GitHub
// answers 500. 41 credits the issue, so c1's CI passes at the commit, and no cause names 41.
// TestAnUnprovenHeadAloneLeavesTheCIOfItsCommitUnread is its control.
func TestAProvenHeadKeepsTheCIOfItsCommitBesideAnUnprovenOne(t *testing.T) {
	t.Parallel()
	readCIBesideAnUnprovenHead(t, fixtureAppPEM(t), ciBesideUnprovenRow{
		project: "UPP", proven: true, unprovenRepo: parityRepo, state: model.CIStatePass, ciCase: "success",
	})
}

// TestAnUnprovenHeadAloneLeavesTheCIOfItsCommitUnread: the control of
// TestAProvenHeadKeepsTheCIOfItsCommitBesideAnUnprovenOne stores 62 alone at unheadedCommit, where
// c1's run passed, credited by a commit trailer no whole read proved, whose read again GitHub
// answers 500: no proven head is at the commit, so c1's CI is unread for read_failed, whatever the
// run says.
func TestAnUnprovenHeadAloneLeavesTheCIOfItsCommitUnread(t *testing.T) {
	t.Parallel()
	readCIBesideAnUnprovenHead(t, fixtureAppPEM(t), ciBesideUnprovenRow{
		project: "UPQ", unprovenRepo: parityRepo, state: model.CIStateUnread, ciCase: ciCaseReadFailed,
	})
}

// TestAProvenHeadKeepsItsCIBesideAnUnprovenRowSpellingTheRepositoryInCapitals: c1, a check CI
// proves, reads the issue's two open pull requests at unheadedCommit, where its run passed: 41,
// with a whole read's marker, learned last, and 62, credited by a commit trailer no whole read
// proved, whose read again GitHub answers 500 and whose row spells the repository in capitals.
// GitHub reads a repository's name in any case, so the two rows are of one repository: 41 credits
// the issue, so c1's CI passes at the commit, and no cause names 41.
func TestAProvenHeadKeepsItsCIBesideAnUnprovenRowSpellingTheRepositoryInCapitals(t *testing.T) {
	t.Parallel()
	readCIBesideAnUnprovenHead(t, fixtureAppPEM(t), ciBesideUnprovenRow{
		project: "UPC", proven: true, unprovenRepo: "Acme/Widgets", state: model.CIStatePass, ciCase: "success",
	})
}

func readTwoRepositoriesHeadsAtOneCommit(t *testing.T, appKey, project string, plant func(t *testing.T, rig *diagnosticsRig)) {
	t.Helper()
	head := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, project, nil)
		rig.upload(t, parityBeforeMergeCheck)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		storeParityHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		storeUnprovenHead(t, rig.stack.rig.database, parityLinkedRepo, 62, "open", unheadedCommit, rig.issue)
		plant(t, rig)
		read, _ := rig.read(t, caller, "the read of the two pull requests 62")
		rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+head)
		if got, want := subjectTexts(checkOf(t, read, "k1").PassStands), []string{head + ": unknown (read_failed)", head + ": yes"}; !slices.Equal(got, want) {
			t.Errorf("k1 names the subjects %q, want %q", got, want)
		}
	})
}

// TestAnIssueWithNoRepositoryKeepsTwoRepositoriesHeadsApart: the issue resolves to no repository,
// so no basis names one, and k1 holds a pass at unheadedCommit, which heads two open pull requests
// 62 credited to the issue, neither through a link: parityRepo's, with a whole read's marker, and
// parityLinkedRepo's, credited by a commit trailer no whole read proved, which the App cannot read
// again. The two are two heads: the pass stands at the proven one, which is a subject whose pass
// stands, and only the other's subject reads not known.
func TestAnIssueWithNoRepositoryKeepsTwoRepositoriesHeadsApart(t *testing.T) {
	t.Parallel()
	readTwoRepositoriesHeadsAtOneCommit(t, fixtureAppPEM(t), "UPN", clearRepository)
}

// TestAnIssueWhoseRepositoryResolveFailsKeepsTwoRepositoriesHeadsApart: the resolve of the issue's
// repository fails, so no basis names a repository, and k1 holds a pass at unheadedCommit, which
// heads two open pull requests 62 credited to the issue, neither through a link: parityRepo's, with
// a whole read's marker, and parityLinkedRepo's, credited by a commit trailer no whole read proved,
// which the App cannot read again. The two are two heads: the pass stands at the proven one, which
// is a subject whose pass stands, and only the other's subject reads not known.
func TestAnIssueWhoseRepositoryResolveFailsKeepsTwoRepositoriesHeadsApart(t *testing.T) {
	t.Parallel()
	readTwoRepositoriesHeadsAtOneCommit(t, fixtureAppPEM(t), "UNR", loopParentChain)
}

func newRecordedRig(t *testing.T, appKey, project string) (*diagnosticsRig, *logtest.Recorder) {
	t.Helper()
	recorded := &logtest.Recorder{}
	rig := newDiagnosticsRig(t, appKey, project, func(options *testServerOptions) {
		options.logger = slog.New(slog.NewMultiHandler(options.logger.Handler(), recorded))
	})
	rig.upload(t, parityBeforeMergeCheck)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	return rig, recorded
}

// TestACutBodyCopyOfTheRowsOwnSecondIsReadAgain: pull request 62, open at unheadedCommit, was read
// ten minutes ago under the current rule and proven, credited to the issue by a commit trailer.
// The intake's copy of an `edited` envelope of the row's own second whose body the listener cut
// then leaves the row incomplete, unproven and stamped with the copy's own read, keeping the read
// time and the rule of the read before it (delivery's headLaidRules). No read of the pull request
// was refused, so the next read that names no commit reads it again, rather than answer it refused
// within the hour. Its controls are TestAWritersStampOfARefusedReadStopsTheReadAgain and
// TestAWritersStampOfAFailedHistoryReadLeavesTheRowReadAgain.
func TestACutBodyCopyOfTheRowsOwnSecondIsReadAgain(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pull := parityPull + " of " + parityRepo
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, _ := newRecordedRig(t, appKey, "UPX")
		database := rig.stack.rig.database
		ctx := context.Background()
		eventAt := time.Date(2026, time.November, 1, 9, 0, 0, 0, time.UTC)
		readAt := rig.clock.now().Add(-10 * time.Minute).Truncate(time.Microsecond)
		head := delivery.PullRequestHead{
			Repo: parityRepo, Number: 62, HeadSHA: unheadedCommit, HeadRef: "legion/x", BaseRef: "main", State: "open",
			IssueKey: &rig.issue, AttributionSource: "commit_message", AttributionComplete: true, Title: "Tidy the build",
			URL: "https://github.com/" + parityRepo + "/pull/62", EventAt: &eventAt, CheckedAt: &readAt,
		}
		if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, head); err != nil {
			t.Fatalf("store #62 read and proven: %v", err)
		}
		if _, proven := storedCredit(t, database, 62); !proven {
			t.Fatal("setup: #62 is not proven after a complete read")
		}
		cut := head
		cut.IssueKey, cut.AttributionSource, cut.AttributionComplete, cut.CheckedAt, cut.FromEvent = nil, "none", false, nil, true
		if err := delivery.UpsertPullRequestHead(ctx, database.Pool, nil, cut); err != nil {
			t.Fatalf("write the cut envelope's copy of #62: %v", err)
		}
		if _, err := database.Pool.Exec(ctx, `
			update pull_request_heads set attribution_incomplete_by = 'the delivery of the cut envelope',
				attribution_incomplete_cause = 'the envelope''s body was cut', attribution_incomplete_at = clock_timestamp()
			where repo = $1 and number = 62`, parityRepo); err != nil {
			t.Fatalf("stamp the copy of #62 with its delivery: %v", err)
		}
		var checkedAt *time.Time
		var rule int
		var complete bool
		if err := database.Pool.QueryRow(ctx, `
			select checked_at, attribution_rule, attribution_complete from pull_request_heads where repo = $1 and number = 62`,
			parityRepo).Scan(&checkedAt, &rule, &complete); err != nil {
			t.Fatalf("read #62 after the copy: %v", err)
		}
		if checkedAt == nil || !checkedAt.Equal(readAt) || rule != delivery.AttributionRuleVersion || complete {
			t.Fatalf("#62 after the copy is read at %v under rule %d, complete %t; want read at %v under rule %d, incomplete",
				checkedAt, rule, complete, readAt, delivery.AttributionRuleVersion)
		}
		read, asked := rig.read(t, caller, "the read after the copy")
		wantAsked(t, asked, pull, 1)
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
	})
}

// TestAWritersStampOfARefusedReadStopsTheReadAgain: a control of
// TestACutBodyCopyOfTheRowsOwnSecondIsReadAgain. Pull request 62, open at unheadedCommit, is
// credited to the issue by a commit trailer no whole read proved, and GitHub answers its read again
// 404. The writer's read leaves the row incomplete, stamped with the refusal, so its read a minute
// later asks GitHub nothing for it and names the first read as the one GitHub refused; a read-only
// caller's read stores no stamp, so its read a minute later asks again and names itself.
func TestAWritersStampOfARefusedReadStopsTheReadAgain(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pull := parityPull + " of " + parityRepo
	row := map[string]any{"repo": parityRepo, "number": float64(62)}
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, recorded := newRecordedRig(t, appKey, "UPY")
		database := rig.stack.rig.database
		storeUnprovenHead(t, database, parityRepo, 62, "open", unheadedCommit, rig.issue)
		firstAt, before := rig.clock.now(), rig.github.snapshot()
		_, firstID, _ := rig.readLogged(t, caller, "the read whose read again GitHub answers 404")
		wantAsked(t, rig.github.since(before), pull, 1)
		wantCauseIs(t, recorded.Records(), firstID, dependencyPull, delivery.ErrPullRequestNotFound)
		wantStamp := headStamp{}
		if caller == discoveryWriter {
			wantStamp = headStamp{by: firstID, refused: true}
		}
		if got := storedStamp(t, rig, 62); got != wantStamp {
			t.Errorf("#62 after the first read holds %+v, want %+v", got, wantStamp)
		}
		rig.clock.advance(time.Minute)
		secondAt, before := rig.clock.now(), rig.github.snapshot()
		read, secondID, lines := rig.readLogged(t, caller, "the read a minute later")
		if caller == discoveryWriter {
			wantAsked(t, rig.github.since(before), pull, 0)
			wantEarlier(t, lines, secondID, causeWant{dependencyPull, row, ""}, earlierAt(firstID, firstAt, delivery.ErrPullRequestNotFound.Error()))
		} else {
			wantAsked(t, rig.github.since(before), pull, 1)
			wantEarlier(t, lines, secondID, causeWant{dependencyPull, row, ""}, earlierAt(secondID, secondAt, delivery.ErrPullRequestNotFound.Error()))
		}
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
	})
}

// TestAWritersStampOfAFailedHistoryReadLeavesTheRowReadAgain: a control of
// TestACutBodyCopyOfTheRowsOwnSecondIsReadAgain. Pull request 62, open at unheadedCommit, is
// credited to the issue by a commit trailer no whole read proved, and GitHub answers the pull
// request and 502 at every try of its history. The writer's read leaves the row incomplete with its
// own stamp, which records no refusal, so its read a minute later reads the row again, as a
// read-only caller's does.
func TestAWritersStampOfAFailedHistoryReadLeavesTheRowReadAgain(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pull := parityPull + " of " + parityRepo
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, _ := newRecordedRig(t, appKey, "UPZ")
		database := rig.stack.rig.database
		storeUnprovenHead(t, database, parityRepo, 62, "open", unheadedCommit, rig.issue)
		rig.answersOneCommit("Tidy the build\n\nDispatch: "+rig.issue, rig.clock.now().Add(time.Minute))
		rig.github.answer(messagesKey(parityRepo, 62), discoveryBadGateway)
		before := rig.github.snapshot()
		_, firstID, _ := rig.readLogged(t, caller, "the read whose read again of the history GitHub answers 502")
		asked := rig.github.since(before)
		wantAsked(t, asked, pull, 1)
		if asked[messagesKey(parityRepo, 62)] == 0 {
			t.Errorf("the first read asked GitHub nothing of #62's history, want its tries (all it asked: %v)", asked)
		}
		wantStamp := headStamp{}
		if caller == discoveryWriter {
			wantStamp = headStamp{by: firstID}
		}
		if got := storedStamp(t, rig, 62); got != wantStamp {
			t.Errorf("#62 after the first read holds %+v, want %+v", got, wantStamp)
		}
		rig.clock.advance(time.Minute)
		read, asked := rig.read(t, caller, "the read a minute later")
		wantAsked(t, asked, pull, 1)
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
	})
}

func TestAnOpenParentsFailedHistoryIsReadAgainBeforeItsBackgroundReadIsDue(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	pull := parityPull + " of " + parityParentRepo
	history := messagesKey(parityParentRepo, 62)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig, _ := newRecordedRig(t, appKey, "UPP")
		database := rig.stack.rig.database
		storeUnprovenParentHead(t, database, 62, unheadedCommit, rig.issue)
		rig.github.answer(pull, discoveryAnsweredJSON(map[string]any{
			"number": 62, "title": "Tidy the build", "body": "", "html_url": "https://github.com/" + parityParentRepo + "/pull/62",
			"state": "open", "merged": false, "updated_at": rig.clock.now().UTC().Format(time.RFC3339), "commits": 1,
			"head": map[string]any{"ref": "legion/x", "sha": unheadedCommit, "repo": map[string]any{"full_name": parityRepo}},
			"base": map[string]any{"ref": "main", "sha": longHistoryBase, "repo": map[string]any{"full_name": parityParentRepo}},
		}))
		rig.github.answer(history, discoveryBadGateway)
		firstAt := rig.clock.now()
		_, firstID, _ := rig.readLogged(t, discoveryWriter, "the writer's transient parent history failure")
		var checkedAt, incompleteAt *time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			select checked_at, attribution_incomplete_at from pull_request_heads where repo = $1 and number = 62`,
			parityParentRepo).Scan(&checkedAt, &incompleteAt); err != nil {
			t.Fatalf("read the parent's history failure stamp: %v", err)
		}
		if checkedAt == nil || incompleteAt == nil || !checkedAt.Equal(firstAt) || !incompleteAt.Equal(firstAt) {
			t.Fatalf("the parent's read/stamp times are %v/%v, want both %s to preserve its background cadence and failure identity",
				checkedAt, incompleteAt, firstAt)
		}
		heads, err := rig.served.deps.Attributor.HeadsAttributedTo(t.Context(), database.Pool, rig.issue, delivery.HeadAnswers{}, nil, nil)
		if err != nil || len(heads) != 1 || heads[0].Refused || heads[0].Proven || heads[0].Incomplete.By != firstID {
			t.Fatalf("the parent's failed history reads as %+v, %v; want one unproven, non-refused head naming %s", heads, err, firstID)
		}
		rig.clock.advance(time.Minute)
		before := rig.github.snapshot()
		read, readID, lines := rig.readLogged(t, caller, "the parent's retry before its background read is due")
		asked := rig.github.since(before)
		wantAsked(t, asked, pull, 1)
		if asked[history] == 0 {
			t.Errorf("the retry asked no history, all requests: %v", asked)
		}
		wantCause(t, lines, readID, causeWant{dependencyHistory, map[string]any{"repo": parityParentRepo, "number": float64(62)}, "502"})
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		rig.github.answer(history, discoveryAnsweredJSON([]map[string]any{
			{"sha": unheadedCommit, "commit": map[string]any{"message": "Tidy the build\n\nDispatch: " + rig.issue}},
		}))
		rig.clock.advance(time.Minute)
		recovered, asked := rig.read(t, caller, "the parent's whole history retry")
		wantAsked(t, asked, pull, 1)
		wantPass(t, recovered, "k1", model.PassStandsYes, fmt.Sprintf("pull request 62 at %.7s of %s: yes", unheadedCommit, parityParentRepo))
	})
}

type headStamp struct {
	complete bool
	by       string
	refused  bool
}

func storedStamp(t *testing.T, rig *diagnosticsRig, number int) headStamp {
	t.Helper()
	pool := rig.stack.rig.database.Pool
	var stamp headStamp
	if err := pool.QueryRow(t.Context(), `
		select attribution_complete, coalesce(attribution_incomplete_by, '')
		from pull_request_heads where repo = $1 and number = $2`, parityRepo, number).Scan(&stamp.complete, &stamp.by); err != nil {
		t.Fatalf("read the stamp of %s#%d: %v", parityRepo, number, err)
	}
	heads, err := rig.served.deps.Attributor.HeadsAttributedTo(t.Context(), pool, rig.issue, delivery.HeadAnswers{}, nil, nil)
	if err != nil {
		t.Fatalf("read the heads of %s: %v", rig.issue, err)
	}
	index := slices.IndexFunc(heads, func(head delivery.AttributedHead) bool { return head.Repo == parityRepo && head.Number == number })
	if index < 0 {
		t.Fatalf("the heads of %s hold no %s#%d", rig.issue, parityRepo, number)
	}
	stamp.refused = heads[index].Refused
	return stamp
}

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
					const failure = "failure at the proven head"
					if failAtProven {
						rig.record(t, failure, "k1", "fail", headCommit)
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
					read, _ := rig.read(t, caller, "the read of an unproven pass beside the selected merged subject")
					check := checkOf(t, read, "k1")
					want, commit, reason := model.PassStandsNo, headCommit, model.PassSubjectReasonNoResult
					var results []string
					if failAtProven {
						reason, results = model.PassSubjectReasonFail, []string{rig.ids[failure]}
					}
					if newerUnproven {
						want, commit, reason, results = model.PassStandsUnknown, unheadedCommit, model.PassSubjectReasonReadFailed, nil
					}
					if check.PassStands.Answer != want || len(check.PassStands.Subjects) != 1 {
						t.Fatalf("k1 stands %+v, want %s with sole subject %s", check.PassStands, want, commit)
					}
					subject := check.PassStands.Subjects[0]
					number := 61
					if newerUnproven {
						number = 62
					}
					if subject.Basis.Kind != model.CheckBasisPullRequest || subject.Basis.Repo != "" ||
						subject.Basis.PullRequest == nil || *subject.Basis.PullRequest != number || !subject.Basis.Merged ||
						subject.Basis.Commit != commit || subject.Answer != want || subject.Reason != reason || !slices.Equal(subject.Results, results) {
						t.Errorf("the merged subject is %+v, want %s at %s for %s with results %v", subject, want, commit, reason, results)
					}
					pass := resultRead(t, read, "k1", rig.ids[passAtUnheaded])
					if pass.CommitStands == nil || pass.CommitStands.Answer != model.CommitUnknown || pass.CommitStands.Reason != model.ReasonReadFailed {
						t.Errorf("the recorded unproven pass stands %+v, want its individual read_failed uncertainty retained", pass.CommitStands)
					}
					if failAtProven {
						resultRead(t, read, "k1", rig.ids[failure])
					}
				})
			})
		}
	}
}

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
				read, _ := rig.read(t, caller, "the read of CI shared by a proven fork and unproven parent")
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

func TestALoneUnprovenParentsCIDetailNamesTheParentPullRequest(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "PARENTCI", nil)
		rig.upload(t, ciCheckBlock("c1", ciCheckKept))
		storeUnprovenParentHead(t, rig.stack.rig.database, 7, unheadedCommit, rig.issue)
		rig.github.answer(parityPull+" of "+parityParentRepo, discoveryServerError)
		rig.stack.record.webhook(parityRepo, unheadedCommit, ciCheckRun, 11, "completed", "success", ciRunCompletedAt)
		read, _ := rig.read(t, caller, "the CI read whose only head is an unproven parent pull request")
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

func TestAProvenLinkedHeadAtTheSameCommitDoesNotMakeAnOlderOwnPassRelevant(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, failAtSubject := range []bool{false, true} {
		t.Run(fmt.Sprintf("fail-at-subject=%t", failAtSubject), func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiscoveryRig(t, appKey, "OWNREL")
				rig.upload(t, parityBeforeMergeCheck)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				const failure = "failure at the selected own head"
				if failAtSubject {
					rig.record(t, failure, "k1", "fail", headCommit)
				}
				storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue,
					issueMerge{62, unheadedCommit, "work/62", "main", unprovenOlderMerge, true, true, 0})
				storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue,
					issueMerge{61, headCommit, "work/61", "main", afterMergeM, true, false, time.Hour})
				rig.stack.github.linksTo(parityLinked{held: []string{linkedUnheadedCommit}, states: map[int]string{9: "merged"}})
				linkPullRequests(t, rig.stack.rig.handler, rig.issue, "https://github.com/"+parityLinkedRepo+"/pull/9")
				storeIssueMerge(t, rig.stack.rig.database, parityLinkedRepo, "",
					issueMerge{9, unheadedCommit, "work/9", "main", linkedUnheadedCommit, false, false, -time.Hour})
				rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
				read, _ := rig.read(t, caller, "the older own pass beside an unrelated proven linked head at the same commit")
				check := checkOf(t, read, "k1")
				if check.PassStands.Answer != model.PassStandsNo || len(check.PassStands.Subjects) != 1 {
					t.Fatalf("k1 stands %+v, want no at the sole newer own subject", check.PassStands)
				}
				subject := check.PassStands.Subjects[0]
				reason := model.PassSubjectReasonNoResult
				var results []string
				if failAtSubject {
					reason, results = model.PassSubjectReasonFail, []string{rig.ids[failure]}
					resultRead(t, read, "k1", rig.ids[failure])
				}
				if subject.Basis.Kind != model.CheckBasisPullRequest || subject.Basis.Repo != "" ||
					subject.Basis.PullRequest == nil || *subject.Basis.PullRequest != 61 || !subject.Basis.Merged ||
					subject.Basis.Commit != headCommit || subject.Answer != model.PassStandsNo ||
					subject.Reason != reason || !slices.Equal(subject.Results, results) {
					t.Errorf("the selected subject is %+v, want no at %s for %s with results %v", subject, headCommit, reason, results)
				}
				pass := resultRead(t, read, "k1", rig.ids[passAtUnheaded])
				if pass.CommitStands == nil || pass.CommitStands.Answer != model.CommitUnknown || pass.CommitStands.Reason != model.ReasonReadFailed {
					t.Errorf("the older own pass stands %+v, want unknown for read_failed", pass.CommitStands)
				}
			})
		})
	}
}

func TestAnUnreadableLinkedPassIsNotRuledOutByAnOlderOwnHeadAtTheSameCommit(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiscoveryRig(t, appKey, "LINKREL")
		rig.upload(t, parityBeforeMergeCheck)
		rig.stack.github.linksTo(parityLinked{held: []string{linkedUnheadedCommit, secondUnheadedCommit}, states: map[int]string{9: "merged"}})
		linkPullRequests(t, rig.stack.rig.handler, rig.issue, "https://github.com/"+parityLinkedRepo+"/pull/9")
		storeIssueMerge(t, rig.stack.rig.database, parityLinkedRepo, "",
			issueMerge{9, secondUnheadedCommit, "work/9", "main", unprovenSideMerge, false, false, -time.Hour})
		rig.recordOfLinked(t, passAtLinked, "k1", linkedUnheadedCommit)
		storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue,
			issueMerge{62, linkedUnheadedCommit, "work/62", "main", unprovenOlderMerge, true, true, 0})
		storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue,
			issueMerge{61, headCommit, "work/61", "main", afterMergeM, true, false, time.Hour})
		rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
		rig.github.answer(parityRepository+" of "+parityLinkedRepo,
			discoveryAnswer{status: http.StatusNotFound, body: `{"message":"Not Found"}`})
		rig.served.branches = delivery.Branches{}
		read, _ := rig.read(t, caller, "the unreadable linked pass beside an older own head at the same commit")
		check := checkOf(t, read, "k1")
		if check.PassStands.Answer != model.PassStandsUnknown || len(check.PassStands.Subjects) != 1 {
			t.Fatalf("k1 stands %+v, want unknown while the linked pass cannot be placed", check.PassStands)
		}
		subject := check.PassStands.Subjects[0]
		if subject.Basis.Kind != model.CheckBasisPullRequest || subject.Basis.Repo != "" ||
			subject.Basis.PullRequest == nil || *subject.Basis.PullRequest != 61 || !subject.Basis.Merged ||
			subject.Basis.Commit != headCommit || subject.Answer != model.PassStandsNo || subject.Reason != model.PassSubjectReasonNoResult ||
			len(subject.Results) != 0 {
			t.Errorf("the selected own subject is %+v, want no_result at %s", subject, headCommit)
		}
		pass := resultRead(t, read, "k1", rig.ids[passAtLinked])
		if pass.CommitStands == nil || pass.CommitStands.Answer != model.CommitUnknown ||
			pass.CommitStands.Reason != model.ReasonRepositoryUnreadable || pass.CommitStands.Repo != parityLinkedRepo {
			t.Errorf("the recorded linked pass stands %+v, want unknown for repository_unreadable in %s", pass.CommitStands, parityLinkedRepo)
		}
	})
}

func TestAnIssueWithNoRepositoryPlacesEachDerivedCIResultAtItsOwnRepository(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "NOREPO", nil)
		rig.upload(t, ciCheckBlock("c1", ciCheckKept))
		storeParityHead(t, rig.stack.rig.database, 61, unheadedCommit, rig.issue, rig.clock.now().Add(-2*time.Hour))
		if _, err := rig.stack.rig.database.Pool.Exec(t.Context(), `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
				title, url, event_at, checked_at, attribution_rule, attribution_complete, attribution_whole_read_at)
			values ($1, 62, $2, 'legion/x', 'main', 'open', $3, 'commit_message', 'Tidy the build',
				'https://github.com/' || $1 || '/pull/62', $4, $4, $5, true, clock_timestamp())`,
			parityLinkedRepo, unheadedCommit, rig.issue, rig.clock.now().Add(-time.Hour), delivery.AttributionRuleVersion); err != nil {
			t.Fatal(err)
		}
		clearRepository(t, rig)
		rig.stack.record.webhook(parityRepo, unheadedCommit, ciCheckRun, 11, "completed", "success", ciRunCompletedAt)
		rig.stack.record.webhook(parityLinkedRepo, unheadedCommit, ciCheckRun, 12, "completed", "failure", ciRunCompletedAt)
		read, _ := rig.read(t, caller, "derived CI for two repositories sharing one commit without an own repository")
		check := checkOf(t, read, "c1")
		wantPR := map[string]int{"ci-run:11": 61, "ci-run:12": 62}
		for _, result := range check.Results {
			want, expected := wantPR[result.ID]
			if !expected {
				continue
			}
			if result.CommitStands == nil || result.CommitStands.Answer != model.CommitAtBasis ||
				result.CommitStands.Basis == nil || result.CommitStands.Basis.PullRequest == nil ||
				*result.CommitStands.Basis.PullRequest != want {
				t.Errorf("%s stands %+v, want PR #%d of its own repository", result.ID, result.CommitStands, want)
			}
			delete(wantPR, result.ID)
		}
		if len(wantPR) != 0 {
			t.Errorf("missing derived CI results %v from %+v", wantPR, check.Results)
		}
	})
}

func TestEqualSHAUnprovenBasesAreIndependentOfLearnedOrder(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, openNewer := range []bool{false, true} {
		t.Run(fmt.Sprintf("open-newer=%t", openNewer), func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiscoveryRig(t, appKey, "ORD")
				rig.upload(t, parityBeforeMergeCheck)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.record(t, "fail at proven", "k1", "fail", headCommit)
				storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-3*time.Hour))
				mergedAt, openAt := time.Hour, time.Duration(0)
				if openNewer {
					mergedAt, openAt = time.Duration(0), time.Hour
				}
				storeIssueMerge(t, rig.stack.rig.database, parityRepo, rig.issue,
					issueMerge{62, unheadedCommit, "work/62", "main", unprovenOlderMerge, true, true, mergedAt})
				storeUnprovenHead(t, rig.stack.rig.database, parityRepo, 63, "open", unheadedCommit, rig.issue)
				if _, err := rig.stack.rig.database.Pool.Exec(t.Context(), `
					update pull_request_heads set event_at = $2, checked_at = $2 where repo = $1 and number = 63`,
					parityRepo, mergedHeadsAt.Add(openAt)); err != nil {
					t.Fatal(err)
				}
				rig.github.answer(parityPull+" of "+parityRepo, discoveryServerError)
				read, _ := rig.read(t, caller, "equal-SHA merged and open unproven rows beside a failing proven head")
				check := checkOf(t, read, "k1")
				if check.PassStands.Answer != model.PassStandsUnknown {
					t.Errorf("k1 stands %+v, want unknown in both learned orders (unproven open #63 is a subject matching the pass)", check.PassStands)
				}
				pass := resultRead(t, read, "k1", rig.ids[passAtUnheaded])
				if pass.CommitStands == nil || pass.CommitStands.Answer != model.CommitUnknown || pass.CommitStands.Reason != model.ReasonReadFailed {
					t.Errorf("pass at shared unproven SHA stands %+v, want unknown/read_failed", pass.CommitStands)
				}
			})
		})
	}
}
