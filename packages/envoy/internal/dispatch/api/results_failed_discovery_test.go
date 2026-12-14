package api

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// results_failed_discovery_test.go holds what a results read answers where Dispatch could not
// learn which pull requests carry a result's commit, and what it keeps of what it did learn. The
// read sends GitHub no request but the check-run read: it owes each read no stored row answers,
// and a delivery reconcile pass reads them (comparison_reads_owed). GitHub failing that pass's read
// of the commit's pull requests or of a pull request's commit messages, so that its head, at the
// commit or past it, is stored without its attribution, and Dispatch's own read of the heads it
// stores at the commit failing each leave open whether that commit heads a pull request of the
// issue. A commit the issue's own repository and a linked one share is discovered in each. So the
// result is not known, and neither is the answer of each `before_merge` check whose heads that
// discovery could have added to, while each head the check already names keeps the state its own
// results give it. The pull request the discovery missed may also be the issue's merge, so an
// `after_merge` or `default_branch` check of an issue with no known merge reads every result and
// its pass not known, keeping each basis it names, and one of an issue with a known merge reads not
// known each result of the repository whose discovery failed. A failed read of a repository itself
// leaves unknown what only that read answers, while the pass still reads the pull requests of each
// commit owed in it. A closed pull request that never merged is neither a head nor a merge, and
// leaves nothing open. A deleted fork's pull request, whose every read names no head repository, is
// attributed from every source it will have and leaves nothing open. A pass whose store of its
// answer fails leaves the commit owed and its result not known until a later pass stores it. A
// linked repository two results' rows spell in two cases is one repository: the passes ask GitHub
// for it once, for the discovery of their commit in it once and for the comparison of one of its
// branches with that commit once, as they ask once in each of two repositories for the discovery of
// a commit they share, and each result answers as a read of its own spelling alone answers it.

// The commits of the results whose pull requests a row's passes ask GitHub for: two of parityRepo
// and one of parityLinkedRepo, each the head of no pull request Dispatch stores when it is
// recorded.
const (
	unheadedCommit       = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	secondUnheadedCommit = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
	linkedUnheadedCommit = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
)

// standInInstallation is the installation the parity stand-in answers for every repository it
// holds, whose scope the GitHub client holds a rate limit under (githubapp.InstallationScope).
const standInInstallation = 77

// The names a row gives the results it records (discoveryRig.record), which its failures name.
const (
	passAtHead     = "k1's pass at the head"
	failAtHead     = "k3's fail at the head"
	passAtUnheaded = "k1's pass at a commit no head names"
	passAtSecond   = "k1's pass at a second commit no head names"
	passAtLinked   = "k1's pass at a commit of the linked repository no head names"
	trunkAtLinked  = "k5's pass at a commit of the linked repository no head names"
)

// notKnownResult and notKnownPass are the answers a read that could not learn a commit's pull
// requests gives, in discoveryStandsText's and passText's words: a result not known for
// read_failed, and a check whose pass is not known for read_failed.
var (
	notKnownResult = model.CommitUnknown + " (" + model.ReasonReadFailed + ")"
	notKnownPass   = model.PassStandsUnknown + " (" + model.PassStandsReasonReadFailed + ")"
)

// TestAFailedDiscoveryLeavesTheCheckNotKnown reads, for each way the discovery of a result's
// commit can fail, an issue whose pull request 41 is open at headCommit, where k1 holds a pass and
// k3 a fail, and whose k1 holds passes at commits no head names. Each row runs on a Dispatch of its
// own, for a writer and for a read-only caller: a read owes what no stored row answers, one
// delivery reconcile pass reads it from the row's GitHub with the row's faults in place, and the
// read after that pass is asserted with the requests the pass made of the stand-in
// (discoveryRig.read). The result at a commit whose discovery failed, and every other result of its
// check at a commit no basis names, reads unknown for read_failed, never other_commit; each result
// at a head stands there; and each `before_merge` check whose heads the discovery could add to
// reads unknown for read_failed, from yes and from no alike, each subject keeping its own state.
// The rows of an `after_merge` or `default_branch` check (d1, m1) hold the branch rule: with no
// known merge a failed discovery in any repository leaves every result and the pass unknown for
// read_failed and keeps every basis, and with a known merge only the results of the repository whose
// discovery failed read unknown, the pass following the newest result that counts. The rows named
// controls hold the answers no failed discovery changes. Where every read answers, a pass asks
// GitHub once for a linked repository that two results' rows spell in two cases and once for the
// pull requests of their commit in it, each result standing where a read of one spelling places it
// and naming the repository as its row does, and once in each repository for the pull requests of
// a commit the issue's own repository and a linked one share. Two results of a branch check (k5,
// k4) at one commit of a linked repository their rows spell in two cases make the passes ask GitHub
// once for the repository and once for the comparison of its branch with the commit, whether GitHub
// answers that comparison or answers it 404. A row whose answer needs a branch walk, and which does
// not test the read of the repository's default branch, stores that default branch first
// (discoveryRig.storesDefaultBranch), so one pass reads what its read owes. A read owes the walk of
// a result's commit on a branch only where no discovery in that repository failed for it, and a
// discovery no pass has answered yet fails (onNamedBranch), so the control row with known merges in
// its own and a linked repository reads after a second pass, once the first left that walk owed. The rows whose checks a
// document writes only under the next release's manifest, checks CI proves and checks a `ci_repo`
// scopes, are TestAFailedDiscoveryLeavesAScopedCheckNotKnown's, which the test hooks build alone
// holds.
func TestAFailedDiscoveryLeavesTheCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)

	t.Run("commit-pulls answers 502 until its retries are spent, so its result and every result no basis names read unknown for read_failed, and so does each check whose heads it could add to", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
			read, asked := rig.read(t, caller, "the read whose discovery GitHub answers 502")
			// One fetch: the first try and the two more githubPageAttempts allows a 502.
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
			wantAsked(t, asked, pullsKey(parityRepo, secondUnheadedCommit), 1)
			notKnown(t, rig, read, head)
		})
	})

	t.Run("commit-pulls of a linked repository's commit answers 502 until its retries are spent, so its result reads unknown for read_failed and names that repository", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.linksTools(t)
			rig.recordUnheaded(t)
			rig.recordLinked(t)
			rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)
			read, asked := rig.read(t, caller, "the read whose discovery of the linked commit GitHub answers 502")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
			rig.wantStands(t, read, "k1", passAtLinked, notKnownResult+" of "+parityLinkedRepo)
			notKnown(t, rig, read, head)
		})
	})

	// branchRig is a rig of project whose issue's Verification document holds k1 and d1, and whose
	// own repository's GitHub carries every commit on every branch it is asked about.
	branchRig := func(t *testing.T, project string) *discoveryRig {
		t.Helper()
		rig := newDiscoveryRig(t, appKey, project)
		rig.upload(t, parityBeforeMergeCheck+"\n"+parityDefaultBranchCheck)
		rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "behind" })
		return rig
	}
	// trunkPass is the name of d1's pass at a commit of the own repository's default branch, and
	// linkedTrunkPass of d1's pass at a commit of parityLinkedRepo.
	const (
		trunkPass       = "d1's pass at a commit of the own default branch"
		linkedTrunkPass = "d1's pass at a commit of the linked repository"
	)

	for _, row := range []struct {
		name, verification, check string
		// bases is what the check still compares with, and nothing the reason it gives where it
		// compares with nothing.
		bases   []string
		nothing string
	}{
		{"default_branch with no known merge keeps its default branch and reads unknown for read_failed when commit-pulls exhausts its 502 retries", parityDefaultBranchCheck, "d1", []string{"branch main"}, ""},
		{"after_merge with no known merge compares with nothing for read_failed instead of not_merged when commit-pulls exhausts its 502 retries", parityAfterMergeCheck, "m1", nil, model.ReasonReadFailed},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiscoveryRig(t, appKey, "FDB")
				rig.upload(t, parityBeforeMergeCheck+"\n"+row.verification)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				const branchPass = "the branch check's pass before the missed merge"
				rig.record(t, branchPass, row.check, "pass", secondUnheadedCommit)
				rig.stack.github.answersCompare(func(base, head string) (int, string) {
					if base == "main" && head == secondUnheadedCommit {
						return http.StatusOK, "behind"
					}
					return http.StatusOK, "diverged"
				})
				// The merge happened after the results were recorded, and no webhook taught
				// Dispatch its row. The failed discovery hides it from this read too.
				merged := strings.Replace(parityOpenPull(62, unheadedCommit, rig.issue),
					`"state":"open","merged":false`,
					fmt.Sprintf(`"state":"closed","merged":true,"merged_at":"2026-11-20T12:00:00Z","merge_commit_sha":%q`, mergeCommit), 1)
				rig.stack.github.answersPulls(func(string) string { return merged })
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)

				read, asked := rig.read(t, caller, "the read whose failed discovery hides the issue's merge")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
				wantComparedWith(t, read, row.check, row.bases...)
				if nothing := checkOf(t, read, row.check).ComparedNothing; nothing != row.nothing {
					t.Errorf("%s compares with nothing for %q, want %q", row.check, nothing, row.nothing)
				}
				rig.wantStands(t, read, row.check, branchPass, notKnownResult)
				wantPass(t, read, row.check, notKnownPass)
			})
		})
	}

	t.Run("default_branch with no known merge reads its own result unknown for read_failed naming no repository when a linked discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDP")
			rig.linksTools(t)
			rig.recordLinked(t)
			rig.record(t, trunkPass, "d1", "pass", secondUnheadedCommit)
			rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)

			read, asked := rig.read(t, caller, "the read whose linked discovery may hide the issue's first merge")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
			wantComparedWith(t, read, "d1", "branch main")
			rig.wantStands(t, read, "d1", trunkPass, notKnownResult)
			wantPass(t, read, "d1", notKnownPass)
		})
	})

	t.Run("default_branch with no known merge and no result reads its pass unknown for read_failed when commit-pulls exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDN")
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)

			read, asked := rig.read(t, caller, "the read whose failed discovery may hide the issue's first merge")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
			wantComparedWith(t, read, "d1", "branch main")
			wantPass(t, read, "d1", notKnownPass)
		})
	})

	t.Run("control: with no known merge and an own discovery that exhausts its 502 retries, a default_branch result of a linked repository the App cannot see keeps repository_unreadable naming it", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDU")
			rig.linksTools(t)
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.recordOfLinked(t, linkedTrunkPass, "d1", linkedUnheadedCommit)
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
			// The App loses parityLinkedRepo: GitHub answers its read 404.
			rig.github.answer(parityLinkedCall(parityRepository), discoveryNotFound)

			read, asked := rig.read(t, caller, "the read of a linked repository the App cannot see")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
			rig.wantStands(t, read, "d1", linkedTrunkPass,
				model.CommitUnknown+" ("+model.ReasonRepositoryUnreadable+") of "+parityLinkedRepo)
		})
	})

	t.Run("control: a read that names a commit answers the branch check for that commit alone and owes GitHub no commit's pull requests, under the fault that leaves a default read not known", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDA")
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			rig.record(t, trunkPass, "d1", "pass", secondUnheadedCommit)
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)

			read, asked := rig.readAt(t, caller, secondUnheadedCommit, "the read at the commit of d1's pass")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			wantAsked(t, asked, pullsKey(parityRepo, secondUnheadedCommit), 0)
			named := fmt.Sprintf("commit %.7s", secondUnheadedCommit)
			wantComparedWith(t, read, "d1", named)
			rig.wantStands(t, read, "d1", trunkPass, model.CommitAtBasis+" "+named)
			rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})

	t.Run("control: default_branch with a known own merge keeps its own at_basis and yes when a linked discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDK")
			rig.storesDefaultBranch(t, parityRepo)
			writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
			rig.linksTools(t)
			rig.recordLinked(t)
			const branchPass = "the own default-branch pass holding the known merge"
			rig.record(t, branchPass, "d1", "pass", mergeCommit)
			rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)

			read, asked := rig.read(t, caller, "the read whose linked discovery cannot change the own merge")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
			rig.wantStands(t, read, "d1", branchPass, model.CommitAtBasis+" branch main")
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})

	t.Run("default_branch with a known own merge reads unknown for read_failed naming no repository when an own discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDO")
			writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			const branchPass = "the own default-branch pass whose merge set could grow"
			rig.record(t, branchPass, "d1", "pass", mergeCommit)
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)

			read, asked := rig.read(t, caller, "the read whose own discovery could change the own merge set")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
			rig.wantStands(t, read, "d1", branchPass, notKnownResult)
			wantPass(t, read, "d1", model.PassStandsUnknown+" (not_placed)")
		})
	})

	t.Run("default_branch with a known own merge reads a result of a linked repository unknown for read_failed naming it when that repository's discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := branchRig(t, "FDJ")
			writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
			rig.linksTools(t)
			rig.recordLinked(t)
			rig.recordOfLinked(t, linkedTrunkPass, "d1", linkedUnheadedCommit)
			rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)

			read, asked := rig.read(t, caller, "the read whose linked discovery could change the linked merge set")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
			rig.wantStands(t, read, "d1", linkedTrunkPass, notKnownResult+" of "+parityLinkedRepo)
			wantPass(t, read, "d1", model.PassStandsUnknown+" (not_placed)")
		})
	})

	t.Run("default_branch with known merges in its own and a linked repository, and an own discovery that exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		// The linked repository's merge: pull request 10 of parityLinkedRepo, headed at
		// linkedMergedHead, merged into main as linkedMergeCommit, which that repository's main
		// carries.
		const (
			linkedMergedHead  = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
			linkedMergeCommit = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
		)
		const (
			ownPass    = "d1's pass at the own merge commit"
			linkedPass = "d1's pass at the linked merge commit"
		)
		for _, row := range []struct {
			name             string
			ownNewest, fault bool
			// own is where d1's own result stands, and pass d1's answer to the gate's question.
			own, pass string
		}{
			{"an affected own result newer than a linked result at its basis leaves the pass unknown for not_placed", true, true, notKnownResult, model.PassStandsUnknown + " (not_placed)"},
			{"an affected own result older than a linked result at its basis leaves the linked result's yes", false, true, notKnownResult, model.PassStandsYes},
			{"control: with no failed discovery both results stand at their bases and the linked result's yes stands", false, false, model.CommitAtBasis + " branch main", model.PassStandsYes},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := branchRig(t, "FDM")
					rig.storesDefaultBranch(t, parityRepo, parityLinkedRepo)
					database := rig.stack.rig.database
					writeKnownMergeOnBase(t, database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
					rig.stack.github.linksTo(parityLinked{
						held:     []string{linkedMergedHead, linkedMergeCommit},
						states:   map[int]string{10: "merged"},
						branches: map[string][]string{"main": {linkedMergeCommit}},
					})
					linkPullRequests(t, rig.stack.rig.handler, rig.issue, "https://github.com/"+parityLinkedRepo+"/pull/10")
					writeKnownMergeOnBase(t, database, parityLinkedRepo, 10, linkedMergedHead, "", "main", linkedMergeCommit)
					rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
					// A results read lists a check's results newest first by the time each
					// recording transaction began (results_rows.go), so the one recorded last is
					// the newest.
					if row.ownNewest {
						rig.recordOfLinked(t, linkedPass, "d1", linkedMergeCommit)
						rig.record(t, ownPass, "d1", "pass", mergeCommit)
					} else {
						rig.record(t, ownPass, "d1", "pass", mergeCommit)
						rig.recordOfLinked(t, linkedPass, "d1", linkedMergeCommit)
					}
					if row.fault {
						rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
					}

					read, _ := rig.read(t, caller, "the read of d1's results in both repositories")
					if !row.fault {
						// The read owes the walk of main for the own merge commit only once k1's
						// discovery in the own repository has answered, so the pass that answers it
						// leaves the own result unknown and that walk owed, and the next pass reads it.
						rig.wantStands(t, read, "d1", ownPass, notKnownResult)
						requireOwedSet(t, "the read after the pass that answers k1's discovery", rig.stack.rig.database, rig.issue,
							owedRead{kind: "commit_on_branch", repo: parityRepo, ref: "main", sha: mergeCommit})
						read, _ = rig.read(t, caller, "the read after the pass that walks main for the own merge commit")
					}
					wantComparedWith(t, read, "d1", "branch main", "branch main of "+parityLinkedRepo)
					rig.wantStands(t, read, "d1", ownPass, row.own)
					rig.wantStands(t, read, "d1", linkedPass, model.CommitAtBasis+" branch main of "+parityLinkedRepo)
					wantPass(t, read, "d1", row.pass)
				})
			})
		}
	})

	t.Run("commit-pulls of the issue's own commit answers 500 while the linked repository's discovery answers, so the linked result reads unknown for read_failed and names no repository, since its own repository's read answered", func(t *testing.T) {
		// ResultCommitStands.Repo names the linked repository that decided an unknown answer, and a
		// reader prints it as the repository whose read did not answer (check-results.ts'
		// read_failed words). Here the read that failed is of the issue's own repository, and the
		// linked repository's read answered, so naming the linked one sends a reader to the wrong
		// repository.
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.linksTools(t)
			rig.recordUnheaded(t)
			rig.recordLinked(t)
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
			rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryAnswered("[]"))
			read, asked := rig.read(t, caller, "the read whose discovery of the issue's own commit GitHub answers 500")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 1)
			rig.wantStands(t, read, "k1", passAtLinked, notKnownResult)
			notKnown(t, rig, read, head)
		})
	})

	t.Run("commit-pulls answers 500, which is not asked again, so the read answers as at a 502 after one request", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
			read, asked := rig.read(t, caller, "the read whose discovery GitHub answers 500")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			notKnown(t, rig, read, head)
		})
	})

	t.Run("commit-pulls answers a rate limit, so the pass asks for no later commit's pull requests, and every result no basis names reads unknown for read_failed, and so does each check whose heads they could add to", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			commits := make([]string, 3)
			for index := range commits {
				commits[index] = fmt.Sprintf("%040x", 0xc100+index)
				rig.record(t, historicalPass(index), "k1", "pass", commits[index])
			}
			// A pass reads the commits one read owed in the order of their names (delivery's
			// listOwedReads), so the first is the one whose read meets the installation's limit.
			rig.github.answer(pullsKey(parityRepo, commits[0]), discoveryRateLimited)
			read, asked := rig.read(t, caller, "the read whose discovery GitHub answers a rate limit")
			wantAsked(t, asked, pullsKey(parityRepo, commits[0]), 1)
			for _, sha := range commits[1:] {
				wantAsked(t, asked, pullsKey(parityRepo, sha), 0)
			}
			ledger := ratelimit.New(rig.stack.rig.database.Pool)
			testwait.Eventually(t, "the GitHub client to record the installation's rate limit", func() bool {
				wait, _, err := ledger.Wait(t.Context(), githubapp.InstallationScope(standInInstallation))
				return err == nil && wait > 0
			})
			for index := range commits {
				rig.wantStands(t, read, "k1", historicalPass(index), notKnownResult)
			}
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
			rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
			wantPass(t, read, "k1", notKnownPass, head+": yes")
			wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
		})
	})

	t.Run("commit-pulls answers 403 with no rate limit in a repository whose other reads answer, so its result reads unknown for read_failed and not other_commit", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryRefused)
			read, asked := rig.read(t, caller, "the read whose discovery GitHub refuses")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, pullsKey(parityRepo, secondUnheadedCommit), 1)
			notKnown(t, rig, read, head)
		})
	})

	t.Run("the pass fails the discovery, and a writer's and a read-only read after it read unknown for read_failed from the commit it leaves owed, with no request", func(t *testing.T) {
		t.Parallel()
		rig, head := newDiscoveryIssue(t, appKey, false)
		rig.recordUnheaded(t)
		rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
		read, asked := rig.read(t, discoveryWriter, "the writer's read whose discovery GitHub answers 502")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
		notKnown(t, rig, read, head)
		if !rig.owesPulls(t, parityRepo, unheadedCommit) {
			t.Errorf("the failed pass left no read of the pull requests of %s owed, want it owed for the next pass", unheadedCommit)
		}
		rig.clock.set(rig.clock.now().Add(time.Minute))
		for _, caller := range discoveryCallers {
			notKnown(t, rig, rig.readStored(t, caller, "a read after the failed pass"), head)
		}
	})

	t.Run("a read-only caller's read alone owes the discovery as a writer's read does and stores nothing, and the pass after the failed one asks GitHub again", func(t *testing.T) {
		t.Parallel()
		rig, head := newDiscoveryIssue(t, appKey, false)
		rig.recordUnheaded(t)
		rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
		stored := parityStored(t, rig.stack.rig.database)
		rig.readStored(t, discoveryReadOnly, "the read-only read that owes the discovery")
		if got := parityStored(t, rig.stack.rig.database); got != stored {
			t.Errorf("the read-only read changed the stored rows; it found\n%s\nand left\n%s", stored, got)
		}
		if !rig.owesPulls(t, parityRepo, unheadedCommit) {
			t.Errorf("the read-only read left no read of the pull requests of %s owed, want it owed as a writer's read owes it", unheadedCommit)
		}
		asked := rig.drain(t, "the pass the read-only read owed")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
		notKnown(t, rig, rig.readStored(t, discoveryReadOnly, "the read-only read after the failed pass"), head)
		rig.clock.set(rig.clock.now().Add(time.Minute))
		read, asked := rig.read(t, discoveryWriter, "the writer's read after it")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
		notKnown(t, rig, read, head)
	})

	t.Run("a pull request at the commit whose commit messages GitHub fails to list is stored without its attribution, so the check reads unknown for read_failed", func(t *testing.T) {
		t.Parallel()
		t.Run("the pass stores the row, and writers' and read-only reads after it read it, as they do past the answered read's span, where the next pass meets the same failure", func(t *testing.T) {
			t.Parallel()
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesUnattributedPull()
			rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
			read, asked := rig.read(t, discoveryWriter, "the writer's read whose pass stores the row without its attribution")
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			notKnown(t, rig, read, head)
			for _, caller := range []discoveryCaller{discoveryWriter, discoveryReadOnly, discoveryWriter, discoveryReadOnly} {
				notKnown(t, rig, rig.readStored(t, caller, "a read inside the answered read's span"), head)
			}
			rig.outlivesTheAnsweredRead(t, parityRepo, unheadedCommit)
			read, asked = rig.read(t, discoveryReadOnly, "the read-only read past the answered read's span")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			notKnown(t, rig, read, head)
			notKnown(t, rig, rig.readStored(t, discoveryWriter, "the writer's read past the answered read's span"), head)
		})
		t.Run("a read-only caller's read alone owes it, and reads it after the pass", func(t *testing.T) {
			t.Parallel()
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesUnattributedPull()
			rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
			read, asked := rig.read(t, discoveryReadOnly, "the read-only read whose pass's commit-message read fails")
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			notKnown(t, rig, read, head)
		})
	})

	t.Run("the row without its attribution stored when the result was recorded, so a later read reads unknown for read_failed", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.namesUnattributedPull()
			rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
			rig.recordUnheaded(t)
			row := fmt.Sprintf("pull request head %s#62 at %s, base main, open, issue none", parityRepo, unheadedCommit)
			if rows := parityRows(t, rig.stack.rig.database); !rows[row] {
				t.Fatalf("the record stored the rows %v, want %s among them", slices.Sorted(maps.Keys(rows)), row)
			}
			read, _ := rig.read(t, caller, "the read after the record stored the row")
			notKnown(t, rig, read, head)
		})
	})

	t.Run("past the answered read's span, with the commit messages answering, the pass reads the commit through past the row and its head is a subject", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesUnattributedPull()
			rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
			rig.read(t, caller, "the read whose pass stores the row without its attribution")
			rig.outlivesTheAnsweredRead(t, parityRepo, unheadedCommit)
			rig.github.answer(messagesKey(parityRepo, 62), discoveryAnswered(fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}}]`, unheadedCommit, rig.issue+": the work")))
			read, _ := rig.read(t, caller, "the read past the answered read's span")
			headIsASubject(t, rig, read, head)
			row := fmt.Sprintf("pull request head %s#62 at %s, base main, open, issue %s", parityRepo, unheadedCommit, rig.issue)
			if rows := parityRows(t, rig.stack.rig.database); !rows[row] {
				t.Errorf("the pass left the rows %v, want %s among them", slices.Sorted(maps.Keys(rows)), row)
			}
		})
	})

	t.Run("control: a complete write of the row from another writer makes its head a subject", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesUnattributedPull()
			rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
			rig.read(t, discoveryWriter, "the writer's read whose pass stores the row without its attribution")
			rig.storeHead(t, parityRepo, 62, rig.issue, true)
			headIsASubject(t, rig, rig.readStored(t, caller, "the read after the complete write"), head)
		})
	})

	t.Run("a pull request GitHub names for the commit, headed past it, whose commit messages GitHub fails to list reads unknown for read_failed, and later reads read the same from the answered read and owe GitHub nothing", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesPullPast()
			rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
			read, asked := rig.read(t, caller, "the read whose pull request past the commit is attributed without its commit messages")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			notKnown(t, rig, read, head)
			row := fmt.Sprintf("pull request head %s#62 at %s, base main, open, issue none", parityRepo, pastHeadCommit)
			if rows := parityRows(t, rig.stack.rig.database); !rows[row] {
				t.Errorf("the pass left the rows %v, want %s among them", slices.Sorted(maps.Keys(rows)), row)
			}
			rig.clock.set(rig.clock.now().Add(time.Minute))
			for _, later := range discoveryCallers {
				notKnown(t, rig, rig.readStored(t, later, "a read inside the answered read's span"), head)
			}
			asked = rig.drain(t, "a pass inside the answered read's span")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			wantAsked(t, asked, messagesKey(parityRepo, 62), 0)
		})
	})

	t.Run("control: a pull request GitHub names for the commit, headed past it, whose commit messages name the issue is a subject, and the check answers from it", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesPullPast()
			rig.github.answer(messagesKey(parityRepo, 62), discoveryAnswered(fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}}]`, pastHeadCommit, rig.issue+": the work")))
			read, asked := rig.read(t, caller, "the read whose pull request past the commit its commit messages attribute")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			past := fmt.Sprintf("pull request 62 at %.7s", pastHeadCommit)
			rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
			rig.wantStands(t, read, "k1", passAtSecond, model.CommitOtherCommit)
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
			rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
			wantPass(t, read, "k1", model.PassStandsNo, head+": yes", past+": no (no_result)")
			wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", past+": no (no_result)")
		})
	})

	t.Run("a closed unmerged pull request with unread commit messages changes no answer and leaves no read_failed", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, head string
		}{
			{"headed past the result's commit", pastHeadCommit},
			{"headed at the result's commit", unheadedCommit},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig, head := newDiscoveryIssue(t, appKey, false)
					rig.recordUnheaded(t)
					baseline, _ := rig.read(t, discoveryReadOnly, "the read before GitHub names the closed pull request")
					closed := strings.Replace(parityOpenPullTitled(62, row.head, "Tidy the build"),
						`"state":"open"`, `"state":"closed"`, 1)
					rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+closed+"]"))
					rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
					rig.outlivesTheAnsweredRead(t, parityRepo, unheadedCommit)

					read, asked := rig.read(t, caller, "the read whose pass's discovery names the closed unmerged pull request")
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
					wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
					keptAnswer(t, rig, read, head)
					if got, want := rig.summary(read), rig.summary(baseline); got != want {
						t.Errorf("the closed pull request changed the answer:\n%s\nwant the answer without it:\n%s", got, want)
					}
					if summary := rig.summary(read); strings.Contains(summary, model.ReasonReadFailed) {
						t.Errorf("the closed pull request left read_failed in %s", summary)
					}
				})
			})
		}
	})

	t.Run("control: a row at the result's commit", func(t *testing.T) {
		t.Parallel()
		atRow := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
		for _, row := range []struct {
			name  string
			place func(t *testing.T, rig *discoveryRig)
			// basis is the head the result at unheadedCommit stands at, "" where it stands at none.
			basis string
		}{
			{"complete and attributed to another issue keeps the check's answer", func(t *testing.T, rig *discoveryRig) {
				response := dispatchRequest(t, rig.stack.rig.handler, http.MethodPost, "/api/v1/issues",
					map[string]any{"project": "FDQ", "title": "Another issue's work", "spec": "A spec\n"}, "alice")
				if response.Code != http.StatusCreated {
					t.Fatalf("create the other issue: status=%d body=%s", response.Code, response.Body.String())
				}
				storeParityHead(t, rig.stack.rig.database, 71, unheadedCommit, decodeBody[model.Issue](t, response).Key, rig.clock.now().Add(-time.Hour))
			}, ""},
			{"complete and attributed to this issue keeps the check's answer", func(t *testing.T, rig *discoveryRig) {
				storeParityHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue, rig.clock.now().Add(-time.Hour))
			}, atRow},
			{"attributed to this issue by an earlier write and written since from a read missing a source is a basis and keeps the check's answer", func(t *testing.T, rig *discoveryRig) {
				storeParityHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue, rig.clock.now().Add(-time.Hour))
				rig.storeHead(t, parityRepo, 62, "", false)
			}, atRow},
			{"written from a read missing a source in a repository the check does not read changes nothing", func(t *testing.T, rig *discoveryRig) {
				rig.storeHead(t, "acme/gadgets", 63, "", false)
			}, ""},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig, head := newDiscoveryIssue(t, appKey, false)
					rig.recordUnheaded(t)
					row.place(t, rig)
					read, _ := rig.read(t, caller, "the read of the commit's row")
					rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
					rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
					rig.wantStands(t, read, "k1", passAtSecond, model.CommitOtherCommit)
					if row.basis == "" {
						rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
						wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
						wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)")
						return
					}
					rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+row.basis)
					wantPass(t, read, "k1", model.PassStandsYes, head+": yes", row.basis+": yes")
					wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", row.basis+": no (no_result)")
				})
			})
		}
	})

	t.Run("a deleted fork's pull request at the result's commit, whose read names no head repository, is attributed for good: the check answers from that attribution, reads no read_failed, and a pass past the answered read's span asks GitHub nothing for it", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			// Titled after the issue, which a head outside the repository attributes nobody by.
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+deletedForkPull(63, unheadedCommit, rig.issue+" the work")+"]"))
			read, asked := rig.read(t, caller, "the read whose pass's discovery names a deleted fork's pull request at the commit")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			keptAnswer(t, rig, read, head)
			row := fmt.Sprintf("pull request head %s#63 at %s, base main, open, issue none", parityRepo, unheadedCommit)
			if rows := parityRows(t, rig.stack.rig.database); !rows[row] {
				t.Errorf("the pass left the rows %v, want %s among them", slices.Sorted(maps.Keys(rows)), row)
			}
			// Past the answered read's span the stored row answers alone.
			rig.outlivesTheAnsweredRead(t, parityRepo, unheadedCommit)
			for _, later := range discoveryCallers {
				read, asked := rig.read(t, later, "a read past the answered read's span")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
				keptAnswer(t, rig, read, head)
			}
		})
	})

	t.Run("an issue with no open pull request that passes at its last merge's final head", func(t *testing.T) {
		t.Parallel()
		t.Run("commit-pulls answers 500 for a result whose discovery could add an open head, so the check reads unknown for read_failed, its merged basis and subject kept", func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig, head := newDiscoveryIssue(t, appKey, true)
				rig.recordUnheaded(t)
				rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
				read, asked := rig.read(t, caller, "the read whose discovery GitHub answers 500")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
				notKnown(t, rig, read, head)
			})
		})
		t.Run("control: the discovery answers, naming no pull request, and the check keeps its answer", func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig, head := newDiscoveryIssue(t, appKey, true)
				rig.recordUnheaded(t)
				read, asked := rig.read(t, caller, "the read whose discovery answers")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
				keptAnswer(t, rig, read, head)
			})
		})
	})

	t.Run("control: a read with no failed discovery, whose discoveries name no pull request, keeps other_commit", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			read, asked := rig.read(t, caller, "the read whose discoveries answer")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			wantAsked(t, asked, pullsKey(parityRepo, secondUnheadedCommit), 1)
			keptAnswer(t, rig, read, head)
		})
	})

	t.Run("control: a result at a stored head keeps at_basis while another commit's discovery fails", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryServerError)
			read, _ := rig.read(t, caller, "the read whose discovery GitHub answers 500")
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
			rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
		})
	})

	t.Run("the read of the repository answers 500, so every result no basis names reads unknown for read_failed, while the pass reads the pull requests of each commit all the same and each check keeps the answer its heads give, and the pass after GitHub recovers asks the repository again", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			repository := parityRepository + " of " + parityRepo
			rig.github.answer(repository, discoveryServerError)
			read, asked := rig.read(t, caller, "the read whose read of the repository GitHub answers 500")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			unplaced(t, rig, read, head)
			rig.github.answer(repository, parityRepositoryAnswered)
			read, asked = rig.read(t, caller, "the read once GitHub answers the repository again")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			keptAnswer(t, rig, read, head)
		})
	})

	t.Run("the read of the repository answers a rate limit, which ends the pass's reads, so every result no basis names reads unknown for read_failed and so does each check whose heads its discovery could add to, and the pass once the limit lapses asks the repository again", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			repository := parityRepository + " of " + parityRepo
			rig.github.answer(repository, discoveryRateLimited)
			read, asked := rig.read(t, caller, "the read whose read of the repository GitHub answers a rate limit")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			notKnown(t, rig, read, head)
			// The limit lapses, which the test makes so by deleting it from the ledger every
			// process obeys, and GitHub answers the repository again.
			ledger := ratelimit.New(rig.stack.rig.database.Pool)
			limit, found, err := ledger.Get(t.Context(), githubapp.InstallationScope(standInInstallation))
			if err != nil || !found {
				t.Fatalf("read the installation's rate limit: found %v, error %v; want the limit the repository's read met", found, err)
			}
			if err := ledger.Clear(t.Context(), limit); err != nil {
				t.Fatalf("let the installation's rate limit lapse: %v", err)
			}
			rig.github.answer(repository, parityRepositoryAnswered)
			read, asked = rig.read(t, caller, "the read once the limit lapses")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			keptAnswer(t, rig, read, head)
		})
	})

	t.Run("the read of a linked repository answers 500, so its result reads unknown for read_failed naming it, while the pass reads the pull requests of its commit all the same and every other answer stands, and the pass after GitHub recovers asks that repository again", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.linksTools(t)
			rig.recordUnheaded(t)
			rig.recordLinked(t)
			repository := parityLinkedCall(parityRepository)
			rig.github.answer(repository, discoveryServerError)
			read, asked := rig.read(t, caller, "the read whose read of the linked repository GitHub answers 500")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 1)
			rig.wantStands(t, read, "k1", passAtLinked, notKnownResult+" of "+parityLinkedRepo)
			keptAnswer(t, rig, read, head)
			rig.github.answer(repository, linkedRepositoryAnswered)
			read, asked = rig.read(t, caller, "the read once GitHub answers the linked repository again")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 0)
			rig.wantStands(t, read, "k1", passAtLinked, model.CommitOtherCommit+" of "+parityLinkedRepo)
			keptAnswer(t, rig, read, head)
		})
	})

	// sharedCommit is a commit the issue's own repository and parityLinkedRepo share, as a fork and
	// its upstream do, and ownAtShared and linkedAtShared are k1's passes there, one of each
	// repository.
	const (
		sharedCommit   = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
		ownAtShared    = "k1's pass at the shared commit, of the issue's own repository"
		linkedAtShared = "k1's pass at the shared commit, of the linked repository"
	)
	// sharedCommitRig is newDiscoveryIssue's issue, linked to pull request 7 of parityLinkedRepo,
	// with ownAtShared and linkedAtShared recorded, the one recorded last the newer, which a read
	// walks first (results_rows.go): ownAtShared where ownFirst. The stand-in holds a commit in one
	// repository at a time (parityGitHub.holds), so each is recorded while the repository it is of
	// holds the commit. GitHub answers the own repository's discovery of the commit naming no pull
	// request.
	sharedCommitRig := func(t *testing.T, ownFirst bool) (*discoveryRig, string) {
		t.Helper()
		rig, head := newDiscoveryIssue(t, appKey, false)
		ownHolds := parityLinked{states: map[int]string{7: "open"}}
		rig.stack.github.linksTo(ownHolds)
		linkPullRequests(t, rig.stack.rig.handler, rig.issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
		recordOwn := func() {
			rig.stack.github.linksTo(ownHolds)
			rig.record(t, ownAtShared, "k1", "pass", sharedCommit)
			if repo := storedCommitRepo(t, rig.stack.rig.database, displaymodel.CheckResult{ID: rig.ids[ownAtShared]}); repo != nil {
				t.Fatalf("%s is stored as of %s, want the issue's own repository", ownAtShared, *repo)
			}
		}
		recordLinked := func() {
			rig.stack.github.linksTo(parityLinked{held: []string{sharedCommit}, states: map[int]string{7: "open"}})
			rig.recordOfLinked(t, linkedAtShared, "k1", sharedCommit)
		}
		if ownFirst {
			recordLinked()
			recordOwn()
		} else {
			recordOwn()
			recordLinked()
		}
		rig.github.answer(pullsKey(parityRepo, sharedCommit), discoveryAnswered("[]"))
		return rig, head
	}
	sharedCommitOrders := []struct {
		name     string
		ownFirst bool
	}{
		{"the own result walked first", true},
		{"the linked result walked first", false},
	}

	t.Run("an own and a linked result at one commit, the linked repository's read answering 500 and both discoveries answering: the linked result reads unknown for read_failed naming that repository and every other answer stands, in either walk order", func(t *testing.T) {
		t.Parallel()
		for _, order := range sharedCommitOrders {
			t.Run(order.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig, head := sharedCommitRig(t, order.ownFirst)
					repository := parityLinkedCall(parityRepository)
					rig.github.answer(repository, discoveryServerError)
					read, asked := rig.read(t, caller, "the read whose read of the linked repository GitHub answers 500")
					wantAsked(t, asked, pullsKey(parityRepo, sharedCommit), 1)
					wantAsked(t, asked, repository, 1)
					wantAsked(t, asked, pullsKey(parityLinkedRepo, sharedCommit), 1)
					rig.wantStands(t, read, "k1", linkedAtShared, notKnownResult+" of "+parityLinkedRepo)
					rig.wantStands(t, read, "k1", ownAtShared, model.CommitOtherCommit)
					rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
					rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
					wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
					wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)")
				})
			})
		}
	})

	t.Run("control: an own and a linked result at one commit, with the linked repository's read answering, each stand at another commit and each check keeps its answer, and the pass asks GitHub once for the commit's pull requests in each repository, in either walk order", func(t *testing.T) {
		t.Parallel()
		for _, order := range sharedCommitOrders {
			t.Run(order.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig, head := sharedCommitRig(t, order.ownFirst)
					read, asked := rig.read(t, caller, "the read whose discoveries answer")
					wantAsked(t, asked, pullsKey(parityRepo, sharedCommit), 1)
					wantAsked(t, asked, pullsKey(parityLinkedRepo, sharedCommit), 1)
					rig.wantStands(t, read, "k1", linkedAtShared, model.CommitOtherCommit+" of "+parityLinkedRepo)
					rig.wantStands(t, read, "k1", ownAtShared, model.CommitOtherCommit)
					rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
					rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
					wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
					wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)")
				})
			})
		}
	})

	// againAtLinked is a second k1 pass at linkedUnheadedCommit, recorded after passAtLinked, and
	// capitalLinkedRepo is parityLinkedRepo spelled in capitals, a name GitHub reads as the same
	// repository.
	const (
		againAtLinked     = "k1's second pass at the commit of the linked repository no head names"
		capitalLinkedRepo = "Acme/Tools"
	)
	t.Run("two results at one commit of a linked repository no basis names, their rows spelling the repository in two cases, every read answering: the pass asks GitHub once for the repository and once for the commit's pull requests, as it does where both rows spell it alike, and each result stands at another commit naming the repository as its row does, whichever spelling is walked first", func(t *testing.T) {
		t.Parallel()
		for _, spelled := range []struct {
			name, older, newer string
		}{
			{"control: both rows spelled as the link spells the repository", parityLinkedRepo, parityLinkedRepo},
			{"the older row spelled in capitals, the newer one walked first", capitalLinkedRepo, parityLinkedRepo},
			{"the newer row, walked first, spelled in capitals", parityLinkedRepo, capitalLinkedRepo},
		} {
			t.Run(spelled.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig, head := newDiscoveryIssue(t, appKey, false)
					rig.linksTools(t)
					rig.recordLinked(t)
					rig.recordOfLinked(t, againAtLinked, "k1", linkedUnheadedCommit)
					rig.spellCommitRepo(t, passAtLinked, spelled.older)
					rig.spellCommitRepo(t, againAtLinked, spelled.newer)
					read, asked := rig.read(t, caller, "the read of the two results")
					wantAsked(t, asked, parityLinkedCall(parityRepository), 1)
					wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 1)
					rig.wantStands(t, read, "k1", passAtLinked, model.CommitOtherCommit+" of "+spelled.older)
					rig.wantStands(t, read, "k1", againAtLinked, model.CommitOtherCommit+" of "+spelled.newer)
					rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
					rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
					wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
					wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)")
				})
			})
		}
	})

	// olderAtLinked and newerAtLinked are a branch check's two passes at linkedUnheadedCommit, the
	// newer recorded last and so walked first (results_rows.go), and spelledPairs each pair of
	// spellings their rows store the linked repository under: each spelling alone, the controls
	// that say what a read of that spelling alone answers, and each spelling walked first beside
	// the other.
	const (
		olderAtLinked = "the branch check's older pass at the commit of the linked repository"
		newerAtLinked = "the branch check's newer pass at the commit of the linked repository"
	)
	spelledPairs := []struct {
		name, older, newer string
	}{
		{"control: both rows spelled as the link spells the repository", parityLinkedRepo, parityLinkedRepo},
		{"control: both rows spelled in capitals", capitalLinkedRepo, capitalLinkedRepo},
		{"the older row spelled in capitals, the newer one walked first", capitalLinkedRepo, parityLinkedRepo},
		{"the newer row, walked first, spelled in capitals", parityLinkedRepo, capitalLinkedRepo},
	}
	// spelledPairRig is an issue whose Verification document holds k1, k3, k4 and k5 and which holds
	// pull request 41 open at headCommit and main as its own repository's default branch, as the
	// rig of the k5 row below is, with check's passes olderAtLinked and newerAtLinked recorded at
	// linkedUnheadedCommit once links has set up the linked repository, and their rows then
	// spelling that repository older and newer.
	spelledPairRig := func(t *testing.T, check, older, newer string, links func(t *testing.T, rig *discoveryRig)) *discoveryRig {
		t.Helper()
		rig := newDiscoveryRig(t, appKey, "FDT")
		rig.upload(t, siblingChecks+"\n"+afterMergeAndDefaultChecks)
		storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		rig.storesDefaultBranch(t, parityRepo)
		links(t, rig)
		rig.recordOfLinked(t, olderAtLinked, check, linkedUnheadedCommit)
		rig.recordOfLinked(t, newerAtLinked, check, linkedUnheadedCommit)
		rig.spellCommitRepo(t, olderAtLinked, older)
		rig.spellCommitRepo(t, newerAtLinked, newer)
		return rig
	}

	t.Run("two default_branch results at one commit of a linked repository whose default branch carries it, their rows spelling the repository in two cases: the passes ask GitHub once for the repository and, in the pass after the one that read it, once for the comparison of its default branch with the commit, and each result stands at that branch named as its row names the repository, as a read of its spelling alone places it, whichever spelling is walked first", func(t *testing.T) {
		t.Parallel()
		for _, spelled := range spelledPairs {
			t.Run(spelled.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := spelledPairRig(t, "k5", spelled.older, spelled.newer, func(t *testing.T, rig *discoveryRig) { rig.linksTools(t) })
					// GitHub answers that main, the linked repository's default branch, carries the
					// commit: the one comparison the passes make in that repository, which a read
					// owes once a pass has named that branch.
					rig.github.answer(parityLinkedCall(parityCompare), discoveryAnswered(`{"status":"behind"}`))
					_, first := rig.read(t, caller, "the read that owes the linked repository's default branch")
					wantAsked(t, first, parityLinkedCall(parityRepository), 1)
					wantAsked(t, first, parityLinkedCall(parityCompare), 0)
					read, second := rig.read(t, caller, "the read that owes the comparison of that branch with the commit")
					wantAsked(t, second, parityLinkedCall(parityRepository), 0)
					wantAsked(t, second, parityLinkedCall(parityCompare), 1)
					wantComparedWith(t, read, "k5", "branch main")
					rig.wantStands(t, read, "k5", olderAtLinked, model.CommitAtBasis+" branch main of "+spelled.older)
					rig.wantStands(t, read, "k5", newerAtLinked, model.CommitAtBasis+" branch main of "+spelled.newer)
					wantPass(t, read, "k5", model.PassStandsYes)
				})
			})
		}
	})

	t.Run("two after_merge results at one commit of a linked repository where the issue's link merged into main, their rows spelling the repository in two cases, GitHub answering the comparison of main with the commit 404: the pass asks GitHub once for the repository and once for that comparison, and each result reads unknown for read_failed naming the repository as its row does, as a read of its spelling alone answers it, whichever spelling is walked first", func(t *testing.T) {
		t.Parallel()
		// The linked repository's merge: pull request 10 of parityLinkedRepo, headed at
		// linkedPullHead and merged into main as linkedPullMerge, which the check names main of
		// that repository with.
		const (
			linkedPullHead  = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
			linkedPullMerge = "c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9"
		)
		mergesTools := func(t *testing.T, rig *discoveryRig) {
			rig.stack.github.linksTo(parityLinked{
				held:   []string{linkedUnheadedCommit, linkedPullHead, linkedPullMerge},
				states: map[int]string{10: "merged"},
			})
			linkPullRequests(t, rig.stack.rig.handler, rig.issue, "https://github.com/"+parityLinkedRepo+"/pull/10")
			writeKnownMergeOnBase(t, rig.stack.rig.database, parityLinkedRepo, 10, linkedPullHead, "", "main", linkedPullMerge)
		}
		for _, spelled := range spelledPairs {
			t.Run(spelled.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := spelledPairRig(t, "k4", spelled.older, spelled.newer, mergesTools)
					// GitHub answers the comparison of main with the commit 404, as it answers a
					// comparison naming a commit it cannot find: the one comparison the pass makes in
					// that repository.
					rig.github.answer(parityLinkedCall(parityCompare), discoveryNotFound)
					read, asked := rig.read(t, caller, "the read of the two after_merge results")
					wantAsked(t, asked, parityLinkedCall(parityRepository), 1)
					wantAsked(t, asked, parityLinkedCall(parityCompare), 1)
					wantComparedWith(t, read, "k4", "branch main", "branch main of "+parityLinkedRepo)
					rig.wantStands(t, read, "k4", olderAtLinked, notKnownResult+" of "+spelled.older)
					rig.wantStands(t, read, "k4", newerAtLinked, notKnownResult+" of "+spelled.newer)
					wantPass(t, read, "k4", model.PassStandsUnknown+" (not_placed)")
				})
			})
		}
	})

	t.Run("the read of a linked repository answers 500, so a default_branch result at a commit of it reads unknown for read_failed naming it, not repository_unreadable, and once GitHub recovers the passes place it at another commit of that repository", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDL")
			rig.upload(t, siblingChecks+"\n"+afterMergeAndDefaultChecks)
			storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
			rig.storesDefaultBranch(t, parityRepo)
			rig.linksTools(t)
			rig.record(t, trunkAtLinked, "k5", "pass", linkedUnheadedCommit)
			if repo := storedCommitRepo(t, rig.stack.rig.database, displaymodel.CheckResult{ID: rig.ids[trunkAtLinked]}); repo == nil || *repo != parityLinkedRepo {
				t.Fatalf("%s is stored as of %v, want %s", trunkAtLinked, repo, parityLinkedRepo)
			}
			repository := parityLinkedCall(parityRepository)
			rig.github.answer(repository, discoveryServerError)
			read, asked := rig.read(t, caller, "the read whose read of the linked repository GitHub answers 500")
			wantAsked(t, asked, repository, 1)
			rig.wantStands(t, read, "k5", trunkAtLinked, notKnownResult+" of "+parityLinkedRepo)
			rig.github.answer(repository, linkedRepositoryAnswered)
			_, asked = rig.read(t, caller, "the read that owes the linked repository again once GitHub answers it")
			wantAsked(t, asked, repository, 1)
			read, asked = rig.read(t, caller, "the read that owes the comparison of the linked repository's default branch with the commit")
			wantAsked(t, asked, repository, 0)
			rig.wantStands(t, read, "k5", trunkAtLinked, model.CommitOtherCommit+" of "+parityLinkedRepo)
		})
	})

	t.Run("control: a repository the App cannot read keeps repository_unreadable, and once a pass has stored it so no read owes GitHub its commits' pull requests", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.github.loses(parityRepo)
			unreadable := model.CommitUnknown + " (" + model.ReasonRepositoryUnreadable + ")"
			// The first read owes the repository and its commits' pull requests at once, before any
			// pass has read that the App cannot see it, so the pass that stores it unreadable is
			// refused each of those reads once.
			read, asked := rig.read(t, caller, "the read of a repository the App lost")
			wantAsked(t, asked, parityRepository+" of "+parityRepo, 1)
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			rig.wantStands(t, read, "k1", passAtUnheaded, unreadable)
			rig.wantStands(t, read, "k1", passAtSecond, unreadable)
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
			read, asked = rig.read(t, caller, "the read after the pass that stored the repository unreadable")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			rig.wantStands(t, read, "k1", passAtUnheaded, unreadable)
			rig.wantStands(t, read, "k1", passAtSecond, unreadable)
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
		})
	})

	t.Run("control: inside the span of a pass's answered discovery, the stored rows answer", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.read(t, discoveryWriter, "the writer's read whose pass answers the commits' discoveries")
			// GitHub now names an open pull request of the issue headed at the commit, and no
			// event tells Dispatch of it.
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
			rig.clock.set(rig.clock.now().Add(time.Minute))
			read, asked := rig.read(t, caller, "the read inside the answered read's span")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			keptAnswer(t, rig, read, head)
		})
	})
}

// TestAFailedStoreOfTheBackgroundReadLeavesTheCommitOwed reads, through the real route, a result's
// commit GitHub names an open pull request of the issue for, headed at that commit, while the test's
// own database refuses the write of that pull request's row: once with no row of the answer written
// before it, and once after an earlier row of the same answer is written. The pass whose store
// failed records no answered read, so the commit stays owed and the read after it answers the result
// unknown for read_failed, as it does the check whose heads the discovery could add to; the row
// written before the failure stays stored. Once the database takes the write again, the next pass
// asks GitHub once more and stores the answer, and the read after it answers as the read of a
// Dispatch of its own whose store succeeds, the result at the head GitHub named. A writer's and a
// read-only caller's reads answer alike.
func TestAFailedStoreOfTheBackgroundReadLeavesTheCommitOwed(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	for _, failure := range []struct {
		name string
		// pulls is GitHub's answer for unheadedCommit, given the issue's key.
		pulls func(issue string) string
		// written is the row the store writes before the refused one, "" where it writes none.
		written string
	}{
		{
			name: "the store fails before it writes a head",
			pulls: func(issue string) string {
				return "[" + parityOpenPullTitled(61, unheadedCommit, issue+" the work") + "]"
			},
		},
		{
			name: "the store fails after it wrote an earlier head of the same answer",
			pulls: func(issue string) string {
				return "[" + parityOpenPullTitled(60, secondUnheadedCommit, issue+" the first half") + "," +
					parityOpenPullTitled(61, unheadedCommit, issue+" the work") + "]"
			},
			written: fmt.Sprintf("pull request head %s#60 at %s, base main, open, issue ", parityRepo, secondUnheadedCommit),
		},
	} {
		t.Run(failure.name, func(t *testing.T) {
			t.Parallel()
			healthy := newStoreFailureRig(t, appKey, failure.pulls)
			control, _ := healthy.read(t, discoveryWriter, "the writer's read whose pass stores the answer")
			healthy.wantStands(t, control, "k1", passAtUnheaded, fmt.Sprintf("%s pull request 61 at %.7s", model.CommitAtBasis, unheadedCommit))
			oracle := healthy.summary(control)
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newStoreFailureRig(t, appKey, failure.pulls)
				refuseHeadWrites(t, rig.stack.rig.database, 61)
				read, asked := rig.read(t, caller, "the read whose pass fails to store the answer")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
				rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
				if got := passText(checkOf(t, read, "k1").PassStands); got != notKnownPass {
					t.Errorf("k1 answers pass_stands %q after the failed store, want %q", got, notKnownPass)
				}
				if !rig.owesPulls(t, parityRepo, unheadedCommit) {
					t.Errorf("the pass whose store failed left no read of the pull requests of %s owed, want it owed for the next pass", unheadedCommit)
				}
				allowHeadWrites(t, rig.stack.rig.database)
				rows := parityRows(t, rig.stack.rig.database)
				if failure.written != "" && !rows[failure.written+rig.issue] {
					t.Errorf("the stored rows are %v, want %s among them", slices.Sorted(maps.Keys(rows)), failure.written+rig.issue)
				}
				read, asked = rig.read(t, caller, "the read whose pass stores the answer once the database takes it")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
				if got := rig.summary(read); got != oracle {
					t.Errorf("the read after the pass that stored the answer answered\n%s\nwant the answer of the read whose store succeeds\n%s", got, oracle)
				}
			})
		})
	}
}

// discoveryCaller is who makes a read of a row: a writer, presenting the identity's token that is
// not narrowed, or a read-only caller, presenting the same identity's token narrowed to reading
// (parityWriterToken, parityReadOnlyToken).
type discoveryCaller struct {
	who, token string
}

var (
	discoveryWriter   = discoveryCaller{who: "a writer", token: parityWriterToken}
	discoveryReadOnly = discoveryCaller{who: "a read-only caller", token: parityReadOnlyToken}
	discoveryCallers  = []discoveryCaller{discoveryWriter, discoveryReadOnly}
)

// forEachCaller runs row for a writer and for a read-only caller, beside each other, each making
// its reads as that caller on a Dispatch of its own.
func forEachCaller(t *testing.T, row func(t *testing.T, caller discoveryCaller)) {
	t.Helper()
	for _, caller := range discoveryCallers {
		t.Run(caller.who, func(t *testing.T) {
			t.Parallel()
			row(t, caller)
		})
	}
}

// discoveryAnswer is what a row's GitHub answers one request with in the script's place: a status,
// the headers sent with it and a body.
type discoveryAnswer struct {
	status int
	header map[string]string
	body   string
}

func (a discoveryAnswer) write(w http.ResponseWriter) {
	for name, value := range a.header {
		w.Header().Set(name, value)
	}
	w.WriteHeader(a.status)
	fmt.Fprint(w, a.body)
}

// The faults a row's GitHub answers a read with: a 502, GitHub giving up on a query, which a page
// read asks again for (delivery's retryGitHubPage); a 500, which it does not; a 403 that is no rate
// limit, the App refused that read; a 403 that is one, the installation's budget spent; and the
// 404 GitHub answers every read of a repository the App cannot see.
var (
	discoveryBadGateway  = discoveryAnswer{status: http.StatusBadGateway, body: `{"message":"Bad Gateway"}`}
	discoveryServerError = discoveryAnswer{status: http.StatusInternalServerError, body: `{"message":"Internal Server Error"}`}
	discoveryRefused     = discoveryAnswer{status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`}
	discoveryRateLimited = discoveryAnswer{
		status: http.StatusForbidden,
		header: map[string]string{"X-RateLimit-Remaining": "0", "Retry-After": "60"},
		body:   fmt.Sprintf(`{"message":"API rate limit exceeded for installation ID %d."}`, standInInstallation),
	}
	discoveryNotFound = discoveryAnswer{status: http.StatusNotFound, body: `{"message":"Not Found"}`}
)

// discoveryAnswered is GitHub answering body.
func discoveryAnswered(body string) discoveryAnswer {
	return discoveryAnswer{status: http.StatusOK, body: body}
}

// discoveryGitHub is what a row puts before its stand-in's script (parityGitHub.intercepts): the
// requests the stand-in served, by the key each is read by (discoveryKey), the answers the row
// gives in the script's place, by key, and the repositories the App has lost, every request about
// which it answers 404 (loses). It lowercases the repository each request names before it keys,
// answers or serves the request, since GitHub reads a repository's name in any case: the script
// names its repositories in lower case, so a request that spells one in capitals is answered as
// that repository, and counted under its one key.
type discoveryGitHub struct {
	mu      sync.Mutex
	asked   map[string]int
	answers map[string]discoveryAnswer
	lost    map[string]bool
}

// pullsKey is the key of a read of the pull requests GitHub names for sha in repo.
func pullsKey(repo, sha string) string {
	return "the pull requests of " + repo + " at " + sha
}

// messagesKey is the key of a read of the commit messages of repo's pull request number.
func messagesKey(repo string, number int) string {
	return fmt.Sprintf("the commit messages of %s#%d", repo, number)
}

// discoveryKey is the key of request r, served under route: a commit's pull requests by repository
// and commit, a pull request's commit messages by repository and number, and every other request by
// its route and repository, each repository as intercept lowercased it.
func discoveryKey(r *http.Request, route string) string {
	repo := standInRepo(r)
	switch route {
	case parityPulls:
		return pullsKey(repo, r.PathValue("sha"))
	case parityPullCommits:
		number, _ := strconv.Atoi(r.PathValue("number"))
		return messagesKey(repo, number)
	}
	return route + " of " + repo
}

func (g *discoveryGitHub) intercept(w http.ResponseWriter, r *http.Request, route string) bool {
	for _, name := range []string{"owner", "repo"} {
		if value := r.PathValue(name); value != "" {
			r.SetPathValue(name, strings.ToLower(value))
		}
	}
	key := discoveryKey(r, route)
	g.mu.Lock()
	g.asked[key]++
	answer, given := g.answers[key]
	if g.lost[standInRepo(r)] {
		answer, given = discoveryNotFound, true
	}
	g.mu.Unlock()
	if !given {
		return false
	}
	answer.write(w)
	return true
}

// answer makes GitHub answer every request of key with answer from now on.
func (g *discoveryGitHub) answer(key string, answer discoveryAnswer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[key] = answer
}

// loses makes GitHub answer every request about repo 404 from now on, as it does once the App can
// no longer see the repository: its installation, the repository and every read of it.
func (g *discoveryGitHub) loses(repo string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.lost[repo] = true
}

func (g *discoveryGitHub) snapshot() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return maps.Clone(g.asked)
}

// since is the requests served after before was taken, by key, each key asked at least once.
func (g *discoveryGitHub) since(before map[string]int) map[string]int {
	made := map[string]int{}
	for key, count := range g.snapshot() {
		if count > before[key] {
			made[key] = count - before[key]
		}
	}
	return made
}

// discoveryRig is one Dispatch of a row: the package's server with the stub broker, which knows the
// writer's and the read-only token of one identity (newParityIdentity), the parity stand-in GitHub
// with the row's own answers before its script (discoveryGitHub), the results clock, which stands
// still until the row moves it, and an issue of parityRepo. ids and names are each recorded
// result's id by the name the row gave it, and the other way round.
type discoveryRig struct {
	stack  *parityStack
	served *server
	caller *brokerCaller
	clock  *parityClock
	github *discoveryGitHub
	issue  string
	ids    map[string]string
	names  map[string]string
}

func newDiscoveryRig(t *testing.T, appKey, project string) *discoveryRig {
	t.Helper()
	identity := newParityIdentity(t, appKey)
	stack := identity.stack(t, "the row's Dispatch", parityWriterToken)
	github := &discoveryGitHub{asked: map[string]int{}, answers: map[string]discoveryAnswer{}, lost: map[string]bool{}}
	stack.github.intercepts(github.intercept)
	issue := issueInRepository(t, stack.rig.handler, project, parityRepo, "Work whose commits GitHub is asked about")
	return &discoveryRig{
		stack: stack, served: stack.rig.served, caller: identity.caller, clock: identity.clock,
		github: github, issue: issue.Key, ids: map[string]string{}, names: map[string]string{},
	}
}

// newDiscoveryIssue is a rig whose issue's Verification document holds k1 and k3, and which holds
// one pull request headed at headCommit, where k1 holds a pass and k3 a fail: open, pull request
// 41, or, where merged, pull request 51, merged into main with no pull request open. It answers the
// rig and the name of that head's basis (parityBasisName).
func newDiscoveryIssue(t *testing.T, appKey string, merged bool) (*discoveryRig, string) {
	t.Helper()
	rig := newDiscoveryRig(t, appKey, "FDQ")
	rig.upload(t, siblingChecks)
	head := fmt.Sprintf("pull request 41 at %.7s", headCommit)
	if merged {
		writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
		head = fmt.Sprintf("pull request 51 at %.7s", headCommit)
	} else {
		storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
	}
	rig.record(t, passAtHead, "k1", "pass", headCommit)
	rig.record(t, failAtHead, "k3", "fail", headCommit)
	return rig, head
}

// newStoreFailureRig is a rig whose issue's Verification document holds k1 and whose k1 holds a
// pass at unheadedCommit, for which GitHub answers pulls from then on.
func newStoreFailureRig(t *testing.T, appKey string, pulls func(issue string) string) *discoveryRig {
	t.Helper()
	rig := newDiscoveryRig(t, appKey, "FDS")
	rig.upload(t, parityBeforeMergeCheck)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(pulls(rig.issue)))
	return rig
}

func (r *discoveryRig) upload(t *testing.T, verification string) {
	t.Helper()
	uploadDocument(t, r.stack.rig.handler, "/api/v1/issues/"+r.issue, "verification.md", verification)
}

// record records verdict of check at commit, as a person does, as the result named name.
func (r *discoveryRig) record(t *testing.T, name, check, verdict, commit string) {
	t.Helper()
	var fields map[string]any
	if verdict == "fail" {
		fields = map[string]any{"failed": 1}
	}
	response := recordResult(t, r.stack.rig.handler, r.issue, resultBody(check, verdict, commit, fields))
	if response.Code != http.StatusCreated {
		t.Fatalf("record %s: status=%d body=%s", name, response.Code, response.Body.String())
	}
	id := decodeBody[recordedResult](t, response).Result.ID
	r.ids[name], r.names[id] = id, name
}

// recordUnheaded records k1's passes at unheadedCommit and secondUnheadedCommit.
func (r *discoveryRig) recordUnheaded(t *testing.T) {
	t.Helper()
	r.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	r.record(t, passAtSecond, "k1", "pass", secondUnheadedCommit)
}

// linksTools makes the stand-in hold parityLinkedRepo, holding linkedUnheadedCommit and an open
// pull request 7 Dispatch stores no row of, and links that pull request to the rig's issue, so a
// result at that commit is recorded as of that repository.
func (r *discoveryRig) linksTools(t *testing.T) {
	t.Helper()
	r.stack.github.linksTo(parityLinked{held: []string{linkedUnheadedCommit}, states: map[int]string{7: "open"}})
	linkPullRequests(t, r.stack.rig.handler, r.issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
}

// recordLinked records k1's pass at linkedUnheadedCommit, which the record stores as of
// parityLinkedRepo.
func (r *discoveryRig) recordLinked(t *testing.T) {
	t.Helper()
	r.recordOfLinked(t, passAtLinked, "k1", linkedUnheadedCommit)
}

// recordOfLinked records a pass of check at commit, a commit parityLinkedRepo holds and the
// issue's own repository does not, as the result named name, and fails the test unless the record
// stores it as of parityLinkedRepo.
func (r *discoveryRig) recordOfLinked(t *testing.T, name, check, commit string) {
	t.Helper()
	r.record(t, name, check, "pass", commit)
	if repo := storedCommitRepo(t, r.stack.rig.database, displaymodel.CheckResult{ID: r.ids[name]}); repo == nil || *repo != parityLinkedRepo {
		t.Fatalf("%s is stored as of %v, want %s", name, repo, parityLinkedRepo)
	}
}

// spellCommitRepo stores repo as the commit_repo of the result the row named name. The record
// route stores one repository under two spellings: a result recorded at a head attributed to the
// issue keeps that head's repository as its stored row spells it, GitHub's spelling
// (headRepositoryOther), while one recorded through a link keeps the link's repository, lowercased.
func (r *discoveryRig) spellCommitRepo(t *testing.T, name, repo string) {
	t.Helper()
	if _, err := r.stack.rig.database.Pool.Exec(context.Background(),
		`update check_results set commit_repo = $2 where id = $1::uuid`, r.ids[name], repo); err != nil {
		t.Fatalf("store %s as the repository of %s: %v", repo, name, err)
	}
}

// storesDefaultBranch stores main as the default branch of each of repos, which the App can read,
// read at the clock's moment, as a pass that read it leaves it (storeDefaultBranch). A row whose
// answer needs a walk of a branch, and which does not test the read of that default branch, stores
// it first, so its first read owes the walk and one pass answers it.
func (r *discoveryRig) storesDefaultBranch(t *testing.T, repos ...string) {
	t.Helper()
	for _, repo := range repos {
		storeDefaultBranch(t, r.stack.rig.database, repo, "main", r.clock.now())
	}
}

// namesUnattributedPull makes GitHub name, for unheadedCommit, pull request 62 of parityRepo, open
// and headed there, whose title, body and branch name no issue, so its attribution reads its
// commit messages (delivery's attributeHead).
func (r *discoveryRig) namesUnattributedPull() {
	r.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullTitled(62, unheadedCommit, "Tidy the build")+"]"))
}

// pastHeadCommit is the head of pull request 62 where GitHub names it for unheadedCommit with its
// head past that commit (namesPullPast): a commit no result is recorded at.
const pastHeadCommit = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"

// namesPullPast makes GitHub name, for unheadedCommit, pull request 62 of parityRepo, open and
// headed past that commit at pastHeadCommit, whose title, body and branch name no issue, so its
// attribution reads its commit messages (delivery's attributeHead).
func (r *discoveryRig) namesPullPast() {
	r.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+parityOpenPullTitled(62, pastHeadCommit, "Tidy the build")+"]"))
}

// deletedForkPull is one open pull request of parityRepo as GitHub's answer naming a commit's pull
// requests lists it once the fork its head branch lived in is deleted: headed at head, titled
// title, its body empty and its head repository null.
func deletedForkPull(number int, head, title string) string {
	return fmt.Sprintf(`{"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
		"head":{"ref":"legion/x","sha":%q,"repo":null},"base":{"ref":"main"}}`,
		number, title, parityRepo, number, head)
}

// parityRepositoryAnswered is GitHub answering the read of parityRepo as the stand-in's script
// does: its name and its default branch, main.
var parityRepositoryAnswered = discoveryAnswered(fmt.Sprintf(`{"full_name":%q,"default_branch":"main"}`, parityRepo))

// linkedRepositoryAnswered is GitHub answering the read of parityLinkedRepo as the stand-in's script
// does once it holds that repository (parityGitHub.linksTo): its name and its default branch, main.
var linkedRepositoryAnswered = discoveryAnswered(fmt.Sprintf(`{"full_name":%q,"default_branch":"main"}`, parityLinkedRepo))

// read is caller's read of the rig's issue's results after one delivery reconcile pass has read what
// caller's read before it owed (readStored, drain): the answer the stored rows give once that pass
// has run, and the requests the pass made of the stand-in, by key.
func (r *discoveryRig) read(t *testing.T, caller discoveryCaller, what string) (issueResults, map[string]int) {
	t.Helper()
	return r.readAt(t, caller, noCommitNamed, what)
}

// readAt is read at the commit at names (`?at=`), and with no commit named where at is
// noCommitNamed.
func (r *discoveryRig) readAt(t *testing.T, caller discoveryCaller, at, what string) (issueResults, map[string]int) {
	t.Helper()
	r.readStoredAt(t, caller, at, what+", before the pass")
	asked := r.drain(t, "the pass after "+what)
	return r.readStoredAt(t, caller, at, what), asked
}

// readStored is one read of the rig's issue's results by caller, at the clock's moment, once every
// settlement and background write of the rig has landed, with no pass before it: what the stored
// rows answer. It fails the test where the read sent GitHub a request a results read never sends
// (requireOnlyTheCheckRunRead).
func (r *discoveryRig) readStored(t *testing.T, caller discoveryCaller, what string) issueResults {
	t.Helper()
	return r.readStoredAt(t, caller, noCommitNamed, what)
}

// readStoredAt is readStored at the commit at names (`?at=`), and with no commit named where at is
// noCommitNamed.
func (r *discoveryRig) readStoredAt(t *testing.T, caller discoveryCaller, at, what string) issueResults {
	t.Helper()
	settleAndQuiesce(t, r.stack.rig, r.stack.documentClock)
	path := "/api/v1/issues/" + r.issue + "/results"
	if at != noCommitNamed {
		path += "?at=" + at
	}
	before := r.stack.calls.snapshot()
	response := r.stack.rig.serve(r.caller.presenting(t, http.MethodGet, path, caller.token, nil))
	requireOnlyTheCheckRunRead(t, what+", by "+caller.who, r.stack.calls.since(before))
	if response.Code != http.StatusOK {
		t.Fatalf("%s, by %s: status=%d body=%s", what, caller.who, response.Code, response.Body.String())
	}
	read := decodeBody[issueResults](t, response)
	t.Logf("%s, by %s, answered %s", what, caller.who, r.summary(read))
	return read
}

// drain runs one delivery reconcile pass over the rig's database and its GitHub
// (drainResultsComparisonPass), which reads what the reads before it owed with the row's answers
// and faults in place, and answers the requests it made of the stand-in, by key.
func (r *discoveryRig) drain(t *testing.T, what string) map[string]int {
	t.Helper()
	before := r.github.snapshot()
	drainResultsComparisonPass(t, r.served)
	asked := r.github.since(before)
	t.Logf("%s asked GitHub %v", what, asked)
	return asked
}

// owesPulls is whether comparison_reads_owed holds a read of the pull requests of sha in repo.
func (r *discoveryRig) owesPulls(t *testing.T, repo, sha string) bool {
	t.Helper()
	return slices.ContainsFunc(owedReads(t, r.stack.rig.database), func(owed owedRead) bool {
		return owed.kind == "commit_pulls" && owed.repo == strings.ToLower(repo) && owed.sha == sha
	})
}

// outlivesTheAnsweredRead moves the results clock to the moment the answered read of the pull
// requests of sha in repo stops standing (commit_pull_reads.not_before, which the delivery
// reconcile stamps on its own clock), as the clock moves on its own between two reads, so the next
// read owes that read again.
func (r *discoveryRig) outlivesTheAnsweredRead(t *testing.T, repo, sha string) {
	t.Helper()
	var notBefore time.Time
	if err := r.stack.rig.database.Pool.QueryRow(context.Background(),
		`select not_before from commit_pull_reads where repo = lower($1) and sha = $2`, repo, sha).Scan(&notBefore); err != nil {
		t.Fatalf("read when the answered read of the pull requests of %s@%s stops standing: %v", repo, sha, err)
	}
	r.clock.set(notBefore)
}

// summary is read in short, for a failure and for comparing two reads: for each check, its bases in
// order of their names, the answer of its pass and each subject's state (passText, subjectTexts),
// and where each result stands (discoveryStandsText), each named as the row named it.
func (r *discoveryRig) summary(read issueResults) string {
	var checks []string
	for _, check := range read.Checks {
		bases := parityBases(check)
		slices.Sort(bases)
		results := make([]string, 0, len(check.Results))
		for _, result := range check.Results {
			name := r.names[result.ID]
			if name == "" {
				name = "a result Dispatch derived"
			}
			results = append(results, name+" "+discoveryStandsText(result.CommitStands))
		}
		compared := fmt.Sprint(bases)
		if check.ComparedNothing != "" {
			compared = "nothing (" + check.ComparedNothing + ")"
		}
		checks = append(checks, fmt.Sprintf("%s compared with %s, pass_stands %s at %v: %s",
			check.BlockID, compared, passText(check.PassStands), subjectTexts(check.PassStands), strings.Join(results, "; ")))
	}
	return strings.Join(checks, " | ")
}

// wantStands asserts that the result the row named result, of check, stands as want says, in
// discoveryStandsText's words.
func (r *discoveryRig) wantStands(t *testing.T, read issueResults, check, result, want string) {
	t.Helper()
	if got := discoveryStandsText(resultRead(t, read, check, r.ids[result]).CommitStands); got != want {
		t.Errorf("%s stands %q, want %q", result, got, want)
	}
}

// wantPass asserts what check answers the gate's question with, in passText's words, and the
// subjects it names, each with its state in subjectTexts' words, in any order.
func wantPass(t *testing.T, read issueResults, check, want string, subjects ...string) {
	t.Helper()
	stands := checkOf(t, read, check).PassStands
	if got := passText(stands); got != want {
		t.Errorf("%s answers pass_stands %q, want %q", check, got, want)
	}
	slices.Sort(subjects)
	if got := subjectTexts(stands); !slices.Equal(got, subjects) {
		t.Errorf("%s names the subjects %q, want %q", check, got, subjects)
	}
}

// wantComparedWith asserts what check compares with, each basis in short (parityBasisName), in
// the order the answer names them.
func wantComparedWith(t *testing.T, read issueResults, check string, want ...string) {
	t.Helper()
	if got := parityBases(checkOf(t, read, check)); !slices.Equal(got, want) {
		t.Errorf("%s compares with %q, want %q", check, got, want)
	}
}

// parityBases is what check compared with, each basis in short (parityBasisName).
func parityBases(check displaymodel.CheckBlock) []string {
	bases := make([]string, 0, len(check.ComparedWith))
	for _, basis := range check.ComparedWith {
		bases = append(bases, parityBasisName(&basis))
	}
	return bases
}

// wantAsked asserts that a pass asked GitHub count times for key.
func wantAsked(t *testing.T, asked map[string]int, key string, count int) {
	t.Helper()
	if asked[key] != count {
		t.Errorf("the pass asked GitHub for %s %d times, want %d (all it asked: %v)", key, asked[key], count, asked)
	}
}

// discoveryStandsText is where one result stands in short: its answer, the basis it stands at, the
// reason it is not known and the linked repository the answer is about, where each is given.
func discoveryStandsText(stands *model.ResultCommitStands) string {
	if stands == nil {
		return "no answer"
	}
	text := stands.Answer
	if stands.Basis != nil {
		text += " " + parityBasisName(stands.Basis)
	}
	if stands.Reason != "" {
		text += " (" + stands.Reason + ")"
	}
	if stands.Repo != "" {
		text += " of " + stands.Repo
	}
	return text
}

// passText is a check's answer to the gate's question in short: the answer, and its reason where
// it gives one.
func passText(stands displaymodel.CheckPassStands) string {
	if stands.Reason == "" {
		return stands.Answer
	}
	return stands.Answer + " (" + stands.Reason + ")"
}

// subjectTexts is each subject of a check's answer in short, in order: its basis (parityBasisName),
// its state and the state's reason where it gives one.
func subjectTexts(stands displaymodel.CheckPassStands) []string {
	each := make([]string, 0, len(stands.Subjects))
	for _, subject := range stands.Subjects {
		text := parityBasisName(&subject.Basis) + ": " + subject.Answer
		if subject.Reason != "" {
			text += " (" + subject.Reason + ")"
		}
		each = append(each, text)
	}
	slices.Sort(each)
	return each
}

// notKnown asserts the answer a failed discovery leaves on newDiscoveryIssue's issue, whose head's
// basis is head: k1's results at the commits no head names not known for read_failed, the result at
// each head standing there, and both checks not known for read_failed, k1 from the yes its pass at
// the head gives and k3 from the no its fail there gives, each subject keeping that state.
func notKnown(t *testing.T, rig *discoveryRig, read issueResults, head string) {
	t.Helper()
	rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
	rig.wantStands(t, read, "k1", passAtSecond, notKnownResult)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", notKnownPass, head+": yes")
	wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
}

// unplaced asserts the answer newDiscoveryIssue's issue gives where every discovery answered and
// named no pull request but no default branch of its repository is stored: k1's results at the
// commits no head names not known for read_failed, since nothing says the repository holds them
// elsewhere, the result at each head standing there, and both checks answering from their heads,
// k1 yes and k3 no, since no discovery could add a head to them.
func unplaced(t *testing.T, rig *discoveryRig, read issueResults, head string) {
	t.Helper()
	rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
	rig.wantStands(t, read, "k1", passAtSecond, notKnownResult)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
	wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)")
}

// keptAnswer asserts the answer newDiscoveryIssue's issue gives where every discovery answered and
// named no pull request: k1's results at the commits no head names at another commit, the result
// at each head standing there, k1 yes and k3 no.
func keptAnswer(t *testing.T, rig *discoveryRig, read issueResults, head string) {
	t.Helper()
	rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitOtherCommit)
	rig.wantStands(t, read, "k1", passAtSecond, model.CommitOtherCommit)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", model.PassStandsYes, head+": yes")
	wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)")
}

// headIsASubject asserts the answer newDiscoveryIssue's issue gives once pull request 62, open at
// unheadedCommit, is attributed to it: a head of both checks, k1's pass there standing at it, k1
// yes with a pass at each head, and k3 no.
func headIsASubject(t *testing.T, rig *discoveryRig, read issueResults, head string) {
	t.Helper()
	learned := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
	rig.wantStands(t, read, "k1", passAtUnheaded, model.CommitAtBasis+" "+learned)
	rig.wantStands(t, read, "k1", passAtSecond, model.CommitOtherCommit)
	rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
	wantPass(t, read, "k1", model.PassStandsYes, head+": yes", learned+": yes")
	wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", learned+": no (no_result)")
}

// historicalPass is the name of k1's pass at the index-th of the rate-limit row's commits.
func historicalPass(index int) string {
	return fmt.Sprintf("k1's pass at historical commit %d", index)
}

// storeHead writes pull request number of repo, open at unheadedCommit, through the writer every
// writer of pull_request_heads writes through (delivery.UpsertPullRequestHead), as a read at the
// clock's moment, newer than any answer the row holds, leaves it: attributed to issue where
// complete, from a read of every source of its attribution, and else from a read missing one,
// which keeps the attribution the row holds.
func (r *discoveryRig) storeHead(t *testing.T, repo string, number int, issue string, complete bool) {
	t.Helper()
	eventAt := r.clock.now()
	head := delivery.PullRequestHead{
		Repo: repo, Number: number, HeadSHA: unheadedCommit, HeadRef: "legion/x", BaseRef: "main",
		State: "open", AttributionSource: "none", AttributionComplete: complete, Title: "Tidy the build",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &eventAt,
	}
	if issue != "" {
		head.IssueKey, head.AttributionSource = &issue, "commit_message"
	}
	if err := delivery.UpsertPullRequestHead(context.Background(), r.stack.rig.database.Pool, nil, head); err != nil {
		t.Fatalf("write the head of %s#%d: %v", repo, number, err)
	}
}

// refuseHeadWrites makes the test's own database refuse every write of a pull_request_heads row of
// pull request number, as a database refuses a write it cannot make, until allowHeadWrites drops
// the refusal.
func refuseHeadWrites(t *testing.T, database *store.Store, number int) {
	t.Helper()
	for _, statement := range []string{
		`create function refuse_head_write() returns trigger language plpgsql as $$
		begin
			raise exception 'this test refuses the write of pull request %', new.number;
		end $$`,
		fmt.Sprintf(`create trigger refuse_head_write before insert or update on pull_request_heads
			for each row when (new.number = %d) execute function refuse_head_write()`, number),
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("refuse the writes of pull request %d: %v", number, err)
		}
	}
}

// allowHeadWrites drops refuseHeadWrites' refusal.
func allowHeadWrites(t *testing.T, database *store.Store) {
	t.Helper()
	for _, statement := range []string{
		`drop trigger refuse_head_write on pull_request_heads`,
		`drop function refuse_head_write()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("allow the writes of pull request heads again: %v", err)
		}
	}
}
