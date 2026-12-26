package record

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestRepositoryScopedBranchChecksKeepTheirOwnSubjects(t *testing.T) {
	t.Parallel()
	source := PullRequest{Number: 9, Repo: cwLinkedRepo, HeadSHA: cwOtherHead, MergeSHA: cwEarlierSHA, Base: "source-release",
		MergedAt: cwEntered.Add(-time.Hour), State: PullRequestMerged, Linked: true}
	for _, tc := range []struct {
		name, repo, head, answer, reason string
		merged                           bool
		want                             CloseWait
	}{
		{name: "an open matching part at the source merge head", repo: cwLinkedRepo, head: cwOtherHead,
			answer: dispatch.PassStandsYes, want: CloseWait{Unread: true}},
		{name: "the final matching merge before another source branch merged", repo: cwLinkedRepo, head: cwPartHead,
			merged: true, answer: dispatch.PassStandsYes},
		{name: "a failed final matching merge keeps its deciding result", repo: cwLinkedRepo, head: cwPartHead,
			merged: true, answer: dispatch.PassStandsNo, reason: dispatch.PassStandsReasonFail,
			want: CloseWait{Checks: []CheckWait{{Check: "source-part", State: CheckStateFail, Answer: dispatch.PassStandsNo,
				Reason: dispatch.PassStandsReasonFail, Result: "part-result", Commit: cwPartHead}}}},
		{name: "a foreign subject at the identical source SHA", repo: cwRepo, head: cwOtherHead,
			merged: true, answer: dispatch.PassStandsYes, want: CloseWait{Unread: true}},
		{name: "a foreign subject at another SHA", repo: cwRepo, head: cwPartHead,
			merged: true, answer: dispatch.PassStandsYes, want: CloseWait{Unread: true}},
		{name: "a same-SHA subject under an unproven repository name", repo: "acme/old-infra", head: cwPartHead,
			merged: true, answer: dispatch.PassStandsYes, want: CloseWait{Unread: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subject := cwSubject(tc.head, 8, tc.merged, tc.answer, tc.reason, "part-result")
			subject.Basis.Repo = tc.repo
			check := cwPart("source-part", subject)
			check.CIRepo = " Acme/Infra.git "
			encoded, err := json.Marshal(CheckReadAnswer{
				Results: cwResults(check), AtMergeHead: cwAtHead("source-part", cwPass),
			})
			if err != nil {
				t.Fatal(err)
			}
			facts := CloseFacts{Repo: cwRepo, Merge: cwMerge(), PullRequestSet: []PullRequest{source}, Entered: cwEntered,
				Read: &CheckRead{ReadAt: cwEntered.Add(time.Minute), Answer: encoded}}
			if got := CloseWaitOf(facts); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("CloseWaitOf = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRepositoryApplicabilityUsesRecordedRepositoryMerges(t *testing.T) {
	t.Parallel()
	source := PullRequest{Number: 9, Repo: cwLinkedRepo, HeadSHA: cwOtherHead, MergeSHA: cwEarlierSHA, Base: "source-release",
		MergedAt: cwEntered.Add(-time.Hour), State: PullRequestMerged, Linked: true}
	facts := CloseFacts{Repo: cwRepo, Merge: cwMerge(), PullRequestSet: []PullRequest{source}}
	check := cwCheck("source", dispatch.CheckAfterMerge, cwPass,
		cwBranch("main", cwMergeSHA), cwLinkedBranch(cwLinkedRepo, "source-release", cwEarlierSHA))
	check.CIRepo = " Acme/Old-Infra.git "
	if basis, counts := facts.AfterMergeBasis(check, nil); counts {
		t.Errorf("an unproven repository spelling selected a different repository's merge: %+v", basis)
	}
	check.CIRepo = " Acme/Infra.git "
	if basis, counts := facts.AfterMergeBasis(check, nil); !counts || basis.Repo != cwLinkedRepo || basis.MergeCommit != cwEarlierSHA {
		t.Fatalf("the earlier source merge did not select its own branch under its canonical name: %+v, %t", basis, counts)
	}
	check.ComparedWith[1].Repo = "acme/old-infra"
	if basis, counts := facts.AfterMergeBasis(check, nil); counts {
		t.Errorf("an unproven repository spelling supplied a different repository's branch: %+v", basis)
	}
	check.ComparedWith[1].Repo = cwLinkedRepo
	check.ComparedWith[1].MergeCommit = cwLaterSHA
	wrong := []MergeAncestry{{Repo: cwRepo, Base: "main", RecordedMerge: cwMergeSHA, BasisMerge: cwLaterSHA}}
	if _, counts := facts.AfterMergeBasis(check, wrong); counts {
		t.Fatal("primary ancestry authorized a different repository's merge")
	}
	right := []MergeAncestry{{Repo: cwLinkedRepo, Base: source.Base, RecordedMerge: source.MergeSHA, BasisMerge: cwLaterSHA}}
	if _, counts := facts.AfterMergeBasis(check, right); !counts {
		t.Fatal("the source's own bound ancestry did not count")
	}
	wrong[0] = right[0]
	wrong[0].Repo = "acme/old-infra"
	if _, counts := facts.AfterMergeBasis(check, wrong); counts {
		t.Error("an unproven repository spelling authorized a different repository's ancestry")
	}
	check.When = dispatch.CheckDefaultBranch
	if _, fresh := facts.CheckAtNewestMerge(check, CheckReadAnswer{}); fresh {
		t.Fatal("a source base with a different merge counted as the recorded merge")
	}
	check.ComparedWith[1].Branch = "main"
	if _, fresh := facts.CheckAtNewestMerge(check, CheckReadAnswer{}); !fresh {
		t.Fatal("a source default-branch landing was not counted")
	}
	before := cwBeforeMerge("source", cwSubject(cwOtherHead, 9, true, dispatch.PassStandsYes, "", "source-pass"))
	before.CIRepo = check.CIRepo
	before.PassStands.Subjects[0].Basis.Repo = cwLinkedRepo
	if got, fresh := facts.checkAtMergeHead(before, nil); !fresh || got.State != CheckStatePass {
		t.Fatalf("source head proof = %+v, %t", got, fresh)
	}
	before.PassStands.Subjects[0].Basis.Repo = cwRepo
	if _, fresh := facts.checkAtMergeHead(before, nil); fresh {
		t.Fatal("a wrong-repository same-SHA subject counted at close")
	}
	for _, scope := range []string{"acme", "acme/..", "acme/missing"} {
		before.CIRepo, check.CIRepo = scope, scope
		if _, fresh := facts.checkAtMergeHead(before, nil); fresh {
			t.Errorf("scope %q borrowed a primary head", scope)
		}
		if _, fresh := facts.CheckAtNewestMerge(check, CheckReadAnswer{}); fresh {
			t.Errorf("scope %q borrowed a primary branch", scope)
		}
	}
	check.CIRepo = cwLinkedRepo
	facts.PullRequestSet = nil
	if _, fresh := facts.CheckAtNewestMerge(check, CheckReadAnswer{}); fresh {
		t.Fatal("a missing recorded source merge counted")
	}
}

func TestTheMergeOfEachPairedRepositoryUsesItsOwnEvidence(t *testing.T) {
	t.Parallel()
	const from, to = "acme/widgets", "acme/gizmos"
	old := PullRequest{Repo: from, Number: 43, Base: "main", MergeSHA: cwMergeSHA, MergedAt: cwEntered.Add(-time.Hour),
		State: PullRequestMerged, Linked: true}
	moved := old.MergeSnapshot()
	moved.Repo, moved.MergedAt = to, cwEntered
	facts := CloseFacts{Repo: to, Merge: moved, PullRequestSet: []PullRequest{old}}
	for _, pair := range [][2]string{{from, to}, {to, from}} {
		t.Run(pair[0], func(t *testing.T) {
			check := cwCheck("paired", dispatch.CheckAfterMerge, cwPass,
				cwLinkedBranch(pair[1], "main", cwMergeSHA), cwLinkedBranch(pair[0], "main", cwMergeSHA))
			check.CIRepo = pair[0]
			if basis, counted := facts.AfterMergeBasis(check, nil); !counted || basis.Repo != pair[0] {
				t.Errorf("branch evidence = %s, counted=%t; want only %s", basis.Repo, counted, pair[0])
			}
			check.ComparedWith = []dispatch.CheckBasis{cwLinkedBranch(pair[0], "main", cwLaterSHA)}
			proof := []MergeAncestry{{Repo: pair[1], Base: "main", RecordedMerge: cwMergeSHA, BasisMerge: cwLaterSHA}}
			if _, counted := facts.AfterMergeBasis(check, proof); counted {
				t.Errorf("ancestry from %s counted for the distinct %s merge", pair[1], pair[0])
			}
			proof[0].Repo = pair[0]
			if _, counted := facts.AfterMergeBasis(check, proof); !counted {
				t.Errorf("ancestry from %s did not count for its own merge", pair[0])
			}
		})
	}
}

func TestPostMergeRepositoryEvidenceBelongsToOneMerge(t *testing.T) {
	t.Parallel()
	const oldRepo, newRepo = "acme/widgets", "acme/gizmos"
	merged := Merge{Repo: newRepo, Number: 43, Base: "main", SHA: cwMergeSHA, MergedAt: cwEntered, RepositoryID: 710}
	transfer := CloseCheckMergeRename{OldRepo: oldRepo, NewRepo: newRepo, Number: 43, SHA: cwMergeSHA, RepositoryID: 710}
	for _, tc := range []struct {
		name     string
		number   int
		sha      string
		oldPull  []PullRequest
		verified bool
		legacy   bool
		basisID  int64
		want     bool
	}{
		{name: "the witnessed merge", number: 43, sha: cwMergeSHA, verified: true, basisID: 710, want: true},
		{name: "a read from an older producer", number: 43, sha: cwMergeSHA, verified: true},
		{name: "the reused name", number: 43, sha: cwMergeSHA, verified: true, basisID: 973},
		{name: "a legacy row without identity", number: 43, sha: cwMergeSHA, verified: true, legacy: true, basisID: 710},
		{name: "a legacy row and an older producer", number: 43, sha: cwMergeSHA, verified: true, legacy: true},
		{name: "no evidence", number: 43, sha: cwMergeSHA, basisID: 710},
		{name: "a newer pull with the same SHA", number: 44, sha: cwMergeSHA, verified: true, basisID: 710,
			oldPull: []PullRequest{{Repo: newRepo, Number: 43, Base: "main", MergeSHA: cwMergeSHA,
				MergedAt: cwEntered.Add(-time.Minute), State: PullRequestMerged}}},
		{name: "the same pull with another SHA", number: 43, sha: cwLaterSHA, verified: true, basisID: 710},
		{name: "a distinct exact open pull", number: 43, sha: cwMergeSHA, verified: true, basisID: 710,
			oldPull: []PullRequest{{Repo: oldRepo, Number: 46, State: PullRequestOpen}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			current := merged
			current.Number, current.SHA = tc.number, tc.sha
			facts := CloseFacts{Repo: newRepo, Merge: current, PullRequestSet: tc.oldPull}
			if tc.verified {
				facts.mergeRenames = []CloseCheckMergeRename{transfer}
				if tc.legacy {
					facts.mergeRenames[0].RepositoryID = 0
				}
			}
			for _, when := range []string{dispatch.CheckAfterMerge, dispatch.CheckDefaultBranch} {
				check := cwCheck("transfer", when, cwPass, cwLinkedBranch(oldRepo, "main", tc.sha))
				check.ComparedWith[0].RepositoryID = dispatch.RepositoryID(tc.basisID)
				check.CIRepo = oldRepo
				if got, fresh := facts.CheckAtNewestMerge(check, CheckReadAnswer{}); fresh != tc.want {
					t.Errorf("%s with alternate scope and basis = %+v, fresh=%t; want fresh=%t", when, got, fresh, tc.want)
				}
				check.CIRepo = newRepo
				if got, fresh := facts.CheckAtNewestMerge(check, CheckReadAnswer{}); fresh != tc.want {
					t.Errorf("%s with exact scope and alternate basis = %+v, fresh=%t; want fresh=%t", when, got, fresh, tc.want)
				}
				check.ComparedWith[0].Repo = newRepo
				check.ComparedWith[0].RepositoryID = 0
				if got, fresh := facts.CheckAtNewestMerge(check, CheckReadAnswer{}); !fresh {
					t.Errorf("%s with exact scope and basis = %+v, fresh=%t; want fresh without identity", when, got, fresh)
				}
			}
		})
	}
	t.Run("distinct repositories with the same pull and merge", func(t *testing.T) {
		const original = "acme/old"
		facts := CloseFacts{Repo: newRepo, Merge: merged, mergeRenames: []CloseCheckMergeRename{
			{OldRepo: original, NewRepo: oldRepo, Number: 43, SHA: cwMergeSHA, RepositoryID: 973},
			transfer,
		}}
		check := cwCheck("transfer", dispatch.CheckDefaultBranch, cwNoResult, cwLinkedBranch(original, "trunk", ""))
		check.CIRepo = original
		check.ComparedWith[0].RepositoryID = 973
		if got, fresh := facts.CheckAtNewestMerge(check, CheckReadAnswer{}); fresh {
			t.Errorf("the other repository borrowed a merge with the same number and SHA: %+v", got)
		}
	})
	t.Run("v1 wire without a positive ID", func(t *testing.T) {
		facts := CloseFacts{Repo: newRepo, Merge: merged, mergeRenames: []CloseCheckMergeRename{transfer}}
		for _, tc := range []struct {
			name, raw string
		}{
			{"omitted", ""},
			{"zero", `,"repository_id":0`},
			{"empty string", `,"repository_id":""`},
			{"numeric string", `,"repository_id":"710"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, repo := range []string{oldRepo, newRepo} {
					raw := `{"results":{"checks":[{"block_id":"on-trunk","ci_repo":"` + repo +
						`","when":"default_branch","compared_with":[{"kind":"branch","repo":"` + repo +
						`","branch":"trunk"` + tc.raw + `}],"pass_stands":{"answer":"no","reason":"no_result"}}]}}`
					answer, decoded := DecodeCheckAnswer(json.RawMessage(raw))
					// A malformed optional identifier must not discard the check.
					if !decoded || len(answer.Results.Checks) != 1 {
						t.Fatalf("%s: old v1 response did not decode: %+v", repo, answer)
					}
					got, fresh := facts.CheckAtNewestMerge(answer.Results.Checks[0], answer)
					if want := repo == newRepo; fresh != want || want && got.State != CheckStateNoResult {
						t.Errorf("%s: got %+v, fresh=%t; want fresh=%t", repo, got, fresh, want)
					}
				}
			})
		}
	})
	t.Run("a production merge without a captured ID stays exact-name only", func(t *testing.T) {
		noID := merged
		noID.RepositoryID = 0
		facts := CloseFacts{Repo: newRepo, Merge: noID, mergeRenames: []CloseCheckMergeRename{transfer}}
		check := cwCheck("transfer", dispatch.CheckDefaultBranch, cwNoResult, cwLinkedBranch(oldRepo, "trunk", ""))
		check.CIRepo = oldRepo
		check.ComparedWith[0].RepositoryID = 710
		if got, fresh := facts.CheckAtNewestMerge(check, CheckReadAnswer{}); fresh {
			t.Errorf("a comparison and witness without a recorded ID qualified: %+v", got)
		}
		check.CIRepo, check.ComparedWith[0].Repo = newRepo, newRepo
		if got, fresh := facts.CheckAtNewestMerge(check, CheckReadAnswer{}); !fresh || got.State != CheckStateNoResult {
			t.Errorf("exact-name result was lost: %+v, fresh=%t", got, fresh)
		}
	})
}

func TestReviewIdentityAtReusedRecordedName(t *testing.T) {
	const original, intermediate, current = "acme/widgets", "acme/gizmos", "acme/tools"
	const repoA, repoB = 710, 973
	genuine := Merge{Repo: current, Number: 43, Base: "main", SHA: cwMergeSHA, MergedAt: cwEntered, RepositoryID: repoA}
	foreign := PullRequest{Repo: intermediate, Number: genuine.Number, Base: genuine.Base, MergeSHA: genuine.SHA,
		State: PullRequestMerged, MergedAt: genuine.MergedAt.Add(-time.Minute), Linked: true}
	check := cwCheck("c-owed", dispatch.CheckDefaultBranch, cwNoResult, cwLinkedBranch(original, "trunk", ""))
	check.CIRepo = original
	check.ComparedWith[0].RepositoryID = repoA
	facts := CloseFacts{Repo: current, Merge: genuine, mergeRenames: []CloseCheckMergeRename{
		{OldRepo: original, NewRepo: intermediate, Number: 43, SHA: cwMergeSHA, RepositoryID: repoA},
		{OldRepo: intermediate, NewRepo: current, Number: 43, SHA: cwMergeSHA, RepositoryID: repoA},
		{OldRepo: intermediate, NewRepo: current, Number: 43, SHA: cwMergeSHA, RepositoryID: repoB},
	}}
	if got, ok := facts.CheckMerge(check); !ok || got != genuine {
		t.Fatalf("genuine control selected %+v, ok=%t", got, ok)
	}
	facts.PullRequestSet = []PullRequest{foreign}
	if got, ok := facts.CheckMerge(check); !ok || got != genuine {
		t.Errorf("the colliding intermediate record vetoed the genuine merge: %+v, ok=%t", got, ok)
	}
	facts.Merge.Number++
	if got, ok := facts.CheckMerge(check); ok {
		t.Errorf("the colliding intermediate record supplied the genuine merge: %+v", got)
	}
	facts.Merge = foreign.MergeSnapshot()
	facts.Merge.RepositoryID = repoB
	facts.PullRequestSet = nil
	if got, fresh := facts.CheckAtNewestMerge(check, CheckReadAnswer{}); fresh {
		t.Errorf("the intermediate record with a different positive ID qualified: %+v", got)
	}
}

func TestReviewWitnessConflictDropsDistinctGitHubID(t *testing.T) {
	ctx := context.Background()
	st, records := migratedStore(t), NewStore()
	const issue, from, to = "LEGION-208", "acme/widgets", "acme/gizmos"
	merge := Merge{Repo: from, Number: 43, Base: "main", Head: cwMergeSHA, SHA: cwMergeSHA, MergedAt: cwEntered}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issueFixture(issue)))
		for _, tc := range []struct {
			observed, redirected int64
			want                 bool
		}{
			{0, 710, false}, {973, 710, false}, {710, 710, true}, {710, 710, false}, {973, 973, true}, {973, 973, false},
		} {
			// The prerequisite will supply this identity with the trusted merge observation.
			merge.MergedAt = merge.MergedAt.Add(time.Second)
			merge.RepositoryID = tc.observed
			saved, err := records.PutMergeSnapshot(ctx, tx, issue, merge)
			must(t, err)
			if !saved {
				t.Fatal("seed did not write the source merge")
			}
			wrote, err := RememberCloseCheckMergeRenames(ctx, tx, issue, from, to, tc.redirected, merge)
			must(t, err)
			t.Logf("observed ID %d, redirect ID %d: inserted=%t", tc.observed, tc.redirected, wrote)
			if wrote != tc.want {
				t.Errorf("observed ID %d, redirect ID %d: inserted=%t, want %t", tc.observed, tc.redirected, wrote, tc.want)
			}
		}
		rows, err := records.CloseCheckMergeRenames(ctx, tx, issue)
		must(t, err)
		var first, second bool
		for _, row := range rows {
			if row.OldRepo == from && row.NewRepo == to && row.Number == 43 && row.SHA == cwMergeSHA {
				first = first || row.RepositoryID == 710
				second = second || row.RepositoryID == 973
			}
		}
		if !first || !second || len(rows) != 2 {
			t.Errorf("want one witness for each of 710 and 973: %+v", rows)
		}
	})
}
