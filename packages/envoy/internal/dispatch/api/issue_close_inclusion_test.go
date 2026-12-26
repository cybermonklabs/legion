package api

import (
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
	inclusionTask = "ship"
	inclusionRepo = "acme/other"
	inclusionPull = 70
)

type inclusionCloseRig struct {
	closeRig
	compares atomic.Int32
	answer   atomic.Value
}

func newInclusionCloseRig(t *testing.T) *inclusionCloseRig {
	t.Helper()
	rig := &inclusionCloseRig{}
	rig.answer.Store("behind")
	broker := ciphertokentest.NewStubBroker(t)
	options := resultsGitHubOptions(t, map[string]bool{closeRepo: true, inclusionRepo: true}, nil, "main", func(base, head string) (int, string) {
		rig.compares.Add(1)
		if base != mergeCommit && base != integrationCommit || head != headCommit {
			t.Errorf("GitHub compare = %s...%s, want the protected merge against the reported commit %s", base, head, headCommit)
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
	response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": rig.project, "title": fmt.Sprintf("Deliver pull request %d", number), "spec": "A spec\n", "force": true}, "alice")
	rig.issue = decodeBody[struct{ Key string }](t, wantStatus(t, "create the issue", response, http.StatusCreated)).Key
	seedExec(t, rig.database, "record the repository's default branch",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, repo)
	plan := map[string]any{"tasks": []any{closeTask(inclusionTask, map[string]any{"merges": true})}}
	wantStatus(t, "register the task plan", rig.putPlan(t, uuid.NewString(), plan), http.StatusOK)
	writeHeadOnBase(t, rig.database, repo, number, headCommit, "open", rig.issue, "main")
	attempt := uuid.NewString()
	rig.seedAttempt(t, inclusionTask, attempt, uuid.NewString(), fmt.Sprintf(`{"repository":%q,"number":%d}`, repo, number))
	writeKnownMergeOnBase(t, rig.database, repo, number, head, rig.issue, "main", merge)
	return attempt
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

func TestAVerifiedCloseWaitsForTheReportedCommitsInclusion(t *testing.T) {
	t.Parallel()
	rig := newInclusionCloseRig(t)
	rig.answer.Store("")
	attempt := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
	requestID, revision := uuid.NewString(), rig.revision(t)
	first := rig.close(t, rig.daemon, requestID, revision)
	refusal := wantCloseRefused(t, first, apicode.CloseDeliveryMissing, inclusionTask, headCommit, mergeCommit, "not yet known")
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
	wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, headCommit, mergeCommit, "not part of")
	rig.requireDelivered(t, attempt, false)
	rig.answer.Store("behind")
	wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, headCommit, mergeCommit, "not part of")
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
			wantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, headCommit, test.merge, "not yet known")
			rig.requireDelivered(t, attempt, false)
			rig.requireCompares(t, 2)
		})
	}
}
