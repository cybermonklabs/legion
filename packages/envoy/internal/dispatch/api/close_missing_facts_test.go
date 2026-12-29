package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	closeLinkedOwnHead    = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
	closeLinkedOwnMerge   = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
	closeLinkedToolsHead  = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
	closeLinkedToolsMerge = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
	closeLinkedShared     = "c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9"
)

type closeLinkedResults int

const (
	closeOwnPassNewest closeLinkedResults = iota
	closeLinkedFailNewest
	closeLinkedPassAlone
)

func closeLinkedSharedRig(t *testing.T, title string, results closeLinkedResults, answer func(base, head string) (int, string)) (closeRig, func() int) {
	t.Helper()
	options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true, closeTools: true}, nil, "main", answer)
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	askedHold := func() int {
		asked := 0
		for _, request := range counter.Requests() {
			if strings.HasSuffix(request.Path, "/compare/"+closeLinkedShared+"..."+closeLinkedToolsMerge) {
				asked++
			}
		}
		return asked
	}
	rig.open(t, title, ciCheckBlock("k1", ciCheckOrdinary+` when="after_merge"`))
	writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, closeLinkedOwnHead, rig.issue, "main", closeLinkedOwnMerge)
	writeKnownMergeOnBase(t, rig.database, closeTools, 70, closeLinkedToolsHead, "", "main", closeLinkedToolsMerge)
	linkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70")
	switch results {
	case closeOwnPassNewest:
		rig.record(t, "k1", "fail", closeLinkedShared, closeTools)
		rig.record(t, "k1", "pass", closeLinkedShared, closeCheckRepo)
	case closeLinkedFailNewest:
		rig.record(t, "k1", "pass", closeLinkedShared, closeCheckRepo)
		rig.record(t, "k1", "fail", closeLinkedShared, closeTools)
	case closeLinkedPassAlone:
		rig.record(t, "k1", "pass", closeLinkedShared, closeTools)
	}
	writeBranchAnswer(t, rig.database, closeCheckRepo, "main", closeLinkedShared, true)
	closeHolds(t, rig.database, closeCheckRepo, closeLinkedShared, closeLinkedOwnMerge, true)
	return rig, askedHold
}

func closeCompareAnswers(answers map[[2]string]int) func(base, head string) (int, string) {
	return func(base, head string) (int, string) {
		switch status := answers[[2]string{base, head}]; status {
		case 0:
			return http.StatusOK, "diverged"
		case http.StatusOK:
			return http.StatusOK, "behind"
		default:
			return status, ""
		}
	}
}

func (rig closeRig) ageLinkedNegativeBranchAnswer(t *testing.T) {
	t.Helper()
	tag, err := rig.database.Pool.Exec(context.Background(), `
		update branch_commits set checked_at = now() - interval '6 minutes'
		where repo = lower($1) and branch = 'main' and sha = $2 and not on_branch
	`, closeTools, closeLinkedShared)
	if err != nil || tag.RowsAffected() != 1 {
		t.Errorf("age the linked repository's negative branch answer: %v, %d rows", err, tag.RowsAffected())
	}
}

func (rig closeRig) readsYesAfterATakenClose() closeRig {
	rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
		if answer.Code != http.StatusOK || path == closeByDryRun {
			return
		}
		for _, check := range readResults(t, rig.handler, rig.issue).Checks {
			if check.PassStands.Answer != model.PassStandsYes {
				t.Errorf("the close on the %s answered 200, and a read right after answers %s %s/%s",
					path, check.BlockID, check.PassStands.Answer, check.PassStands.Reason)
			}
		}
	}
	return rig
}

func closeExpiredBranchRowRig(storedHold, aged bool, answer func(base, head string) (int, string), results closeLinkedResults) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		rig, _ := closeLinkedSharedRig(t, "A linked repository's negative branch answer expires after the read", results, answer)
		writeBranchAnswer(t, rig.database, closeTools, "main", closeLinkedShared, false)
		if storedHold {
			closeHolds(t, rig.database, closeTools, closeLinkedShared, closeLinkedToolsMerge, true)
		}
		rig.expectEvery(t, model.PassStandsYes)
		if aged {
			rig.atFirstConfirmation(func() { rig.ageLinkedNegativeBranchAnswer(t) })
		}
		return rig.readsYesAfterATakenClose()
	}
}

func runCloseCases(t *testing.T, cases []closeCase) {
	t.Helper()
	for _, c := range cases {
		for _, path := range closePaths {
			want, held := c.want[path]
			if !held {
				continue
			}
			t.Run(c.name+"/"+string(path), func(t *testing.T) {
				t.Parallel()
				runCloseCase(t, c, path, want)
			})
		}
	}
}

// A negative branch answer of a linked repository that expires between the close's read and its
// confirmation is a fact the stored decision lacks: the confirmation does not take the stored yes
// over it, the close reads again, asks GitHub, which finds the shared commit on main, and
// refuses as main does. Left fresh, the answer stands and the close is taken.
func TestACloseFillsABranchAnswerThatExpiredAfterItsRead(t *testing.T) {
	t.Parallel()
	behind := func(storedHold bool) func(base, head string) (int, string) {
		answers := map[[2]string]int{{"main", closeLinkedShared}: http.StatusOK}
		if !storedHold {
			answers[[2]string{closeLinkedShared, closeLinkedToolsMerge}] = http.StatusOK
		}
		return closeCompareAnswers(answers)
	}
	refused := closeNotPassing("k1 (unknown, pass_and_fail)").confirmedIn(2)
	var cases []closeCase
	for _, storedHold := range []bool{true, false} {
		name := "hold_stored"
		if !storedHold {
			name = "hold_unstored"
		}
		cases = append(cases,
			closeCase{name: name + "/aged", want: byPath(refused, refused, closeTaken),
				build: closeExpiredBranchRowRig(storedHold, true, behind(storedHold), closeOwnPassNewest)},
			closeCase{name: name + "/fresh", want: onEveryPath(closeTaken.atOnce()),
				build: closeExpiredBranchRowRig(storedHold, false, behind(storedHold), closeOwnPassNewest)})
	}
	runCloseCases(t, cases)
}

// Where the GitHub comparison that would fill the expired answer fails on every ask, the stored
// decision takes the failed answer the close's read took, so the close gives main's answer: a
// verdict the not-known commit does not decide closes, and one it decides refuses as unreadable.
func TestACloseWhoseFillFailsTakesTheFailedAnswerAsItsRead(t *testing.T) {
	t.Parallel()
	failing := closeCompareAnswers(map[[2]string]int{{"main", closeLinkedShared}: http.StatusBadGateway})
	unreadable := closeUnreadable("k1 (unknown, read_failed)").confirmedIn(2)
	runCloseCases(t, []closeCase{
		{name: "the_verdict_skips_it", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(3), closeTaken),
			build: closeExpiredBranchRowRig(true, true, failing, closeOwnPassNewest)},
		{name: "the_verdict_uses_it", want: byPath(unreadable, unreadable, closeTaken),
			build: closeExpiredBranchRowRig(true, true, failing, closeLinkedFailNewest)},
	})
}

func closeStoredAncestryRig(results closeLinkedResults) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		rig, askedHold := closeLinkedSharedRig(t, "Another reader stores the ancestry GitHub failed to answer", results, closeCompareAnswers(map[[2]string]int{
			{"main", closeLinkedShared}:                http.StatusOK,
			{closeLinkedShared, closeLinkedToolsMerge}: http.StatusBadGateway,
		}))
		writeBranchAnswer(t, rig.database, closeTools, "main", closeLinkedShared, true)
		before := map[string]string{"k1": model.PassStandsYes}
		if results == closeLinkedPassAlone {
			before["k1"] = model.PassStandsUnknown
		}
		rig.expect(t, before)
		asked := askedHold()
		rig.atFirstConfirmation(func() { closeHolds(t, rig.database, closeTools, closeLinkedShared, closeLinkedToolsMerge, true) })
		taken := rig.readsYesAfterATakenClose().check
		rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
			if got := askedHold() - asked; got != 1 {
				t.Errorf("the close on the %s asked GitHub whether %s holds %s %d times, want once", path, closeLinkedShared, closeLinkedToolsMerge, got)
			}
			taken(t, path, answer)
		}
		return rig
	}
}

// A GitHub ancestry answer that failed in the close's read stays the request's one answer, but an
// answer storage holds decides before it, in the stored decision and in each read again: where
// another reader stores the pair before the close confirms, the linked failure is placed and the
// close refuses, and a linked pass alone is placed and the close is taken.
func TestAStoredAncestryAnswerDecidesBeforeAFailedAskOfTheSameRequest(t *testing.T) {
	t.Parallel()
	refused := closeNotPassing("k1 (unknown, pass_and_fail)").confirmedIn(2)
	runCloseCases(t, []closeCase{
		{name: "a_linked_failure", want: byPath(refused, refused, closeTaken), build: closeStoredAncestryRig(closeOwnPassNewest)},
		{name: "a_linked_pass_alone", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(4), closeUnreadable("k1 (unknown, read_failed)")),
			build: closeStoredAncestryRig(closeLinkedPassAlone)},
	})
}

type closeFailingRecords struct {
	delivery.CIRecords
	number string
	armed  atomic.Bool
}

func (r *closeFailingRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	if number == r.number && r.armed.CompareAndSwap(true, false) {
		return cistore.State{}, false, errors.New("the listener's bucket did not answer")
	}
	return r.CIRecords.Head(ctx, owner, repo, number, sha)
}

// A listener record the stored run misses counts though an earlier pull request's record at the
// same head failed to read first: #11's first lookup fails and #11 comes first at the merged head
// H, #12 belongs to another issue while the close reads and is back before it confirms, and only
// #12's record holds the workflow_dispatch run that leaves go-test unproved. The close reads again
// and refuses, as it does with #12 first.
func TestAnEarlierListenerRecordErrorHidesNoLaterMiss(t *testing.T) {
	t.Parallel()
	const head = "4b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			runs := newCheckRunsFake()
			runs.record = newListenerCIRig(t)
			handler, database, served := closeCheckRunsServed(t, runs.serve, runs.record)
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "An earlier record error beside a later miss").Key
			other := createOutcomeIssue(t, handler, "CLOSE", "The issue #12 belongs to while the close reads")
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", ciCheckKept))
			writeHead(t, database, closeCheckRepo, 11, head, "merged", issue)
			writeHead(t, database, closeCheckRepo, 12, head, "merged", issue)
			seedExec(t, database, "#11 comes first at the head", `
				update pull_request_heads set checked_at = now() - interval '1 hour', event_at = now() - interval '1 hour'
				where repo = $1 and number = 12
			`, closeCheckRepo)
			runs.set(head, completedRun(20, ciCheckRun, "success"))
			foldListenerCIWorkflowRun(t, runs.record, closeCheckRepo, 12, head, ciWorkflowRun{
				suite: 20, path: ciWorkflowPath, event: "workflow_dispatch", runID: 20, attempt: 1, startedAt: ciSuiteStartedAt,
			})
			read := readResults(t, handler, issue)
			if stands := checkOf(t, read, "k1").PassStands; stands.Answer == model.PassStandsYes {
				t.Fatalf("before the close k1 stands %+v, want no pass from a workflow_dispatch run", stands)
			}
			records := &closeFailingRecords{CIRecords: served.deps.CIRecords, number: "11"}
			records.armed.Store(true)
			served.deps.CIRecords = records
			move := func(to string) {
				seedExec(t, database, "credit #12 to "+to, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`,
					closeCheckRepo, 12, to)
			}
			var reads, confirmations atomic.Int64
			served.deps.Docs = closeRequestDocs{API: served.deps.Docs, read: func(artifact string) {
				if artifact == read.VerificationArtifactID && reads.Add(1) == 1 {
					move(other)
				}
			}}
			served.closeConfirming = func(context.Context, string) func() {
				if confirmations.Add(1) == 1 {
					move(issue)
				}
				return nil
			}

			closeCheckRefusal(t, closeRequestClose(t, handler, issue, path.statusChange), http.StatusConflict, closeCheckNotPassing, "k1 (no")
			if records.armed.Load() {
				t.Error("#11's record never failed to read")
			}
			if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
				t.Errorf("the close read %d times and confirmed %d times, want a read again after the stored run missed #12's record", got, confirmations.Load())
			}
		})
	}
}

func closeLinkedLandingsRig(landings int) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			ownHead  = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
			ownMerge = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
			side     = "side/work"
		)
		linked := []string{closeTools, closeGadgets, closeHidden}
		sideHead := func(n int) string { return fmt.Sprintf("b3%038x", n) }
		sideMerge := func(n int) string { return fmt.Sprintf("b4%038x", n) }
		landingMerge := func(n int) string { return fmt.Sprintf("b5%038x", n) }
		repos := map[string]bool{closeCheckRepo: true}
		for _, repo := range linked {
			repos[repo] = true
		}
		rig := closeCompareRig(t, repos, func(base, head string) (int, string) {
			if base == "main" && (head == ownMerge || strings.HasPrefix(head, "b4")) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
		rig.open(t, "Linked side merges land on main while the close confirms", ciCheckBlock("k1", ciCheckOrdinary+` when="after_merge"`))
		writeKnownMergeOnBase(t, rig.database, closeCheckRepo, 12, ownHead, rig.issue, "main", ownMerge)
		rig.record(t, "k1", "pass", ownMerge, closeCheckRepo)
		var urls []string
		for n, repo := range linked {
			writeKnownMergeOnBase(t, rig.database, repo, 70+n, sideHead(n), "", side, sideMerge(n))
			urls = append(urls, fmt.Sprintf("https://github.com/%s/pull/%d", repo, 70+n))
		}
		linkPullRequests(t, rig.handler, rig.issue, urls...)
		for n, repo := range linked {
			rig.record(t, "k1", "pass", sideMerge(n), repo)
		}
		rig.expectEvery(t, model.PassStandsYes)
		var landed atomic.Int32
		rig.eachConfirmation(func(int) {
			if int(landed.Load()) >= landings {
				return
			}
			n := int(landed.Add(1)) - 1
			writeKnownMergeOnBase(t, rig.database, linked[n], 200+n, sideMerge(n), "", "main", landingMerge(n))
			seedExec(t, rig.database, "the landing comes from the side branch", `
				update pull_request_heads set head_ref = $3 where repo = $1 and number = $2
			`, linked[n], 200+n, side)
		})
		taken := rig.readsYesAfterATakenClose().check
		rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
			taken(t, path, answer)
			if path != closeByDryRun && int(landed.Load()) != landings {
				t.Errorf("the close on the %s reached %d landings, want %d", path, landed.Load(), landings)
			}
		}
		return rig
	}
}

// Side merges of linked repositories that land on main with an equal head, one at each of the
// close's confirmations, each leave the stored decision a branch answer it never read: the close
// fills it and confirms again. A landing at each of three confirmations keeps the PATCH stale in all
// three of its windows, a retry during a race, while the status change closes in its fourth; a
// single landing closes both after one read again.
func TestLinkedLandingsAtEachConfirmationEndInARetryOnlyWhileTheyRace(t *testing.T) {
	t.Parallel()
	runCloseCases(t, []closeCase{
		{name: "three_landings", want: byPath(closeChanged.inEveryAttempt(), closeTaken.confirmedIn(5), closeTaken), build: closeLinkedLandingsRig(3)},
		{name: "one_landing", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(3), closeTaken), build: closeLinkedLandingsRig(1)},
	})
}

// The stored decision answers a fact storage lacks from what the close request learned of it,
// with storage's own answer first, and misses the fact where the request learned nothing of it: a
// branch answer that expired, with no answer the close's fill took, an ancestry pair storage
// lacks, with no ask of the request, and a merged pull request whose row lacks a fact, which the
// request never refreshed. A failed answer the request took is its answer, not a miss, and the
// view a write proposes reads a merged pull request from storage alone, as no close discovers
// what an unsaved link names.
func TestAStoredDecisionTakesWhatItsRequestLearnedAndMissesTheRest(t *testing.T) {
	t.Parallel()
	const issue, branch, merge = "CLOSE-1", "main", "m1"
	now := time.Now()
	expired := now.Add(-2 * delivery.BranchCommitStaleAfter)
	holds, off := true, false
	repo := strings.ToLower(closeCheckRepo)
	facts := delivery.CloseFacts{
		Branches: []delivery.CloseBranchFact{
			{Repo: closeCheckRepo, Branch: branch, Commit: "expired", OnBranch: &off, CheckedAt: &expired},
			{Repo: closeCheckRepo, Branch: branch, Commit: "fresh", OnBranch: &off, CheckedAt: &now},
		},
		Holds: []delivery.CloseHoldFact{
			{Repo: closeCheckRepo, Commit: "stored", Merge: merge, Holds: &holds},
			{Repo: closeCheckRepo, Commit: "lacking", Merge: merge},
		},
		Merged: []delivery.MergedPullRequest{
			{Repo: closeCheckRepo, Number: 1, BaseRef: branch},
			{Repo: closeCheckRepo, Number: 2, BaseRef: branch, MergeCommitSHA: merge, MergedAt: &now},
		},
	}
	var asked closeKeySet
	asked.merge(closeCheckRepo, 1)
	asked.merge(closeCheckRepo, 2)
	stored := func(copies closeCopies) *storedFacts {
		if copies.request == nil {
			copies.request = &closeRequest{closeAnswers: &closeAnswers{}}
		}
		return newStoredFacts(issue, facts, asked, &copies, now)
	}
	ctx := t.Context()
	for _, row := range []struct {
		name   string
		copies closeCopies
		answer func(f *storedFacts) string
		want   string
		misses int
	}{
		{"an expired branch answer the request learned nothing of", closeCopies{},
			func(f *storedFacts) string { return f.OnBranch(ctx, closeCheckRepo, branch, "expired").String() }, delivery.BranchUnknown.String(), 1},
		{"an expired branch answer whose fill failed", closeCopies{branches: map[[3]string]delivery.BranchAnswer{{repo, branch, "expired"}: delivery.BranchUnknown}},
			func(f *storedFacts) string { return f.OnBranch(ctx, closeCheckRepo, branch, "expired").String() }, delivery.BranchUnknown.String(), 0},
		{"an expired branch answer the fill learned", closeCopies{branches: map[[3]string]delivery.BranchAnswer{{repo, branch, "expired"}: delivery.BranchCarries}},
			func(f *storedFacts) string { return f.OnBranch(ctx, closeCheckRepo, branch, "expired").String() }, delivery.BranchCarries.String(), 0},
		{"a fresh branch answer beside another the fill learned", closeCopies{branches: map[[3]string]delivery.BranchAnswer{{repo, branch, "fresh"}: delivery.BranchCarries}},
			func(f *storedFacts) string { return f.OnBranch(ctx, closeCheckRepo, branch, "fresh").String() }, delivery.BranchDoesNotCarry.String(), 0},
		{"a stored ancestry answer beside a failed ask", closeCopies{holds: map[[3]string]delivery.HoldAnswer{{repo, "stored", merge}: delivery.HoldUnknown}},
			func(f *storedFacts) string { return f.Holds(ctx, closeCheckRepo, "stored", merge).String() }, delivery.Holds.String(), 0},
		{"a lacking ancestry answer the request failed to ask", closeCopies{holds: map[[3]string]delivery.HoldAnswer{{repo, "lacking", merge}: delivery.HoldUnknown}},
			func(f *storedFacts) string { return f.Holds(ctx, closeCheckRepo, "lacking", merge).String() }, delivery.HoldUnknown.String(), 0},
		{"a lacking ancestry answer the request never asked", closeCopies{},
			func(f *storedFacts) string { return f.Holds(ctx, closeCheckRepo, "lacking", merge).String() }, delivery.HoldUnknown.String(), 1},
		{"a merged row with no merge commit the request never refreshed", closeCopies{},
			func(f *storedFacts) string {
				learned, _ := f.MergedPull(ctx, closeCheckRepo, 1)
				return learned.pull.MergeCommitSHA
			}, "", 1},
		{"a merged row with no merge commit the request refreshed",
			closeCopies{request: &closeRequest{closeAnswers: &closeAnswers{refreshed: map[mergeRow]bool{mergeRowOf(closeCheckRepo, 1): true}}}},
			func(f *storedFacts) string {
				learned, _ := f.MergedPull(ctx, closeCheckRepo, 1)
				return learned.pull.MergeCommitSHA
			}, "", 0},
		{"a whole merged row", closeCopies{},
			func(f *storedFacts) string {
				learned, _ := f.MergedPull(ctx, closeCheckRepo, 2)
				return learned.pull.MergeCommitSHA
			}, merge, 0},
		{"a merged row with no merge commit in the view a write proposes", closeCopies{},
			func(f *storedFacts) string {
				f.proposed = true
				learned, _ := f.MergedPull(ctx, closeCheckRepo, 1)
				return learned.pull.MergeCommitSHA
			}, "", 0},
	} {
		f := stored(row.copies)
		got := row.answer(f)
		if missed := len(f.misses.branches) + len(f.misses.holds) + len(f.misses.merged) + f.misses.keys.size(); got != row.want || missed != row.misses {
			t.Errorf("%s: answered %q with %d misses (%+v), want %q with %d", row.name, got, missed, f.misses, row.want, row.misses)
		}
	}
}
