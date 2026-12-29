package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	repositoryCloseSource      = "acme/legion"
	repositoryCloseTrunk       = "trunk"
	repositoryClosePrimary     = "primary-verification"
	repositoryCloseSecondary   = "source-verification"
	repositoryCloseSourceHead  = "9191919191919191919191919191919191919191"
	repositoryCloseSourceMerge = "9292929292929292929292929292929292929292"
)

func newRepositoryChecksCloseRig(t *testing.T, project string, github *linkedGitHub, sourceAttributes string) (closeRig, Deps) {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	options := testServerOptions{brokerTokens: stubBrokerTokens(t, broker)}
	handler, database, deps := linkedRepositoriesGitHubWith(t, github, options)
	issue := issueInRepository(t, handler, project, closeRepo, "Deliver work in two repositories")
	tour := &routeTour{handler: handler, database: database, brokerTokens: broker}
	caller := newBrokerCaller(t)
	token := "a-repository-close-token-" + project
	tour.brokerSays(token, liveDaemonTokenOf(caller.jkt, project))
	rig := closeRig{routeTour: tour, project: project, issue: issue.Key, daemon: tourCaller{Token: token, Broker: caller}}
	publishGatedSteps(t, handler, project, []string{model.GatedStepCriteria})
	rig.approveVerification(t, ciCheckBlock(repositoryClosePrimary, ciCheckOrdinary)+"\n"+
		ciCheckBlock(repositoryCloseSecondary, ciCheckOrdinary+` ci_repo="Acme/Legion.git" `+sourceAttributes))
	return rig, deps
}

func writeRepositoryClosePull(t *testing.T, rig closeRig, deps Deps, issue, ref string, want delivery.PullRequestFinalizedEventPayload) {
	t.Helper()
	at := time.Now().UTC()
	head := withTestPullIDs(delivery.PullRequestHead{
		Repo: want.Repository, Number: want.Number, HeadSHA: want.Head, HeadRef: ref, BaseRef: want.Base,
		State: want.State, MergeCommitSHA: want.Merge, IssueKey: &issue, AttributionComplete: true, AttributionSource: "title",
		VerifiedHeadRepository: want.Repository, EventAt: &at, CheckedAt: &at,
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", want.Repository, want.Number),
	})
	if want.State == "merged" {
		head.MergedAt = &at
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, deps.Events, head); err != nil {
		t.Fatalf("store %s pull %s#%d: %v", want.State, want.Repository, want.Number, err)
	}
}

func finalizeRepositoryClosePull(t *testing.T, rig closeRig, deps Deps, issue, ref string, want delivery.PullRequestFinalizedEventPayload) {
	t.Helper()
	writeRepositoryClosePull(t, rig, deps, issue, ref, want)
	var got delivery.PullRequestFinalizedEventPayload
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload from events
		where issue_key = $1 and type = $2 and payload->>'repository' = $3 and payload->>'number' = $4
		order by seq desc limit 1`, issue, delivery.FinalizedEventType, want.Repository, fmt.Sprint(want.Number)).Scan(&got); err != nil {
		t.Fatalf("read finalization of %s#%d on %s: %v", want.Repository, want.Number, issue, err)
	}
	if got != want {
		t.Fatalf("finalization = %+v, want %+v", got, want)
	}
}

func seedRepositoryCloseReport(t *testing.T, rig closeRig, task, repo string, pull int, commit string) {
	t.Helper()
	attempt, receipt := uuid.NewString(), uuid.NewString()
	rig.seedAttempt(t, task, attempt, receipt, fmt.Sprintf(`{"repository":%q,"number":%d}`, repo, pull))
	seedExec(t, rig.database, "accept the task's exact reported revision", `update workflow_run_reports
		set commit_id = $2, task_decision = 'pass' where id = $1`, receipt, commit)
}

func repositoryCloseRefusal(t *testing.T, rig closeRig, stage string, code apicode.Code, keys ...string) issueCloseRefusalBody {
	t.Helper()
	t.Log(stage)
	refusal := wantCloseRefused(t, rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t)), code, keys...)
	state := rig.closeState(t, rig.daemon)
	if state.State != "open" || len(state.Blockers) != 1 || state.Blockers[0].Rule != code.Name() ||
		state.Blockers[0].Count != len(keys) || !slices.Equal(state.Blockers[0].Keys, keys) ||
		state.Request == nil || state.Request.RequestID != refusal.RequestID || state.Request.Reason != refusal.Reason {
		t.Fatalf("%s: GET close = %+v, want the current %s blocker for %v and refusal %s", stage, state, code.Name(), keys, refusal.RequestID)
	}
	if count := repositoryCloseEvents(t, rig); count != 0 {
		t.Fatalf("%s: refusal left %d issue.closed events, want zero", stage, count)
	}
	return refusal
}

func requireRepositoryVerifiedClose(t *testing.T, rig closeRig) {
	t.Helper()
	request := uuid.NewString()
	wantClosed(t, rig.close(t, rig.daemon, request, rig.revision(t)), closeOutcomeClosed)
	state := rig.closeState(t, rig.daemon)
	if state.State != "closed" || state.Disposition == nil || *state.Disposition != model.IssueCloseVerified ||
		state.CloseRequestID == nil || *state.CloseRequestID != request || len(state.Blockers) != 0 {
		t.Fatalf("GET close = %+v, want a verified close by request %s with no blockers", state, request)
	}
	if count := repositoryCloseEvents(t, rig); count != 1 {
		t.Fatalf("verified close left %d issue.closed events, want one", count)
	}
}

func repositoryCloseEvents(t *testing.T, rig closeRig) int {
	t.Helper()
	var count int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from events
		where issue_key = $1 and type = 'issue.closed'`, rig.issue).Scan(&count); err != nil {
		t.Fatalf("count closed events on %s: %v", rig.issue, err)
	}
	return count
}

func recordRepositoryClosePass(t *testing.T, rig closeRig, check, commit, repo string) displaymodel.CheckResult {
	t.Helper()
	result := recordStored(t, rig.handler, rig.issue, check, commit)
	requireRepositoryCloseResultOwner(t, rig, result, repo)
	return result
}

func recordRepositoryCloseDecoy(t *testing.T, rig closeRig, commit string) displaymodel.CheckResult {
	t.Helper()
	result := recordBranchResultAsPerson(t, rig.handler, rig.issue, "bob", resultBody(repositoryCloseSecondary, "pass", commit, nil))
	if result.Actor.Kind != "user" || result.Actor.ID != "bob" || !result.Actor.Proven {
		t.Fatalf("decoy %s actor = %+v, want an independent report by Bob", result.ID, result.Actor)
	}
	requireRepositoryCloseResultOwner(t, rig, result, closeRepo)
	return result
}

func requireRepositoryCloseResultOwner(t *testing.T, rig closeRig, result displaymodel.CheckResult, repo string) {
	t.Helper()
	stored := storedCommitRepo(t, rig.database, result)
	if (repo == closeRepo && stored != nil) || (repo != closeRepo && (stored == nil || *stored != repo)) {
		t.Fatalf("result %s at %s stored repository %v, want ownership by %s", result.ID, result.CommitSHA, stored, repo)
	}
}

func requireRepositoryCloseHead(t *testing.T, read issueResults, check, repo, commit string, pull int, result string) {
	t.Helper()
	requireRepositoryCheckHead(t, read, check, repo, commit, pull, result, true)
}

func requireRepositoryCheckHead(t *testing.T, read issueResults, check, repo, commit string, pull int, result string, merged bool) {
	t.Helper()
	stands := checkOf(t, read, check).PassStands
	if len(stands.Subjects) != 1 {
		t.Fatalf("%s standing = %+v, want one repository-qualified head", check, stands)
	}
	subject := stands.Subjects[0]
	basis := subject.Basis
	if basis.Kind != model.CheckBasisPullRequest || basis.Repo != repo || basis.Commit != commit ||
		basis.PullRequest == nil || *basis.PullRequest != pull || basis.Merged != merged {
		t.Fatalf("%s basis = %+v, want pull %q #%d at %s with merged=%t", check, basis, repo, pull, commit, merged)
	}
	if result == "" {
		if stands.Answer != model.PassStandsNo || subject.Answer != model.PassStandsNo ||
			subject.Reason != model.PassSubjectReasonNoResult || len(subject.Results) != 0 {
			t.Fatalf("%s standing = %+v, want no result at its applicable head", check, stands)
		}
	} else if stands.Answer != model.PassStandsYes || subject.Answer != model.PassStandsYes || !slices.Equal(subject.Results, []string{result}) {
		t.Fatalf("%s standing = %+v, want only result %s at its applicable head with merged=%t", check, stands, result, merged)
	}
}

func TestRepositoryScopedBeforeMergeChecksUseTheirOwnHeadsAtClose(t *testing.T) {
	t.Parallel()
	const primaryPull, sourcePull = 70, 9
	github := &linkedGitHub{
		defaultBranches: map[string]string{repositoryCloseSource: repositoryCloseTrunk},
		held: map[string][]string{
			closeRepo:             {headCommit, repositoryCloseSourceHead},
			repositoryCloseSource: {repositoryCloseSourceHead},
		},
		pulls: map[string]string{fmt.Sprintf("%s#%d", repositoryCloseSource, sourcePull): "merged"},
	}
	rig, deps := newRepositoryChecksCloseRig(t, "VCRBE", github, `branches="work/source"`)
	sourceIssue := issueInRepository(t, rig.handler, "VCRBS", repositoryCloseSource, "The source repository").Key
	wantStatus(t, "select the primary delivery task", rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
		closeTask("primary", map[string]any{"merges": true}),
	}}), http.StatusOK)
	seedRepositoryCloseReport(t, rig, "primary", closeRepo, primaryPull, headCommit)
	sameHeadDecoy := recordRepositoryCloseDecoy(t, rig, repositoryCloseSourceHead)
	finalizeRepositoryClosePull(t, rig, deps, rig.issue, "work/primary", delivery.PullRequestFinalizedEventPayload{
		Repository: closeRepo, Number: primaryPull, Head: headCommit, Merge: mergeCommit, State: "merged", Base: "main", Protected: true,
	})
	finalizeRepositoryClosePull(t, rig, deps, sourceIssue, "work/source", delivery.PullRequestFinalizedEventPayload{
		Repository: repositoryCloseSource, Number: sourcePull, Head: repositoryCloseSourceHead,
		Merge: repositoryCloseSourceMerge, State: "merged", Base: repositoryCloseTrunk, Protected: true,
	})
	linkPullRequests(t, rig.handler, rig.issue, fmt.Sprintf("https://github.com/%s/pull/%d", repositoryCloseSource, sourcePull))

	agent := newBrokerCaller(t)
	answer := liveNamedToken(agent.jkt)
	answer.Projects, answer.Session = []string{rig.project}, "repository-close-worker"
	rig.brokerSays("a-repository-close-worker-token", answer)
	wantCloseError(t, rig.close(t, tourCaller{Token: "a-repository-close-worker-token", Broker: agent}, uuid.NewString(), rig.revision(t)),
		apicode.CloseCallerForbidden)
	if count := rig.closeRecords(t); count != 0 {
		t.Fatalf("the unauthorized worker left %d close records, want zero", count)
	}

	repositoryCloseRefusal(t, rig, "both final heads lack an applicable proof", apicode.CloseCheckPending, repositoryClosePrimary, repositoryCloseSecondary)
	primary := recordRepositoryClosePass(t, rig, repositoryClosePrimary, headCommit, closeRepo)
	repositoryCloseRefusal(t, rig, "the primary pass and the source's same-SHA decoy in primary", apicode.CloseCheckPending, repositoryCloseSecondary)
	wrongHead := recordRepositoryClosePass(t, rig, repositoryCloseSecondary, headCommit, closeRepo)
	repositoryCloseRefusal(t, rig, "the source also receives a pass at the primary head", apicode.CloseCheckPending, repositoryCloseSecondary)
	read := readResults(t, rig.handler, rig.issue)
	requireRepositoryCloseHead(t, read, repositoryClosePrimary, "", headCommit, primaryPull, primary.ID)
	requireRepositoryCloseHead(t, read, repositoryCloseSecondary, repositoryCloseSource, repositoryCloseSourceHead, sourcePull, "")
	for _, id := range []string{sameHeadDecoy.ID, wrongHead.ID} {
		standsAt(t, read, repositoryCloseSecondary, id, "a result from the primary repository", model.CommitOtherCommit, false)
	}

	wantStatus(t, "withdraw the primary proof", retractAsPerson(t, rig.handler, primary.ID, "The original primary observation was withdrawn."), http.StatusCreated)
	wrongPrimary := recordRepositoryClosePass(t, rig, repositoryClosePrimary, repositoryCloseSourceHead, repositoryCloseSource)
	source := recordRepositoryClosePass(t, rig, repositoryCloseSecondary, repositoryCloseSourceHead, repositoryCloseSource)
	repositoryCloseRefusal(t, rig, "the source pass and its head cannot replace the withdrawn primary proof", apicode.CloseCheckPending, repositoryClosePrimary)
	read = readResults(t, rig.handler, rig.issue)
	requireRepositoryCloseHead(t, read, repositoryClosePrimary, "", headCommit, primaryPull, "")
	requireRepositoryCloseHead(t, read, repositoryCloseSecondary, repositoryCloseSource, repositoryCloseSourceHead, sourcePull, source.ID)
	standsAt(t, read, repositoryClosePrimary, wrongPrimary.ID, "the source result on the primary check", model.CommitOtherCommit, false)

	wantStatus(t, "withdraw the source proof", retractAsPerson(t, rig.handler, source.ID, "The original source observation was withdrawn."), http.StatusCreated)
	repositoryCloseRefusal(t, rig, "both original passes were withdrawn", apicode.CloseCheckPending, repositoryClosePrimary, repositoryCloseSecondary)
	recordRepositoryClosePass(t, rig, repositoryClosePrimary, headCommit, closeRepo)
	repositoryCloseRefusal(t, rig, "the replacement primary pass leaves the source pending", apicode.CloseCheckPending, repositoryCloseSecondary)
	recordRepositoryClosePass(t, rig, repositoryCloseSecondary, repositoryCloseSourceHead, repositoryCloseSource)
	requireRepositoryVerifiedClose(t, rig)
}

func TestRepositoryScopedBeforeMergeResultsSurviveFinalization(t *testing.T) {
	t.Parallel()
	const primaryPull, sourcePull = 70, 9
	github := &linkedGitHub{
		defaultBranches: map[string]string{repositoryCloseSource: repositoryCloseTrunk},
		held: map[string][]string{
			closeRepo:             {headCommit},
			repositoryCloseSource: {repositoryCloseSourceHead},
		},
	}
	rig, deps := newRepositoryChecksCloseRig(t, "VCRBR", github, `branches="work/source"`)
	sourceIssue := issueInRepository(t, rig.handler, "VCRBT", repositoryCloseSource, "The source repository").Key
	wantStatus(t, "select the primary delivery task", rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
		closeTask("primary", map[string]any{"merges": true}),
	}}), http.StatusOK)
	seedRepositoryCloseReport(t, rig, "primary", closeRepo, primaryPull, headCommit)
	linkPullRequests(t, rig.handler, rig.issue, fmt.Sprintf("https://github.com/%s/pull/%d", repositoryCloseSource, sourcePull))

	primaryHead := delivery.PullRequestFinalizedEventPayload{
		Repository: closeRepo, Number: primaryPull, Head: headCommit, State: "open", Base: "main",
	}
	sourceHead := delivery.PullRequestFinalizedEventPayload{
		Repository: repositoryCloseSource, Number: sourcePull, Head: repositoryCloseSourceHead, State: "open", Base: repositoryCloseTrunk,
	}
	writeRepositoryClosePull(t, rig, deps, rig.issue, "work/primary", primaryHead)
	writeRepositoryClosePull(t, rig, deps, sourceIssue, "work/source", sourceHead)
	primary := recordRepositoryClosePass(t, rig, repositoryClosePrimary, headCommit, closeRepo)
	source := recordRepositoryClosePass(t, rig, repositoryCloseSecondary, repositoryCloseSourceHead, repositoryCloseSource)
	read := readResults(t, rig.handler, rig.issue)
	requireRepositoryCheckHead(t, read, repositoryClosePrimary, "", headCommit, primaryPull, primary.ID, false)
	requireRepositoryCheckHead(t, read, repositoryCloseSecondary, repositoryCloseSource, repositoryCloseSourceHead, sourcePull, source.ID, false)

	sourceHead.State, sourceHead.Merge, sourceHead.Protected = "merged", repositoryCloseSourceMerge, true
	finalizeRepositoryClosePull(t, rig, deps, sourceIssue, "work/source", sourceHead)
	primaryHead.State, primaryHead.Merge, primaryHead.Protected = "merged", mergeCommit, true
	finalizeRepositoryClosePull(t, rig, deps, rig.issue, "work/primary", primaryHead)

	read = readResults(t, rig.handler, rig.issue)
	requireRepositoryCloseHead(t, read, repositoryClosePrimary, "", headCommit, primaryPull, primary.ID)
	requireRepositoryCloseHead(t, read, repositoryCloseSecondary, repositoryCloseSource, repositoryCloseSourceHead, sourcePull, source.ID)
	requireRepositoryCloseResultOwner(t, rig, primary, closeRepo)
	requireRepositoryCloseResultOwner(t, rig, source, repositoryCloseSource)
	requireRepositoryVerifiedClose(t, rig)
}

func TestRepositoryScopedAfterMergeChecksWaitForTheirOwnDefaultBranch(t *testing.T) {
	t.Parallel()
	const (
		primaryPull = 70
		sidePull    = 9
		landingPull = 10
		release     = "source-release"
		landingHead = "9393939393939393939393939393939393939393"
		landing     = "9494949494949494949494949494949494949494"
		oldTrunk    = "9595959595959595959595959595959595959595"
		built       = "9696969696969696969696969696969696969696"
	)
	github := &linkedGitHub{
		defaultBranches: map[string]string{repositoryCloseSource: repositoryCloseTrunk},
		held: map[string][]string{
			closeRepo:             {headCommit, mergeCommit, landing},
			repositoryCloseSource: {repositoryCloseSourceHead, repositoryCloseSourceMerge, landingHead, landing, oldTrunk, built},
		},
		pulls: map[string]string{fmt.Sprintf("%s#%d", repositoryCloseSource, sidePull): "merged"},
		branches: map[string][]string{
			closeRepo + ":main":                                {mergeCommit, landing},
			repositoryCloseSource + ":" + release:              {repositoryCloseSourceMerge},
			repositoryCloseSource + ":" + repositoryCloseTrunk: {oldTrunk, landing, built},
			repositoryCloseSource + ":" + landingHead:          {repositoryCloseSourceMerge},
			repositoryCloseSource + ":" + built:                {repositoryCloseSourceMerge, landing},
		},
	}
	rig, deps := newRepositoryChecksCloseRig(t, "VCRAE", github, `when="after_merge"`)
	sourceIssue := issueInRepository(t, rig.handler, "VCRAS", repositoryCloseSource, "Land the source release").Key
	wantStatus(t, "select the primary delivery task", rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": []any{
		closeTask("primary", map[string]any{"merges": true}),
	}}), http.StatusOK)
	seedRepositoryCloseReport(t, rig, "primary", closeRepo, primaryPull, headCommit)
	finalizeRepositoryClosePull(t, rig, deps, sourceIssue, "work/source", delivery.PullRequestFinalizedEventPayload{
		Repository: repositoryCloseSource, Number: sidePull, Head: repositoryCloseSourceHead,
		Merge: repositoryCloseSourceMerge, State: "merged", Base: release, Protected: false,
	})
	linkPullRequests(t, rig.handler, rig.issue, fmt.Sprintf("https://github.com/%s/pull/%d", repositoryCloseSource, sidePull))
	finalizeRepositoryClosePull(t, rig, deps, rig.issue, "work/primary", delivery.PullRequestFinalizedEventPayload{
		Repository: closeRepo, Number: primaryPull, Head: headCommit, Merge: mergeCommit, State: "merged", Base: "main", Protected: true,
	})
	primary := recordRepositoryClosePass(t, rig, repositoryClosePrimary, headCommit, closeRepo)
	repositoryCloseRefusal(t, rig, "the linked repository has no landing or result", apicode.CloseCheckPending, repositoryCloseSecondary)
	side := recordRepositoryClosePass(t, rig, repositoryCloseSecondary, repositoryCloseSourceMerge, repositoryCloseSource)
	repositoryCloseRefusal(t, rig, "the side-branch merge has a pass but no landing", apicode.CloseCheckPending, repositoryCloseSecondary)
	read := readResults(t, rig.handler, rig.issue)
	comparedNothing(t, read, repositoryCloseSecondary, model.ReasonNotMerged, model.PassStandsNo)
	requireRepositoryCloseHead(t, read, repositoryClosePrimary, "", headCommit, primaryPull, primary.ID)

	finalizeRepositoryClosePull(t, rig, deps, sourceIssue, release, delivery.PullRequestFinalizedEventPayload{
		Repository: repositoryCloseSource, Number: landingPull, Head: landingHead,
		Merge: landing, State: "merged", Base: repositoryCloseTrunk, Protected: true,
	})
	wrongMerge := recordRepositoryClosePass(t, rig, repositoryCloseSecondary, mergeCommit, closeRepo)
	repositoryCloseRefusal(t, rig, "a pass on the primary protected merge", apicode.CloseCheckPending, repositoryCloseSecondary)
	sameLandingDecoy := recordRepositoryCloseDecoy(t, rig, landing)
	repositoryCloseRefusal(t, rig, "a pass at the exact landing SHA in the primary repository", apicode.CloseCheckPending, repositoryCloseSecondary)
	old := recordRepositoryClosePass(t, rig, repositoryCloseSecondary, oldTrunk, repositoryCloseSource)
	repositoryCloseRefusal(t, rig, "a pass on source trunk before the landing", apicode.CloseCheckPending, repositoryCloseSecondary)
	read = readResults(t, rig.handler, rig.issue)
	wantBasis := model.CheckBasis{Kind: model.CheckBasisBranch, Repo: repositoryCloseSource, Branch: repositoryCloseTrunk, MergeCommit: landing}
	if got := checkOf(t, read, repositoryCloseSecondary); !slices.Equal(got.ComparedWith, []model.CheckBasis{wantBasis}) || got.PassStands.Answer != model.PassStandsNo {
		t.Fatalf("source after-merge check = %+v, want pending at %+v", got, wantBasis)
	}
	for _, id := range []string{side.ID, wrongMerge.ID, sameLandingDecoy.ID, old.ID} {
		standsAt(t, read, repositoryCloseSecondary, id, "a pass outside the protected source landing", model.CommitOtherCommit, false)
	}

	wantStatus(t, "withdraw the primary proof", retractAsPerson(t, rig.handler, primary.ID, "The primary observation was withdrawn."), http.StatusCreated)
	source := recordRepositoryClosePass(t, rig, repositoryCloseSecondary, built, repositoryCloseSource)
	repositoryCloseRefusal(t, rig, "a proven source build leaves the withdrawn primary proof pending", apicode.CloseCheckPending, repositoryClosePrimary)
	read = readResults(t, rig.handler, rig.issue)
	stands := checkOf(t, read, repositoryCloseSecondary).PassStands
	basis := standsAt(t, read, repositoryCloseSecondary, source.ID, "a build containing the source landing", model.CommitAtBasis, false)
	if basis.Basis == nil || *basis.Basis != wantBasis || stands.Answer != model.PassStandsYes ||
		stands.Commit != built || !slices.Equal(stands.Results, []string{source.ID}) {
		t.Fatalf("source proof = %+v at %+v, want only %s at %s after %+v", stands, basis, source.ID, built, wantBasis)
	}

	wantStatus(t, "withdraw the source proof", retractAsPerson(t, rig.handler, source.ID, "The source observation was withdrawn."), http.StatusCreated)
	repositoryCloseRefusal(t, rig, "both actual passes were withdrawn", apicode.CloseCheckPending, repositoryClosePrimary, repositoryCloseSecondary)
	recordRepositoryClosePass(t, rig, repositoryClosePrimary, headCommit, closeRepo)
	repositoryCloseRefusal(t, rig, "the replacement primary pass leaves the source pending", apicode.CloseCheckPending, repositoryCloseSecondary)
	recordRepositoryClosePass(t, rig, repositoryCloseSecondary, built, repositoryCloseSource)
	requireRepositoryVerifiedClose(t, rig)
}

func TestTheCloseReadNamesEachPassedHeadNoMergedHeadHolds(t *testing.T) {
	t.Parallel()
	rig := newCloseRig(t, "VCRHEAD")
	tasks := []struct {
		name, reported, closedHead string
		pull                       int
	}{
		{name: "covered", reported: headCommit, closedHead: headCommit, pull: 70},
		{name: "missing-one", reported: newHeadCommit, closedHead: nearHeadCommit, pull: 71},
		{name: "missing-two", reported: strayCommit, closedHead: strayCommit, pull: 72},
	}
	var plan []any
	for _, task := range tasks {
		plan = append(plan, closeTask(task.name, map[string]any{"merges": true}))
	}
	wantStatus(t, "select the three separately merging tasks", rig.putPlan(t, uuid.NewString(), map[string]any{"tasks": plan}), http.StatusOK)
	for _, task := range tasks {
		seedRepositoryCloseReport(t, rig, task.name, closeRepo, task.pull, task.reported)
	}
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks {
		attempt := workflow.TaskResultAttempt(workflow.Slot("default/" + task.name))
		if attempt == nil || attempt.Report == nil || attempt.Report.Commit != task.reported || attempt.Decision != "pass" {
			t.Fatalf("task %s result = %+v, want an accepted pass at %s", task.name, attempt, task.reported)
		}
		finalizeRepositoryClosePull(t, rig, rig.served.deps, rig.issue, "work/"+task.name, delivery.PullRequestFinalizedEventPayload{
			Repository: closeRepo, Number: task.pull, Head: task.closedHead, State: "closed", Base: "main",
		})
	}

	assertMissing := func(t *testing.T, start int) {
		t.Helper()
		var keys []string
		for _, task := range tasks[start:] {
			keys = append(keys, task.name)
		}
		refusal := repositoryCloseRefusal(t, rig, t.Name(), apicode.CloseDeliveryMissing, keys...)
		for _, task := range tasks[start:] {
			if !strings.Contains(refusal.Reason, task.reported) {
				t.Errorf("refusal for %s omits its accepted commit %s: %q", task.name, task.reported, refusal.Reason)
			}
		}
		for _, task := range tasks[:start] {
			if strings.Contains(refusal.Reason, task.name) || strings.Contains(refusal.Reason, task.reported) {
				t.Errorf("refusal still names the delivered task %s or its commit %s: %q", task.name, task.reported, refusal.Reason)
			}
		}
		if strings.Contains(refusal.Reason, nearHeadCommit) {
			t.Errorf("refusal names the superseding pull head %s instead of the accepted report: %q", nearHeadCommit, refusal.Reason)
		}
	}
	t.Run("no-protected-merge", func(t *testing.T) { assertMissing(t, 0) })
	finalizeRepositoryClosePull(t, rig, rig.served.deps, rig.issue, "work/covered", delivery.PullRequestFinalizedEventPayload{
		Repository: closeRepo, Number: 70, Head: headCommit, Merge: mergeCommit, State: "merged", Base: "main", Protected: true,
	})
	t.Run("mixed-delivery", func(t *testing.T) { assertMissing(t, 1) })
}
