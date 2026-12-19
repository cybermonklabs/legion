//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAFailedDiscoveryReadsTheChecksThatNameTheirCIRepo holds TestAFailedDiscoveryLeavesTheCheckNotKnown's
// rule for the checks whose Verification document names a ci_repo: a check CI proves whose heads
// the failed discovery could add to reads unknown for read_failed, its subject keeping its runs'
// answer, while one whose ci_repo names another repository keeps its answer; a branch check
// scoped by ci_repo with no known merge reads unknown for read_failed when the discovery of a
// repository that could hold its merge fails; a default_branch check scoped to the issue's own
// repository keeps its answer when only a linked discovery fails; and a default_branch check scoped
// to a linked repository keeps the check's spelling of that repository when the result's row spells
// it in another case.
func TestAFailedDiscoveryReadsTheChecksThatNameTheirCIRepo(t *testing.T) {
	// Not parallel: each row writes a ci_repo under the next release's manifest (useTheNextReleasesManifest, seedRepositoryApplicability: pmdoc.UseManifestForTest), which swaps pmdoc's schema manifest for the whole process.
	appKey := fixtureAppPEM(t)

	t.Run("a check CI proves whose heads the failed discovery could add to reads unknown for read_failed, its subject keeping its runs' answer, and a check whose ci_repo names another repository keeps its answer", func(t *testing.T) {
		// Not parallel: it writes a ci_repo under the next release's manifest (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
		for _, caller := range discoveryCallers {
			t.Run(caller.who, func(t *testing.T) {
				rig := newDiscoveryRig(t, appKey, "FDC")
				restore := useTheNextReleasesManifest(t)
				rig.upload(t, ciCheckBlock("c1", ciCheckKept)+"\n"+
					ciCheckBlock("c2", ciCheckOrdinary+` ci_check="go-vet" ci_repo="`+parityRepo+`"`)+"\n"+parityBeforeMergeCheck)
				restore()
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
		}
	})

	// A check whose ci_repo scopes it keeps the same rule: the failed discovery of its own
	// repository can hide the merge that decides it, and for a check scoped to a linked repository,
	// whose merge may be in any repository, so can the failed discovery of any repository.
	t.Run("a branch check scoped by ci_repo with no known merge reads unknown for read_failed when commit-pulls exhausts its 502 retries", func(t *testing.T) {
		// Not parallel: seedRepositoryApplicability swaps pmdoc's schema manifest for the whole process.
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
				for _, caller := range discoveryCallers {
					t.Run(caller.who, func(t *testing.T) {
						rig := newDiscoveryRig(t, appKey, "FDS")
						rig.linksTools(t)
						seedRepositoryApplicability(t, func() {
							rig.upload(t, parityBeforeMergeCheck+"\n"+ciCheckBlock(row.check, ciCheckOrdinary+" "+row.scope))
						})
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
				}
			})
		}
	})

	t.Run("default_branch scoped to the issue's own repository keeps its answer when only a linked discovery exhausts its 502 retries", func(t *testing.T) {
		// Not parallel: seedRepositoryApplicability swaps pmdoc's schema manifest for the whole process.
		for _, caller := range discoveryCallers {
			t.Run(caller.who, func(t *testing.T) {
				rig := newDiscoveryRig(t, appKey, "FDO")
				seedRepositoryApplicability(t, func() {
					rig.upload(t, parityBeforeMergeCheck+"\n"+ciCheckBlock("d1", ciCheckOrdinary+` when="default_branch" ci_repo="`+parityRepo+`"`))
				})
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
		}
	})

	t.Run("default_branch scoped to a linked repository keeps the check's basis spelling when the result row uses another case", func(t *testing.T) {
		// Not parallel: seedRepositoryApplicability swaps pmdoc's schema manifest for the whole process.
		for _, caller := range discoveryCallers {
			t.Run(caller.who, func(t *testing.T) {
				rig := newDiscoveryRig(t, appKey, "FDSPELL")
				seedRepositoryApplicability(t, func() {
					rig.upload(t, ciCheckBlock("d1", ciCheckOrdinary+` when="default_branch" ci_repo="`+parityLinkedRepo+`"`))
				})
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
		}
	})
}
