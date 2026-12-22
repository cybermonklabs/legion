package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// results_failed_discovery_test.go holds what a results read answers where it could not learn
// which pull requests carry a result's commit, and what it keeps of what it did learn. GitHub
// failing the read of the repository itself for a reason other than the App not seeing it, GitHub
// failing the read of the commit's pull requests, GitHub failing the read of a pull request's
// commit messages, or the comparison that holds the whole history of one past the 250 commits
// GitHub lists, so that its head, at the commit or past it, is stored without its attribution,
// and Dispatch's own read of the heads it stores at the commit failing each leave open whether
// that commit heads a pull request of the issue. A commit the issue's own repository and a linked
// one share is discovered in each, so a failed read of either leaves it open, whichever result at
// it a read walks first. So the result is not known, and neither is the answer of each
// `before_merge` check whose heads that read could have added to, while each head the check
// already names keeps the state its own results give it. The pull request the read
// missed may also be the issue's merge, so an `after_merge` or `default_branch` check of an issue
// with no known merge reads every result and its pass not known, keeping each basis it names, and
// one of an issue with a known merge reads not known each result of the repository whose read
// failed. A closed pull request that never merged is neither a head nor a merge, and leaves
// nothing open, and neither does a pull request whose whole history credits another issue, though
// the newest 250 commits GitHub lists of it name this one. A deleted fork's pull request, whose
// every read names no head repository, is
// attributed from every source it will have and leaves nothing open. A read whose GitHub answer
// came back and whose store of it failed answers from that answer, and a read cancelled while it
// held a commit's claim lets the claim go, so the next read asks GitHub at once. A linked
// repository two results' rows spell in two cases is one repository: one read asks GitHub for it
// once, for the discovery of their commit in it once and for the comparison of one of its branches
// with that commit once, as it asks once in each of two repositories for the discovery of a commit
// they share, and each result answers as a read of its own spelling alone answers it.

// The commits of the results whose pull requests a row's reads ask GitHub for: two of parityRepo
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
// requests gives, in standsText's and passText's words: a result not known for read_failed, and a
// check whose pass is not known for read_failed.
var (
	notKnownResult = model.CommitUnknown + " (" + model.ReasonReadFailed + ")"
	notKnownPass   = model.PassStandsUnknown + " (" + model.PassStandsReasonReadFailed + ")"
)

// TestAFailedDiscoveryLeavesTheCheckNotKnown reads, for each way the discovery of a result's
// commit can fail, an issue whose pull request 41 is open at headCommit, where k1 holds a pass and
// k3 a fail, and whose k1 holds passes at commits no head names. Each row runs on a Dispatch of its
// own, for a writer and for a read-only caller, and asserts what the HTTP answer and the stand-in's
// requests show: the result at a commit whose discovery failed, and every other result of its check
// at a commit no basis names, reads unknown for read_failed, never other_commit; each result at a
// head stands there; and each `before_merge` check whose heads the discovery could add to reads
// unknown for read_failed, from yes and from no alike, each subject keeping its own state. The rows
// of an `after_merge` or `default_branch` check (d1, m1) hold the branch rule: with no known merge
// a failed discovery in any repository leaves every result and the pass unknown for read_failed
// and keeps every basis, and with a known merge only the results of the repository whose discovery
// failed read unknown, the pass following the newest result that counts. The rows named controls
// hold the answers no failed discovery changes. Where every read answers, one read asks GitHub
// once for a linked repository that two results' rows spell in two cases and once for the pull
// requests of their commit in it, each result standing where a read of one spelling places it and
// naming the repository as its row does, and once in each repository for the pull requests of a
// commit the issue's own repository and a linked one share. Two results of a branch check (k5, k4)
// at one commit of a linked repository their rows spell in two cases ask GitHub once for the
// repository and once for the comparison of its branch with the commit, whether GitHub answers
// that comparison or answers it 404, each result answering as a read of its own spelling alone
// answers it and naming the repository as its row does.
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
			rig.github.answer(parityLinkedCall(parityRepository), discoveryAnswer{status: http.StatusNotFound, body: `{"message":"Not Found"}`})

			read, asked := rig.read(t, caller, "the read of a linked repository the App cannot see")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
			rig.wantStands(t, read, "d1", linkedTrunkPass,
				model.CommitUnknown+" ("+model.ReasonRepositoryUnreadable+") of "+parityLinkedRepo)
		})
	})

	t.Run("control: a read that names a commit answers the branch check for that commit alone and asks GitHub for no commit's pull requests, under the fault that leaves a default read not known", func(t *testing.T) {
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

	t.Run("commit-pulls answers a rate limit, so every later discovery under the installation is held with no request and reads unknown for read_failed, and so does each check whose heads they could add to", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			// One more commit than a read held to resultsReadConcurrency calls fetches at once, so at
			// least one discovery starts after the first ones have all reached GitHub.
			rig.served.resultsCallSlots = resultsReadConcurrency
			commits := make([]string, resultsReadConcurrency+1)
			for index := range commits {
				commits[index] = fmt.Sprintf("%040x", 0xc100+index)
				rig.record(t, historicalPass(index), "k1", "pass", commits[index])
			}
			gate := newPullsGate()
			rig.github.holds(gate.hold)
			before := rig.github.snapshot()
			response := rig.start(t, t.Context(), caller)
			started := make([]string, 0, resultsReadConcurrency)
			for range resultsReadConcurrency {
				started = append(started, testwait.Receive(t, "the read's first discoveries to reach GitHub", gate.arrived))
			}
			limited := started[0]
			gate.answer(limited, &discoveryRateLimited)
			ledger := ratelimit.New(rig.stack.rig.database.Pool)
			testwait.Eventually(t, "the GitHub client to record the installation's rate limit", func() bool {
				wait, _, err := ledger.Wait(t.Context(), githubapp.InstallationScope(standInInstallation))
				return err == nil && wait > 0
			})
			// Every discovery held here was sent before the limit was recorded; each answers as the
			// script does, and every discovery after it is the client's to hold.
			gate.release()
			read := rig.finish(t, testwait.Receive(t, "the read to answer", response), caller, "the read whose discovery GitHub answers a rate limit")
			asked := rig.github.since(before)
			t.Logf("the discoveries sent before the limit was recorded: %v; the one answered with the limit: %s", started, limited)
			for _, sha := range commits {
				if slices.Contains(started, sha) {
					wantAsked(t, asked, pullsKey(parityRepo, sha), 1)
					continue
				}
				wantAsked(t, asked, pullsKey(parityRepo, sha), 0)
			}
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

	t.Run("a writer's read fails the discovery, and a writer's and a read-only read inside its claim read unknown for read_failed from it with no request", func(t *testing.T) {
		t.Parallel()
		rig, head := newDiscoveryIssue(t, appKey, false)
		rig.recordUnheaded(t)
		rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
		read, asked := rig.read(t, discoveryWriter, "the writer's read whose discovery GitHub answers 502")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
		notKnown(t, rig, read, head)
		rig.clock.advance(time.Minute)
		for _, caller := range discoveryCallers {
			read, asked := rig.read(t, caller, "a read inside the failed discovery's claim")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			notKnown(t, rig, read, head)
		}
	})

	t.Run("a read-only read alone fails the discovery: it reads unknown for read_failed, stores nothing and takes no claim, so the next read asks GitHub again", func(t *testing.T) {
		t.Parallel()
		rig, head := newDiscoveryIssue(t, appKey, false)
		rig.recordUnheaded(t)
		rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)
		stored := parityStored(t, rig.stack.rig.database)
		read, asked := rig.read(t, discoveryReadOnly, "the read-only read whose discovery GitHub answers 502")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
		notKnown(t, rig, read, head)
		if got := parityStored(t, rig.stack.rig.database); got != stored {
			t.Errorf("the read-only read changed the stored rows; it found\n%s\nand left\n%s", stored, got)
		}
		if rig.served.commitPulls.Refuses(parityRepo, unheadedCommit, rig.clock.now()) {
			t.Errorf("the read-only read left a claim on %s, want none", unheadedCommit)
		}
		rig.clock.advance(time.Minute)
		read, asked = rig.read(t, discoveryWriter, "the writer's read after it")
		wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
		notKnown(t, rig, read, head)
	})

	t.Run("the read of the heads Dispatch stores at the commit fails, so its result reads unknown for read_failed and never as a commit no head names", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.served.storedHeadsReadContext = func(ctx context.Context, _, sha string) context.Context {
				if sha != unheadedCommit {
					return ctx
				}
				failing, cancel := context.WithCancel(ctx)
				cancel()
				return failing
			}
			read, _ := rig.read(t, caller, "the read whose read of the stored heads fails")
			notKnown(t, rig, read, head)
		})
	})

	t.Run("a pull request at the commit whose commit messages GitHub fails to list is stored without its attribution, so the check reads unknown for read_failed", func(t *testing.T) {
		t.Parallel()
		t.Run("a writer's read stores the row, and writers' and read-only reads before the reconcile reads it and past the claim's span read it", func(t *testing.T) {
			t.Parallel()
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesUnattributedPull()
			rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
			read, asked := rig.read(t, discoveryWriter, "the writer's read that stores the row without its attribution")
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			notKnown(t, rig, read, head)
			for _, caller := range []discoveryCaller{discoveryWriter, discoveryReadOnly, discoveryWriter, discoveryReadOnly} {
				read, asked := rig.read(t, caller, "a read before the reconcile reads the row")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
				notKnown(t, rig, read, head)
			}
			rig.clock.advance(delivery.CommitPullReadStaleAfter)
			// Past the span nothing holds the pair, so the read-only read, first, answers the
			// commit for its own request alone from one ask of GitHub; the writer's read after it
			// claims the pair.
			read, asked = rig.read(t, discoveryReadOnly, "the read-only read past the claim's span")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			notKnown(t, rig, read, head)
			read, _ = rig.read(t, discoveryWriter, "the writer's read past the claim's span")
			notKnown(t, rig, read, head)
		})
		t.Run("a read-only read alone reads it from its own answer", func(t *testing.T) {
			t.Parallel()
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesUnattributedPull()
			rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
			read, asked := rig.read(t, discoveryReadOnly, "the read-only read whose commit-message read fails")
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

	t.Run("past the claim's span, with the commit messages answering, the read reads the commit through past the row and its head is a subject", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesUnattributedPull()
			rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
			rig.read(t, discoveryWriter, "the writer's read that stores the row without its attribution")
			rig.clock.advance(delivery.CommitPullReadStaleAfter)
			rig.github.answer(messagesKey(parityRepo, 62), discoveryAnswered(fmt.Sprintf(`[{"sha":%q,"commit":{"message":%q}}]`, unheadedCommit, rig.issue+": the work")))
			stored := parityStored(t, rig.stack.rig.database)
			read, _ := rig.read(t, caller, "the read past the claim's span")
			headIsASubject(t, rig, read, head)
			if caller == discoveryReadOnly {
				if got := parityStored(t, rig.stack.rig.database); got != stored {
					t.Errorf("the read-only read changed the stored rows; it found\n%s\nand left\n%s", stored, got)
				}
				return
			}
			row := fmt.Sprintf("pull request head %s#62 at %s, base main, open, issue %s", parityRepo, unheadedCommit, rig.issue)
			if rows := parityRows(t, rig.stack.rig.database); !rows[row] {
				t.Errorf("the writer's read left the rows %v, want %s among them", slices.Sorted(maps.Keys(rows)), row)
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
			rig.read(t, discoveryWriter, "the writer's read that stores the row without its attribution")
			rig.storeHead(t, parityRepo, 62, rig.issue, true)
			read, _ := rig.read(t, caller, "the read after the complete write")
			headIsASubject(t, rig, read, head)
		})
	})

	t.Run("a pull request GitHub names for the commit, headed past it, whose commit messages GitHub fails to list reads unknown for read_failed, and a read inside the writer's failed claim asks GitHub nothing and reads the same", func(t *testing.T) {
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
			if caller == discoveryReadOnly {
				// The read-only read took no claim, so the writer's read after it claims the commit
				// and asks GitHub itself.
				read, asked = rig.read(t, discoveryWriter, "the writer's read after the read-only one")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
				notKnown(t, rig, read, head)
			}
			row := fmt.Sprintf("pull request head %s#62 at %s, base main, open, issue none", parityRepo, pastHeadCommit)
			if rows := parityRows(t, rig.stack.rig.database); !rows[row] {
				t.Errorf("the writer's read left the rows %v, want %s among them", slices.Sorted(maps.Keys(rows)), row)
			}
			rig.clock.advance(time.Minute)
			for _, inside := range discoveryCallers {
				read, asked := rig.read(t, inside, "a read inside the writer's failed claim")
				wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
				wantAsked(t, asked, messagesKey(parityRepo, 62), 0)
				notKnown(t, rig, read, head)
			}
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

	t.Run("a pull request at the commit past the 250 commits GitHub lists, whose history GitHub fails to compare at every try, leaves the check unknown for read_failed", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.namesUnattributedPull()
			rig.answersLongHistory(func(i int) string { return fmt.Sprintf("step %d", i) }, &discoveryBadGateway)
			read, asked := rig.read(t, caller, "the read whose pull request's history GitHub fails to compare")
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			wantAsked(t, asked, parityCompare+" of "+parityRepo, pageAttempts)
			notKnown(t, rig, read, head)
		})
	})

	t.Run("a pull request at the commit whose whole history credits another issue changes no answer and leaves no read_failed", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			other := issueInRepository(t, rig.stack.rig.handler, "FDA", parityRepo, "Work a commit older than the newest 250 names").Key
			baseline, _ := rig.read(t, discoveryReadOnly, "the read before GitHub names the pull request")
			rig.namesUnattributedPull()
			// The newest 250 commits name the rig's issue and an older one names the other: the cut
			// list would credit the rig's issue, and the whole history credits the other.
			rig.answersLongHistory(func(i int) string {
				switch i {
				case 10:
					return "An older step\n\nDispatch: " + other
				case 280:
					return "A newer step\n\nDispatch: " + rig.issue
				}
				return fmt.Sprintf("step %d", i)
			}, nil)
			read, asked := rig.read(t, caller, "the read whose pull request's whole history credits another issue")
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			wantAsked(t, asked, parityCompare+" of "+parityRepo, 1)
			keptAnswer(t, rig, read, head)
			if got, want := rig.summary(read), rig.summary(baseline); got != want {
				t.Errorf("the pull request credited to %s changed the answer:\n%s\nwant the answer without it:\n%s", other, got, want)
			}
			if summary := rig.summary(read); strings.Contains(summary, model.ReasonReadFailed) {
				t.Errorf("the pull request credited to %s left read_failed in %s", other, summary)
			}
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

					read, asked := rig.read(t, caller, "the read whose discovery names the closed unmerged pull request")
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
				// The incomplete write took the row's whole-read marker, so the read reads the pull
				// request's history again before it takes the row as this issue's head. GitHub answers
				// that history whole, updated after the incomplete write, or the read's answer would
				// be older than the row and not apply.
				rig.answersOneCommit("Tidy the build\n\nDispatch: "+rig.issue, rig.clock.now().Add(time.Minute))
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

	t.Run("a row attributed to this issue by an earlier write and written since from a read missing a source, whose history GitHub fails to list when the read reads it again, stays a basis that reads unknown for read_failed", func(t *testing.T) {
		t.Parallel()
		atRow := fmt.Sprintf("pull request 62 at %.7s", unheadedCommit)
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			storeParityHead(t, rig.stack.rig.database, 62, unheadedCommit, rig.issue, rig.clock.now().Add(-time.Hour))
			rig.storeHead(t, parityRepo, 62, "", false)
			rig.answersOneCommit("Tidy the build\n\nDispatch: "+rig.issue, rig.clock.now().Add(time.Minute))
			rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
			read, asked := rig.read(t, caller, "the read whose read again of the row's history fails")
			wantAsked(t, asked, parityPull+" of "+parityRepo, 1)
			wantAsked(t, asked, messagesKey(parityRepo, 62), 1)
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
			rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
			rig.wantStands(t, read, "k1", passAtSecond, model.CommitOtherCommit)
			rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
			wantPass(t, read, "k1", model.PassStandsUnknown, head+": yes", atRow+": unknown (read_failed)")
			wantPass(t, read, "k3", model.PassStandsNo, head+": no (fail)", atRow+": unknown (read_failed)")
		})
	})

	t.Run("a deleted fork's pull request at the result's commit, whose read names no head repository, is attributed for good: the check answers from that attribution, reads no read_failed, and a later read asks GitHub nothing for it", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			// Titled after the issue, which a head outside the repository attributes nobody by.
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered("["+deletedForkPull(63, unheadedCommit, rig.issue+" the work")+"]"))
			read, asked := rig.read(t, caller, "the read whose discovery names a deleted fork's pull request at the commit")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			keptAnswer(t, rig, read, head)
			if caller == discoveryReadOnly {
				read, _ = rig.read(t, discoveryWriter, "the writer's read that stores the deleted fork's row")
				keptAnswer(t, rig, read, head)
			}
			row := fmt.Sprintf("pull request head %s#63 at %s, base main, open, issue none", parityRepo, unheadedCommit)
			if rows := parityRows(t, rig.stack.rig.database); !rows[row] {
				t.Errorf("the writer's read left the rows %v, want %s among them", slices.Sorted(maps.Keys(rows)), row)
			}
			// Past the claim's span the stored row answers alone.
			rig.clock.advance(delivery.CommitPullReadStaleAfter)
			for _, later := range discoveryCallers {
				read, asked := rig.read(t, later, "a read past the claim's span")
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

	t.Run("the read of the repository answers 500, so every result no basis names reads unknown for read_failed and so does each check whose heads its discovery could add to, and the read after GitHub recovers asks the repository again", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			repository := parityRepository + " of " + parityRepo
			rig.github.answer(repository, discoveryServerError)
			read, asked := rig.read(t, caller, "the read whose read of the repository GitHub answers 500")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			notKnown(t, rig, read, head)
			rig.github.answer(repository, parityRepositoryAnswered)
			read, asked = rig.read(t, caller, "the read once GitHub answers the repository again")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
			keptAnswer(t, rig, read, head)
		})
	})

	t.Run("the read of the repository answers a rate limit, so every result no basis names reads unknown for read_failed and so does each check whose heads its discovery could add to, and the read once the limit lapses asks the repository again", func(t *testing.T) {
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

	t.Run("the read of a linked repository answers 500, so its result reads unknown for read_failed naming it and every other result no basis names reads unknown naming none, each check whose heads its discovery could add to reads the same, and the read after GitHub recovers asks that repository again", func(t *testing.T) {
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
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 0)
			rig.wantStands(t, read, "k1", passAtLinked, notKnownResult+" of "+parityLinkedRepo)
			notKnown(t, rig, read, head)
			rig.github.answer(repository, linkedRepositoryAnswered)
			read, asked = rig.read(t, caller, "the read once GitHub answers the linked repository again")
			wantAsked(t, asked, repository, 1)
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 1)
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

	t.Run("an own and a linked result at one commit, the linked repository's read answering 500 and the own discovery answering: each repository's discovery of the commit runs, so the linked result reads unknown for read_failed naming that repository, and so does each check whose heads its discovery could add to, in either walk order", func(t *testing.T) {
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
					wantAsked(t, asked, pullsKey(parityLinkedRepo, sharedCommit), 0)
					rig.wantStands(t, read, "k1", linkedAtShared, notKnownResult+" of "+parityLinkedRepo)
					rig.wantStands(t, read, "k1", ownAtShared, notKnownResult)
					rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
					rig.wantStands(t, read, "k3", failAtHead, model.CommitAtBasis+" "+head)
					wantPass(t, read, "k1", notKnownPass, head+": yes")
					wantPass(t, read, "k3", notKnownPass, head+": no (fail)")
				})
			})
		}
	})

	t.Run("control: an own and a linked result at one commit, with the linked repository's read answering, each stand at another commit and each check keeps its answer, and the read asks GitHub once for the commit's pull requests in each repository, in either walk order", func(t *testing.T) {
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
	t.Run("two results at one commit of a linked repository no basis names, their rows spelling the repository in two cases, every read answering: the read asks GitHub once for the repository and once for the commit's pull requests, as it does where both rows spell it alike, and each result stands at another commit naming the repository as its row does, whichever spelling is walked first", func(t *testing.T) {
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
	// pull request 41 open at headCommit, as the rig of the k5 row below is, with check's passes
	// olderAtLinked and newerAtLinked recorded at linkedUnheadedCommit once links has set up the
	// linked repository, and their rows then spelling that repository older and newer.
	spelledPairRig := func(t *testing.T, check, older, newer string, links func(t *testing.T, rig *discoveryRig)) *discoveryRig {
		t.Helper()
		rig := newDiscoveryRig(t, appKey, "FDT")
		rig.upload(t, siblingChecks+"\n"+afterMergeAndDefaultChecks)
		storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
		links(t, rig)
		rig.recordOfLinked(t, olderAtLinked, check, linkedUnheadedCommit)
		rig.recordOfLinked(t, newerAtLinked, check, linkedUnheadedCommit)
		rig.spellCommitRepo(t, olderAtLinked, older)
		rig.spellCommitRepo(t, newerAtLinked, newer)
		return rig
	}

	t.Run("two default_branch results at one commit of a linked repository whose default branch carries it, their rows spelling the repository in two cases: the read asks GitHub once for the repository and once for the comparison of its default branch with the commit, and each result stands at that branch named as its row names the repository, as a read of its spelling alone places it, whichever spelling is walked first", func(t *testing.T) {
		t.Parallel()
		for _, spelled := range spelledPairs {
			t.Run(spelled.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := spelledPairRig(t, "k5", spelled.older, spelled.newer, func(t *testing.T, rig *discoveryRig) { rig.linksTools(t) })
					// GitHub answers that main, the linked repository's default branch, carries the
					// commit: the one comparison the read makes in that repository.
					rig.github.answer(parityLinkedCall(parityCompare), discoveryAnswered(`{"status":"behind"}`))
					read, asked := rig.read(t, caller, "the read of the two default_branch results")
					wantAsked(t, asked, parityLinkedCall(parityRepository), 1)
					wantAsked(t, asked, parityLinkedCall(parityCompare), 1)
					wantComparedWith(t, read, "k5", "branch main")
					rig.wantStands(t, read, "k5", olderAtLinked, model.CommitAtBasis+" branch main of "+spelled.older)
					rig.wantStands(t, read, "k5", newerAtLinked, model.CommitAtBasis+" branch main of "+spelled.newer)
					wantPass(t, read, "k5", model.PassStandsYes)
				})
			})
		}
	})

	t.Run("two after_merge results at one commit of a linked repository where the issue's link merged into main, their rows spelling the repository in two cases, GitHub answering the comparison of main with the commit 404: the read asks GitHub once for the repository and once for that comparison, and each result reads unknown for read_failed naming the repository as its row does, as a read of its spelling alone answers it, whichever spelling is walked first", func(t *testing.T) {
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
					// comparison naming a commit it cannot find: the one comparison the read makes in
					// that repository.
					rig.github.answer(parityLinkedCall(parityCompare), discoveryAnswer{status: http.StatusNotFound, body: `{"message":"Not Found"}`})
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

	t.Run("the read of a linked repository answers 500, so a default_branch result at a commit of it reads unknown for read_failed naming it, not repository_unreadable, and the read after GitHub recovers places it at another commit of that repository", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDL")
			rig.upload(t, siblingChecks+"\n"+afterMergeAndDefaultChecks)
			storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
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
			read, asked = rig.read(t, caller, "the read once GitHub answers the linked repository again")
			wantAsked(t, asked, repository, 1)
			rig.wantStands(t, read, "k5", trunkAtLinked, model.CommitOtherCommit+" of "+parityLinkedRepo)
		})
	})

	t.Run("control: a repository the App cannot read keeps repository_unreadable", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.stack.github.loseRepository()
			read, asked := rig.read(t, caller, "the read of a repository the App lost")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			unreadable := model.CommitUnknown + " (" + model.ReasonRepositoryUnreadable + ")"
			rig.wantStands(t, read, "k1", passAtUnheaded, unreadable)
			rig.wantStands(t, read, "k1", passAtSecond, unreadable)
			rig.wantStands(t, read, "k1", passAtHead, model.CommitAtBasis+" "+head)
		})
	})

	t.Run("control: inside the claim of a read whose discovery answered, the stored rows answer", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig, head := newDiscoveryIssue(t, appKey, false)
			rig.recordUnheaded(t)
			rig.read(t, discoveryWriter, "the writer's read that claims the commits")
			// GitHub now names an open pull request of the issue headed at the commit, and no
			// event tells Dispatch of it.
			rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
			rig.clock.advance(time.Minute)
			read, asked := rig.read(t, caller, "the read inside the claim")
			wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 0)
			keptAnswer(t, rig, read, head)
		})
	})
}

// TestAFailedDiscoveryReadsTheChecksThatNameTheirCIRepo holds TestAFailedDiscoveryLeavesTheCheckNotKnown's
// rule for the checks whose Verification document names a ci_repo: a check CI proves whose heads
// the failed discovery could add to reads unknown for read_failed, its subject keeping its runs'
// answer, while one whose ci_repo names another repository keeps its answer; a branch check
// scoped by ci_repo with no known merge reads unknown for read_failed when the discovery of a
// repository that could hold its merge fails, a result of a linked repository whose discovery
// failed naming that repository; a default_branch check scoped to the issue's own repository keeps
// its answer when only a linked discovery fails; and a default_branch check scoped to a linked
// repository keeps the check's spelling of that repository when the result's row spells it in
// another case.
func TestAFailedDiscoveryReadsTheChecksThatNameTheirCIRepo(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)

	t.Run("a check CI proves whose heads the failed discovery could add to reads unknown for read_failed, its subject keeping its runs' answer, and a check whose ci_repo names another repository keeps its answer", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDC")
			rig.upload(t, ciCheckBlock("c1", ciCheckKept)+"\n"+
				ciCheckBlock("c2", ciCheckOrdinary+` ci_check="go-vet" ci_repo="`+parityRepo+`"`)+"\n"+parityBeforeMergeCheck)
			storeParityHead(t, rig.stack.rig.database, 41, headCommit, rig.issue, rig.clock.now().Add(-time.Hour))
			head := fmt.Sprintf("pull request 41 at %.7s", headCommit)
			rig.stack.github.listsRuns(headCommit, completedRun(11, ciCheckRun, "success"), completedRun(12, "go-vet", "success"))
			rig.linksTools(t)
			rig.recordLinked(t)
			rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryServerError)

			read, asked := rig.read(t, caller, "the read whose discovery of the linked commit fails")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), 1)
			rig.wantStands(t, read, "k1", passAtLinked, notKnownResult+" of "+parityLinkedRepo)
			wantPass(t, read, "k1", notKnownPass, head+": no (no_result)")
			wantPass(t, read, "c1", notKnownPass, head+": yes")
			wantPass(t, read, "c2", model.PassStandsYes, head+": yes")
		})
	})

	// A check whose ci_repo scopes it keeps the same rule: the failed discovery of its own
	// repository can hide the merge that decides it, and for a check scoped to a linked repository,
	// whose merge may be in any repository, so can the failed discovery of any repository.
	t.Run("a branch check scoped by ci_repo with no known merge reads unknown for read_failed when commit-pulls exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, check, scope string
			// recorded is whether the check holds a pass at a commit of its default branch.
			recorded bool
			bases    []string
			nothing  string
		}{
			{"default_branch scoped to the issue's own repository", "d1", `when="default_branch" ci_repo="` + parityRepo + `"`, true, []string{"branch main"}, ""},
			{"after_merge scoped to the issue's own repository", "m1", `when="after_merge" ci_repo="` + parityRepo + `"`, true, nil, model.ReasonReadFailed},
			{"after_merge scoped to a linked repository", "m1", `when="after_merge" ci_repo="` + parityLinkedRepo + `"`, false, nil, model.ReasonReadFailed},
		} {
			t.Run(row.name, func(t *testing.T) {
				t.Parallel()
				forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
					rig := newDiscoveryRig(t, appKey, "FDS")
					rig.linksTools(t)
					rig.upload(t, parityBeforeMergeCheck+"\n"+ciCheckBlock(row.check, ciCheckOrdinary+" "+row.scope))
					rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
					const branchPass = "the scoped branch check's pass before the missed merge"
					if row.recorded {
						rig.record(t, branchPass, row.check, "pass", secondUnheadedCommit)
					}
					rig.stack.github.answersCompare(func(base, head string) (int, string) {
						if base == "main" && head == secondUnheadedCommit {
							return http.StatusOK, "behind"
						}
						return http.StatusOK, "diverged"
					})
					merged := strings.Replace(parityOpenPull(62, unheadedCommit, rig.issue),
						`"state":"open","merged":false`,
						fmt.Sprintf(`"state":"closed","merged":true,"merged_at":"2026-11-20T12:00:00Z","merge_commit_sha":%q`, mergeCommit), 1)
					rig.stack.github.answersPulls(func(string) string { return merged })
					rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryBadGateway)

					read, asked := rig.read(t, caller, "the read whose failed discovery hides the issue's merge from a scoped check")
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), pageAttempts)
					wantComparedWith(t, read, row.check, row.bases...)
					if nothing := checkOf(t, read, row.check).ComparedNothing; nothing != row.nothing {
						t.Errorf("%s compares with nothing for %q, want %q", row.check, nothing, row.nothing)
					}
					if row.recorded {
						rig.wantStands(t, read, row.check, branchPass, notKnownResult)
					}
					wantPass(t, read, row.check, notKnownPass)
				})
			})
		}
	})

	t.Run("default_branch scoped to a linked repository with no known merge reads its result there unknown for read_failed naming that repository when that repository's discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDLB")
			rig.upload(t, parityBeforeMergeCheck+"\n"+ciCheckBlock("d1", ciCheckOrdinary+` when="default_branch" ci_repo="`+parityLinkedRepo+`"`))
			rig.linksTools(t)
			rig.recordLinked(t)
			rig.recordOfLinked(t, linkedTrunkPass, "d1", linkedUnheadedCommit)
			// The linked main carries the commit, so only the merge the failed discovery may have
			// missed leaves the result unknown.
			rig.github.answer(parityLinkedCall(parityCompare), discoveryAnswered(`{"status":"behind"}`))
			rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)

			read, asked := rig.read(t, caller, "the read whose failed linked discovery may hide the issue's first merge from a check scoped to that repository")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
			wantComparedWith(t, read, "d1", "branch main of "+parityLinkedRepo)
			rig.wantStands(t, read, "d1", linkedTrunkPass, notKnownResult+" of "+parityLinkedRepo)
			wantPass(t, read, "d1", notKnownPass)
		})
	})

	t.Run("default_branch scoped to the issue's own repository keeps its answer when only a linked discovery exhausts its 502 retries", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDO")
			rig.upload(t, parityBeforeMergeCheck+"\n"+ciCheckBlock("d1", ciCheckOrdinary+` when="default_branch" ci_repo="`+parityRepo+`"`))
			rig.stack.github.answersCompare(func(string, string) (int, string) { return http.StatusOK, "behind" })
			rig.linksTools(t)
			rig.recordLinked(t)
			rig.record(t, trunkPass, "d1", "pass", secondUnheadedCommit)
			rig.github.answer(pullsKey(parityLinkedRepo, linkedUnheadedCommit), discoveryBadGateway)

			read, asked := rig.read(t, caller, "the read whose only failed discovery is of the linked repository")
			wantAsked(t, asked, pullsKey(parityLinkedRepo, linkedUnheadedCommit), pageAttempts)
			wantComparedWith(t, read, "d1", "branch main")
			rig.wantStands(t, read, "d1", trunkPass, model.CommitAtBasis+" branch main")
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})

	t.Run("default_branch scoped to a linked repository keeps the check's basis spelling when the result row uses another case", func(t *testing.T) {
		t.Parallel()
		forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
			rig := newDiscoveryRig(t, appKey, "FDSPELL")
			rig.upload(t, ciCheckBlock("d1", ciCheckOrdinary+` when="default_branch" ci_repo="`+parityLinkedRepo+`"`))
			rig.linksTools(t)
			const branchPass = "the scoped linked branch's pass"
			rig.recordOfLinked(t, branchPass, "d1", linkedUnheadedCommit)
			rig.spellCommitRepo(t, branchPass, "Acme/Tools")
			rig.github.answer(parityLinkedCall(parityCompare), discoveryAnswered(`{"status":"behind"}`))

			read, _ := rig.read(t, caller, "the scoped linked branch read with a differently cased result repository")
			compared := checkOf(t, read, "d1").ComparedWith
			if len(compared) != 1 || compared[0].Repo != parityLinkedRepo {
				t.Fatalf("the scoped check's basis is %+v, want repository %s", compared, parityLinkedRepo)
			}
			rig.wantStands(t, read, "d1", branchPass, model.CommitAtBasis+" branch main of "+parityLinkedRepo)
			wantPass(t, read, "d1", model.PassStandsYes)
		})
	})
}

// trunkPass is the name of d1's pass at a commit of the own repository's default branch, and
// linkedTrunkPass of d1's pass at a commit of parityLinkedRepo.
const (
	trunkPass       = "d1's pass at a commit of the own default branch"
	linkedTrunkPass = "d1's pass at a commit of the linked repository"
)

// TestAResultsReadUsesItsOwnAnswerWhenTheStoreFails reads, through the real route, a result's
// commit GitHub names an open pull request of the issue for, headed at that commit, while the
// test's own database refuses the write of that pull request's row: once with no row of the answer
// written before it, and once after an earlier row of the same answer is written. The read whose
// store failed answers from what GitHub answered it, as the read whose store succeeds answers, and
// lets the commit go with no claim, failed mark or settle, so the next read, a writer's or a
// read-only caller's, asks GitHub at once and answers the same; the row written before the failure
// stays stored. Each failure's control is a Dispatch of its own whose store succeeds.
func TestAResultsReadUsesItsOwnAnswerWhenTheStoreFails(t *testing.T) {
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
			control, _ := healthy.read(t, discoveryWriter, "the writer's read whose store succeeds")
			healthy.wantStands(t, control, "k1", passAtUnheaded, fmt.Sprintf("%s pull request 61 at %.7s", model.CommitAtBasis, unheadedCommit))
			oracle := healthy.summary(control)
			for _, next := range discoveryCallers {
				t.Run("then "+next.who+"'s read", func(t *testing.T) {
					t.Parallel()
					rig := newStoreFailureRig(t, appKey, failure.pulls)
					refuseHeadWrites(t, rig.stack.rig.database, 61)
					read, asked := rig.read(t, discoveryWriter, "the writer's read whose store fails")
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
					if got := rig.summary(read); got != oracle {
						t.Errorf("the read whose store failed answered\n%s\nwant the answer of the read whose store succeeds\n%s", got, oracle)
					}
					if rig.served.commitPulls.Refuses(parityRepo, unheadedCommit, rig.clock.now()) {
						t.Errorf("the read whose store failed left a claim, a failed mark or a settle on %s, want none", unheadedCommit)
					}
					allowHeadWrites(t, rig.stack.rig.database)
					rows := parityRows(t, rig.stack.rig.database)
					if failure.written != "" && !rows[failure.written+rig.issue] {
						t.Errorf("the stored rows are %v, want %s among them", slices.Sorted(maps.Keys(rows)), failure.written+rig.issue)
					}
					read, asked = rig.read(t, next, "the read after the failed store")
					wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
					if got := rig.summary(read); got != oracle {
						t.Errorf("the read after the failed store answered\n%s\nwant the answer of the read whose store succeeds\n%s", got, oracle)
					}
				})
			}
		})
	}
}

// TestCancelledClaimedDiscoveryReleasesTheClaimImmediately cancels a writer's results read while
// the read holds a commit's claim and waits on GitHub for that commit's pull requests, on the path
// where the read claims the commit after its speculative reads: a claim another read holds makes
// those reads pass the commit over, and the results clock moves past that claim's span while the
// read waits between the two (server.resultsPrefetched), so the read's own claim is granted and it
// asks GitHub itself. Once the cancelled read has returned, no claim, failed mark or settle holds
// the commit, and the next read asks GitHub at once and stands its result at the head GitHub names.
// TestCancelledResultsPrefetchLeavesNoClaimsOrStoredAnswers holds the speculative reads' own path.
func TestCancelledClaimedDiscoveryReleasesTheClaimImmediately(t *testing.T) {
	t.Parallel()
	rig := newDiscoveryRig(t, fixtureAppPEM(t), "FDX")
	rig.upload(t, parityBeforeMergeCheck)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	if !rig.served.commitPulls.Claim(parityRepo, unheadedCommit, rig.clock.now()) {
		t.Fatalf("the test's own claim on %s was refused", unheadedCommit)
	}
	key := pullsKey(parityRepo, unheadedCommit)
	asked := make(chan struct{}, 1)
	var holding sync.Once
	rig.github.holds(func(_ http.ResponseWriter, r *http.Request, at string) bool {
		held := false
		if at == key {
			holding.Do(func() { held = true })
		}
		if !held {
			return false
		}
		asked <- struct{}{}
		select {
		case <-r.Context().Done():
		case <-t.Context().Done():
		}
		return true
	})
	prefetched, resume := make(chan struct{}), make(chan struct{})
	var pausing sync.Once
	rig.served.resultsPrefetched = func() {
		pausing.Do(func() {
			prefetched <- struct{}{}
			select {
			case <-resume:
			case <-t.Context().Done():
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	before := rig.github.snapshot()
	response := rig.start(t, ctx, discoveryWriter)
	testwait.Receive(t, "the read to finish its speculative reads", prefetched)
	rig.clock.advance(delivery.CommitPullReadStaleAfter)
	close(resume)
	testwait.Receive(t, "the read to ask GitHub for the commit under its own claim", asked)
	if !rig.served.commitPulls.Refuses(parityRepo, unheadedCommit, rig.clock.now()) {
		t.Fatalf("no claim holds %s while the read asks GitHub about it, want the read's own", unheadedCommit)
	}
	cancel()
	testwait.Receive(t, "the cancelled read to return", response)
	wantAsked(t, rig.github.since(before), key, 1)
	if rig.served.commitPulls.Refuses(parityRepo, unheadedCommit, rig.clock.now()) {
		t.Errorf("the cancelled read left a claim, a failed mark or a settle on %s, want none, so the next read asks GitHub at once", unheadedCommit)
	}
	rig.github.answer(key, discoveryAnswered(parityOpenPull(61, unheadedCommit, rig.issue)))
	read, made := rig.read(t, discoveryWriter, "the read after the cancelled one")
	wantAsked(t, made, key, 1)
	rig.wantStands(t, read, "k1", passAtUnheaded, fmt.Sprintf("%s pull request 61 at %.7s", model.CommitAtBasis, unheadedCommit))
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
// limit, the App refused that read; and a 403 that is one, the installation's budget spent.
var (
	discoveryBadGateway  = discoveryAnswer{status: http.StatusBadGateway, body: `{"message":"Bad Gateway"}`}
	discoveryServerError = discoveryAnswer{status: http.StatusInternalServerError, body: `{"message":"Internal Server Error"}`}
	discoveryRefused     = discoveryAnswer{status: http.StatusForbidden, body: `{"message":"Resource not accessible by integration"}`}
	discoveryRateLimited = discoveryAnswer{
		status: http.StatusForbidden,
		header: map[string]string{"X-RateLimit-Remaining": "0", "Retry-After": "60"},
		body:   fmt.Sprintf(`{"message":"API rate limit exceeded for installation ID %d."}`, standInInstallation),
	}
)

// discoveryAnswered is GitHub answering body.
func discoveryAnswered(body string) discoveryAnswer {
	return discoveryAnswer{status: http.StatusOK, body: body}
}

// discoveryAnsweredJSON is GitHub answering body as JSON.
func discoveryAnsweredJSON(body any) discoveryAnswer {
	text, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return discoveryAnswered(string(text))
}

// discoveryGitHub is what a row puts before its stand-in's script (parityGitHub.intercepts): the
// requests the stand-in served, by the key each is read by (discoveryKey), the answers the row
// gives in the script's place, by key, and the row's hold, where it sets one, which sees each
// request first and answers it itself where it returns true. It lowercases the repository each
// request names before it keys, holds, answers or serves the request, since GitHub reads a
// repository's name in any case: the script names its repositories in lower case, so a request
// that spells one in capitals is answered as that repository, and counted under its one key.
type discoveryGitHub struct {
	mu      sync.Mutex
	asked   map[string]int
	answers map[string]discoveryAnswer
	hold    func(w http.ResponseWriter, r *http.Request, key string) bool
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
// and commit, as the results read keys its discoveries (askedPulls), a pull request's commit
// messages by repository and number, and every other request by its route and repository, each
// repository as intercept lowercased it.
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
	hold := g.hold
	g.mu.Unlock()
	if hold != nil && hold(w, r, key) {
		return true
	}
	g.mu.Lock()
	answer, given := g.answers[key]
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

// holds makes hold see each request from now on before any answer the row gave.
func (g *discoveryGitHub) holds(hold func(w http.ResponseWriter, r *http.Request, key string) bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = hold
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

// pullsGate holds each read of a commit's pull requests of parityRepo as it reaches the stand-in,
// until the test answers it (answer) or lets every held and later one through to the script
// (release).
type pullsGate struct {
	mu sync.Mutex
	// arrived is the commit of each read held, in the order the reads arrived.
	arrived chan string
	waiting map[string]chan *discoveryAnswer
	open    bool
}

func newPullsGate() *pullsGate {
	return &pullsGate{arrived: make(chan string, 64), waiting: map[string]chan *discoveryAnswer{}}
}

func (g *pullsGate) hold(w http.ResponseWriter, r *http.Request, key string) bool {
	sha := r.PathValue("sha")
	if key != pullsKey(parityRepo, sha) {
		return false
	}
	answer := make(chan *discoveryAnswer, 1)
	g.mu.Lock()
	if g.open {
		g.mu.Unlock()
		return false
	}
	g.waiting[sha] = answer
	g.mu.Unlock()
	g.arrived <- sha
	select {
	case given := <-answer:
		if given == nil {
			return false
		}
		given.write(w)
		return true
	case <-r.Context().Done():
		return true
	}
}

// answer answers the held read of sha's pull requests with given.
func (g *pullsGate) answer(sha string, given *discoveryAnswer) {
	g.mu.Lock()
	waiting := g.waiting[sha]
	delete(g.waiting, sha)
	g.mu.Unlock()
	waiting <- given
}

// release lets every read held, and every read from now on, through to the script.
func (g *pullsGate) release() {
	g.mu.Lock()
	g.open = true
	waiting := g.waiting
	g.waiting = map[string]chan *discoveryAnswer{}
	g.mu.Unlock()
	for _, held := range waiting {
		held <- nil
	}
}

// discoveryRig is one Dispatch of a row: the package's server with the stub broker, which knows the
// writer's and the read-only token of one identity (newParityIdentity), the parity stand-in GitHub
// with the row's own answers and holds before its script (discoveryGitHub), the results clock,
// which stands still until the row moves it, and an issue of parityRepo. ids and names are each
// recorded result's id by the name the row gave it, and the other way round. identity is the
// identity its stack was built of, which a row that runs a second Dispatch beside it builds that
// one's stack of.
type discoveryRig struct {
	identity *parityPair
	stack    *parityStack
	served   *server
	caller   *brokerCaller
	clock    *parityClock
	github   *discoveryGitHub
	issue    string
	ids      map[string]string
	names    map[string]string
}

func newDiscoveryRig(t *testing.T, appKey, project string) *discoveryRig {
	t.Helper()
	return newDiscoveryRigWith(t, appKey, project, nil)
}

// newDiscoveryRigWith is newDiscoveryRig whose server configure sets more of the options of, where
// configure is not nil (parityPair.stackWith).
func newDiscoveryRigWith(t *testing.T, appKey, project string, configure func(*testServerOptions)) *discoveryRig {
	t.Helper()
	identity := newParityIdentity(t, appKey)
	stack := identity.stackWith(t, "the row's Dispatch", parityWriterToken, configure)
	github := &discoveryGitHub{asked: map[string]int{}, answers: map[string]discoveryAnswer{}}
	stack.github.intercepts(github.intercept)
	issue := issueInRepository(t, stack.rig.handler, project, parityRepo, "Work whose commits GitHub is asked about")
	return &discoveryRig{
		identity: identity, stack: stack, served: stack.rig.served, caller: identity.caller, clock: identity.clock,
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

// longHistoryBase is the base commit of pull request 62 wherever GitHub answers its read
// (answersHistoryAt, answersOneCommit).
const longHistoryBase = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"

// answersLongHistory makes GitHub answer pull request 62 of parityRepo open at unheadedCommit
// (namesUnattributedPull), as answersHistoryAt answers it.
func (r *discoveryRig) answersLongHistory(message func(i int) string, compared *discoveryAnswer) {
	answersHistoryAt(r, unheadedCommit, "", message, compared)
}

// answersOneCommit makes GitHub answer pull request 62 of parityRepo, open at unheadedCommit
// (namesUnattributedPull) and updated at updated, as a pull request of one commit, unheadedCommit,
// whose message is message: its read naming that one commit, and its commit list that commit.
func (r *discoveryRig) answersOneCommit(message string, updated time.Time) {
	r.github.answer(messagesKey(parityRepo, 62), discoveryAnsweredJSON([]map[string]any{{"sha": unheadedCommit, "commit": map[string]any{"message": message}}}))
	r.github.answer(parityPull+" of "+parityRepo, discoveryAnsweredJSON(map[string]any{
		"number": 62, "title": "Tidy the build", "body": "", "html_url": "https://github.com/" + parityRepo + "/pull/62",
		"state": "open", "merged": false, "updated_at": updated.UTC().Format(time.RFC3339), "commits": 1,
		"head": map[string]any{"ref": "legion/x", "sha": unheadedCommit, "repo": map[string]any{"full_name": parityRepo}},
		"base": map[string]any{"ref": "main", "sha": longHistoryBase, "repo": map[string]any{"full_name": parityRepo}},
	}))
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

// read is one read of the rig's issue's results by caller, at the clock's moment, and the requests
// it made of the stand-in, by key.
func (r *discoveryRig) read(t *testing.T, caller discoveryCaller, what string) (issueResults, map[string]int) {
	t.Helper()
	return r.readAt(t, caller, noCommitNamed, what)
}

// readAt is read at the commit at names (`?at=`), and with no commit named where at is
// noCommitNamed.
func (r *discoveryRig) readAt(t *testing.T, caller discoveryCaller, at, what string) (issueResults, map[string]int) {
	t.Helper()
	before := r.github.snapshot()
	response := testwait.Receive(t, what, r.startAt(t, t.Context(), caller, at))
	read := r.finish(t, response, caller, what)
	asked := r.github.since(before)
	t.Logf("%s, by %s, asked GitHub %v", what, caller.who, asked)
	return read, asked
}

// start begins one read of the rig's issue's results by caller, at the clock's moment, on a
// goroutine of its own under ctx, once every settlement and background write of the rig has
// landed, and answers where its response arrives.
func (r *discoveryRig) start(t *testing.T, ctx context.Context, caller discoveryCaller) <-chan *httptest.ResponseRecorder {
	t.Helper()
	return r.startAt(t, ctx, caller, noCommitNamed)
}

// startAt is start at the commit at names (`?at=`), and with no commit named where at is
// noCommitNamed.
func (r *discoveryRig) startAt(t *testing.T, ctx context.Context, caller discoveryCaller, at string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	settleAndQuiesce(t, r.stack.rig, r.stack.documentClock)
	path := "/api/v1/issues/" + r.issue + "/results"
	if at != noCommitNamed {
		path += "?at=" + at
	}
	request := r.caller.presenting(t, http.MethodGet, path, caller.token, nil).WithContext(ctx)
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		r.stack.rig.handler.ServeHTTP(answer, request)
		response <- answer
	}()
	return response
}

// finish is the answer of a read start began.
func (r *discoveryRig) finish(t *testing.T, response *httptest.ResponseRecorder, caller discoveryCaller, what string) issueResults {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s, by %s: status=%d body=%s", what, caller.who, response.Code, response.Body.String())
	}
	read := decodeBody[issueResults](t, response)
	t.Logf("%s, by %s, answered %s", what, caller.who, r.summary(read))
	return read
}

// summary is read in short, for a failure and for comparing two reads: for each check, its bases in
// order of their names, the answer of its pass and each subject's state (passText, subjectTexts),
// and where each result stands (standsText), each named as the row named it.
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
			results = append(results, name+" "+standsText(result.CommitStands))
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
// standsText's words.
func (r *discoveryRig) wantStands(t *testing.T, read issueResults, check, result, want string) {
	t.Helper()
	if got := standsText(resultRead(t, read, check, r.ids[result]).CommitStands); got != want {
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

// wantAsked asserts that a read asked GitHub count times for key.
func wantAsked(t *testing.T, asked map[string]int, key string, count int) {
	t.Helper()
	if asked[key] != count {
		t.Errorf("the read asked GitHub for %s %d times, want %d (all it asked: %v)", key, asked[key], count, asked)
	}
}

// standsText is where one result stands in short: its answer, the basis it stands at, the reason
// it is not known and the linked repository the answer is about, where each is given.
func standsText(stands *model.ResultCommitStands) string {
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

// TestARecheckFailureLeavesTheSecondCheckNotKnown: k1 holds a pass and k3 a fail at
// unheadedCommit, for which GitHub names pull request 62, open and headed there, whose title, body
// and branch name no issue and whose commit list GitHub answers 500, so its attribution stays
// incomplete. The read-through of the commit, made once for both checks, stores or lays the row,
// and readThroughHead's recheck of the stored heads finds it unattributed for the issue: the
// discovery fails for 62's history read, the recheck's cause. Both results, the one the read reads
// through and the second check's at the same commit, read not known for read_failed, and the line
// of 62's history read names both checks among those it served.
func TestARecheckFailureLeavesTheSecondCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	const failAtUnheaded = "k3's fail at a commit no head names"
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "RCK", nil)
		rig.upload(t, siblingChecks)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		rig.record(t, failAtUnheaded, "k3", "fail", unheadedCommit)
		rig.namesUnattributedPull()
		rig.github.answer(messagesKey(parityRepo, 62), discoveryServerError)
		read, logID, lines := rig.readLogged(t, caller, "the read whose recheck finds pull request 62 unattributed")
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		rig.wantStands(t, read, "k3", failAtUnheaded, notKnownResult)
		history := causeWant{dependencyHistory, map[string]any{"repo": parityRepo, "number": float64(62)}, "500"}
		wantCause(t, lines, logID, history)
		for _, line := range causeLines(lines, logID, history) {
			if checks, _ := line["checks"].([]any); !slices.Contains(checks, any("k1")) || !slices.Contains(checks, any("k3")) {
				t.Errorf("the line of 62's history read serves the checks %v, want k1 and k3", line["checks"])
			}
		}
	})
}

// storedKeysRead is a part of the text of the statement a commit-pulls read sends to read the
// stored rows of the pull requests GitHub named for the commit (delivery's storedHistoryKeys), and
// of no other statement of a read that reads no unproven row again.
const storedKeysRead = "left join history_keys k on k.repo = h.repo"

// TestADatabaseFailureInsideACommitPullsReadIsNamedAsTheDatabase: GitHub names pull request 62,
// open and headed at unheadedCommit, where k1 holds a pass, and Dispatch's read of the stored rows
// that pull request is judged by fails, as a statement the database does not answer fails. k1 reads
// not known for a cause that names that read of Dispatch's own (dependencyAttributionRows), and the
// read's line of the failed read names the database. The control is a rate limit GitHub answers
// for 62's commit list inside the same read, whose line is that of a read of the commit's pull
// requests that failed (discoveryGitHubMessage).
func TestADatabaseFailureInsideACommitPullsReadIsNamedAsTheDatabase(t *testing.T) {
	t.Parallel()
	appKey := fixtureAppPEM(t)
	commit := map[string]any{"repo": parityRepo, "commit": unheadedCommit}
	for _, row := range []struct {
		name, project string
		// stored is whether the read of the stored rows fails.
		stored bool
		// limited is whether GitHub answers 62's commit list a rate limit.
		limited bool
		want    causeWant
		// line is the message of the read's line of the failed read, and not the one it does not write.
		line, not string
	}{
		{name: "the read of the stored rows fails", project: "DBF", stored: true,
			want: causeWant{dependencyAttributionRows, commit, "canceled"}, line: discoveryDatabaseMessage, not: discoveryGitHubMessage},
		{name: "control: GitHub answers the commit list of 62 a rate limit", project: "DBG", limited: true,
			want: causeWant{dependencyCommitPulls, commit, "rate-limited"}, line: discoveryGitHubMessage, not: discoveryDatabaseMessage},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				failing := &failingStatement{marker: storedKeysRead}
				var configure func(*testServerOptions)
				if row.stored {
					configure = func(options *testServerOptions) {
						options.store = storetest.TracedStore(t, storetest.Open(t), failing)
					}
				}
				rig := newDiagnosticsRig(t, appKey, row.project, configure)
				rig.upload(t, parityBeforeMergeCheck)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				rig.namesUnattributedPull()
				if row.limited {
					rig.github.answer(messagesKey(parityRepo, 62), discoveryRateLimited)
				}
				read, logID, lines := rig.readLogged(t, caller, "the read whose read of the commit's pull requests fails")
				if row.stored && failing.failed.Load() == 0 {
					t.Fatal("setup: no read of the stored rows of the commit's pull requests failed")
				}
				wantNotKnown(t, read, "k1")
				wantCause(t, lines, logID, row.want)
				written := false
				for _, line := range lines {
					if line["log_id"] != logID {
						continue
					}
					switch line["msg"] {
					case row.line:
						written = true
					case row.not:
						t.Errorf("the read wrote %v, want its line of the failed read to be %q", line, row.line)
					}
				}
				if !written {
					t.Errorf("the read wrote no line %q of its failed read of the commit's pull requests", row.line)
				}
			})
		})
	}
}
