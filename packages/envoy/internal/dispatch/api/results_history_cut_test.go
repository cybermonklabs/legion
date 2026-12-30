package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type headRow struct {
	head, issue, source, mergedAt string
	complete, checked, marked     bool
	rule                          int
}

func readHeadRow(t *testing.T, database *store.Store, number int) (headRow, bool) {
	t.Helper()
	var row headRow
	err := database.Pool.QueryRow(context.Background(), `
		select head_sha, coalesce(issue_key, ''), attribution_source, coalesce(merged_at::text, ''),
			attribution_complete, checked_at is not null, attribution_whole_read_at is not null, attribution_rule
		from pull_request_heads where lower(repo) = lower($1) and number = $2`, parityRepo, number).
		Scan(&row.head, &row.issue, &row.source, &row.mergedAt, &row.complete, &row.checked, &row.marked, &row.rule)
	if errors.Is(err, pgx.ErrNoRows) {
		return headRow{}, false
	}
	if err != nil {
		t.Fatalf("read the row of %s#%d: %v", parityRepo, number, err)
	}
	return row, true
}

func wantHeadRowAsItStood(t *testing.T, database *store.Store, number int, before headRow) {
	t.Helper()
	if after, stored := readHeadRow(t, database, number); !stored || after != before {
		t.Errorf("the read left %s#%d as %+v (stored %t), want it as it stood, %+v: a history its deadline stopped writes nothing", parityRepo, number, after, stored, before)
	}
}

func newCutHistoryRig(t *testing.T, project string) (*historyRig, *clocktest.Fake) {
	t.Helper()
	clock := clocktest.New(historyClockStart)
	return newHistoryRig(t, fixtureAppPEM(t), project, onTheClock(clock, 0)), clock
}

func (r *historyRig) readStopped(t *testing.T, clock *clocktest.Fake, caller discoveryCaller, held int, during func()) issueResults {
	t.Helper()
	response := r.start(t, t.Context(), caller)
	r.histories.awaitHeld(t, held)
	if during != nil {
		during()
	}
	passTheDeadline(t, clock)
	return r.finish(t, testwait.Receive(t, "the read the deadline stopped", response), caller, "the read the deadline stopped")
}

func (r *historyRig) recordThrough(t *testing.T, clock *clocktest.Fake, during func()) {
	t.Helper()
	body := resultBody("k1", "pass", unheadedCommit, nil)
	delete(body, "role")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+r.issue+"/results", body, "alice")
	recorded := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		r.stack.rig.handler.ServeHTTP(response, request)
		recorded <- response
	}()
	r.histories.awaitHeld(t, 1)
	if during != nil {
		during()
	}
	awaitArmedAt(t, clock, "the read-through's GitHub deadline", historyClockStart.Add(testHistoryDeadline))
	clock.Advance(testHistoryDeadline)
	if response := testwait.Receive(t, "the record's answer", recorded); response.Code != http.StatusCreated {
		t.Fatalf("record k1's pass: status=%d body=%s", response.Code, response.Body.String())
	}
}

func titledPull(number int, head, issue string) *historyPull {
	pull := longHistory(number, head, 3, quietStep)
	pull.title = issue + " the work"
	return pull
}

func closedHistoryPull(number int, head string) *historyPull {
	pull := longHistory(number, head, 300, quietStep)
	pull.closed = true
	return pull
}

func atPullRequest(number int, head string) string {
	return model.CommitAtBasis + fmt.Sprintf(" pull request %d at %.7s", number, head)
}

func proveStoredHistory(t *testing.T, database *store.Store, number int, head, issue string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update pull_request_heads set issue_key = $3::text, attribution_source = 'commit_message', attribution_complete = true,
			attribution_rule = $4, checked_at = now(), attribution_whole_read_at = clock_timestamp(),
			attribution_commit_trailer_keys = array[$3::text], attribution_commit_keys = array[$3::text],
			attribution_commit_keys_head = $5::text, attribution_history_decided = true,
			attribution_history_repo = $1::text, attribution_history_base = $6::text
		where repo = $1 and number = $2`,
		parityRepo, number, issue, delivery.AttributionRuleVersion, head, fmt.Sprintf("b5%02x%036x", number, 0)); err != nil {
		t.Fatalf("complete %s#%d as another whole read would: %v", parityRepo, number, err)
	}
}

// TestAHistoryCutLeavesTheProofAnotherReadCompleted: while a results read holds pull request 62's
// history at GitHub, another read stores the row complete with its whole read's marker at the same
// head. The history then stops at the read's deadline, and the row keeps its credit, completeness,
// marker and read time as that other read left them, in a recorded result's read-through and a
// writer's refresh of the row, which the unproven re-read makes.
func TestAHistoryCutLeavesTheProofAnotherReadCompleted(t *testing.T) {
	t.Parallel()
	t.Run("a recorded result's read-through", func(t *testing.T) {
		t.Parallel()
		rig, clock := newCutHistoryRig(t, "SPR")
		database := rig.stack.rig.database
		rig.histories.add(longHistory(62, unheadedCommit, 300, trailerAt(10, rig.issue)))
		rig.histories.name(unheadedCommit, 62)
		rig.histories.holdComparisons(62)
		var before headRow
		rig.recordThrough(t, clock, func() {
			storeUnattributedHead(t, database, 62, unheadedCommit)
			proveStoredHistory(t, database, 62, unheadedCommit, rig.issue)
			before, _ = readHeadRow(t, database, 62)
		})
		wantHeadRowAsItStood(t, database, 62, before)
	})
	t.Run("a writer's refresh", func(t *testing.T) {
		t.Parallel()
		rig, clock := newCutHistoryRig(t, "SPF")
		database := rig.stack.rig.database
		seedCutListHead(t, database, 62, unheadedCommit, rig.issue)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.histories.add(longHistory(62, unheadedCommit, 300, trailerAt(10, rig.issue)))
		rig.histories.holdComparisons(62)
		var before headRow
		rig.readStopped(t, clock, discoveryWriter, 1, func() {
			proveStoredHistory(t, database, 62, unheadedCommit, rig.issue)
			before, _ = readHeadRow(t, database, 62)
		})
		wantHeadRowAsItStood(t, database, 62, before)
	})
}

func seedUnprovenMerge(t *testing.T, database *store.Store, pull *historyPull, issue string) {
	t.Helper()
	seedBeforeTheMigration(t, database, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
			title, url, event_at, checked_at, attribution_rule, merge_commit_sha)
		values ($1, $2::integer, $3, 'legion/x', 'main', 'merged', $4, 'commit_message', 'Tidy the build',
			'https://github.com/' || $1 || '/pull/' || $2::integer::text, '2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z', 0, $5)`,
		parityRepo, pull.number, pull.head(), issue, pull.mergeCommit())
}

// TestARefreshWhoseHistoryIsCutWritesNothing: a merged pull request 62 stored with no time of merge,
// credited to the issue by an earlier rule, whose commits credit another issue, is read again by the
// unproven re-read, a writer's refresh of the row. Its history stops at the read's deadline: the
// refresh writes no row, so the row keeps the stored credit and still has no time of merge, the
// read names the pull request's read as a cause, and once GitHub answers the next read refreshes
// the row again and reads its history.
func TestARefreshWhoseHistoryIsCutWritesNothing(t *testing.T) {
	t.Parallel()
	rig, clock := newCutHistoryRig(t, "SRM")
	database := rig.stack.rig.database
	other := issueInRepository(t, rig.stack.rig.handler, "SRMO", parityRepo, "Other work of the repository").Key
	pull := longHistory(62, unheadedCommit, 300, trailerAt(10, other))
	pull.merged = true
	seedUnprovenMerge(t, database, pull, rig.issue)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.histories.add(pull)
	rig.histories.holdComparisons(62)
	before, _ := readHeadRow(t, database, 62)
	mark := rig.logged.Len()
	rig.readStopped(t, clock, discoveryWriter, 1, nil)
	wantHeadRowAsItStood(t, database, 62, before)
	if !slices.ContainsFunc(strings.Split(rig.logged.String()[mark:], "\n"), func(line string) bool {
		return strings.Contains(line, `dependency="`+dependencyPull+`"`) && strings.Contains(line, "number=62")
	}) {
		t.Errorf("no cause line of the read names the refresh of #62 whose history its deadline stopped")
	}
	rig.histories.letGo()
	before2 := rig.histories.snapshot()
	rig.read(t, discoveryWriter, "the read once GitHub answers")
	if made := rig.histories.since(before2); historyCalls(made, 62) == 0 {
		t.Errorf("the read once GitHub answers asked GitHub %v, want #62 refreshed again with its history", made)
	}
}

// TestTheUnprovenReReadOfACutHistoryWritesNothing: an unproven open pull request 62 of the issue, its
// credit stored by an earlier rule, is read again by a writer's unproven re-read, and its history
// stops at the read's deadline. The re-read writes no row: the result at its head reads not known,
// and the row stays as it stood.
func TestTheUnprovenReReadOfACutHistoryWritesNothing(t *testing.T) {
	t.Parallel()
	rig, clock := newCutHistoryRig(t, "SUW")
	database := rig.stack.rig.database
	seedCutListHead(t, database, 62, unheadedCommit, rig.issue)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.histories.add(longHistory(62, unheadedCommit, 300, trailerAt(10, rig.issue)))
	rig.histories.holdComparisons(62)
	before, _ := readHeadRow(t, database, 62)
	read := rig.readStopped(t, clock, discoveryWriter, 1, nil)
	rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
	wantHeadRowAsItStood(t, database, 62, before)
}

var storedBeforeTheCut = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

// TestAHistoryCutIsSharedWithNoReadOfTheRequest: pull request 61 is stored at an earlier head,
// credited to the issue by a whole read before GitHub's newer answer. GitHub names it at the
// result's commit, pushed there, its body mentioning the issue below a commit trailer's rank and its
// commits crediting another issue, and its history stops at the read's deadline. A read-only
// caller's read, and a writer's whose claim on the commit another read holds, lay nothing of it on
// their request: the check still compares with 61's stored head, the result at the commit reads not
// known rather than standing at pull request 61 for the stored credit, and nothing is written.
func TestAHistoryCutIsSharedWithNoReadOfTheRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		caller        discoveryCaller
		claimed       bool
	}{
		{name: "a read-only caller", project: "SSR", caller: discoveryReadOnly},
		{name: "a writer whose claim another read holds", project: "SSW", caller: discoveryWriter, claimed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, clock := newCutHistoryRig(t, row.project)
			database := rig.stack.rig.database
			other := issueInRepository(t, rig.stack.rig.handler, row.project+"O", parityRepo, "Other work of the repository").Key
			storeParityHead(t, database, 61, headCommit, rig.issue, storedBeforeTheCut)
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			pull := longHistory(61, unheadedCommit, 300, trailerAt(10, other))
			pull.body = "Follows " + rig.issue + "."
			rig.histories.add(pull)
			rig.histories.name(unheadedCommit, 61)
			rig.histories.holdComparisons(61)
			if row.claimed && !rig.served.commitPulls.Claim(parityRepo, unheadedCommit, rig.clock.now()) {
				t.Fatalf("the test's own claim on %s was refused", unheadedCommit)
			}
			before, _ := readHeadRow(t, database, 61)
			read := rig.readStopped(t, clock, row.caller, 1, nil)
			wantComparedWith(t, read, "k1", fmt.Sprintf("pull request 61 at %.7s", headCommit))
			rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
			wantHeadRowAsItStood(t, database, 61, before)
		})
	}
}

// TestAFailedStoreBesideAClosedCutLaysTheWholeAnswer: GitHub names, at the result's commit, an open
// pull request 61 whose title credits the issue and a closed, unmerged pull request 63 whose history
// stops at the read's deadline, and the test's database refuses the write of 61. The writer lays its
// own whole answer for its request, so the result stands at 61, writes no row of 63, releases its
// claim and records no answered read.
func TestAFailedStoreBesideAClosedCutLaysTheWholeAnswer(t *testing.T) {
	t.Parallel()
	rig, clock := newCutHistoryRig(t, "SFS")
	database := rig.stack.rig.database
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.histories.add(titledPull(61, unheadedCommit, rig.issue), closedHistoryPull(63, unheadedCommit))
	rig.histories.name(unheadedCommit, 61, 63)
	rig.histories.holdComparisons(63)
	refuseHeadWrites(t, database, 61)
	read := rig.readStopped(t, clock, discoveryWriter, 1, nil)
	allowHeadWrites(t, database)
	rig.wantStands(t, read, "k1", passAtUnheaded, atPullRequest(61, unheadedCommit))
	wantNoHistoryRow(t, database, 63)
	wantNothingRecordedAt(t, rig.discoveryRig, unheadedCommit)
}

// TestAClosedCutBesideAWholeHeadStoresTheWholeHeadAlone: GitHub names, at the result's commit, an
// open pull request 61 whose title credits the issue and a closed, unmerged pull request 63 whose
// history stops at the read's deadline. A closed pull request changes no comparison, so the result
// stands at 61 as main's read answers it. A writer stores 61 and no row of 63, leaves a stored row
// of 63 as it stood, releases its claim and records no answered read; a read-only caller writes
// nothing; a recorded result's read-through stores 61 and no row of 63.
func TestAClosedCutBesideAWholeHeadStoresTheWholeHeadAlone(t *testing.T) {
	t.Parallel()
	setUp := func(t *testing.T, project string) (*historyRig, *clocktest.Fake) {
		rig, clock := newCutHistoryRig(t, project)
		rig.histories.add(titledPull(61, unheadedCommit, rig.issue), closedHistoryPull(63, unheadedCommit))
		rig.histories.holdComparisons(63)
		return rig, clock
	}
	for _, row := range []struct {
		name, project string
		caller        discoveryCaller
		storedClosed  bool
	}{
		{name: "a writer", project: "SCW", caller: discoveryWriter},
		{name: "a writer beside a stored row of the closed pull request", project: "SCS", caller: discoveryWriter, storedClosed: true},
		{name: "a read-only caller", project: "SCR", caller: discoveryReadOnly},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, clock := setUp(t, row.project)
			database := rig.stack.rig.database
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.histories.name(unheadedCommit, 61, 63)
			var closed headRow
			if row.storedClosed {
				storeUnattributedHead(t, database, 63, unheadedCommit)
				closed, _ = readHeadRow(t, database, 63)
			}
			read := rig.readStopped(t, clock, row.caller, 1, nil)
			rig.wantStands(t, read, "k1", passAtUnheaded, atPullRequest(61, unheadedCommit))
			switch {
			case row.storedClosed:
				wantHeadRowAsItStood(t, database, 63, closed)
			default:
				wantNoHistoryRow(t, database, 63)
			}
			if row.caller == discoveryReadOnly {
				wantNoHistoryRow(t, database, 61)
				return
			}
			if stored, found := readHeadRow(t, database, 61); !found || !stored.complete || stored.issue != rig.issue {
				t.Errorf("the writer stored #61 as %+v (found %t), want it complete, crediting %s", stored, found, rig.issue)
			}
			wantNothingRecordedAt(t, rig.discoveryRig, unheadedCommit)
		})
	}
	t.Run("a recorded result's read-through", func(t *testing.T) {
		t.Parallel()
		rig, clock := setUp(t, "SCT")
		database := rig.stack.rig.database
		rig.histories.name(unheadedCommit, 61, 63)
		rig.recordThrough(t, clock, nil)
		wantNoHistoryRow(t, database, 63)
		if stored, found := readHeadRow(t, database, 61); !found || !stored.complete {
			t.Errorf("the read-through stored #61 as %+v (found %t), want it complete", stored, found)
		}
	})
}

// TestAClosedCutLeavesTheAnswerOfTheWholeHead: GitHub names, at the result's commit, an open pull
// request 61 whose title credits the issue and a closed, unmerged pull request 63 whose history
// stops at the read's deadline. The read answers the result at 61, and the next writer's read
// answers it from 61's stored row with no ask of the commit's pull requests, while a read-only
// caller, which stored nothing, asks again.
func TestAClosedCutLeavesTheAnswerOfTheWholeHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		caller        discoveryCaller
		asksAgain     int
	}{
		{name: "a writer", project: "SAW", caller: discoveryWriter, asksAgain: 0},
		{name: "a read-only caller", project: "SAR", caller: discoveryReadOnly, asksAgain: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, clock := newCutHistoryRig(t, row.project)
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.histories.add(titledPull(61, unheadedCommit, rig.issue), closedHistoryPull(63, unheadedCommit))
			rig.histories.name(unheadedCommit, 61, 63)
			rig.histories.holdComparisons(63)
			read := rig.readStopped(t, clock, row.caller, 1, nil)
			rig.wantStands(t, read, "k1", passAtUnheaded, atPullRequest(61, unheadedCommit))
			rig.histories.letGo()
			before := rig.histories.snapshot()
			read, _ = rig.read(t, row.caller, "the next read")
			rig.wantStands(t, read, "k1", passAtUnheaded, atPullRequest(61, unheadedCommit))
			if asked := rig.histories.since(before)[pullsKey(parityRepo, unheadedCommit)]; asked != row.asksAgain {
				t.Errorf("the next read asked GitHub for the commit's pull requests %d times, want %d", asked, row.asksAgain)
			}
		})
	}
}

// TestAnOpenCutBesideAWholeHeadStoresNothing: GitHub names, at the result's commit, an open pull
// request 61 whose title credits the issue and pull request 62, open or merged, whose history stops
// at the read's deadline. 62 could change the comparison, so nothing of the answer is stored or laid,
// 61 included: a writer stores no row, releases its claim and records no answered read, a read-only
// caller writes nothing, and both answer the result not known; a recorded result's read-through
// stores no row. Once GitHub answers, the next read answers at 61 as main's read does.
func TestAnOpenCutBesideAWholeHeadStoresNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, project string
		caller        discoveryCaller
		merged        bool
	}{
		{name: "a writer", project: "SOW", caller: discoveryWriter},
		{name: "a writer beside a merged cut", project: "SOM", caller: discoveryWriter, merged: true},
		{name: "a read-only caller", project: "SOR", caller: discoveryReadOnly},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, clock := newCutHistoryRig(t, row.project)
			database := rig.stack.rig.database
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			cut := longHistory(62, unheadedCommit, 300, quietStep)
			cut.merged = row.merged
			rig.histories.add(titledPull(61, unheadedCommit, rig.issue), cut)
			rig.histories.name(unheadedCommit, 61, 62)
			rig.histories.holdComparisons(62)
			read := rig.readStopped(t, clock, row.caller, 1, nil)
			rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
			wantNoHistoryRow(t, database, 61)
			wantNoHistoryRow(t, database, 62)
			if row.caller == discoveryWriter {
				wantNothingRecordedAt(t, rig.discoveryRig, unheadedCommit)
			}
			if row.merged {
				return
			}
			rig.histories.letGo()
			read, _ = rig.read(t, row.caller, "the read once GitHub answers")
			rig.wantStands(t, read, "k1", passAtUnheaded, atPullRequest(61, unheadedCommit))
		})
	}
	t.Run("a recorded result's read-through", func(t *testing.T) {
		t.Parallel()
		rig, clock := newCutHistoryRig(t, "SOT")
		database := rig.stack.rig.database
		rig.histories.add(titledPull(61, unheadedCommit, rig.issue), longHistory(62, unheadedCommit, 300, quietStep))
		rig.histories.name(unheadedCommit, 61, 62)
		rig.histories.holdComparisons(62)
		rig.recordThrough(t, clock, nil)
		wantNoHistoryRow(t, database, 61)
		wantNoHistoryRow(t, database, 62)
	})
}

// TestAClosedCutWhereNoHeadIsAtTheCommitRecordsNoAnsweredRead: GitHub names, at the result's
// commit, an open pull request 61 whose title credits the issue and a closed, unmerged pull request
// 63, both headed past the commit, in a repository that is no fork while GitHub's pull request
// deliveries arrive, where a whole answer is held until a head names the commit. 63's history stops
// at the read's deadline: the writer stores no row of 63, releases its claim and records no answered
// read for any process.
func TestAClosedCutWhereNoHeadIsAtTheCommitRecordsNoAnsweredRead(t *testing.T) {
	t.Parallel()
	rig, clock := newCutHistoryRig(t, "SLH")
	heardPullRequestEvent(t, rig.stack.rig.database)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.histories.add(titledPull(61, pastHeadCommit, rig.issue), closedHistoryPull(63, movedFromHead))
	rig.histories.name(unheadedCommit, 61, 63)
	rig.histories.holdComparisons(63)
	rig.readStopped(t, clock, discoveryWriter, 1, nil)
	wantNoHistoryRow(t, rig.stack.rig.database, 63)
	wantNothingRecordedAt(t, rig.discoveryRig, unheadedCommit)
}

// TestACutMergedPullRequestWritesNoBranchAnswer: GitHub names a merged pull request 62 at the
// result's commit, and its history stops at the read's deadline: the writer stores no row and
// records no branch answer for its merge commit.
func TestACutMergedPullRequestWritesNoBranchAnswer(t *testing.T) {
	t.Parallel()
	rig, clock := newCutHistoryRig(t, "SMB")
	database := rig.stack.rig.database
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	pull := longHistory(62, unheadedCommit, 300, trailerAt(10, rig.issue))
	pull.merged = true
	rig.histories.add(pull)
	rig.histories.name(unheadedCommit, 62)
	rig.histories.holdComparisons(62)
	rig.readStopped(t, clock, discoveryWriter, 1, nil)
	wantNoHistoryRow(t, database, 62)
	var seeded int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from branch_commits where repo = lower($1) and sha = $2`, parityRepo, pull.mergeCommit()).Scan(&seeded); err != nil {
		t.Fatal(err)
	}
	if seeded != 0 {
		t.Errorf("the writer recorded %d branch answers of #62's merge commit, want none from a stopped history", seeded)
	}
}

// TestTheKeepPassStoresNothingOfACutHistory: a writer's read leaves while pull request 62's history
// is held at GitHub, and the history stops at the read's deadline after: the keep pass of the read
// whose request ended stores no row, releases its claim and records no answered read.
func TestTheKeepPassStoresNothingOfACutHistory(t *testing.T) {
	t.Parallel()
	rig, clock := newCutHistoryRig(t, "SKP")
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.histories.add(longHistory(62, unheadedCommit, 300, trailerAt(10, rig.issue)))
	rig.histories.name(unheadedCommit, 62)
	rig.histories.holdComparisons(62)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	response := rig.start(t, ctx, discoveryWriter)
	rig.histories.awaitHeld(t, 1)
	leave()
	passTheDeadline(t, clock)
	testwait.Receive(t, "the read whose caller left to return", response)
	awaitBackgroundWrites(t, rig.served)
	wantNoHistoryRow(t, rig.stack.rig.database, 62)
	wantNothingRecordedAt(t, rig.discoveryRig, unheadedCommit)
}

// TestACutWriterEndsTheHoldItWouldHaveEnded: while a writer's read holds pull request 62's history
// at GitHub, another process records that no pull request heads the result's commit. The history
// stops at the read's deadline: the writer stores no row of 62 but ends that hold, as its write of
// 62's head would have, so the next read asks GitHub and answers at 62.
func TestACutWriterEndsTheHoldItWouldHaveEnded(t *testing.T) {
	t.Parallel()
	rig, clock := newCutHistoryRig(t, "SHE")
	database := rig.stack.rig.database
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.histories.add(longHistory(62, unheadedCommit, 300, trailerAt(10, rig.issue)))
	rig.histories.name(unheadedCommit, 62)
	rig.histories.holdComparisons(62)
	rig.readStopped(t, clock, discoveryWriter, 1, func() {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into commit_pull_reads (repo, sha, not_before, answered, answered_whole_at)
			values ($1, $2, now() + interval '1 hour', true, clock_timestamp())`, parityRepo, unheadedCommit); err != nil {
			t.Fatalf("record another process's hold of %s: %v", unheadedCommit, err)
		}
	})
	wantNoHistoryRow(t, database, 62)
	var holds int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from commit_pull_reads where lower(repo) = lower($1) and sha = $2`, parityRepo, unheadedCommit).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if holds != 0 {
		t.Errorf("the stopped writer left %d holds of %s, want the hold its write would have ended ended", holds, unheadedCommit)
	}
	rig.histories.letGo()
	before := rig.histories.snapshot()
	read, _ := rig.read(t, discoveryWriter, "the next read")
	rig.wantStands(t, read, "k1", passAtUnheaded, atPullRequest(62, unheadedCommit))
	if asked := rig.histories.since(before)[pullsKey(parityRepo, unheadedCommit)]; asked != 1 {
		t.Errorf("the next read asked GitHub for the commit's pull requests %d times, want once", asked)
	}
}

// TestAFailedHistoryThatIsNoCutKeepsMainsAnswer: GitHub names an open pull request 62 headed past
// the result's commit whose commit list answers 500 at every try, under no stop: the writer stores
// 62's row incomplete and fails its claim, as main's read does.
func TestAFailedHistoryThatIsNoCutKeepsMainsAnswer(t *testing.T) {
	t.Parallel()
	rig := newDiagnosticsRig(t, fixtureAppPEM(t), "SNC", nil)
	rig.upload(t, parityBeforeMergeCheck)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.namesPullPast()
	rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
	read, _ := rig.read(t, discoveryWriter, "the read")
	rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
	if stored, found := readHeadRow(t, rig.stack.rig.database, 62); !found || stored.complete {
		t.Errorf("the writer stored #62 as %+v (found %t), want it stored incomplete", stored, found)
	}
	if held := rig.served.commitPulls.Held(parityRepo, unheadedCommit, rig.clock.now()); held != delivery.CommitPullFailed {
		t.Errorf("after the read %s is held %v, want a failed claim", unheadedCommit, held)
	}
}

// TestAFetchItsLifetimeBoundEndedIsTheCallersEnd: a writer's planned fetch of the result commit's
// pull requests, on its detached context, is held at GitHub past its lifetime bound (the read's
// deadline and keepFetchedBound) while the request still waits. The read stores nothing, releases
// its claim rather than failing it, records no answered read, and answers the result not known with
// the fetch's failure as its cause.
func TestAFetchItsLifetimeBoundEndedIsTheCallersEnd(t *testing.T) {
	t.Parallel()
	clock := clocktest.New(historyClockStart)
	rig := newDiagnosticsRig(t, fixtureAppPEM(t), "SLB", onTheClock(clock, 0))
	rig.upload(t, parityBeforeMergeCheck)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	arrived := make(chan struct{}, 1)
	rig.github.holds(func(_ http.ResponseWriter, r *http.Request, key string) bool {
		if key != unheadedPulls {
			return false
		}
		select {
		case arrived <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
		return true
	})
	mark := rig.logged.Len()
	response := rig.start(t, t.Context(), discoveryWriter)
	testwait.Receive(t, "the planned fetch to be held at GitHub", arrived)
	bound := historyClockStart.Add(testHistoryDeadline + keepFetchedBound)
	awaitArmedAt(t, clock, "the planned fetches' lifetime bound", bound)
	clock.Advance(testHistoryDeadline + keepFetchedBound)
	read := rig.finish(t, testwait.Receive(t, "the read", response), discoveryWriter, "the read")
	rig.github.holds(nil)
	rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
	lines := logtest.JSONLines(t, rig.logged.String()[mark:])
	wantCause(t, lines, rig.logID(t, lines), causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": unheadedCommit}, "deadline exceeded"})
	wantNothingRecordedAt(t, rig.discoveryRig, unheadedCommit)
}

func storedIssueStatus(t *testing.T, database *store.Store, issue string) string {
	t.Helper()
	var status string
	if err := database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, issue).Scan(&status); err != nil {
		t.Fatalf("read the status of %s: %v", issue, err)
	}
	return status
}

func storeMergedCloseBasis(t *testing.T, database *store.Store, issue string) {
	t.Helper()
	merge := strings.Repeat("8", 40)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
			attribution_whole_read_at, merge_commit_sha, merged_at)
		values ($1, 70, $2, 'legion/merged', 'main', 'merged', $3, '2026-10-20T00:00:00Z', '2026-10-20T00:00:00Z',
			clock_timestamp(), $4, '2026-10-19T12:00:00Z')`,
		parityRepo, strings.Repeat("7", 40), issue, merge); err != nil {
		t.Fatalf("store the merged pull request 70 of %s: %v", issue, err)
	}
	writeBranchAnswer(t, database, parityRepo, "main", merge, true)
}

// TestACloseDoesNotCloseOnACutHistory: the issue holds a merged pull request 70, so a close reads its
// checks. Pull request 61 is stored at an earlier head, credited to the issue by a whole read. GitHub
// names it at k1's pass commit, pushed there, its body mentioning the issue below a commit trailer's
// rank and its commits crediting another issue, and its history stops at the close read's deadline.
// A close does not close on the cut: it is refused, the issue keeps its status, and the stored row of
// 61 stays as it stood.
func TestACloseDoesNotCloseOnACutHistory(t *testing.T) {
	t.Parallel()
	rig, clock := newCutHistoryRig(t, "SXC")
	database := rig.stack.rig.database
	other := issueInRepository(t, rig.stack.rig.handler, "SXCO", parityRepo, "Other work of the repository").Key
	storeParityHead(t, database, 61, headCommit, rig.issue, storedBeforeTheCut)
	storeMergedCloseBasis(t, database, rig.issue)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	pull := longHistory(61, unheadedCommit, 300, trailerAt(10, other))
	pull.body = "Follows " + rig.issue + "."
	rig.histories.add(pull)
	rig.histories.name(unheadedCommit, 61)
	rig.histories.holdComparisons(61)
	status := storedIssueStatus(t, database, rig.issue)
	before, _ := readHeadRow(t, database, 61)
	settleAndQuiesce(t, rig.stack.rig, rig.stack.documentClock)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- dispatchRequest(t, rig.stack.rig.handler, http.MethodPost, legionStatusChangePath(rig.issue), map[string]any{"status": "done"}, "alice")
	}()
	rig.histories.awaitHeld(t, 1)
	passTheDeadline(t, clock)
	if response := testwait.Receive(t, "the close's answer", answered); response.Code == http.StatusOK {
		t.Errorf("the close answered %d %s, want it refused: a cut history is not known", response.Code, response.Body.String())
	}
	if after := storedIssueStatus(t, database, rig.issue); after != status {
		t.Errorf("the close left %s %q, want it %q", rig.issue, after, status)
	}
	wantHeadRowAsItStood(t, database, 61, before)
}

// TestAnIncompleteRowCreditingNobodyIsUnattributed: pull request 62's row at k1's pass commit is
// stored incomplete and credits nobody, as an intake whose history read failed leaves it. A writer's
// and a read-only caller's read of the issue count it unattributed and ask GitHub for the commit's
// pull requests.
func TestAnIncompleteRowCreditingNobodyIsUnattributed(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "RNB", nil)
		rig.upload(t, parityBeforeMergeCheck)
		storeUnattributedHead(t, rig.stack.rig.database, 62, unheadedCommit)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.github.answer(unheadedPulls, discoveryAnswered("[]"))
		_, asked := rig.read(t, caller, "the read")
		wantAsked(t, asked, unheadedPulls, 1)
	})
}
