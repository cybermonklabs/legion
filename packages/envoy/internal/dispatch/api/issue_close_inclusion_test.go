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
	"github.com/jackc/pgx/v5"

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
	return newInclusionCloseRigWithCompare(t, nil, nil)
}

func newInclusionCloseRigWithCompare(t *testing.T, compare func(base, head string) (int, string), tracer pgx.QueryTracer) *inclusionCloseRig {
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
	options.brokerTokens, options.tracer = stubBrokerTokens(t, broker), tracer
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
	rig := newInclusionCloseRigWithCompare(t, func(_, _ string) (int, string) {
		return http.StatusOK, "behind"
	}, nil)
	attempt := rig.setupReport(t, closeRepo, "main~1", nearHeadCommit, mergeCommit, inclusionPull)
	response := rig.requestClose(t)
	if got := rig.compares.Load(); got != 0 {
		t.Errorf("compared a stored revision that is not a commit: %d GitHub calls", got)
	}
	wantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask)
	rig.requireDelivered(t, attempt, false)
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
	}, nil)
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
	for _, test := range []struct {
		which   string
		private bool
	}{{"repository id", false}, {"pull number", false}, {"repository id", true}, {"pull number", true}} {
		which := test.which
		t.Run(fmt.Sprintf("%s, private=%t", which, test.private), func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			attempt := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull)
			if test.private {
				rig.hideFrom(t, rig.daemon)
			}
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

func TestAVerifiedClosePassesOverAnAttemptThatItsFirstReadMissed(t *testing.T) {
	t.Parallel()
	const attempts, placements, reviews, inputs = "from workflow_task_attempts a left join workflow_task_failure_rounds round",
		"imported.attempt->'prepared_placement'", "'legacy_review_id')::bigint", "from workflow_task_attempt_inputs"
	ofTheEdge := func(issue, second, first string, _ int64) []any { return []any{issue, second, first} }
	ofTheImport := func(issue, second, _ string, generation int64) []any { return []any{issue, second, generation} }
	for _, test := range []struct {
		name, before, record string
		args                 func(issue, second, first string, generation int64) []any
	}{
		{"with an input edge", inputs, `insert into workflow_task_attempt_inputs (issue_key, attempt, input_attempt, attests) values ($1, $2, $3, true)`, ofTheEdge},
		{"with a prepared placement", placements, `insert into workflow_task_imports (issue_key, import_id, plan_id, contents)
			select a.issue_key, gen_random_uuid(), a.plan_id::uuid, jsonb_build_object('plan', jsonb_build_object('generation', $3::bigint),
				'attempts', jsonb_build_array(jsonb_build_object('id', a.id, 'task', a.task_id, 'team_run', a.team_run, 'current', true,
					'prepared_placement', '{}'::jsonb)))
			from workflow_task_attempts a where a.issue_key = $1 and a.id = $2`, ofTheImport},
		{"with an imported review", reviews, `insert into workflow_task_imports (issue_key, import_id, plan_id, contents)
			select a.issue_key, gen_random_uuid(), a.plan_id::uuid, jsonb_build_object('plan', jsonb_build_object('generation', $3::bigint),
				'attempts', jsonb_build_array(jsonb_build_object('id', a.id, 'task', a.task_id, 'team_run', a.team_run, 'legacy_review_id', 7)))
			from workflow_task_attempts a where a.issue_key = $1 and a.id = $2`, ofTheImport},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRigWithCompare(t, nil, &statementCounter{})
			first, second := rig.setup(t, closeRepo, nearHeadCommit, mergeCommit, inclusionPull), uuid.NewString()
			workflow, err := workflowstore.ReadTaskWorkflow(t.Context(), rig.database.Pool, rig.issue)
			if err != nil {
				t.Fatal(err)
			}
			rig.hideFrom(t, rig.daemon)
			var read, committed bool
			hook := func(query pgx.TraceQueryStartData) {
				read = read || strings.Contains(query.SQL, attempts)
				if committed || !read || !strings.Contains(query.SQL, test.before) {
					return
				}
				committed = true
				err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
					for _, step := range []struct {
						query string
						args  []any
					}{
						{`insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
							select issue_key, $2, task_key, task_id, gen_random_uuid(), team_project, $4, 0, task
							from workflow_task_attempts where issue_key = $1 and id = $3`, []any{rig.issue, second, first, workflow.Plan.ID}},
						{`update workflow_task_slots set attempt = $2 where issue_key = $1 and attempt = $3`, []any{rig.issue, second, first}},
						{test.record, test.args(rig.issue, second, first, workflow.Plan.Generation)},
					} {
						if _, err := tx.Exec(t.Context(), step.query, step.args...); err != nil {
							return err
						}
					}
					return nil
				})
				if err != nil {
					t.Error(err)
				}
			}
			request := rig.request(t, apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v2/issues/" + rig.issue + "/close"}},
				tourRequest{As: rig.daemon, Body: map[string]any{"request_id": uuid.NewString(), "expected_revision": rig.revision(t)}}, "")
			response := rig.serve(request.WithContext(context.WithValue(request.Context(), statementCounterHookKey{}, hook)))
			if !committed {
				t.Fatal("the close read no attempts before the statement that the new attempt comes in front of")
			}
			wantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask)
			var recorded int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_merge_inclusions`).Scan(&recorded); err != nil || recorded != 0 {
				t.Errorf("the refused close stores %d inclusions (%v), want none", recorded, err)
			}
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
