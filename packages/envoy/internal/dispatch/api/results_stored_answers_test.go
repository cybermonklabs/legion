package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// heldRigInstallation is the installation the read-through stand-in's App answers for every
// repository (newReadThroughStandInWithChecks).
const heldRigInstallation = 77

func execHeld(t *testing.T, database *store.Store, what, sql string, args ...any) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// spendTheBudget leaves the stand-in's installation no commit-pulls read in the database's minute.
func spendTheBudget(t *testing.T, database *store.Store) {
	t.Helper()
	execHeld(t, database, "forget the permits taken", `delete from commit_pull_read_minutes`)
	execHeld(t, database, "spend the commit-pulls budget",
		`insert into commit_pull_read_minutes values ($1::bigint, date_trunc('minute', now()), $2)`,
		heldRigInstallation, delivery.CommitPullReadsPerHour)
}

// permitsTaken is every commit-pulls permit the budget holds.
func permitsTaken(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var used int64
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(sum(used), 0) from commit_pull_read_minutes`).Scan(&used); err != nil {
		t.Fatalf("read the commit-pulls budget: %v", err)
	}
	return used
}

func commitStandingOf(t *testing.T, read issueResults, resultID, what string) model.ResultCommitStands {
	t.Helper()
	result := resultRead(t, read, "k1", resultID)
	if result.CommitStands == nil {
		t.Fatalf("%s carries no commit_stands", what)
	}
	return *result.CommitStands
}

// A read past the installation's budget of commit-pulls reads asks GitHub nothing and stores no
// answer, and its result stands as it stands where another process holds the commit's answer: from
// the stored facts, with no reason of its own. The first read once the budget has room asks
// (INFRA-3663).
func TestAPacedReadAsksNothingUntilTheBudgetHasRoom(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "PACE", true)
	spendTheBudget(t, rig.database)
	paced := commitStandingOf(t, rig.requireAsks(t, rig.handler, "a read with the budget spent", 0), rig.recorded.Result.ID,
		"the read with the budget spent")
	if until, held := heldUntil(t, rig.database, headCommit); held {
		t.Fatalf("a paced read stored an answer held until %s, want none", until)
	}
	if err := delivery.RecordCommitPullAnswered(t.Context(), rig.database.Pool, "acme/widgets", headCommit,
		delivery.CommitPullHeldForGood, rig.stamps.Now(), false); err != nil {
		t.Fatal(err)
	}
	held := commitStandingOf(t, rig.requireAsks(t, rig.handler, "a read of a commit whose answer another process holds", 0),
		rig.recorded.Result.ID, "the read of a commit whose answer another process holds")
	if !reflect.DeepEqual(paced, held) {
		t.Fatalf("the result at a paced commit stands %+v, want %+v, as where another process holds the commit's answer", paced, held)
	}
	execHeld(t, rig.database, "forget the other process's answer", `delete from commit_pull_reads`)
	execHeld(t, rig.database, "age the spent minute past the budget's 63 minutes", `update commit_pull_read_minutes set minute = minute - interval '63 minutes'`)
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "the first read once the budget has room", 1)
	requireHeldUntil(t, rig.database, headCommit, "after the read that asked", delivery.CommitPullHeldForGood)
}

// A budget no permit can be taken from, as when its table is missing while a release rolls out,
// sends no commit-pulls request: neither the results read nor the record of a result asks GitHub,
// and nothing is stored. Once the budget can be read again, the next read asks (INFRA-3663).
func TestABudgetThatCannotBeReadSendsNothing(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "FAIL", true)
	execHeld(t, rig.database, "hide the budget", `alter table commit_pull_read_minutes rename to commit_pull_read_minutes_away`)
	rig.requireAsks(t, rig.handler, "a read while the budget cannot be read", 0)
	if until, held := heldUntil(t, rig.database, headCommit); held {
		t.Fatalf("a read with no budget to read stored an answer held until %s, want none", until)
	}
	spent := rig.standIn.fake.asks("acme/widgets")
	if response := recordResult(t, rig.handler, rig.issue.Key, resultBody("k1", "pass", strayCommit, nil)); response.Code != http.StatusCreated {
		t.Fatalf("record a result while the budget cannot be read: status=%d body=%s", response.Code, response.Body.String())
	}
	if asked := rig.standIn.fake.asks("acme/widgets") - spent; asked != 0 {
		t.Fatalf("recording a result while the budget cannot be read asked GitHub for the commit's pull requests %d times, want 0", asked)
	}
	execHeld(t, rig.database, "show the budget again", `alter table commit_pull_read_minutes_away rename to commit_pull_read_minutes`)
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	if _, asked := rig.read(t, rig.handler); asked == 0 {
		t.Fatal("the first read once the budget can be read asked GitHub nothing, want its commits asked")
	}
}

// The budget counts each permit in the database's minute, not the reading process's: a process
// whose clock runs two hours ahead charges the minute the database is in (INFRA-3663).
func TestTheBudgetCountsOnTheDatabasesClock(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "DBCK", true)
	execHeld(t, rig.database, "forget the permits taken", `delete from commit_pull_read_minutes`)
	rig.stamps.Set(rig.stamps.Now().Add(2 * time.Hour))
	databaseMinute := func() time.Time {
		t.Helper()
		var minute time.Time
		if err := rig.database.Pool.QueryRow(t.Context(), `select date_trunc('minute', clock_timestamp())`).Scan(&minute); err != nil {
			t.Fatal(err)
		}
		return minute
	}
	before := databaseMinute()
	rig.requireAsks(t, rig.handler, "a read on a clock two hours ahead", 1)
	after := databaseMinute()
	rows, err := rig.database.Pool.Query(t.Context(), `select minute from commit_pull_read_minutes`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	minutes := 0
	for rows.Next() {
		var minute time.Time
		if err := rows.Scan(&minute); err != nil {
			t.Fatal(err)
		}
		minutes++
		if minute.Before(before) || minute.After(after) {
			t.Fatalf("the read charged the minute %s, want the database's, from %s to %s", minute, before, after)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if minutes == 0 {
		t.Fatal("the read that asked charged no minute, want the database's")
	}
}

// A read-only results read writes no row but the budget's, and only for a request it sends: with its
// installation's rate limit held, its read sends nothing and takes no permit; with the limit free,
// its one request takes one permit. No row of the state the results read keeps changes
// (INFRA-3663; the route's read-only contract).
func TestAReadOnlyReadTakesPermitsOnlyForTheRequestsItSends(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "ROBG", true)
	rig.requireAsks(t, rig.handler, "the writer's first read", 1)
	awaitBackgroundWrites(t, rig.served)
	forgetCommitPullReads(t, rig.served)
	execHeld(t, rig.database, "forget the permits taken", `delete from commit_pull_read_minutes`)
	stored := parityStored(t, rig.database)

	rig.requireReadOnlyAsks(t, rig.handler, "a read-only read", 1)
	if taken := permitsTaken(t, rig.database); taken != 1 {
		t.Fatalf("a read-only read that sent one request took %d permits, want 1", taken)
	}
	if left := parityStored(t, rig.database); left != stored {
		t.Fatalf("a read-only read changed the rows the results read keeps; it found\n%s\nand left\n%s", stored, left)
	}

	if _, err := ratelimit.New(rig.database.Pool).Record(t.Context(), githubapp.InstallationScope(heldRigInstallation), time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("hold the installation's rate limit: %v", err)
	}
	rig.requireReadOnlyAsks(t, rig.handler, "a read-only read while the installation's rate limit is held", 0)
	if taken := permitsTaken(t, rig.database); taken != 1 {
		t.Fatalf("a read-only read that sent nothing left %d permits taken, want the 1 before it", taken)
	}
	if left := parityStored(t, rig.database); left != stored {
		t.Fatalf("a read-only read changed the rows the results read keeps; it found\n%s\nand left\n%s", stored, left)
	}
}

// A result at a commit that was the head of a pull request now open or merged at another head is
// answered by the stored former head, and the results read asks GitHub nothing about it. A closed
// pull request's former heads are dropped, so a result at one is asked about, as a commit no head
// was (INFRA-3663).
func TestAFormerHeadOfAnOpenOrMergedPullRequestAsksNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		pull  string
		state string
		asks  int
	}{
		{"an open pull request", "open", 0},
		{"a merged pull request", "merged", 0},
		{"a closed pull request", "closed", 1},
		{"no pull request", "", 1},
	} {
		t.Run(row.pull, func(t *testing.T) {
			t.Parallel()
			rig := newHeldRig(t, "FRMR", true)
			if row.state != "" {
				writeHead(t, rig.database, "acme/widgets", 97, newHeadCommit, "open", "")
				execHeld(t, rig.database, "store the pull request's former head",
					`insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 97, $1)`, headCommit)
				if row.state != "open" {
					writeHead(t, rig.database, "acme/widgets", 97, newHeadCommit, row.state, "")
				}
			}
			rig.requireAsks(t, rig.handler, "a read of a result at a former head of "+row.pull, row.asks)
		})
	}
}

// A result at a former head of a pull request whose current row an incomplete write left, crediting
// no issue, is read through: that pull request may be the issue's. GitHub names it at its current
// head, whose commit names the issue, so the read credits it to the issue, the result stands behind
// the issue's head, and the next read asks nothing (INFRA-3663).
func TestAFormerHeadOfAnIncompletePullRequestIsReadThrough(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "FRMI", true)
	writeHead(t, rig.database, "acme/widgets", 97, newHeadCommit, "open", "")
	execHeld(t, rig.database, "leave the pull request as an incomplete write leaves it", `
		update pull_request_heads set attribution_complete = false, checked_at = null, event_at = '2026-11-01T00:00:00Z'
		where repo = 'acme/widgets' and number = 97`)
	execHeld(t, rig.database, "store the pull request's former head",
		`insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 97, $1)`, headCommit)
	rig.standIn.fake.answers(func(repo, _ string) string {
		return fmt.Sprintf(`[{"number":97,"title":"Tidy the build","body":"","html_url":"https://github.com/%s/pull/97",
			"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
			"head":{"ref":"legion/tidy","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}]`,
			repo, newHeadCommit, repo, repo)
	})
	rig.standIn.fake.listsCommits(func(_, _ string) string {
		return fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}}]`, newHeadCommit, "fix: tidy the build\n\nDispatch: "+rig.issue.Key)
	})
	standsAt(t, rig.requireAsks(t, rig.handler, "a read of a result at a former head of an incomplete pull request", 1),
		"k1", rig.recorded.Result.ID, "the result at a former head of the issue's pull request", model.CommitOtherCommit, false)
	rig.requireAsks(t, rig.handler, "the read after the pull request was credited to the issue", 0)
}

// A complete pull request that shares a former head with an incomplete one answers nothing for the
// incomplete one: the result at that commit is read through, GitHub names both pull requests at
// their current heads, the incomplete one's commit names the issue, and the result stands behind the
// issue's head (INFRA-3663).
func TestAFormerHeadSharedWithAnIncompletePullRequestIsReadThrough(t *testing.T) {
	t.Parallel()
	const unrelatedHead = "d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9"
	rig := newHeldRig(t, "FRMS", true)
	writeHead(t, rig.database, "acme/widgets", 96, unrelatedHead, "open", "")
	writeHead(t, rig.database, "acme/widgets", 97, newHeadCommit, "open", "")
	execHeld(t, rig.database, "leave #97 as an incomplete write leaves it", `
		update pull_request_heads set attribution_complete = false, checked_at = null, event_at = '2026-11-01T00:00:00Z'
		where repo = 'acme/widgets' and number = 97`)
	execHeld(t, rig.database, "store the former head both pull requests shared",
		`insert into pull_request_former_heads (repo, number, head_sha) values ('acme/widgets', 96, $1), ('acme/widgets', 97, $1)`, headCommit)
	rig.standIn.fake.answers(func(repo, _ string) string {
		pull := func(number int, title, head string) string {
			return fmt.Sprintf(`{"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
				"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
				"head":{"ref":"legion/pull-%d","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":%q}}}`,
				number, title, repo, number, number, head, repo, repo)
		}
		return "[" + pull(96, "Unrelated work", unrelatedHead) + "," + pull(97, "Tidy the build", newHeadCommit) + "]"
	})
	rig.standIn.fake.listsCommits(func(_, number string) string {
		if number == "96" {
			return fmt.Sprintf(`[{"sha":%q,"commit":{"message":"chore: unrelated work"}}]`, unrelatedHead)
		}
		return fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}}]`, newHeadCommit, "fix: tidy the build\n\nDispatch: "+rig.issue.Key)
	})
	standsAt(t, rig.requireAsks(t, rig.handler, "a read of a result at a former head two pull requests shared, one of them incomplete", 1),
		"k1", rig.recorded.Result.ID, "the result at a former head of the issue's pull request", model.CommitOtherCommit, false)
	var credited *string
	if err := rig.database.Pool.QueryRow(t.Context(),
		`select issue_key from pull_request_heads where lower(repo) = 'acme/widgets' and number = 97`).Scan(&credited); err != nil {
		t.Fatalf("read #97's stored row: %v", err)
	}
	if credited == nil || *credited != rig.issue.Key {
		t.Fatalf("#97 after the read credits %q, want %s, which its commit names", derefString(credited), rig.issue.Key)
	}
	rig.requireAsks(t, rig.handler, "the read after the incomplete pull request was credited to the issue", 0)
}

// A result recorded at the commit a day or more after its stored answer makes the next read ask
// GitHub once: a pull request opened at the commit while its event was lost is found then. A result
// recorded within the day asks nothing (INFRA-3663).
func TestAResultRecordedADayAfterTheAnswerReadsTheCommitOnce(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RERD", true)
	rig.requireAsks(t, rig.handler, "the first read", 1)
	requireHeldUntil(t, rig.database, headCommit, "after the first read", delivery.CommitPullHeldForGood)
	answeredBefore := func(gap string) {
		t.Helper()
		execHeld(t, rig.database, "date the answer", `
			update commit_pull_reads set answered_at = (select max(created_at) from check_results where commit_sha = $1) - $2::interval
			where sha = $1
		`, headCommit, gap)
	}
	answeredBefore("23 hours")
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "a read of a result recorded 23 h after the answer", 0)
	answeredBefore("25 hours")
	rig.requireAsks(t, rig.handler, "a read of a result recorded 25 h after the answer", 1)
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "the read after that", 0)
}

// A result recorded a day after the answer at the same commit of another repository leaves the
// answer held: only a result whose commit is of the answer's repository, or names none, asks again
// (INFRA-3663).
func TestAResultOfAnotherRepositoryAtTheCommitLeavesTheAnswerHeld(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "RERO", true)
	rig.requireAsks(t, rig.handler, "the first read", 1)
	execHeld(t, rig.database, "date the answer a day before the result", `
		update commit_pull_reads set answered_at = (select max(created_at) from check_results where commit_sha = $1) - interval '23 hours'
		where sha = $1
	`, headCommit)
	execHeld(t, rig.database, "record a result at the commit of another repository", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at, commit_repo)
		select issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor,
			(select answered_at from commit_pull_reads where sha = $1) + interval '25 hours', 'upstream/widgets'
		from check_results where commit_sha = $1 limit 1
	`, headCommit)
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "a read after a result of another repository at the commit", 0)
}

// The backstop asks GitHub by itself, with no results read, about the oldest answer held for good
// whose commit has a result in the last 30 days, at most the number it is given per account, and
// once an hour across processes; each answer it reads is held again from then (INFRA-3663).
func TestTheBackstopAsksGitHubAboutTheOldestStoredAnswerByItself(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "BKST", true)
	rig.requireAsks(t, rig.handler, "the first read", 1)
	pool, ctx := rig.database.Pool, t.Context()
	const younger = "6666666666666666666666666666666666666666"
	const noResult = "7777777777777777777777777777777777777777"
	for _, sha := range []string{younger, noResult} {
		if err := delivery.RecordCommitPullAnswered(ctx, pool, "acme/widgets", sha, delivery.CommitPullHeldForGood, rig.stamps.Now(), false); err != nil {
			t.Fatal(err)
		}
	}
	execHeld(t, rig.database, "record a result at the younger answer's commit", `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at)
		select issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, $2, verdict, actor, now() - interval '29 hours'
		from check_results where commit_sha = $1 limit 1
	`, headCommit, younger)
	for sha, age := range map[string]string{headCommit: "48 hours", younger: "30 hours", noResult: "72 hours"} {
		execHeld(t, rig.database, "date the answer", `update commit_pull_reads set answered_at = now() - $2::interval where sha = $1`, sha, age)
	}
	answeredLately := func(sha string) bool {
		t.Helper()
		var lately bool
		if err := pool.QueryRow(ctx, `select answered_at > now() - interval '1 hour' from commit_pull_reads where sha = $1`, sha).Scan(&lately); err != nil {
			t.Fatal(err)
		}
		return lately
	}
	pass := func(served *server, what string, want int) {
		t.Helper()
		spent := rig.standIn.fake.asks("acme/widgets")
		served.rereadStoredAnswers(ctx, 1)
		if asked := rig.standIn.fake.asks("acme/widgets") - spent; asked != want {
			t.Fatalf("%s asked GitHub for a commit's pull requests %d times, want %d", what, asked, want)
		}
	}

	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	pass(rig.served, "the backstop's first pass", 1)
	if !answeredLately(headCommit) {
		t.Fatal("the first pass did not read the oldest answer with a recent result again")
	}
	requireHeldUntil(t, rig.database, headCommit, "after the backstop read it again", delivery.CommitPullHeldForGood)
	for _, sha := range []string{younger, noResult} {
		if answeredLately(sha) {
			t.Fatalf("the first pass read %s again, want only the oldest answer with a recent result", sha)
		}
	}
	pass(rig.served, "a second pass within the hour", 0)
	_, _, other := rig.standIn.process(t, rig.database)
	pass(other, "another process's pass within the hour", 0)

	execHeld(t, rig.database, "end the backstop's hour", `update commit_pull_answer_rereads set released_at = released_at - interval '1 hour'`)
	pass(other, "another process's pass an hour later", 1)
	if !answeredLately(younger) || answeredLately(noResult) {
		t.Fatal("the pass an hour later did not read the next oldest answer with a recent result, or read the one with none")
	}
}

// An answer held for good of a commit with no result in the last 30 days, which the backstop does
// not read again, is held as an answer naming no pull request was before: 36 to 72 hours from when
// it was stored. A reader still sees a result 31 days old; at a commit answered 30 days ago, the
// next read asks GitHub, so a pull request opened there while its event was lost is found, and the
// answer that read stores holds the read after it off (INFRA-3663).
func TestAnAnswerTheBackstopNoLongerReadsIsHeldAsBefore(t *testing.T) {
	t.Parallel()
	rig := newHeldRig(t, "OLDR", true)
	rig.requireAsks(t, rig.handler, "the first read", 1)
	requireHeldUntil(t, rig.database, headCommit, "after the first read", delivery.CommitPullHeldForGood)
	execHeld(t, rig.database, "date the result 31 days ago",
		`update check_results set created_at = now() - interval '31 days' where commit_sha = $1`, headCommit)
	execHeld(t, rig.database, "date the answer 30 days ago",
		`update commit_pull_reads set answered_at = now() - interval '30 days' where sha = $1`, headCommit)
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "a read of a result 31 days old at a commit answered 30 days ago", 1)
	rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
	rig.requireAsks(t, rig.handler, "the read after that", 0)
}

// The backstop reads each account's oldest answer before any account's second, and marks an answer
// read again only as it begins to read it: where its turn ends at the tenth of one account's thirty
// answers, it has read the other account's one answer, and the twenty answers it never reached keep
// their place for the next turn (INFRA-3663).
func TestTheBackstopReachesEachAccountBeforeItsTurnEnds(t *testing.T) {
	t.Parallel()
	const turnEndsAt = 10
	const gadget = "9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e"
	rig := newHeldRigInstalling(t, "BKRR", true, "zeta/gadgets")
	pool, ctx := rig.database.Pool, t.Context()
	hold := func(repo, sha string) {
		t.Helper()
		if err := delivery.RecordCommitPullAnswered(ctx, pool, repo, sha, delivery.CommitPullHeldForGood, rig.stamps.Now(), false); err != nil {
			t.Fatal(err)
		}
		execHeld(t, rig.database, "record a result at the answer's commit", `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at)
			select issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, $2, verdict, actor, now() - interval '29 hours'
			from check_results where commit_sha = $1 limit 1
		`, headCommit, sha)
	}
	for index := range delivery.CommitPullRereadsPerHour {
		hold("acme/widgets", fmt.Sprintf("%040x", 0xacbe00+index))
	}
	hold("zeta/gadgets", gadget)
	execHeld(t, rig.database, "date every answer two days ago", `update commit_pull_reads set answered_at = now() - interval '48 hours'`)
	spent := rig.standIn.fake.asks("acme/widgets")
	turn, end := context.WithCancel(ctx)
	defer end()
	rig.standIn.fake.answers(func(repo, _ string) string {
		if repo == "acme/widgets" && rig.standIn.fake.asks(repo)-spent == turnEndsAt {
			end()
		}
		return `[]`
	})
	rig.served.rereadStoredAnswers(turn, delivery.CommitPullRereadsPerHour)
	if asked := rig.standIn.fake.asks("acme/widgets") - spent; asked != turnEndsAt {
		t.Fatalf("the turn asked GitHub about %d of acme's answers, want %d, where it ended", asked, turnEndsAt)
	}
	if asked := rig.standIn.fake.asks("zeta/gadgets"); asked != 1 {
		t.Errorf("the turn that ended at acme's answer %d asked GitHub about zeta's one answer %d times, want 1: each account's oldest answer comes before any account's second", turnEndsAt, asked)
	}
	var marked int
	if err := pool.QueryRow(ctx, `select count(*) from commit_pull_reads where repo = 'acme/widgets' and reread_at is not null`).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if marked != turnEndsAt {
		t.Errorf("the turn marked %d of acme's answers read again, want the %d it began to read: an answer it never reached keeps its place", marked, turnEndsAt)
	}
}

// The backstop takes first, within each place, the accounts it took an answer of longest ago, so
// an account a turn did not reach comes first at the next turn. Thirty accounts' answers sort before
// zeta's, and each read of them ends with the turn's bound and stores nothing, as a read that times
// out does (the test puts each one's answered_at back). A turn bounded at 30 reads misses zeta;
// the next turn reads it. With 29 such accounts, the first turn reaches zeta (INFRA-3663).
func TestTheBackstopTakesAnAccountItDidNotReachFirstAtTheNextTurn(t *testing.T) {
	t.Parallel()
	const turnBound = 30
	const gadget = "9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f9f"
	for _, row := range []struct {
		slow, reachedBy int
	}{{30, 2}, {29, 1}} {
		t.Run(fmt.Sprintf("%d slow accounts", row.slow), func(t *testing.T) {
			t.Parallel()
			var slow []string
			for index := range row.slow {
				slow = append(slow, fmt.Sprintf("o%02d/widgets", index))
			}
			rig := newHeldRigInstalling(t, "BKSL", true, append(slow, "zeta/gadgets")...)
			pool, ctx := rig.database.Pool, t.Context()
			hold := func(repo, sha string) {
				t.Helper()
				if err := delivery.RecordCommitPullAnswered(ctx, pool, repo, sha, delivery.CommitPullHeldForGood, rig.stamps.Now(), false); err != nil {
					t.Fatal(err)
				}
				execHeld(t, rig.database, "record a result at the answer's commit", `
					insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at)
					select issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, $2, verdict, actor, now() - interval '29 hours'
					from check_results where commit_sha = $1 limit 1
				`, headCommit, sha)
			}
			for index, repo := range slow {
				hold(repo, fmt.Sprintf("%040x", 0xb00000+index))
			}
			hold("zeta/gadgets", gadget)
			slowAnswersStay := func() {
				t.Helper()
				execHeld(t, rig.database, "leave the slow accounts' answers as a read that timed out leaves them",
					`update commit_pull_reads set answered_at = now() - interval '48 hours' where repo <> 'zeta/gadgets'`)
			}
			slowAnswersStay()
			execHeld(t, rig.database, "date zeta's answer after the others", `update commit_pull_reads set answered_at = now() - interval '47 hours' where repo = 'zeta/gadgets'`)
			var mu sync.Mutex
			var asked int
			var end context.CancelFunc
			rig.standIn.fake.answers(func(string, string) string {
				mu.Lock()
				defer mu.Unlock()
				if asked++; asked == turnBound {
					end()
				}
				return `[]`
			})
			reached := 0
			for turn := 1; turn <= 3 && reached == 0; turn++ {
				turnCtx, cancel := context.WithCancel(ctx)
				mu.Lock()
				asked, end = 0, cancel
				mu.Unlock()
				before := rig.standIn.fake.asks("zeta/gadgets")
				rig.served.rereadStoredAnswers(turnCtx, delivery.CommitPullRereadsPerHour)
				cancel()
				if rig.standIn.fake.asks("zeta/gadgets") > before {
					reached = turn
				}
				slowAnswersStay()
				execHeld(t, rig.database, "end the backstop's hour", `update commit_pull_answer_rereads set released_at = released_at - interval '1 hour'`)
				rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
			}
			if reached == 0 || reached > row.reachedBy {
				t.Fatalf("with %d slow accounts the backstop first asked GitHub about zeta's answer at turn %d (0: none of 3), want by turn %d: an account a turn did not reach comes first at the next", row.slow, reached, row.reachedBy)
			}
		})
	}
}

// The backstop keeps when it last took an answer of each account where a pull request headed at
// the answer's commit ends the answer. A turn takes zeta's one answer. An hour later thirty other
// accounts' answers sort before it, and each of their reads finds a pull request headed at the
// commit and stores it, which ends the answer the turn took and stores a short hold in its place;
// the turn ends at its thirtieth stored read, before zeta's. Those accounts were taken since zeta
// was, so zeta comes first at the next turn. With 29 such accounts, the first of those turns
// reaches zeta (INFRA-3663).
func TestTheBackstopKeepsWhenItTookAnAccountWhoseAnswerAHeadEnded(t *testing.T) {
	t.Parallel()
	const turnBound = 30
	const turns = 3
	const gadget = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	for _, row := range []struct {
		headed, reachedBy int
	}{{30, 2}, {29, 1}} {
		t.Run(fmt.Sprintf("%d accounts with a pull request at the commit", row.headed), func(t *testing.T) {
			t.Parallel()
			var headed []string
			for index := range row.headed {
				headed = append(headed, fmt.Sprintf("h%02d/widgets", index))
			}
			rig := newHeldRigInstalling(t, "BKHD", true, append(headed, "zeta/gadgets")...)
			pool, ctx := rig.database.Pool, t.Context()
			hold := func(repo, sha string) {
				t.Helper()
				if err := delivery.RecordCommitPullAnswered(ctx, pool, repo, sha, delivery.CommitPullHeldForGood, rig.stamps.Now(), false); err != nil {
					t.Fatal(err)
				}
				execHeld(t, rig.database, "record a result at the answer's commit", `
					insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, commit_sha, verdict, actor, created_at)
					select issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256, role, $2, verdict, actor, now() - interval '29 hours'
					from check_results where commit_sha = $1 limit 1
				`, headCommit, sha)
			}
			nextHour := func() {
				t.Helper()
				execHeld(t, rig.database, "date zeta's answer two days ago", `update commit_pull_reads set answered_at = now() - interval '47 hours' where repo = 'zeta/gadgets'`)
				execHeld(t, rig.database, "end the backstop's hour", `update commit_pull_answer_rereads set released_at = released_at - interval '1 hour'`)
				rig.stamps.Advance(delivery.CommitPullReadStaleAfter)
			}
			hold("zeta/gadgets", gadget)
			nextHour()
			rig.served.rereadStoredAnswers(ctx, delivery.CommitPullRereadsPerHour)
			if asked := rig.standIn.fake.asks("zeta/gadgets"); asked != 1 {
				t.Fatalf("the turn before the other accounts' answers asked GitHub about zeta's answer %d times, want 1", asked)
			}
			nextHour()
			for index, repo := range headed {
				for answer := range turns {
					hold(repo, fmt.Sprintf("%040x", 0xd00000+index*turns+answer))
				}
			}
			execHeld(t, rig.database, "date the other accounts' answers two days ago", `update commit_pull_reads set answered_at = now() - interval '48 hours' where repo <> 'zeta/gadgets'`)
			var mu sync.Mutex
			pulls := 0
			rig.standIn.fake.answers(func(repo, sha string) string {
				if repo == "zeta/gadgets" {
					return `[]`
				}
				mu.Lock()
				pulls++
				number := 100 + pulls
				mu.Unlock()
				return openPullAt(number, rig.issue.Key)(repo, sha)
			})
			var stored int
			var end context.CancelFunc
			rig.served.resultsStored = func(context.Context, string, string) {
				if stored++; stored == turnBound {
					end()
				}
			}
			reached := 0
			for turn := 1; turn <= turns && reached == 0; turn++ {
				turnCtx, cancel := context.WithCancel(ctx)
				stored, end = 0, cancel
				before := rig.standIn.fake.asks("zeta/gadgets")
				rig.served.rereadStoredAnswers(turnCtx, delivery.CommitPullRereadsPerHour)
				cancel()
				if rig.standIn.fake.asks("zeta/gadgets") > before {
					reached = turn
				} else if stored != turnBound {
					t.Fatalf("turn %d stored %d reads and did not reach zeta's answer, want it to end at its stored read %d", turn, stored, turnBound)
				}
				nextHour()
			}
			if reached != row.reachedBy {
				t.Fatalf("with %d accounts whose reads store a pull request at the commit, the backstop first asked GitHub about zeta's answer at turn %d (0: none of %d), want at turn %d: an account taken since zeta was does not come before it", row.headed, reached, turns, row.reachedBy)
			}
		})
	}
}
