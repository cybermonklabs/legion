package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	scopedCloseSource = "acme/legion"
	scopedCloseCheck  = "c-source"
	scopedClosePull   = 9
)

// Each repository has the existing rig's independent commit graph, refs and pull requests.
// Only GitHub is a stand-in: Dispatch and the daemon use their actual routes.
func repositoryScopedCloseRig(t *testing.T, when, base string) (*doneByChecksRig, *doneByChecksGitHub) {
	t.Helper()
	source := newDoneByChecksGitHubWith(t, doneByChecksGitHubOptions{
		repository: scopedCloseSource, base: doneByChecksBaseCommit, pullTitle: "The Legion source",
	})
	source.openOn(scopedClosePull, "work/source", doneByChecksSecondHead, base)
	verification := doneByChecksBeforeOnly + "\n:::check{#" + scopedCloseCheck +
		` ci_repo="Acme/Legion.git" when="` + when + `" run="Read the source repository."}` +
		"\nThe Legion source is proved in its own repository.\n:::\n"
	r := newDoneByChecksRigWith(t, doneByChecksOptions{
		issues:              []doneByChecksIssueSpec{{title: doneByChecksTitle, verification: verification, number: doneByChecksPull, head: stepRecordsHead}},
		seedStagedDocuments: true,
		githubURL: func(primary string) string {
			proxy := func(address string) *httputil.ReverseProxy {
				target, err := url.Parse(address)
				if err != nil {
					t.Fatal(err)
				}
				return httputil.NewSingleHostReverseProxy(target)
			}
			own, linked := proxy(primary), proxy(source.url)
			return githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, request *http.Request) {
				if request.URL.Path == "/installation/repositories" {
					_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 2, "repositories": []any{
						map[string]string{"full_name": liveRepo}, map[string]string{"full_name": scopedCloseSource},
					}})
					return
				}
				if request.URL.Path == "/repos/"+scopedCloseSource || strings.HasPrefix(request.URL.Path, "/repos/"+scopedCloseSource+"/") {
					linked.ServeHTTP(w, request)
					return
				}
				own.ServeHTTP(w, request)
			}})
		},
	})
	return r, source
}

// sourceFirstAtClose makes the actual linked source merge arrive before the primary's.
// The daemon must retain both repository facts without changing the primary snapshot.
func sourceFirstAtClose(t *testing.T, r *doneByChecksRig, source *doneByChecksGitHub) time.Time {
	t.Helper()
	r.linkTo(scopedCloseSource, scopedClosePull)
	publish := func(action string) {
		t.Helper()
		pull, held := source.pullRequest(scopedClosePull)
		if !held {
			t.Fatal("the source stand-in holds no pull request")
		}
		event := publishRigPull(&r.liveProof, pull.rigGitHubPull, "The Legion source", "", action, "scoped-source-"+action)
		r.awaitProcessed("github", event)
	}
	publish("opened")
	source.merge(scopedClosePull, doneByChecksSecondMerge)
	publish("closed")
	testwait.WithinPolling(t, stepRecordsWait, 100*time.Millisecond, "the source merge in the daemon's own set", func() bool {
		return r.pullState(scopedCloseSource, scopedClosePull) == "merged"
	})
	r.stands("only the source has merged", phase.Merging)
	merged := r.mergeOf(r.key, doneByChecksPull, doneByChecksMergeCommit)
	r.awaitIssue(r.key, "the primary merges last", inPhase(phase.Verifying))
	if got := r.issueRow(r.key).Merge; got.Repo != liveRepo || got.Head != stepRecordsHead || got.SHA != doneByChecksMergeCommit {
		t.Fatalf("the source replaced the recorded primary merge: %+v", got)
	}
	return merged
}

func scopedReadState(id string, state record.CheckState, repo, head string) func(doneByChecksRead) error {
	return func(read doneByChecksRead) error {
		check, held := read.check(id)
		if !held {
			return fmt.Errorf("the read holds no check %s", id)
		}
		if id == scopedCloseCheck && check.CIRepo != "Acme/Legion.git" {
			return fmt.Errorf("actual Dispatch response lost ci_repo: %+v", check)
		}
		if head != "" {
			if check.When != dispatch.CheckBeforeMerge {
				return fmt.Errorf("%s = %+v, want before_merge at %s/%s", id, check, repo, head)
			}
			subject, named := subjectAt(check.PassStands.Subjects, head)
			subjectRepo := subject.Basis.Repo
			if subjectRepo == "" {
				subjectRepo = liveRepo
			}
			if len(check.PassStands.Subjects) != 1 || !named || subjectRepo != repo {
				return fmt.Errorf("%s subjects = %+v, want only %s at %s", id, check.PassStands.Subjects, repo, head)
			}
			if check.PassStands.Answer != subject.Answer {
				return fmt.Errorf("%s aggregate answer = %q, want its sole subject's %q", id, check.PassStands.Answer, subject.Answer)
			}
			// Before-merge aggregates omit per-head reasons; classify the required subject.
			check.PassStands = dispatch.PassStands{
				Answer: subject.Answer, Reason: subject.Reason, Results: subject.Results, Commit: subject.Basis.Commit,
			}
		}
		if record.CloseCheckOf(check).State != state {
			return fmt.Errorf("%s = %+v, want %s", id, check, state)
		}
		return nil
	}
}

func retractScopedPrimaryPass(t *testing.T, r *doneByChecksRig, pass string) time.Time {
	t.Helper()
	r.person(http.MethodPost, "/api/v1/results/"+pass+"/retract",
		map[string]string{"reason": "The primary observation is withdrawn; a source pass cannot replace it."}, http.StatusCreated, nil)
	return r.awaitApplied("the withdrawn primary proof", r.key, func(event doneByChecksEvent) bool {
		return event.Type == "result.retracted" && strings.Contains(string(event.Payload), pass)
	})
}

func requireScopedCloseHeld(t *testing.T, r *doneByChecksRig, after string) {
	t.Helper()
	if row := r.issueRow(r.key); row.Phase != phase.Verifying || row.ClosedOnChecksAt != nil {
		t.Fatalf("%s closed prematurely: %+v", after, row)
	}
}

// The new field must survive the real process's JSON decode and influence the actual close.
// A source pass never covers the unscoped primary obligation, even after the source merged first.
func TestRepositoryScopedBeforeMergeChecksUseTheirOwnHeadsAtClose(t *testing.T) {
	t.Parallel()
	r, source := repositoryScopedCloseRig(t, dispatch.CheckBeforeMerge, "main")
	primaryPass := r.walkToMergingPassingBefore(doneByChecksPull, stepRecordsHead)
	merged := sourceFirstAtClose(t, r, source)
	r.awaitCloseRead(r.key, "missing source result", merged, scopedReadState(scopedCloseCheck, record.CheckStateNoResult, scopedCloseSource, doneByChecksSecondHead))
	requireScopedCloseHeld(t, r, "missing source result")
	wrong := r.awaitResultFact(r.recordCheck(scopedCloseCheck, "pass", stepRecordsHead))
	r.awaitCloseRead(r.key, "wrong-repository pass", wrong, scopedReadState(scopedCloseCheck, record.CheckStateNoResult, scopedCloseSource, doneByChecksSecondHead))
	requireScopedCloseHeld(t, r, "wrong-repository pass")
	retractScopedPrimaryPass(t, r, primaryPass)
	r.awaitResultFact(r.recordCheck(doneByChecksBeforeCheck, "pass", doneByChecksSecondHead))
	passed := r.awaitResultFact(r.recordCheck(scopedCloseCheck, "pass", doneByChecksSecondHead))
	r.awaitCloseRead(r.key, "source proof without primary proof", passed, func(read doneByChecksRead) error {
		if err := scopedReadState(scopedCloseCheck, record.CheckStatePass, scopedCloseSource, doneByChecksSecondHead)(read); err != nil {
			return err
		}
		return scopedReadState(doneByChecksBeforeCheck, record.CheckStateNoResult, liveRepo, stepRecordsHead)(read)
	})
	requireScopedCloseHeld(t, r, "source proof without the unscoped primary proof")
	primary := r.awaitResultFact(r.recordCheck(doneByChecksBeforeCheck, "pass", stepRecordsHead))
	r.awaitCloseReadApplied(r.key, "actual primary proof", primary, scopedReadState(scopedCloseCheck, record.CheckStatePass, scopedCloseSource, doneByChecksSecondHead))
	r.awaitIssue(r.key, "both applicable proofs", inPhase(phase.Done))
}

// The Legion source merges into source-release first; the primary merges into main last.
// Neither the primary's branch nor the source's unmerged default branch proves source-release.
func TestRepositoryScopedAfterMergeChecksUseTheirOwnMergedBranch(t *testing.T) {
	t.Parallel()
	r, source := repositoryScopedCloseRig(t, dispatch.CheckAfterMerge, "source-release")
	primaryPass := r.walkToMergingPassingBefore(doneByChecksPull, stepRecordsHead)
	merged := sourceFirstAtClose(t, r, source)
	r.awaitCloseRead(r.key, "missing source branch proof", merged, func(read doneByChecksRead) error {
		if err := scopedReadState(scopedCloseCheck, record.CheckStateNoResult, "", "")(read); err != nil {
			return err
		}
		check, _ := read.check(scopedCloseCheck)
		if len(check.ComparedWith) != 1 || check.ComparedWith[0].Repo != scopedCloseSource || check.ComparedWith[0].Branch != "source-release" || check.ComparedWith[0].MergeCommit != doneByChecksSecondMerge {
			return fmt.Errorf("source branch = %+v, want its earlier source-release merge", check.ComparedWith)
		}
		return nil
	})
	requireScopedCloseHeld(t, r, "missing source branch proof")
	wrong := r.awaitResultFact(r.recordCheck(scopedCloseCheck, "pass", doneByChecksMergeCommit))
	r.awaitCloseRead(r.key, "a primary-main pass", wrong, scopedReadState(scopedCloseCheck, record.CheckStateNoResult, "", ""))
	requireScopedCloseHeld(t, r, "a primary-main pass")
	source.commitOnMain(doneByChecksLaterCommit)
	wrongBranch := r.awaitResultFact(r.recordCheck(scopedCloseCheck, "pass", doneByChecksLaterCommit))
	r.awaitCloseRead(r.key, "source main does not hold the source-release merge", wrongBranch, scopedReadState(scopedCloseCheck, record.CheckStateNoResult, "", ""))
	requireScopedCloseHeld(t, r, "a pass on the wrong source branch")
	retractScopedPrimaryPass(t, r, primaryPass)
	passed := r.awaitResultFact(r.recordCheck(scopedCloseCheck, "pass", doneByChecksSecondMerge))
	r.awaitCloseRead(r.key, "source-release proof without primary proof", passed, func(read doneByChecksRead) error {
		if err := scopedReadState(scopedCloseCheck, record.CheckStatePass, "", "")(read); err != nil {
			return err
		}
		check, _ := read.check(scopedCloseCheck)
		if !slices.ContainsFunc(check.ComparedWith, func(basis dispatch.CheckBasis) bool {
			return basis.Repo == scopedCloseSource && basis.Branch == "source-release" && basis.MergeCommit == doneByChecksSecondMerge
		}) {
			return fmt.Errorf("the passing source read names no source-release merge: %+v", check)
		}
		return scopedReadState(doneByChecksBeforeCheck, record.CheckStateNoResult, liveRepo, stepRecordsHead)(read)
	})
	requireScopedCloseHeld(t, r, "source-release proof without primary proof")
	primary := r.awaitResultFact(r.recordCheck(doneByChecksBeforeCheck, "pass", stepRecordsHead))
	r.awaitCloseReadApplied(r.key, "actual primary proof", primary, scopedReadState(scopedCloseCheck, record.CheckStatePass, "", ""))
	r.awaitIssue(r.key, "source merged branch and unchanged primary proof", inPhase(phase.Done))
}
