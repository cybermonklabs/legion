//go:build testhooks

package api

import (
	"errors"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheGateAtAHeadReadsTheChecksOfItsBranches holds the gate to the ordinary read's branch
// scope on an issue whose checks name branches: pull request 70 is a part, on p1's branch, and
// pull request 71 is on the whole issue's branch. At the part's head only p1 is required. At the
// whole issue's head, while the part is open, w1 is not yet due, so no pass of it stands, and p1
// is no check of that head. Once the part merges, w1 is due and its pass at the whole issue's head
// stands, and p1, compared with the part's final head, is still no check of that head.
func TestTheGateAtAHeadReadsTheChecksOfItsBranches(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	r.head(t, 70, partBranch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "p1", headCommit)
	r.pass(t, "w1", newHeadCommit)

	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the part's head the gate answers %+v and the bot reads %+v; want only p1 required, and passing", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); !slices.Equal(results.Failing, []string{"w1"}) {
		t.Errorf("at the whole issue's head while the part is open the gate answers %+v; want w1 failing, as not yet due, and p1 not required", results)
	}
	merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	r.head(t, 70, partBranch, headCommit, &merged)
	if results, readiness := r.readinessAt(t, newHeadCommit, 71); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the whole issue's head after the part merged the gate answers %+v and the bot reads %+v; want w1 passing and p1 not required", results, readiness)
	}
}

// TestTheGateAtAHeadKeepsEachCheckToItsRepository asks the gate about the issue's pull request 9
// of acme/gadgets, on the issue's own branch, whose head is headCommit, the head of the issue's
// pull request 70 in acme/widgets. p1 names 70's branch, so its subject is acme/widgets#70; c1
// names acme/widgets as its ci_repo, also in the spellings Dispatch reads as acme/widgets (`.git`,
// capitals, spaces). Neither is a check of the acme/gadgets pull request at the same commit. At
// acme/widgets' own head each is required, and fails, since neither has a pass.
func TestTheGateAtAHeadKeepsEachCheckToItsRepository(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	const partBranch = "legion/GATE-1-p1"
	ciRepoCheck := func(ciRepo string) string {
		return ":::check{#c1 surface=\"cli\" run=\"go test ./...\" ci_repo=\"" + ciRepo + "\"}\nThe widgets repository passes at its head.\n:::\n"
	}
	for _, row := range []struct {
		name, check, verification string
		other                     []string
	}{
		{name: "a branch check", check: "p1", verification: ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"" + partBranch + "\"}\nThe part passes at its own head.\n:::\n"},
		{name: "a ci_repo check", check: "c1", verification: ciRepoCheck("acme/widgets")},
		{name: "a ci_repo check spelled with .git", check: "c1", verification: ciRepoCheck("acme/widgets.git")},
		{name: "a ci_repo check spelled in capitals with .GIT", check: "c1", verification: ciRepoCheck("Acme/Widgets.GIT")},
		{name: "a ci_repo check spelled with spaces around it", check: "c1", verification: ciRepoCheck(" acme/widgets ")},
		// A blank ci_repo names no repository, so the ordinary read compares the check with every
		// head, and the gate requires it at the other repository's pull request too.
		{name: "a blank ci_repo", check: "c1", verification: ciRepoCheck(" "), other: []string{"c1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGateRig(t, row.verification)
			r.head(t, 70, partBranch, headCommit, nil)
			r.headIn(t, "acme/gadgets", 9, "legion/GATE-1", headCommit, nil)
			own, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(own.Failing, []string{row.check}) {
				t.Errorf("at acme/widgets#70's head the gate answers %+v (%v); want %s required and failing", own, err, row.check)
			}
			other, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, "acme/gadgets", r.base, 9, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(other.Failing, row.other) {
				t.Errorf("at an acme/gadgets pull request's head, the same commit, the gate answers %+v (%v); want failing %v", other, err, row.other)
			}
		})
	}
}

func TestTheGateFailsForAStoredSubjectOfAnIssueWithoutARepository(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process.
	useTheNextReleasesManifest(t)
	github := newCIEachHeadGitHub()
	handler, _, served := resultsGitHubServed(t, map[string]bool{"acme/widgets": true}, nil, "main",
		func(string, string) (int, string) { return http.StatusOK, "diverged" }, github.serve)
	issue := createInteractionIssue(t, handler, "NOREPO", "No repository", "A spec\n")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"part\"}\nThe part passes.\n:::\n")
	r := gateRig{handler: handler, served: served, gate: NewGateReader(served.deps, nil), issue: issue.Key, repo: "acme/widgets"}
	r.head(t, 70, "part", headCommit, nil)
	subjects := checkOf(t, readResults(t, handler, issue.Key), "p1").PassStands.Subjects
	if len(subjects) != 1 || subjects[0].Basis.Repo != "" || subjects[0].Basis.PullRequest == nil ||
		*subjects[0].Basis.PullRequest != 70 || subjects[0].Basis.Commit != headCommit {
		t.Fatalf("ordinary read subjects = %+v; want #70 at the head with no repository", subjects)
	}
	for _, pass := range []bool{false, true} {
		if pass {
			r.pass(t, "p1", headCommit)
			passed := checkOf(t, readResults(t, handler, issue.Key), "p1").PassStands.Subjects
			if len(passed) != 1 || passed[0].Answer != model.PassStandsYes {
				t.Fatalf("after the pass the ordinary read subject = %+v; want #70 reading yes, so the match by commit alone would have passed it", passed)
			}
		}
		got, err := r.gate.ResultsAt(t.Context(), issue.Key, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
		if err != nil || !slices.Equal(got.Failing, []string{"p1"}) {
			t.Errorf("stored #70, pass=%t: got %+v, error %v; want p1 failing", pass, got, err)
		}
	}
}

// TestTheGateRequiresABranchCheckThatMatchesNoPullRequest is the same rule on a served issue:
// p1 names a branch no pull request is on, so the ordinary read answers it no
// (no_pull_request_on_branches), and at pull request 70's head the gate fails it and the bot
// does not read the pull request as ready.
func TestTheGateRequiresABranchCheckThatMatchesNoPullRequest(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\"legion/GATE-1-other\"}\nThe part passes at its own head.\n:::\n")
	r.pass(t, "p1", headCommit)
	if results, readiness := r.readinessAt(t, headCommit, 70); readiness.Ready || !slices.Equal(results.Failing, []string{"p1"}) {
		t.Errorf("at #70's head the gate answers %+v and the bot reads %+v; want p1 failing and the pull request not ready", results, readiness)
	}
}

// TestTheGateLetsAPartMergeBeforeItsSiblingOpens reads an issue of two parts, p1 and p2, where
// only p1's pull request, 70, is open, with p1's pass at its head, and the whole issue's pull
// request 71 is open on the issue's own branch. p2's branch matches no pull request yet, so the
// read places p2 at no head and answers it no. At the part's head p2 is not required, so p1 can
// merge before p2's pull request opens; at the issue's own head p2 fails.
func TestTheGateLetsAPartMergeBeforeItsSiblingOpens(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	const p1Branch, p2Branch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1-p2", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+p1Branch+"\"}\nThe first part passes at its own head.\n:::\n\n"+
		":::check{#p2 surface=\"cli\" run=\"go test ./...\" branches=\""+p2Branch+"\"}\nThe second part passes at its own head.\n:::\n")
	r.head(t, 70, p1Branch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "p1", headCommit)
	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the first part's head, before the second part's pull request opens, the gate answers %+v and the bot reads %+v; want p1 passing, p2 not required, and the pull request ready", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); !slices.Equal(results.Failing, []string{"p2"}) {
		t.Errorf("at the issue's own head the gate answers %+v; want p2 failing, as its branch matches no pull request, and p1 not required", results)
	}
}

// TestTheGateTakesAPartFromABranchCheckOfAnyWhen reads an issue whose only branch check, p1, is
// after_merge, with the part's pull request 70 open on its branch and the whole issue's pull
// request 71 open on the issue's own branch, w1 passing at 71's head. The read makes 70 a part,
// as a check of any when that names its branch does (comparisonReader.isPartHead), so w1 is not
// yet due while 70 is open. At 70's head the gate takes the same part and does not require w1,
// so the part's pull request is ready; at 71's head w1 fails, as not yet due.
func TestTheGateTakesAPartFromABranchCheckOfAnyWhen(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part's merge carries its commit.\n:::\n\n"+
		":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes at its head.\n:::\n")
	r.head(t, 70, partBranch, headCommit, nil)
	r.head(t, 71, wholeBranch, newHeadCommit, nil)
	r.pass(t, "w1", newHeadCommit)
	if results, readiness := r.readinessAt(t, headCommit, 70); !readiness.Ready || len(results.Failing) != 0 {
		t.Errorf("at the after_merge part's head the gate answers %+v and the bot reads %+v; want w1 not required and the pull request ready", results, readiness)
	}
	if results, _ := r.readinessAt(t, newHeadCommit, 71); !slices.Equal(results.Failing, []string{"w1"}) {
		t.Errorf("at the issue's own head while the part is open the gate answers %+v; want w1 failing, as not yet due", results)
	}
}

// The ordinary read's subjects and part branches must apply to the requested pull request, not
// another pull request that happens to have the same commit.
func TestTheGateDistinguishesPullRequestsAtTheSameCommit(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process.
	useTheNextReleasesManifest(t)
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	t.Run("after merge part shares the whole issue head", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part merges.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		r.head(t, 70, partBranch, headCommit, nil)
		r.head(t, 71, wholeBranch, headCommit, nil)
		r.pass(t, "w1", headCommit)
		for _, row := range []struct {
			number int
			want   []string
		}{{70, nil}, {71, []string{"w1"}}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, row.number, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d at the shared head: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
	t.Run("merged part shares the whole issue head", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		r.head(t, 70, partBranch, headCommit, &merged)
		r.head(t, 73, partBranch, ciEachHeadH3, nil)
		r.head(t, 71, wholeBranch, headCommit, nil)
		r.pass(t, "w1", headCommit)
		for _, row := range []struct {
			number int
			head   string
			want   []string
		}{{71, headCommit, []string{"w1"}}, {73, ciEachHeadH3, []string{"p1"}}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, row.head, r.repo, r.base, row.number, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
	t.Run("branch subject belongs to the other pull request", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
		r.head(t, 70, partBranch, headCommit, nil)
		r.head(t, 71, wholeBranch, headCommit, nil)
		for _, row := range []struct {
			number int
			want   []string
		}{{70, []string{"p1"}}, {71, nil}} {
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, row.number, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(got.Failing, row.want) {
				t.Errorf("#%d at the shared head: got %+v, error %v; want failing %v", row.number, got, err, row.want)
			}
		}
	})
}

// The stored head of the requested pull request must still be the head the bot asks about.
func TestTheGateFailsClosedForAnUnknownPullRequestHead(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process.
	useTheNextReleasesManifest(t)
	const partBranch, wholeBranch = "legion/GATE-1-p1", "legion/GATE-1"
	for _, row := range []struct {
		name, repo string
		number     int
	}{
		{"another pull request in the same repository", "acme/widgets", 71},
		{"another repository at the old commit", "acme/gadgets", 9},
		{"same number in another repository", "acme/gadgets", 70},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
			r.head(t, 70, partBranch, newHeadCommit, nil)
			r.headIn(t, row.repo, row.number, wholeBranch, headCommit, nil)
			r.pass(t, "p1", headCommit)
			got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(got.Failing, []string{"p1"}) {
				t.Errorf("moved #70 at its old head: got %+v, error %v; want p1 failing", got, err)
			}
			current, err := r.gate.ResultsAt(t.Context(), r.issue, newHeadCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
			if err != nil || !slices.Equal(current.Failing, []string{"p1"}) {
				t.Errorf("current #70 without a pass: got %+v, error %v; want p1 failing", current, err)
			}
			r.pass(t, "p1", newHeadCommit)
			current, err = r.gate.ResultsAt(t.Context(), r.issue, newHeadCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
			if err != nil || len(current.Failing) != 0 {
				t.Errorf("current #70 with a pass: got %+v, error %v; want no failures", current, err)
			}
		})
	}
	t.Run("requested pull request is merged", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes.\n:::\n")
		merged := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
		r.head(t, 70, partBranch, headCommit, &merged)
		r.pass(t, "p1", headCommit)
		got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{})
		if err != nil || !slices.Equal(got.Failing, []string{"p1"}) {
			t.Errorf("merged #70 at its final head: got %+v, error %v; want p1 failing", got, err)
		}
	})
	t.Run("a part's not-yet-due whole issue check at a stale head", func(t *testing.T) {
		r := newGateRig(t, ":::check{#p1 when=\"after_merge\" branches=\""+partBranch+"\"}\nThe part merges.\n:::\n\n"+
			":::check{#w1 surface=\"cli\" run=\"go test ./...\"}\nThe whole issue passes.\n:::\n")
		r.head(t, 70, partBranch, newHeadCommit, nil)
		r.head(t, 71, wholeBranch, ciEachHeadH3, nil)
		// At #70's current head the ordinary read makes it a part, so the not-yet-due w1 is not required.
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, newHeadCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{}); err != nil || len(got.Failing) != 0 {
			t.Fatalf("#70 at its current head: got %+v, error %v; want no failures", got, err)
		}
		// At #70's old head the read no longer knows it, so even the part fails w1 closed.
		if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, mergebot.SnapshotChecks{}); err != nil || !slices.Equal(got.Failing, []string{"w1"}) {
			t.Errorf("#70 at a stale head: got %+v, error %v; want w1 failing", got, err)
		}
	})
}

// gatePartHeads are the heads of the part rig's open pull requests (newPartCIGateRig), by number.
var gatePartHeads = map[int]string{70: headCommit, 71: newHeadCommit, 72: ciEachHeadH3}

// newPartCIGateRig is newGateRig with p1 and c1, a check CI proves, both naming the part's branch:
// #70, open on it, is a part and c1's one subject; #71 is open on the whole issue's branch and #72
// on another. Each head's go-checks run passed, and p1 passed at #70's head. Its checks name
// branches, so its test swaps pmdoc's schema manifest first (useTheNextReleasesManifest).
func newPartCIGateRig(t *testing.T) gateRig {
	t.Helper()
	const partBranch, wholeBranch, otherBranch = "legion/GATE-1-p1", "legion/GATE-1", "legion/GATE-1-other"
	r := newGateRig(t, ":::check{#p1 surface=\"cli\" run=\"go test ./...\" branches=\""+partBranch+"\"}\nThe part passes at its own head.\n:::\n\n"+
		":::check{#c1 negative_control=\"A build whose server does not build.\" ci_check=\"go-checks\" branches=\""+partBranch+"\"}\n"+
		"The part's server builds at its head.\n:::\n")
	r.head(t, 70, partBranch, gatePartHeads[70], nil)
	r.head(t, 71, wholeBranch, gatePartHeads[71], nil)
	r.head(t, 72, otherBranch, gatePartHeads[72], nil)
	for number, head := range gatePartHeads {
		r.github.set(r.repo, head, completedRun(int64(number), "go-checks", "success"))
	}
	r.pass(t, "p1", headCommit)
	return r
}

// TestTheGatesBranchReadStillListsEveryOpenHead holds the gate's ordinary read, the read naming no
// commit that places the checks of an issue whose checks name branches, to its listing, on the part
// rig (newPartCIGateRig). Asked at #70's head with the snapshot's checks there, the gate answers no
// failing check, as for any part, and only the ordinary read lists GitHub, at c1's subject: #70
// once, #71 and #72 not at all. A read at the head that lists every open head lists #70 twice, and
// #71 and #72 once each.
func TestTheGatesBranchReadStillListsEveryOpenHead(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	r := newPartCIGateRig(t)
	got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70,
		mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}})
	if err != nil || !got.Read || len(got.Failing) != 0 {
		t.Errorf("at the part's head the gate answers %+v (%v); want p1 and c1 passing", got, err)
	}
	listed := map[int]int{}
	for number, head := range gatePartHeads {
		listed[number] = r.github.requests(r.repo, head)
	}
	if want := map[int]int{70: 1, 71: 0, 72: 0}; !maps.Equal(listed, want) {
		t.Errorf("the gate listed GitHub's check runs %v times, by pull request; want %v: c1's subject once, by the ordinary read alone", listed, want)
	}
}

// TestTheGateAnswersEachFailedStepOfItsOrdinaryReadWithTheHeadsAlone: on the part rig
// (newPartCIGateRig), whose checks name branches, the gate's read at #70's head selects c1's three
// open heads, and the ordinary read then places the checks. Each step of the ordinary read that can
// fail, failed in turn (GateReader.faults), answers an error that carries the planted one, in the
// step's own words, with CIHeads 3 and nothing else, as the failed carry of the owner's acceptance
// does (TestTheGateKeepsTheHeadsItSelectedWhenALaterReadFails): the read itself, its comparison, the
// resolve of the issue's repository and the issue's attributed heads.
func TestTheGateAnswersEachFailedStepOfItsOrdinaryReadWithTheHeadsAlone(t *testing.T) {
	// Not parallel: it swaps pmdoc's schema manifest for the whole process (useTheNextReleasesManifest, pmdoc.UseManifestForTest).
	useTheNextReleasesManifest(t)
	r := newPartCIGateRig(t)
	checks := mergebot.SnapshotChecks{Head: headCommit, Successful: []string{mergebot.CIOKCheck, "go-checks"}}
	if got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, checks); err != nil || !got.Read || got.CIHeads != 3 {
		t.Fatalf("with no step failed the gate answers %+v (%v); want a read with CIHeads 3", got, err)
	}
	for _, row := range []struct {
		step string
		// says is what the step's error says: the planted error's words, and the step's own where it
		// has an error of its own.
		says string
	}{
		{step: "ordinary read", says: "the planted failure of the ordinary read"},
		{step: "comparison", says: "read the checks of " + r.issue + ": the ordinary read answered no comparison\nthe planted failure of the comparison"},
		{step: "resolve", says: "read the repository of " + r.issue + ": the resolve did not answer\nthe planted failure of the resolve"},
		{step: "attributed heads", says: "the planted failure of the attributed heads"},
	} {
		planted := errors.New("the planted failure of the " + row.step)
		r.gate.faults = map[string]error{row.step: planted}
		got, err := r.gate.ResultsAt(t.Context(), r.issue, headCommit, r.repo, r.base, 70, checks)
		if want := (mergebot.IssueResults{CIHeads: 3}); !errors.Is(err, planted) || err.Error() != row.says || !reflect.DeepEqual(got, want) {
			t.Errorf("with the %s failed the gate answers %+v (%v); want an error that says %q, with %+v", row.step, got, err, row.says, want)
		}
	}
}
