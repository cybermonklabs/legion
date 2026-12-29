package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	inclusionTask   = "ship"
	inclusionRepo   = "acme/other"
	inclusionPull   = 70
	inclusionRepoID = 7001
)

type inclusionCloseRig struct {
	closeRig
	compares      atomic.Int32
	answer        atomic.Value
	finalizedHead atomic.Value
}

func newInclusionCloseRig(t *testing.T) *inclusionCloseRig {
	t.Helper()
	return newInclusionCloseRigWithCompare(t, nil)
}

func newInclusionCloseRigWithCompare(t *testing.T, compare func(base, head string) (int, string)) *inclusionCloseRig {
	t.Helper()
	rig := &inclusionCloseRig{}
	rig.answer.Store("behind")
	broker := ciphertokentest.NewStubBroker(t)
	options := resultsGitHubOptions(t, map[string]bool{closeRepo: true, inclusionRepo: true}, nil, "main", func(base, head string) (int, string) {
		rig.compares.Add(1)
		if compare != nil {
			return compare(base, head)
		}
		if head != headCommit {
			t.Errorf("GitHub compare head = %s, want the reported commit %s", head, headCommit)
		}
		if base != rig.finalizedHead.Load() {
			return http.StatusOK, "diverged"
		}
		if answer := rig.answer.Load().(string); answer != "" {
			return http.StatusOK, answer
		}
		return http.StatusServiceUnavailable, ""
	})
	options.brokerTokens = stubBrokerTokens(t, broker)
	handler, database, _, served := newRegisteredTestServer(t, options)
	project := "VCINC"
	wantStatus(t, "create the project", dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": "Merge inclusion"}, "alice"), http.StatusCreated)
	setDefaultRepository(t, handler, project, closeRepo)
	tour := &routeTour{handler: handler, database: database, served: served, brokerTokens: broker}
	caller := newBrokerCaller(t)
	token := "a-close-daemon-token-" + project
	tour.brokerSays(token, liveDaemonTokenOf(caller.jkt, project))
	rig.closeRig = closeRig{routeTour: tour, project: project, daemon: tourCaller{Token: token, Broker: caller}}
	return rig
}

func (rig *inclusionCloseRig) setup(t *testing.T, repo, head, merge string, number int) string {
	t.Helper()
	return rig.setupReport(t, repo, headCommit, head, merge, number)
}

func (rig *inclusionCloseRig) setupReport(t *testing.T, repo, reported, head, merge string, number int) string {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": rig.project, "title": fmt.Sprintf("Deliver pull request %d", number), "spec": "A spec\n", "force": true}, "alice")
	rig.issue = decodeBody[struct{ Key string }](t, wantStatus(t, "create the issue", response, http.StatusCreated)).Key
	seedExec(t, rig.database, "record the repository's default branch",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, repo)
	plan := map[string]any{"tasks": []any{closeTask(inclusionTask, map[string]any{"merges": true})}}
	wantStatus(t, "register the task plan", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
	writeHeadOnBase(t, rig.database, repo, number, reported, "open", rig.issue, "main")
	attempt, receipt := uuid.NewString(), uuid.NewString()
	rig.seedAttempt(t, inclusionTask, attempt, receipt, fmt.Sprintf(`{"repository":%q,"number":%d}`, repo, number))
	if reported != headCommit {
		seedExec(t, rig.database, "accept the exact earlier report before the pull request finalizes",
			`update workflow_run_reports set commit_id = $2 where id = $1`, receipt, reported)
	}
	writeKnownMergeOnBase(t, rig.database, repo, number, head, rig.issue, "main", merge)
	// A protected merge delivers only from a head proven to be in the repository
	// (workflowstore.taskPullRepositoryProof), as closeRig.protectedMerge records.
	verifyFixturePullRepository(t, rig.database, repo, number)
	rig.finalizedHead.Store(head)
	rig.setRepositoryID(t, repo, map[string]int64{closeRepo: inclusionRepoID, inclusionRepo: inclusionRepoID + 1}[repo])
	return attempt
}

func (rig *inclusionCloseRig) setRepositoryID(t *testing.T, repo string, id int64) {
	t.Helper()
	seedExec(t, rig.database, "observe pull identities in the repository",
		`update pull_request_heads set pull_repository_id = $2, pull_request_id = $2::bigint * 1000000000 + number
		where repo = $1`, repo, id)
}

func (rig *inclusionCloseRig) requestClose(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return rig.close(t, rig.daemon, uuid.NewString(), rig.revision(t))
}

func (rig *inclusionCloseRig) requireDelivered(t *testing.T, attempt string, want bool) {
	t.Helper()
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue)
	if err != nil {
		t.Fatal(err)
	}
	if got := workflow.Attempt(attempt); got == nil || got.Delivered != want {
		t.Fatalf("attempt %s = %+v, want delivered %t", attempt, got, want)
	}
}

func (rig *inclusionCloseRig) requireCompares(t *testing.T, want int32) {
	t.Helper()
	if got := rig.compares.Load(); got != want {
		t.Fatalf("GitHub compares = %d, want %d", got, want)
	}
}

func TestAVerifiedCloseAcceptsAnEarlierCommitOfTheMergedPullRequest(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	attempt := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
	wantClosed(t, rig.requestClose(t), closeOutcomeClosed)
	rig.requireDelivered(t, attempt, true)
	rig.requireCompares(t, 1)
}

func TestAHeadThatIsNotAGitHubCommitIsNotComparedForClose(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, reported, finalHead string }{
		{"invalid reported head", "main~1", nearHeadCommit},
		{"missing final head", headCommit, ""},
		{"invalid final head", headCommit, "not-a-commit"},
		{"all-zero final head", headCommit, strings.Repeat("0", 40)},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRigWithCompare(t, func(_, _ string) (int, string) {
				return http.StatusOK, "behind"
			})
			attempt := rig.setupReport(t, closeRepo, test.reported, test.finalHead, mergeCommit, inclusionPull)
			response := rig.requestClose(t)
			if got := rig.compares.Load(); got != 0 {
				t.Errorf("compared an unusable commit pair %q and %q: %d GitHub calls", test.reported, test.finalHead, got)
			}
			wantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask)
			rig.requireDelivered(t, attempt, false)
		})
	}
}

func TestAVerifiedCloseWaitsForTheReportedCommitsInclusion(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	rig.answer.Store("")
	attempt := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
	requestID, revision := uuid.NewString(), rig.revision(t)
	first := rig.close(t, rig.daemon, requestID, revision)
	refusal := wantCloseRefused(t, first, apicode.CloseDeliveryMissing, inclusionTask, headCommit,
		"finalized pull request head "+nearHeadCommit, "The protected merge is "+mergeCommit, "not yet known")
	if strings.Contains(refusal.Reason, "no delivered pull request") {
		t.Fatalf("pending inclusion was described as absent: %q", refusal.Reason)
	}
	rig.requireDelivered(t, attempt, false)
	rig.requireCompares(t, 1)
	rig.answer.Store("behind")
	if replay := rig.close(t, rig.daemon, requestID, revision); !sameCloseRecord(replay, first) {
		t.Fatalf("replayed close = %d %s, want %d %s", replay.Code, replay.Body, first.Code, first.Body)
	}
	rig.requireCompares(t, 1)
	wantClosed(t, rig.requestClose(t), closeOutcomeClosed)
	rig.requireDelivered(t, attempt, true)
	rig.requireCompares(t, 2)
}

func TestAVerifiedCloseRefusesAReportedCommitOutsideTheMerge(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	rig.answer.Store("diverged")
	attempt := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
	wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, headCommit,
		"not part of the history of finalized pull request head "+nearHeadCommit, "The protected merge is "+mergeCommit)
	rig.requireDelivered(t, attempt, false)
	rig.answer.Store("behind")
	wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, headCommit,
		"not part of the history of finalized pull request head "+nearHeadCommit, "The protected merge is "+mergeCommit)
	rig.requireCompares(t, 1)
}

func TestAVerifiedCloseNeedsNoCompareForTheReportedHead(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	attempt := rig.setup(t, closeRepo, headCommit, mergeCommit, inclusionPull)
	wantClosed(t, rig.requestClose(t), closeOutcomeClosed)
	rig.requireDelivered(t, attempt, true)
	rig.requireCompares(t, 0)
}

func TestAVerifiedCloseScopesInclusionToTheRepositoryHeadAndMerge(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, repo, head, merge string }{
		{"repository", inclusionRepo, nearHeadCommit, mergeCommit},
		{"head", closeRepo, integrationCommit, mergeCommit},
		{"merge", closeRepo, nearHeadCommit, integrationCommit},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			first := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
			wantClosed(t, rig.requestClose(t), closeOutcomeClosed)
			rig.requireDelivered(t, first, true)
			rig.answer.Store("")
			attempt := rig.setup(t, test.repo, test.head, test.merge, inclusionPull+1)
			wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, headCommit,
				"finalized pull request head "+test.head, "The protected merge is "+test.merge, "not yet known")
			rig.requireDelivered(t, attempt, false)
			rig.requireCompares(t, 2)
		})
	}
}

func TestAVerifiedCloseUsesFinalPullHeadInclusionAndTheExactSquashForProduction(t *testing.T) {
	t.Parallel()
	const (
		passed    = "8f0ecfb8a1ee42b3e6378561532842befd2946a3"
		finalHead = "d093ac43495aed0f012614d6bc6462a6df7a01fc"
		squash    = "4e9a0da6ec134ccbb4fac2b2b2ef657c36b32a4a"
		check     = "c-replacement"
	)
	var finalComparisons, squashComparisons atomic.Int32
	rig := newInclusionCloseRigWithCompare(t, func(base, head string) (int, string) {
		switch {
		case base == finalHead && head == passed:
			finalComparisons.Add(1)
			return http.StatusOK, "behind"
		case base == squash && head == passed:
			squashComparisons.Add(1)
			return http.StatusOK, "diverged"
		case base == "main" && head == squash:
			return http.StatusOK, "behind"
		default:
			return http.StatusOK, "diverged"
		}
	})
	attempt := rig.setupReport(t, closeRepo, passed, finalHead, squash, inclusionPull)
	rig.approveVerification(t, ciCheckBlock(check, `when="after_merge"`))
	initial := rig.requestClose(t)
	if finalComparisons.Load() != 1 || squashComparisons.Load() != 0 {
		t.Errorf("the earlier report was compared with the final pull head %d times and the squash %d times, want 1 and 0",
			finalComparisons.Load(), squashComparisons.Load())
	}
	wantCloseRefused(t, initial, apicode.CloseCheckPending, check)
	rig.requireDelivered(t, attempt, true)
	recordAfterMerge(t, rig.handler, rig.issue, check, "tester", "pass", finalHead)
	wantCloseRefused(t, rig.requestClose(t), apicode.CloseCheckPending, check)
	recordAfterMerge(t, rig.handler, rig.issue, check, "tester", "pass", squash)
	wantClosed(t, rig.requestClose(t), closeOutcomeClosed)
}

func TestAVerifiedCloseDoesNotReuseAnotherPullRequestsInclusion(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, head string
		number     int
		reusedName bool
	}{
		{name: "a different pull request with the same Git objects", head: nearHeadCommit, number: inclusionPull + 1},
		{name: "the finalized head changed", head: integrationCommit, number: inclusionPull + 1},
		{name: "the earlier repository name was assigned again", head: nearHeadCommit, number: inclusionPull, reusedName: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			first := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
			wantClosed(t, rig.requestClose(t), closeOutcomeClosed)
			rig.requireDelivered(t, first, true)
			if test.reusedName {
				seedExec(t, rig.database, "the previous protected pull request moved to a new repository name",
					`update pull_request_heads set repo = $3 where repo = $1 and number = $2`, closeRepo, inclusionPull, inclusionRepo)
			}
			rig.answer.Store("")
			attempt := rig.setup(t, closeRepo, test.head, mergeCommit, test.number)
			if test.reusedName {
				rig.setRepositoryID(t, closeRepo, inclusionRepoID+2)
			}
			wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask)
			rig.requireDelivered(t, attempt, false)
		})
	}
}

func TestAVerifiedCloseScopesInclusionToTheAcceptedAttempt(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	first := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
	child := createChildIssue(t, rig.handler, rig.project, rig.issue, "A child spec\n")
	wantCloseRefused(t, rig.requestClose(t), apicode.CloseChildOpen, child.Key)
	rig.requireDelivered(t, first, true)
	rig.requireCompares(t, 1)
	closeIssue(t, rig.handler, child.Key)

	second := uuid.NewString()
	rig.seedAttempt(t, inclusionTask, second, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, closeRepo, inclusionPull))
	workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue)
	if err != nil {
		t.Fatal(err)
	}
	prior, current := workflow.Attempt(first), workflow.Attempt(second)
	if prior == nil || prior.Current || current == nil || !current.Current {
		t.Fatalf("want attempt %s superseded and attempt %s current for the same slot", first, second)
	}
	if current.Delivered {
		t.Fatal("the current attempt was delivered by the superseded attempt's inclusion evidence")
	}
	rig.answer.Store("")
	wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, headCommit, mergeCommit, "not yet known")
	rig.requireCompares(t, 2)

	rig.answer.Store("behind")
	wantClosed(t, rig.requestClose(t), closeOutcomeClosed)
	rig.requireDelivered(t, second, true)
	rig.requireCompares(t, 3)
}

func TestAVerifiedCloseIgnoresInclusionWithoutAnAcceptedAttempt(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	rig.answer.Store("")
	attempt := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
	seedExec(t, rig.database, "an answer written by the earlier build",
		`insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included)
		values ($1, $2, $3, $4, true) on conflict do nothing`, closeRepo, headCommit, nearHeadCommit, mergeCommit)
	wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, headCommit, mergeCommit, "not yet known")
	rig.requireDelivered(t, attempt, false)
	rig.requireCompares(t, 1)
}

func TestAVerifiedCloseRecordsInclusionOnlyForTheLockedPull(t *testing.T) {
	t.Parallel()
	for _, which := range []string{"repository id", "pull number"} {
		t.Run(which, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			attempt := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
			rig.served.afterIssueLoad = func(_ context.Context, key string) {
				if key != rig.issue {
					return
				}
				switch which {
				case "repository id":
					rig.setRepositoryID(t, closeRepo, inclusionRepoID+2)
				case "pull number":
					seedExec(t, rig.database, "replace the pull request before the locked reread",
						`update pull_request_heads set number = $3, pull_request_id = $4 where repo = $1 and number = $2`,
						closeRepo, inclusionPull, inclusionPull+1, testPullID(inclusionRepoID, inclusionPull+1))
					seedExec(t, rig.database, "retarget the report before the locked reread",
						`update workflow_run_reports set result_pull_request = jsonb_build_object('repository', $2::text, 'number', $3::int)
						where run_id = $1`, attempt, closeRepo, inclusionPull+1)
				}
			}
			response := rig.requestClose(t)
			rig.requireCompares(t, 1)
			var recorded bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select from workflow_merge_inclusions
				where accepted_attempt = $1)`, attempt).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded {
				t.Error("saved an answer for a pull occurrence that changed before the locked reread")
			}
			wantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask, "not yet known")
		})
	}
}

func TestAVerifiedCloseWaitsForAnImmutableRepositoryID(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	attempt := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
	seedExec(t, rig.database, "invalidate the observed pull request identity",
		`update pull_request_heads set pull_repository_id = null, pull_request_id = null where repo = $1`, closeRepo)
	wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, "not yet known")
	rig.requireDelivered(t, attempt, false)
	rig.requireCompares(t, 0)
}
