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
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func closeLinkedSharedRig(t *testing.T, title string, results closeLinkedResults, answer func(base, head string) (int, string), routes ...gitHubRoute) (closeRig, func() int) {
	t.Helper()
	options, counter := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true, closeTools: true}, nil, "main", answer, routes...)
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

func closeUnreadLinkedMergeRig(mode string, results closeLinkedResults) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		var reads atomic.Int64
		pull := strings.TrimSuffix(strings.TrimPrefix(closeMergedPull(closeTools, 70, "Tools work", "legion/tools",
			closeLinkedToolsHead, closeLinkedToolsMerge, "2026-11-20T12:00:00Z"), "["), "]")
		rig, _ := closeLinkedSharedRig(t, "A linked result whose merge commit storage lacks", results,
			closeCompareAnswers(map[[2]string]int{{"main", closeLinkedShared}: http.StatusOK}),
			gitHubRoute{pattern: "GET /repos/{owner}/{repo}/pulls/{number}", handler: func(w http.ResponseWriter, r *http.Request) {
				if r.PathValue("owner")+"/"+r.PathValue("repo") != closeTools || r.PathValue("number") != "70" {
					w.WriteHeader(http.StatusNotFound)
					fmt.Fprint(w, `{"message":"Not Found"}`)
					return
				}
				reads.Add(1)
				fmt.Fprint(w, pull)
			}},
			closeCommitList)
		writeBranchAnswer(t, rig.database, closeTools, "main", closeLinkedShared, results == closeLinkedPassAlone)
		closeHolds(t, rig.database, closeTools, closeLinkedShared, closeLinkedToolsMerge, true)
		rig.expectEvery(t, model.PassStandsYes)
		seedExec(t, rig.database, "the linked merge's commit is unread in storage", `
			update pull_request_heads set merge_commit_sha = default, event_at = null
			where repo = $1 and number = 70
		`, closeTools)
		if mode == "store_fails" {
			refuseHeadWrites(t, rig.database, 70)
		} else if mode == "rejected" {
			seedExec(t, rig.database, "reject the linked merge write without a database error", `
				create function reject_close_linked_merge() returns trigger language plpgsql as $$
				begin
					return null;
				end $$`)
			seedExec(t, rig.database, "install the non-applying linked merge write", `
				create trigger reject_close_linked_merge before insert or update on pull_request_heads
				for each row when (new.number = 70) execute function reject_close_linked_merge()`)
		}
		if results == closeLinkedPassAlone {
			ctx := store.WithoutBeforeCommit(withCloseRequest(t.Context(), rig.issue))
			live, reader, err := rig.served.discoverIssueChecksView(ctx, rig.issue, noCommitNamed, true, nil, nil, resultsView{closeChecks: true})
			if err != nil {
				t.Fatal(err)
			}
			if got := checkOf(t, issueResults{Checks: live.Checks}, "k1").PassStands.Answer; got != model.PassStandsYes {
				t.Fatalf("the live linked merge premise answers %s, want yes", got)
			}
			read := &closeCheckRead{copies: closeCopiesOf(reader)}
			read.run, err = rig.served.closeRunOf(ctx, reader)
			if err != nil {
				t.Fatal(err)
			}
			view, err := rig.served.captureCloseView(ctx, rig.database.Pool, rig.issue, read, read.run.queries(nil, read.copies))
			if err != nil {
				t.Fatal(err)
			}
			stored, err := rig.served.decideFromStorage(ctx, rig.issue, read, view, false, read.remote(ctx), nil)
			if err != nil {
				t.Fatal(err)
			}
			if stored.passes() && !stored.misses.any() {
				t.Fatalf("storage already passes the linked-only check before its merge fill: %+v", stored)
			}
		}
		before := reads.Load()
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if mode != "stored" {
				if got := countRows(t, rig.database, `
					select count(*) from pull_request_heads
					where repo = $1 and number = 70 and coalesce(merge_commit_sha, '') = ''
				`, closeTools); got != 1 {
					t.Errorf("the close on the %s replaced the unread merge of %s#70", path, closeTools)
				}
			}
			if path == closeByDryRun {
				return
			}
			if mode == "stored" {
				if got := countRows(t, rig.database, `
					select count(*) from pull_request_heads
					where repo = $1 and number = 70 and merge_commit_sha = $2
				`, closeTools, closeLinkedToolsMerge); got != 1 {
					t.Errorf("the close on the %s left %d stored merges for %s#70 at %s, want one", path, got, closeTools, closeLinkedToolsMerge)
				}
			}
			if got := reads.Load() - before; got != 1 {
				t.Errorf("the close on the %s read %s#70 from GitHub %d times, want once", path, closeTools, got)
			}
		}
		return rig
	}
}

func TestACloseWhoseMergeRefreshFailsToStoreKeepsTheMergeMissing(t *testing.T) {
	t.Parallel()
	runCloseCases(t, []closeCase{
		{name: "store_fails_unused", want: onEveryPath(closeTaken.atOnce()),
			build: closeUnreadLinkedMergeRig("store_fails", closeOwnPassNewest)},
		{name: "rejected_unused", want: onEveryPath(closeTaken.atOnce()),
			build: closeUnreadLinkedMergeRig("rejected", closeOwnPassNewest)},
		{name: "store_fails_needed", want: byPath(closeChanged.inEveryAttempt(), closeChanged.inEveryAttempt(), closeTaken),
			build: closeUnreadLinkedMergeRig("store_fails", closeLinkedPassAlone)},
		{name: "rejected_needed", want: byPath(closeChanged.inEveryAttempt(), closeChanged.inEveryAttempt(), closeTaken),
			build: closeUnreadLinkedMergeRig("rejected", closeLinkedPassAlone)},
		{name: "stored_unused", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(3), closeTaken), build: closeUnreadLinkedMergeRig("stored", closeOwnPassNewest)},
		{name: "stored_needed", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(3), closeTaken), build: closeUnreadLinkedMergeRig("stored", closeLinkedPassAlone)},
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

func TestAnEarlierListenerRecordErrorHidesNoLaterMiss(t *testing.T) {
	t.Parallel()
	const head = "4b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
	for _, row := range []struct {
		name      string
		otherPass bool
	}{
		{name: "actions_only"},
		{name: "another_app_passes", otherPass: true},
	} {
		for _, path := range closeRequestPaths {
			t.Run(row.name+"/"+path.name, func(t *testing.T) {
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
				listed := []map[string]any{completedRun(20, ciCheckRun, "success")}
				if row.otherPass {
					otherRun := completedRun(21, ciCheckRun, "success")
					otherRun["app"] = map[string]any{"id": 57789, "slug": "another-app"}
					listed = append(listed, otherRun)
					recordListenerCIRuns(t, runs.record, closeCheckRepo, 12, head, listed)
					storeCIChecksMap(t, database, closeCheckRepo, ciMapCommit, nil, map[string]int64{ciCheckRun: 57789}, nil)
				}
				runs.set(head, listed...)
				foldListenerCIWorkflowRun(t, runs.record, closeCheckRepo, 12, head, ciWorkflowRun{
					suite: 20, path: ciWorkflowPath, event: "workflow_dispatch", runID: 20, attempt: 1, startedAt: ciSuiteStartedAt,
				})
				read := readResults(t, handler, issue)
				stands := checkOf(t, read, "k1").PassStands
				if row.otherPass {
					if stands.Answer != model.PassStandsYes {
						t.Fatalf("before the close k1 stands %+v, want App 57789's pass beside Actions", stands)
					}
				} else if stands.Answer == model.PassStandsYes {
					t.Fatalf("before the close k1 stands %+v, want no pass from a workflow_dispatch run", stands)
				}
				if row.otherPass {
					check := checkOf(t, read, "k1")
					if check.CI == nil || check.CI.Result != "ci-run:21" || len(check.Results) != 1 ||
						check.Results[0].Actor.ID != "another-app" {
						t.Fatalf("before the close k1 reads CI %+v with results %+v, want App 57789's run 21", check.CI, check.Results)
					}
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

				before := runs.reads(head)
				answer := closeRequestClose(t, handler, issue, path.statusChange)
				if row.otherPass {
					requireTaken(t, "close with App 57789's passing alternative", answer, http.StatusOK)
					closeCheckStatus(t, database, issue, "done", true)
				} else {
					closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k1 (no")
				}
				if records.armed.Load() {
					t.Error("#11's record never failed to read")
				}
				if got := reads.Load(); got < 2 || confirmations.Load() < 2 {
					t.Errorf("the close read %d times and confirmed %d times, want a read again after the stored run missed #12's record", got, confirmations.Load())
				}
				if got := runs.reads(head) - before; got != 1 {
					t.Errorf("the close listed %s@%s %d times, want once across its rereads", closeCheckRepo, head, got)
				}
			})
		}
	}
}

func closeLinkedLandingsRig(landings int, stored bool) func(t *testing.T, path closePath) closeRig {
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
			if stored {
				writeBranchAnswer(t, rig.database, linked[n], "main", sideMerge(n), true)
				writeBranchAnswer(t, rig.database, linked[n], "main", landingMerge(n), true)
				closeHolds(t, rig.database, linked[n], sideMerge(n), landingMerge(n), true)
			}
		})
		taken := rig.readsYesAfterATakenClose().check
		rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
			taken(t, path, answer)
			if !stored && path != closeByDryRun && int(landed.Load()) != landings {
				t.Errorf("the close on the %s reached %d landings, want %d", path, landed.Load(), landings)
			}
		}
		return rig
	}
}

func TestLinkedLandingsAtEachConfirmationEndInARetryOnlyWhileTheyRace(t *testing.T) {
	t.Parallel()
	runCloseCases(t, []closeCase{
		{name: "three_landings", want: byPath(closeChanged.inEveryAttempt(), closeTaken.confirmedIn(5), closeTaken), build: closeLinkedLandingsRig(3, false)},
		{name: "one_landing", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(3), closeTaken), build: closeLinkedLandingsRig(1, false)},
	})
}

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
	stored := func(remote closeRemote) *viewFacts {
		view := &closeView{closeStatement: closeStatement{snapshot: delivery.CloseSnapshot{Stored: facts}}, asked: asked}
		return view.factsOf(issue, false, false, &remote, nil, now)
	}
	refreshed := func(outcome mergeOutcome) closeRemote {
		request := &closeRequest{closeAnswers: &closeAnswers{merges: map[mergeRow]mergeRefresh{
			mergeRowOf(closeCheckRepo, 1): {outcome: outcome},
		}}}
		settled, unstored := request.mergeOutcomes()
		return closeRemote{refreshed: settled, unstoredMerges: unstored}
	}
	ctx := t.Context()
	for _, row := range []struct {
		name     string
		remote   closeRemote
		answer   func(f *viewFacts) string
		want     string
		misses   int
		unstored int
	}{
		{"an expired branch answer the request learned nothing of", closeRemote{},
			func(f *viewFacts) string { return f.OnBranch(ctx, closeCheckRepo, branch, "expired").String() }, delivery.BranchUnknown.String(), 1, 0},
		{"an expired branch answer whose fill failed", closeRemote{failedBranches: map[[3]string]delivery.BranchAnswer{{repo, branch, "expired"}: delivery.BranchUnknown}},
			func(f *viewFacts) string { return f.OnBranch(ctx, closeCheckRepo, branch, "expired").String() }, delivery.BranchUnknown.String(), 0, 0},
		{"a fresh branch answer beside a failed lookup", closeRemote{failedBranches: map[[3]string]delivery.BranchAnswer{{repo, branch, "fresh"}: delivery.BranchUnknown}},
			func(f *viewFacts) string { return f.OnBranch(ctx, closeCheckRepo, branch, "fresh").String() }, delivery.BranchDoesNotCarry.String(), 0, 0},
		{"a stored ancestry answer beside a failed ask", closeRemote{holds: map[[3]string]delivery.HoldAnswer{{repo, "stored", merge}: delivery.HoldUnknown}},
			func(f *viewFacts) string { return f.Holds(ctx, closeCheckRepo, "stored", merge).String() }, delivery.Holds.String(), 0, 0},
		{"a lacking ancestry answer the request failed to ask", closeRemote{holds: map[[3]string]delivery.HoldAnswer{{repo, "lacking", merge}: delivery.HoldUnknown}},
			func(f *viewFacts) string { return f.Holds(ctx, closeCheckRepo, "lacking", merge).String() }, delivery.HoldUnknown.String(), 0, 0},
		{"a lacking ancestry answer the request never asked", closeRemote{},
			func(f *viewFacts) string { return f.Holds(ctx, closeCheckRepo, "lacking", merge).String() }, delivery.HoldUnknown.String(), 1, 0},
		{"a fixed ancestry answer held by the storage-only decision", closeRemote{storageOnly: true,
			holds: map[[3]string]delivery.HoldAnswer{{repo, "lacking", merge}: delivery.Holds}},
			func(f *viewFacts) string { return f.Holds(ctx, closeCheckRepo, "lacking", merge).String() }, delivery.Holds.String(), 0, 0},
		{"a stored ancestry answer beside a contrary held answer", closeRemote{storageOnly: true,
			holds: map[[3]string]delivery.HoldAnswer{{repo, "stored", merge}: delivery.DoesNotHold}},
			func(f *viewFacts) string { return f.Holds(ctx, closeCheckRepo, "stored", merge).String() }, delivery.Holds.String(), 0, 0},
		{"an observed ancestry row vanished", closeRemote{storageOnly: true,
			holdRows: map[[3]string]delivery.HoldAnswer{{repo, "lacking", merge}: delivery.Holds},
			holds:    map[[3]string]delivery.HoldAnswer{{repo, "lacking", merge}: delivery.Holds}},
			func(f *viewFacts) string { return f.Holds(ctx, closeCheckRepo, "lacking", merge).String() }, delivery.HoldUnknown.String(), 1, 0},
		{"an observed ancestry row changed", closeRemote{storageOnly: true,
			holdRows: map[[3]string]delivery.HoldAnswer{{repo, "stored", merge}: delivery.DoesNotHold},
			holds:    map[[3]string]delivery.HoldAnswer{{repo, "stored", merge}: delivery.Holds}},
			func(f *viewFacts) string { return f.Holds(ctx, closeCheckRepo, "stored", merge).String() }, delivery.HoldUnknown.String(), 1, 0},
		{"a merged row with no merge commit the request never refreshed", closeRemote{},
			func(f *viewFacts) string {
				learned, _ := f.MergedPull(ctx, closeCheckRepo, 1)
				return learned.pull.MergeCommitSHA
			}, "", 1, 0},
		{"a merged row whose lookup failed", refreshed(mergeLookupFailed),
			func(f *viewFacts) string {
				learned, _ := f.MergedPull(ctx, closeCheckRepo, 1)
				return learned.pull.MergeCommitSHA
			}, "", 0, 0},
		{"a merged row whose answer failed to store", refreshed(mergeUnstored),
			func(f *viewFacts) string {
				learned, _ := f.MergedPull(ctx, closeCheckRepo, 1)
				return learned.pull.MergeCommitSHA
			}, "", 0, 1},
		{"a merged row whose refresh applied", refreshed(mergeStored),
			func(f *viewFacts) string {
				learned, _ := f.MergedPull(ctx, closeCheckRepo, 1)
				return learned.pull.MergeCommitSHA
			}, "", 0, 0},
		{"a whole merged row", closeRemote{},
			func(f *viewFacts) string {
				learned, _ := f.MergedPull(ctx, closeCheckRepo, 2)
				return learned.pull.MergeCommitSHA
			}, merge, 0, 0},
		{"a merged row with no merge commit in the view a write proposes", closeRemote{},
			func(f *viewFacts) string {
				f.proposed = true
				learned, _ := f.MergedPull(ctx, closeCheckRepo, 1)
				return learned.pull.MergeCommitSHA
			}, "", 1, 0},
	} {
		f := stored(row.remote)
		got := row.answer(f)
		missed := len(f.misses.branches) + len(f.misses.holds) + len(f.misses.merged) + f.misses.keys.size()
		unstored := len(f.unstored.branches) + len(f.unstored.holds) + len(f.unstored.merged) + f.unstored.keys.size()
		if got != row.want || missed != row.misses || unstored != row.unstored {
			t.Errorf("%s: answered %q with %d strict misses (%+v) and %d unstored misses (%+v), want %q with %d strict and %d unstored",
				row.name, got, missed, f.misses, unstored, f.unstored, row.want, row.misses, row.unstored)
		}
	}
}
