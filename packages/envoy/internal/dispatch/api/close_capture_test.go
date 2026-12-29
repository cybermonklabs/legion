package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/cichecks"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type closeSnapshotMutation struct {
	armed atomic.Bool
	fired atomic.Bool
	then  func()
}

type closeSnapshotMutationKey struct{}

func (m *closeSnapshotMutation) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "close_candidates as (") && m.armed.CompareAndSwap(true, false) {
		return context.WithValue(ctx, closeSnapshotMutationKey{}, true)
	}
	return ctx
}

func (m *closeSnapshotMutation) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(closeSnapshotMutationKey{}) != nil && data.Err == nil {
		m.then()
		m.fired.Store(true)
	}
}

func TestACloseUsesCapturedMergeContainment(t *testing.T) {
	t.Parallel()
	const (
		first  = "ad1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
		second = "ad2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
		passed = "ad3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
		failed = "ad4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d"
	)
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			mutation := &closeSnapshotMutation{}
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind())
			options.store, options.tracer = storetest.Open(t), mutation
			handler, _, _, served := newRegisteredTestServer(t, options)
			database := options.store
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A close reads containment and branch placement together").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", `when="after_merge"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 11, first, issue, "main", first)
			writeKnownMergeOnBase(t, database, closeCheckRepo, 12, second, issue, "main", second)
			closeCheckResult(t, handler, issue, "k1", "pass", passed)
			closeCheckResult(t, handler, issue, "k1", "fail", failed)
			writeBranchAnswer(t, database, closeCheckRepo, "main", passed, true)
			writeBranchAnswer(t, database, closeCheckRepo, "main", failed, false)
			seedExec(t, database, "set the result ancestry of both candidate merges", `
				insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at)
				values ($1, $2, $4, true, now()), ($1, $2, $5, true, now()),
				       ($1, $3, $4, false, now()), ($1, $3, $5, true, now())
				on conflict (repo, commit_sha, merge_sha) do update set holds = excluded.holds
			`, closeCheckRepo, passed, failed, first, second)
			if got := checkOf(t, readResults(t, handler, issue), "k1").PassStands.Answer; got != model.PassStandsYes {
				t.Fatalf("before the close k1 = %s, want yes", got)
			}
			mutation.then = func() {
				closeHolds(t, database, closeCheckRepo, first, second, true)
				seedExec(t, database, "the failure also holds the containing merge", `
					update commit_holds set holds = true where repo = $1 and commit_sha = $2 and merge_sha = $3
				`, closeCheckRepo, failed, first)
			}
			var confirmations atomic.Int64
			served.closeConfirming = func(context.Context, string) func() {
				if confirmations.Add(1) == 1 {
					writeBranchAnswer(t, database, closeCheckRepo, "main", failed, true)
					mutation.armed.Store(true)
				}
				return nil
			}
			closeCheckRefusal(t, closeRequestClose(t, handler, issue, path.statusChange), http.StatusConflict, closeCheckNotPassing, "k1 (no, fail)")
			if !mutation.fired.Load() || confirmations.Load() < 2 {
				t.Fatalf("mutation fired=%t, confirmations=%d; want the captured refusal to cause a reread", mutation.fired.Load(), confirmations.Load())
			}
			closeCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestARefusalFreezesItsBranchObservationBeforeFill(t *testing.T) {
	t.Parallel()
	const (
		head   = "ae1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
		passed = "ae2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
	)
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			hook := &branchReadHook{sha: passed}
			options, _ := resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind([2]string{"main", passed}))
			options.store, options.tracer = storetest.Open(t), hook
			handler, _, _, _ := newRegisteredTestServer(t, options)
			database := options.store
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A fill cannot replace the live refusal's observation").Key
			closeCheckDocument(t, handler, issue, ciCheckBlock("k1", `when="after_merge"`))
			writeKnownMergeOnBase(t, database, closeCheckRepo, 12, head, issue, "main", head)
			closeCheckResult(t, handler, issue, "k1", "pass", passed)
			writeBranchAnswer(t, database, closeCheckRepo, "main", passed, false)
			seedExec(t, database, "the pass holds the merge", `
				insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())
				on conflict (repo, commit_sha, merge_sha) do update set holds = true
			`, closeCheckRepo, passed, head)
			hook.then = func() {
				seedExec(t, database, "expire the negative answer after the live lookup", `
					update branch_commits set checked_at = now() - interval '6 minutes' where repo = $1 and branch = 'main' and sha = $2
				`, closeCheckRepo, passed)
			}
			hook.armed.Store(true)
			requireTaken(t, "the close after its negative observation expired", closeRequestClose(t, handler, issue, path.statusChange), http.StatusOK)
			if !hook.fired.Load() {
				t.Fatal("the live read never looked up the negative branch answer")
			}
		})
	}
}

func TestAStoredLandingSetDoesNotSpendAnAttemptPerLanding(t *testing.T) {
	t.Parallel()
	runCloseCases(t, []closeCase{{name: "three_stored_landings", want: byPath(closeTaken.atOnce(), closeTaken.atOnce(), closeTaken), build: closeLinkedLandingsRig(3, true)}})
}

func TestARecoveredDefaultBranchPrecedesAMemoizedFailure(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	failing.Store(true)
	var failed atomic.Int32
	options := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		closeBehind([2]string{"main", mergeCommit}, [2]string{"main", baseMergeCommit}),
		gitHubRoute{pattern: "GET /repos/" + closeCheckRepo, handler: func(w http.ResponseWriter, _ *http.Request) {
			if failing.Load() {
				failed.Add(1)
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(w, `{"message":"bad gateway"}`)
				return
			}
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, testRepositoryIDOf(closeCheckRepo), closeCheckRepo)
		}})
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A close whose default branch the process recovers in its transaction").Key
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CLOSE", "title": "Another reader of the repository", "spec": "A spec\n"}, "alice")
	requireTaken(t, "create the other issue", created, http.StatusCreated)
	other := decodeBody[model.Issue](t, created).Key
	closeCheckDocument(t, handler, issue, closeDocumentCheck)
	closeCheckDocument(t, handler, other, closeDocumentCheck)
	writeKnownMergeOnBase(t, database, closeCheckRepo, 12, headCommit, issue, "main", mergeCommit)
	writeKnownMergeOnBase(t, database, closeCheckRepo, 13, newHeadCommit, other, "main", baseMergeCommit)
	closeCheckResult(t, handler, issue, "d1", "pass", mergeCommit)
	var loads atomic.Int32
	var recovered atomic.Bool
	served.afterIssueLoad = func(_ context.Context, key string) {
		if key != issue || loads.Add(1) != 1 {
			return
		}
		failing.Store(false)
		read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+other+"/results", nil, "alice")
		branch, access := served.branches.CachedDefaultBranch(closeCheckRepo)
		recovered.Store(read.Code == http.StatusOK && branch == "main" && access == delivery.RepositoryReadable)
	}
	failed.Store(0)
	answer := closeCheckPatch(t, handler, issue, "done")
	if failed.Load() == 0 || !recovered.Load() || loads.Load() < 2 {
		t.Fatalf("premise: the close met %d failed repository reads, a process cache that another reader recovered to main inside its transaction (%t) and %d issue loads; want a failed read, the recovery and a second attempt",
			failed.Load(), recovered.Load(), loads.Load())
	}
	requireTaken(t, "the close after the process recovered its default branch", answer, http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
}

// The close's first read finds no repository: GitHub answers 404. Inside its transaction the process
// reads the repository again and keeps main, which the confirmation compares against what the read
// saw, so the close reads again and takes main rather than its own unseen answer.
func TestARecoveredDefaultBranchPrecedesAMemoizedUnseenAnswer(t *testing.T) {
	t.Parallel()
	var hidden atomic.Bool
	hidden.Store(true)
	var unseen atomic.Int32
	options := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main",
		closeBehind([2]string{"main", mergeCommit}),
		gitHubRoute{pattern: "GET /repos/" + closeCheckRepo, handler: func(w http.ResponseWriter, _ *http.Request) {
			if hidden.Load() {
				unseen.Add(1)
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, testRepositoryIDOf(closeCheckRepo), closeCheckRepo)
		}})
	handler, database, _, served := newRegisteredTestServer(t, options)
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A close whose default branch the process sees after the close saw none").Key
	closeCheckDocument(t, handler, issue, closeDocumentCheck)
	writeKnownMergeOnBase(t, database, closeCheckRepo, 12, headCommit, issue, "main", mergeCommit)
	closeCheckResult(t, handler, issue, "d1", "pass", mergeCommit)
	served.branches = delivery.Branches{}
	var loads atomic.Int32
	var recovered atomic.Bool
	served.afterIssueLoad = func(ctx context.Context, key string) {
		if key != issue || loads.Add(1) != 1 {
			return
		}
		hidden.Store(false)
		branch, read := served.branches.DefaultBranchOf(ctx, served.deps.resultsGitHub(), nil, closeCheckRepo,
			served.resultsNow().Add(delivery.BranchCommitStaleAfter))
		recovered.Store(branch == "main" && read == delivery.RepositoryReadable)
	}
	unseen.Store(0)
	answer := closeCheckPatch(t, handler, issue, "done")
	if unseen.Load() == 0 || !recovered.Load() || loads.Load() < 2 {
		t.Fatalf("premise: the close met %d unseen repository reads, a process cache recovered to main inside its transaction (%t) and %d issue loads; want an unseen read, the recovery and a second attempt",
			unseen.Load(), recovered.Load(), loads.Load())
	}
	requireTaken(t, "the close after the process saw its default branch", answer, http.StatusOK)
	closeCheckStatus(t, database, issue, "done", true)
}

// A verified close's read-only read fails to read the repository: GitHub answers 502, and the
// request keeps that failure. Before the close reads again, the process reads main while GitHub
// fails again for everyone else, so the second attempt takes main from the process without asking
// GitHub for the same repository and closes.
func TestAVerifiedCloseTakesTheDefaultBranchTheProcessRecoveredOverItsFailedRead(t *testing.T) {
	t.Parallel()
	var failing atomic.Bool
	var failed atomic.Int32
	rig := newDocumentCloseRig(t, "VCRB", gitHubRoute{pattern: "GET /repos/" + closeRepo, handler: func(w http.ResponseWriter, _ *http.Request) {
		if failing.Load() {
			failed.Add(1)
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"message":"bad gateway"}`)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, testRepositoryIDOf(closeRepo), closeRepo)
	}})
	rig.record(t, "d1", "pass", mergeCommit)
	rig.passStands(t, "d1", model.PassStandsYes)
	rig.served.branches = delivery.Branches{}
	failing.Store(true)
	metadata := "/repos/" + closeRepo
	var failedFirst atomic.Int32
	var recovered atomic.Bool
	var asked atomic.Int64
	confirmations := countVerifiedCloseConfirmations(rig, func() {
		failedFirst.Store(failed.Load())
		seedExec(t, rig.database, "the project stops gating its Verification, so the close reads again",
			`update projects set gated_steps = '{}' where key = $1`, rig.project)
		failing.Store(false)
		branch, read := rig.served.branches.DefaultBranchOf(t.Context(), rig.served.deps.resultsGitHub(), nil, closeRepo, rig.served.resultsNow())
		failing.Store(true)
		recovered.Store(branch == "main" && read == delivery.RepositoryReadable)
		asked.Store(int64(closeRequestGets(rig.github, metadata)))
	})
	answer := rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
	if failedFirst.Load() == 0 || !recovered.Load() || confirmations.Load() < 2 {
		t.Fatalf("premise: the first read met %d failed repository reads, the process recovered main (%t) and the close confirmed %d reads; want a failed read, the recovery and a second read",
			failedFirst.Load(), recovered.Load(), confirmations.Load())
	}
	if got := int64(closeRequestGets(rig.github, metadata)) - asked.Load(); got != 0 {
		t.Errorf("after the process recovered the default branch the verified close asked GitHub for %s %d times, want none", metadata, got)
	}
	wantClosed(t, answer, closeOutcomeClosed)
	if rig.status(t) != "done" || rig.events(t, "issue.closed") != 1 {
		t.Fatalf("after the verified close %s is %s, want done once", rig.issue, rig.status(t))
	}
}

func TestACapturedCloseViewDecidesAsCapturedAfterLaterWrites(t *testing.T) {
	t.Parallel()
	const (
		merge  = "a01f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
		passed = "a02f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
	)
	handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind())
	issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A captured view decides as it was captured").Key
	closeCheckDocument(t, handler, issue, ciCheckBlock("k1", `when="after_merge"`))
	writeKnownMergeOnBase(t, database, closeCheckRepo, 12, merge, issue, "main", merge)
	closeCheckResult(t, handler, issue, "k1", "pass", passed)
	writeBranchAnswer(t, database, closeCheckRepo, "main", passed, true)
	seedExec(t, database, "the pass holds the merge", `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())
		on conflict (repo, commit_sha, merge_sha) do update set holds = true
	`, closeCheckRepo, passed, merge)

	ctx := store.WithoutBeforeCommit(withCloseRequest(t.Context()))
	_, reader, err := closeDifferentialLive(ctx, served, issue)
	if err != nil {
		t.Fatalf("the live read: %v", err)
	}
	read := &closeCheckRead{copies: closeCopiesOf(reader)}
	if read.run, err = served.closeRunOf(ctx, reader); err != nil {
		t.Fatalf("the close's run: %v", err)
	}
	capture := func() *closeView {
		view, err := served.captureCloseView(ctx, served.deps.Store.Pool, issue, read, read.run.queries(nil, read.copies))
		if err != nil {
			t.Fatalf("capture the close's view: %v", err)
		}
		return view
	}
	decide := func(view *closeView) storedDecision {
		decided, err := served.decideFromStorage(ctx, issue, read, view, false, read.remote(ctx), nil)
		if err != nil {
			t.Fatalf("decide over the view: %v", err)
		}
		return decided
	}
	view := capture()
	before := decide(view)
	if before.answers["k1"] != model.PassStandsYes || before.misses.any() {
		t.Fatalf("the captured view decides %v with misses %+v, want k1 yes with none", before.answers, before.misses)
	}
	inputs, err := view.inputsOf(issue, false)
	if err != nil {
		t.Fatalf("the captured inputs: %v", err)
	}
	repo := strings.ToLower(closeCheckRepo)

	writeBranchAnswer(t, database, closeCheckRepo, "main", passed, false)
	closeCheckResult(t, handler, issue, "k1", "fail", passed)
	seedExec(t, database, "gate the project's Verification", `update projects set gated_steps = '{criteria}' where key = 'CLOSE'`)
	seedExec(t, database, "store a CI checks map for the repository", `
		with stored as (
			insert into ci_check_maps (repo, commit_sha, blob_sha, app_id, apps) values ($1, 'c0', 'b0', 15368, '{}') returning id
		)
		insert into ci_check_map_heads (repo, map_id, commit_sha, read_seq) select $1, id, 'c0', 1 from stored
	`, repo)

	if after := decide(view); !after.decidesAs(before.answers, before.reasons) {
		t.Errorf("after later writes the captured view decides %v (%v) with misses %+v, want %v (%v)",
			after.answers, after.reasons, after.misses, before.answers, before.reasons)
	}
	if got, err := view.inputsOf(issue, false); err != nil || !got.equal(inputs) {
		t.Errorf("after later writes the captured inputs are %+v, %v; want %+v", got, err, inputs)
	}
	capturedMaps, err := cichecks.DecodeHeads(view.stored.maps)
	if err != nil {
		t.Fatal(err)
	}
	if _, mapped := capturedMaps[repo]; mapped || view.inputs.approvalRequired {
		t.Errorf("after later writes the captured view holds the CI map %t and an approval requirement %t, want neither", mapped, view.inputs.approvalRequired)
	}
	fresh := capture()
	if decide(fresh).answers["k1"] == model.PassStandsYes {
		t.Error("a capture after the writes still passes k1, so the writes changed no decision")
	}
	if got, err := fresh.inputsOf(issue, false); err != nil || got.equal(inputs) {
		t.Errorf("a capture after the writes holds the inputs %+v, %v; want other results than %+v", got, err, inputs)
	}
	freshMaps, err := cichecks.DecodeHeads(fresh.stored.maps)
	if err != nil {
		t.Fatal(err)
	}
	if _, mapped := freshMaps[repo]; !mapped || !fresh.inputs.approvalRequired {
		t.Errorf("a capture after the writes holds the CI map %t and an approval requirement %t, want both", mapped, fresh.inputs.approvalRequired)
	}
}

func TestACloseReadsAgainWhenItsApprovalSelectorChanges(t *testing.T) {
	t.Parallel()
	for _, path := range closeRequestPaths {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			handler, database, served := resultsGitHubServed(t, map[string]bool{closeCheckRepo: true}, nil, "main", closeBehind())
			issue := issueInRepository(t, handler, "CLOSE", closeCheckRepo, "A close confirms which Verification version it read").Key
			publishGatedSteps(t, handler, "CLOSE", []string{model.GatedStepCriteria})
			document := uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", ciCheckBlock("k1", `when="after_merge"`)).Artifact.ID
			writeKnownMergeOnBase(t, database, closeCheckRepo, 12, mergeCommit, issue, "main", mergeCommit)
			closeCheckResult(t, handler, issue, "k1", "pass", headCommit)
			writeBranchAnswer(t, database, closeCheckRepo, "main", headCommit, true)
			closeHolds(t, database, closeCheckRepo, headCommit, mergeCommit, true)
			approveVersion(t, handler, document, "alice", 1)
			requireTaken(t, "save a version that adds k2", editDocument(t, handler, document, map[string]any{
				"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": ciCheckBlock("k2", `when="after_merge"`)}},
			}), http.StatusOK)
			waitForArtifactVersion(t, handler, document, 2)
			before := readResults(t, handler, issue)
			if len(before.Checks) != 1 || checkOf(t, before, "k1").PassStands.Answer != model.PassStandsYes {
				t.Fatalf("the approved version's checks = %+v, want only k1 passing", before.Checks)
			}
			var confirmations atomic.Int64
			served.closeConfirming = func(context.Context, string) func() {
				if confirmations.Add(1) == 1 {
					seedExec(t, database, "the project no longer selects the approved version", `update projects set gated_steps = '{}' where key = 'CLOSE'`)
				}
				return nil
			}
			closeCheckRefusal(t, closeRequestClose(t, handler, issue, path.statusChange), http.StatusConflict, closeCheckNotPassing, "k2")
			if got := confirmations.Load(); got < 2 {
				t.Errorf("the close confirmed %d times, want a reread of the newly selected version", got)
			}
			closeCheckStatus(t, database, issue, "triage", false)
		})
	}
}

func TestACapturedCloseViewHoldsTheDeploysItsStatementRead(t *testing.T) {
	t.Parallel()
	mutation := &closeSnapshotMutation{}
	options, github := afterMergeGitHubOptions(t, nil)
	options.store, options.tracer = storetest.Open(t), mutation
	handler, _, _, served := newRegisteredTestServer(t, options)
	rig := &afterMergeRig{handler: handler, database: options.store, github: github, served: served}
	issue := rig.issue(t, "A captured close reads its deploys with its other facts",
		":::check{#live when=\"after_merge\" subject=\"production\" program=\"worker\"}\nThe worker answers.\n:::\n")
	writeKnownMergeOnBase(t, rig.database, "acme/widgets", 200, headCommit, issue, "main", afterMergeM)
	github.carry("main", afterMergeM, afterMergeC1, afterMergeC2)
	github.hold(afterMergeM, afterMergeC1, afterMergeC2)
	deployed := postDeploy(t, handler, deployBody("worker", afterMergeC1), http.StatusCreated)
	rig.record(t, issue, "live", "tester", "pass", afterMergeC1)

	ctx := store.WithoutBeforeCommit(withCloseRequest(t.Context()))
	_, reader, err := closeDifferentialLive(ctx, served, issue)
	if err != nil {
		t.Fatalf("the live read: %v", err)
	}
	read := &closeCheckRead{copies: closeCopiesOf(reader)}
	if read.run, err = served.closeRunOf(ctx, reader); err != nil {
		t.Fatalf("the close's run: %v", err)
	}
	capture := func() *closeView {
		view, err := served.captureCloseView(ctx, served.deps.Store.Pool, issue, read, read.run.queries(nil, read.copies))
		if err != nil {
			t.Fatalf("capture the close's view: %v", err)
		}
		return view
	}
	decide := func(view *closeView) string {
		decided, err := served.decideFromStorage(ctx, issue, read, view, false, read.remote(ctx), nil)
		if err != nil {
			t.Fatalf("decide over the view: %v", err)
		}
		return decided.answers["live"]
	}
	mutation.then = func() {
		postDeploy(t, handler, deployBody("worker", afterMergeC2), http.StatusCreated)
	}
	mutation.armed.Store(true)
	view := capture()
	if !mutation.fired.Load() {
		t.Fatal("no deploy was recorded after the capture statement")
	}
	if got := view.deploys["acme/widgets"]; got.err != nil || len(got.deploys) != 1 || got.deploys[0].ID != deployed.ID {
		t.Errorf("the view captured the deploys %+v (%v), want only deploy %d, current when its statement ran", got.deploys, got.err, deployed.ID)
	}
	if got := decide(view); got != model.PassStandsYes {
		t.Errorf("the captured view decides live %s, want yes on the deploy its statement read", got)
	}
	fresh := capture()
	if got := fresh.deploys["acme/widgets"]; len(got.deploys) != 1 || got.deploys[0].ID == deployed.ID {
		t.Errorf("a capture after the newer deploy holds %+v, want only the newer deploy", got.deploys)
	}
	if got := decide(fresh); got == model.PassStandsYes {
		t.Error("a capture after the newer deploy still passes the live check on the superseded deploy")
	}
}
