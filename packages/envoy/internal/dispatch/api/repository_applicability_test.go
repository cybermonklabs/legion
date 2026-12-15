package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	applicabilityPrimary = "acme/widgets"
	applicabilitySource  = "acme/legion"
	applicabilityHead    = "9191919191919191919191919191919191919191"
	applicabilityOther   = "9292929292929292929292929292929292929292"
	applicabilityMerge   = "9393939393939393939393939393939393939393"
	applicabilityLive    = "9494949494949494949494949494949494949494"
)

// The next-release fixture seeds ci_repo while creation is staged, then restores this build's
// manifest before every reader and settlement assertion. Once the manifest permits creation,
// the seed uses that manifest directly. An ordinary check carries ci_repo only in a release after
// every build that holds ci_repo's first rule (docs' ciRepoRule), so each test here reads what
// such a release writes (seedRepositoryApplicability).
func TestCheckRepositoryApplicabilityRoundTrips(t *testing.T) {
	// Not parallel: seeding temporarily swaps the process-global schema manifest.
	t.Run("native writes and required heads", func(t *testing.T) {
		github := &linkedGitHub{
			held: map[string][]string{
				applicabilityPrimary: {headCommit, applicabilityHead, applicabilityOther},
				applicabilitySource:  {applicabilityHead},
			},
			pulls: map[string]string{applicabilitySource + "#9": "open"},
		}
		var broken *invalidLoadOnceStore
		handler, database, deps := linkedRepositoriesGitHubWith(t, github, testServerOptions{
			settle: time.Hour, browserPeers: true,
			persistence: func(database *store.Store) docs.VersionedStore {
				broken = &invalidLoadOnceStore{VersionedStore: docs.NewPgVersioned(database), invalid: make(map[string]bool)}
				return broken
			},
		})
		documents := deps.Docs.(*docs.Service)
		issue := issueInRepository(t, handler, "SCOPE", applicabilityPrimary, "Primary infrastructure and Legion source")
		linkPullRequests(t, handler, issue.Key, "https://github.com/"+applicabilitySource+"/pull/9")
		writeHead(t, database, applicabilityPrimary, 70, headCommit, "open", issue.Key)
		var id string
		seedRepositoryApplicability(t, func() {
			id = uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("source", `ci_repo="acme/legion" run="Read the source head."`)+"\n"+
					ciCheckBlock("unscoped", `run="Read all required heads."`)).Artifact.ID
		})
		read := func() issueResults { return readResults(t, handler, issue.Key) }
		requireScope := func(stage string) {
			t.Helper()
			check := checkOf(t, read(), "source")
			if check.CIRepo != "Acme/Legion.git" || check.CICheck != "" || check.CI != nil {
				t.Fatalf("%s lost ordinary applicability or derived CI: %+v", stage, check)
			}
		}
		if got := checkOf(t, read(), "source"); got.CIRepo != applicabilitySource || got.PassStands.Answer == model.PassStandsYes || len(got.ComparedWith) != 0 || got.CI != nil || len(got.Results) != 0 {
			t.Fatalf("a missing source head must not fall back to the primary or derive CI: %+v", got)
		}
		if response := applyOp(t, handler, id, map[string]any{
			"op": "retype", "block": "source", "type": "check",
			"attributes": map[string]any{"ci_repo": "Acme/Legion.git", "run": "Read the source head."},
		}); response.Code != http.StatusOK {
			t.Fatalf("update ordinary applicability: %d %s", response.Code, response.Body.String())
		}
		requireScope("native update")
		markdown := documentMarkdown(t, handler, id)
		broken.failNextLoad(id)
		seedRepositoryApplicability(t, func() {
			if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/rebuild",
				map[string]any{"markdown": markdown + "\nRebuilt.\n"}, "alice"); response.Code != http.StatusOK {
				t.Fatalf("rebuild scoped document: %d %s", response.Code, response.Body.String())
			}
		})
		requireScope("rebuild")
		// A check whose CI derivation breaks a rule loses its ci_repo with its ci_check, as every
		// earlier release repairs it (docs' deleteJudgedCICheck); the ordinary check beside it
		// keeps its scope.
		writeBrowserDocument(t, documents, id, documentMarkdown(t, handler, id)+"\n"+
			ciCheckBlock("repaired", ciCheckKept+` ci_repo="acme/legion" run="Read it."`))
		if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
			t.Fatal(err)
		}
		requireScope("settlement")
		if repaired := checkOf(t, read(), "repaired"); repaired.CIRepo != "" || repaired.CICheck != "" || repaired.CI != nil {
			t.Fatalf("settlement left broken CI derivation or the ci_repo naming where it runs: %+v", repaired)
		}
		// This SHA is held in both repositories, but no source head is known yet. The
		// native record therefore belongs to the primary repository, and stays there.
		recordStored(t, handler, issue.Key, "source", applicabilityHead)
		writeHead(t, database, applicabilitySource, 9, applicabilityHead, "open", "")
		check := checkOf(t, read(), "source")
		if len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.Repo != applicabilitySource || check.PassStands.Subjects[0].Basis.Commit != applicabilityHead || check.PassStands.Answer == model.PassStandsYes {
			t.Fatalf("the wrong-repository same-SHA pass satisfied source applicability: %+v", check)
		}
		if len(check.Results) != 1 || check.Results[0].CommitStands == nil || check.Results[0].CommitStands.Answer != model.CommitOtherCommit {
			t.Fatalf("the primary result was reassigned to the source: %+v", check.Results)
		}
		recordStored(t, handler, issue.Key, "source", applicabilityHead)
		if got := checkOf(t, read(), "source"); got.PassStands.Answer != model.PassStandsYes || got.CI != nil || len(got.Results) != 2 {
			t.Fatalf("a real source-owned pass should stand with no primary pass or derived CI: %+v", got)
		}
		recordStored(t, handler, issue.Key, "unscoped", applicabilityHead)
		if got := checkOf(t, read(), "unscoped"); got.PassStands.Answer == model.PassStandsYes || len(got.PassStands.Subjects) != 2 {
			t.Fatalf("source-only evidence replaced an unscoped primary-head obligation: %+v", got)
		}
		writeHead(t, database, applicabilityPrimary, 71, applicabilityOther, "open", issue.Key)
		recordStored(t, handler, issue.Key, "unscoped", headCommit)
		if got := checkOf(t, read(), "unscoped"); got.PassStands.Answer == model.PassStandsYes || len(got.PassStands.Subjects) != 3 {
			t.Fatalf("an unscoped check lost a previously required open head: %+v", got)
		}
		recordStored(t, handler, issue.Key, "unscoped", applicabilityOther)
		if got := checkOf(t, read(), "unscoped"); got.PassStands.Answer != model.PassStandsYes {
			t.Fatalf("all three native required-head passes should stand: %+v", got)
		}
		// A browser can leave invalid scope briefly. It names no applicable head,
		// then settlement repairs it without turning the old scoped pass into proof.
		writeBrowserDocument(t, documents, id, strings.Replace(documentMarkdown(t, handler, id), `ci_repo="Acme/Legion.git"`, `ci_repo="acme/.."`, 1))
		if got := checkOf(t, read(), "source"); got.PassStands.Answer == model.PassStandsYes || len(got.ComparedWith) != 0 {
			t.Fatalf("invalid nonempty scope fell back to unscoped heads: %+v", got)
		}
		if err := documents.SettleIssueDocuments(context.Background(), issue.Key); err != nil {
			t.Fatal(err)
		}
		if got := checkOf(t, read(), "source"); got.CIRepo != "" || got.PassStands.Answer == model.PassStandsYes {
			t.Fatalf("removing invalid scope manufactured a standing pass: %+v", got)
		}
	})
	t.Run("source branches after the primary merges last", func(t *testing.T) {
		handler, database := linkedRepositoriesGitHub(t, applicabilityBranchGitHub())
		issue := issueInRepository(t, handler, "BRANCH", applicabilityPrimary, "Source branches remain their own")
		linkPullRequests(t, handler, issue.Key, "https://github.com/"+applicabilitySource+"/pull/9")
		writeKnownMergeOnBase(t, database, applicabilitySource, 9, applicabilityHead, "", "source-release", applicabilityMerge)
		writeKnownMergeOnBase(t, database, applicabilityPrimary, 70, headCommit, issue.Key, "main", baseMergeCommit)
		seedRepositoryApplicability(t, func() {
			uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				ciCheckBlock("after", `ci_repo="acme/legion" when="after_merge"`)+"\n"+
					ciCheckBlock("default", `ci_repo="acme/legion" when="default_branch"`))
		})
		for _, id := range []string{"after", "default"} {
			recordStored(t, handler, issue.Key, id, baseMergeCommit)
			if check := checkOf(t, readResults(t, handler, issue.Key), id); check.PassStands.Answer == model.PassStandsYes {
				t.Fatalf("primary branch satisfied source-scoped %s: %+v", id, check)
			}
		}
		recordStored(t, handler, issue.Key, "after", applicabilityMerge)
		after := checkOf(t, readResults(t, handler, issue.Key), "after")
		if after.PassStands.Answer != model.PassStandsYes || len(after.ComparedWith) != 1 || after.ComparedWith[0].Repo != applicabilitySource || after.ComparedWith[0].Branch != "source-release" || after.ComparedWith[0].MergeCommit != applicabilityMerge {
			t.Fatalf("after_merge selected the primary's merge or branch: %+v", after)
		}
		// The source default branch has a landing whose final head holds the source merge.
		writeKnownMergeOnBase(t, database, applicabilitySource, 10, applicabilityLive, "", "main", applicabilityOther)
		if _, err := database.Pool.Exec(context.Background(), `update pull_request_heads set head_ref = 'source-release' where repo = $1 and number = 10`, applicabilitySource); err != nil {
			t.Fatal(err)
		}
		// The landing is not linked to the issue, and both repositories hold this SHA.
		// A source-owned head lets the native writer establish the result's provenance
		// without attributing the landing or changing the issue's source merge.
		writeHead(t, database, applicabilitySource, 11, applicabilityLive, "open", issue.Key)
		recordStored(t, handler, issue.Key, "default", applicabilityLive)
		check := checkOf(t, readResults(t, handler, issue.Key), "default")
		if check.PassStands.Answer != model.PassStandsYes || len(check.ComparedWith) != 1 || check.ComparedWith[0].Repo != applicabilitySource || check.ComparedWith[0].Branch != "main" || check.ComparedWith[0].MergeCommit != applicabilityOther {
			t.Fatalf("default_branch did not use the source repository's containing landing: %+v", check)
		}
	})
}

func TestRepositoryScopedAfterMergeRequiresItsSourceMerge(t *testing.T) {
	// Not parallel: seeding temporarily swaps the process-global schema manifest.
	github := applicabilityBranchGitHub()
	github.pulls[applicabilitySource+"#9"] = "open"
	handler, database := linkedRepositoriesGitHub(t, github)
	issue := issueInRepository(t, handler, "UNMERGED", applicabilityPrimary, "Source checks before any merge")
	linkPullRequests(t, handler, issue.Key, "https://github.com/"+applicabilitySource+"/pull/9")
	writeHead(t, database, applicabilitySource, 9, applicabilityLive, "open", "")
	seedRepositoryApplicability(t, func() {
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
			ciCheckBlock("after", `ci_repo="acme/legion" when="after_merge"`)+"\n"+
				ciCheckBlock("default", `ci_repo="acme/legion" when="default_branch"`))
	})
	afterResult := recordStored(t, handler, issue.Key, "after", applicabilityLive)
	defaultResult := recordStored(t, handler, issue.Key, "default", applicabilityLive)
	for _, result := range []displaymodel.CheckResult{afterResult, defaultResult} {
		if repo := storedCommitRepo(t, database, result); repo == nil || *repo != applicabilitySource {
			t.Fatalf("result %s was not stored with source repository ownership: %+v", result.ID, result)
		}
	}
	read := readResults(t, handler, issue.Key)
	comparedNothing(t, read, "after", model.ReasonNotMerged, model.PassStandsNo)
	standsAt(t, read, "after", afterResult.ID, "a source-owned pass before any merge", model.CommitOtherCommit, false)
	check := checkOf(t, read, "default")
	if check.PassStands.Answer != model.PassStandsYes || len(check.ComparedWith) != 1 || check.ComparedWith[0].Repo != applicabilitySource || check.ComparedWith[0].Branch != "main" || check.ComparedWith[0].MergeCommit != "" {
		t.Fatalf("default_branch lost its pre-merge source-owned pass: %+v", check)
	}
	standsAt(t, read, "default", defaultResult.ID, "a source-owned default-branch pass before any merge", model.CommitAtBasis, false)
}

// seedRepositoryApplicability runs seed, which writes a check carrying ci_repo, as the release
// that writes ordinary repository scope will. A manifest with ci_repo creation staged needs the
// next-release fixture only for seeding; once creation is enabled, the seed exercises the build's
// own writable manifest. The process keeps a ci_repo without ci_check for the rest of the test
// (keepCIRepoWithoutCICheck), so its writes and settlements keep the scope the seed wrote.
func seedRepositoryApplicability(t *testing.T, seed func()) {
	t.Helper()
	keepCIRepoWithoutCICheck(t)
	ciRepo := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "check", Name: "ci_repo"}
	versions, declared := ciRepo.Versions()
	if !declared {
		t.Fatalf("the installed manifest declares no %s", ciRepo)
	}
	if versions.CreatableSince > pmdoc.SchemaVersion() {
		restore := useTheNextReleasesManifest(t)
		defer restore()
	}
	seed()
}

// keepCIRepoWithoutCICheck lets a check of this process carry ci_repo without ci_check for the
// rest of the test, as the release that writes ordinary repository scope will
// (docs.KeepCIRepoWithoutCICheckForTest). The switch is process-wide, so the test runs alone.
func keepCIRepoWithoutCICheck(t *testing.T) {
	t.Helper()
	testcleanup.Add(t, docs.KeepCIRepoWithoutCICheckForTest())
}

func applicabilityBranchGitHub() *linkedGitHub {
	return &linkedGitHub{
		held: map[string][]string{
			applicabilityPrimary: {headCommit, baseMergeCommit, applicabilityLive},
			applicabilitySource:  {applicabilityHead, applicabilityMerge, applicabilityOther, applicabilityLive},
		},
		pulls: map[string]string{applicabilitySource + "#9": "merged"},
		branches: map[string][]string{
			applicabilityPrimary + ":main":                {baseMergeCommit, applicabilityLive},
			applicabilitySource + ":source-release":       {applicabilityMerge},
			applicabilitySource + ":main":                 {applicabilityLive, applicabilityOther},
			applicabilitySource + ":" + applicabilityLive: {applicabilityMerge, applicabilityOther},
		},
	}
}

// A live check selects deployments and probes standing in its declared repository. In
// particular, an identically named program and SHA in the primary cannot supply its proof.
func TestRepositoryScopedLiveChecksUseTheirOwnDeploy(t *testing.T) {
	// Not parallel: seeding temporarily swaps the process-global schema manifest.
	github := applicabilityBranchGitHub()
	// Shared git history makes SHA equality, branch membership and containment all true
	// in the wrong repository too. Repository identity must still reject its observation.
	github.held[applicabilityPrimary] = append(github.held[applicabilityPrimary], applicabilityOther)
	github.branches[applicabilityPrimary+":"+applicabilityLive] = []string{applicabilityOther}
	handler, database := linkedRepositoriesGitHub(t, github)
	issue := issueInRepository(t, handler, "LIVE", applicabilityPrimary, "Read the deployed source build")
	linkPullRequests(t, handler, issue.Key, "https://github.com/"+applicabilitySource+"/pull/9")
	writeKnownMergeOnBase(t, database, applicabilitySource, 9, applicabilityHead, "", "main", applicabilityOther)
	writeKnownMergeOnBase(t, database, applicabilityPrimary, 70, headCommit, issue.Key, "main", baseMergeCommit)
	seedRepositoryApplicability(t, func() {
		uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
			ciCheckBlock("live", `ci_repo="acme/legion" when="after_merge" subject="production"`))
	})
	deploy := func(repo, program, commit string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/deploys", map[string]any{
			"repo": repo, "program": program, "commit": commit,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("record %s deploy: %d %s", repo, response.Code, response.Body.String())
		}
	}
	deploy(applicabilityPrimary, "wrong-program", applicabilityLive)
	read := func() displaymodel.CheckBlock { return checkOf(t, readResults(t, handler, issue.Key), "live") }
	if got := read(); got.PassStands.Answer == model.PassStandsYes || got.PassStands.Deploy != nil || got.PassStands.Reason != "no_deploy" {
		t.Fatalf("source live check selected the primary's deployment: %+v", got)
	}
	deploy(applicabilitySource, "legion", applicabilityLive)
	// The commit exists in both repositories. With no source head there, the record
	// route identifies the primary as its owner. That pass cannot decide this check.
	recordStored(t, handler, issue.Key, "live", applicabilityLive)
	if got := read(); got.PassStands.Deploy == nil || got.PassStands.Deploy.Program != "legion" || got.PassStands.Answer == model.PassStandsYes {
		t.Fatalf("wrong-repository same-build observation counted: %+v", got)
	}
	// A stored source head now lets the native writer establish source ownership.
	writeHead(t, database, applicabilitySource, 11, applicabilityLive, "open", issue.Key)
	recordStored(t, handler, issue.Key, "live", applicabilityLive)
	if got := read(); got.PassStands.Answer != model.PassStandsYes || got.PassStands.Deploy == nil || got.PassStands.Deploy.Program != "legion" {
		t.Fatalf("scoped deployment probe did not retain source ownership: %+v", got)
	}
}

// A failed own-repository branch read leaves scoped checks unknown, even with a stored pass.
func TestRepositoryScopedOwnBranchPreservesReadFailures(t *testing.T) {
	// Not parallel: seeding temporarily swaps the process-global schema manifest.
	for _, when := range []string{checkWhenAfterMerge, checkWhenDefaultBranch} {
		t.Run(when, func(t *testing.T) {
			github := &linkedGitHub{
				held:   map[string][]string{applicabilityPrimary: {headCommit}},
				hidden: []string{applicabilityPrimary},
			}
			handler, database := linkedRepositoriesGitHub(t, github)
			issue := issueInRepository(t, handler, "OWNREAD", applicabilityPrimary, "Own branch read is unavailable")
			// A known merge avoids not_merged, but its historical row names no base branch.
			// GitHub's failed repository read leaves no default branch to compare with either.
			writeKnownMergeOnBase(t, database, applicabilityPrimary, 70, headCommit, issue.Key, "", baseMergeCommit)
			seedRepositoryApplicability(t, func() {
				uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
					ciCheckBlock("own", `ci_repo="`+applicabilityPrimary+`" when="`+when+`"`))
			})
			read := readResults(t, handler, issue.Key)
			comparedNothing(t, read, "own", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
			if got := checkOf(t, read, "own").PassStands; got.Reason != model.PassStandsReasonReadFailed {
				t.Fatalf("an unread branch with no result answered %+v, want unknown for read_failed", got)
			}
			recorded := recordStored(t, handler, issue.Key, "own", headCommit)
			read = readResults(t, handler, issue.Key)
			comparedNothing(t, read, "own", model.ReasonRepositoryUnreadable, model.PassStandsUnknown)
			stands := standsAt(t, read, "own", recorded.ID, "a scoped result whose own branch could not be read", model.CommitUnknown, false)
			if stands.Reason != model.ReasonRepositoryUnreadable {
				t.Fatalf("the scoped result is unknown for %q, want %q", stands.Reason, model.ReasonRepositoryUnreadable)
			}
			if got := checkOf(t, read, "own").PassStands; got.Reason != model.PassStandsReasonReadFailed {
				t.Fatalf("an unread branch with a stored pass answered %+v, want unknown for read_failed", got)
			}
		})
	}
}
