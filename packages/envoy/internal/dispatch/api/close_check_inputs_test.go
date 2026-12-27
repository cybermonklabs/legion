package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	closingProject = "CLOSE"

	closingSideBranch    = "integration/quay"
	closingSideMerge     = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
	closingLandingHead   = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
	closingLanding       = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	closingRelandingHead = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
	closingRelanding     = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
	closingTested        = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
)

func closingHistory(base, head string) (int, string) {
	switch [2]string{base, head} {
	case [2]string{closingLandingHead, closingSideMerge}, [2]string{closingRelandingHead, closingSideMerge},
		[2]string{closingTested, closingSideMerge}, [2]string{closingTested, closingLanding},
		[2]string{"main", closingTested}, [2]string{"main", closingLanding}, [2]string{"main", closingRelanding}:
		return http.StatusOK, "behind"
	}
	return http.StatusOK, "diverged"
}

type closingIssue struct {
	handler           http.Handler
	database          *store.Store
	served            *server
	github            *checkRunsFake
	requests          *githubtest.Counter
	bucket            *countingCIRecords
	ci                *ciRecordRig
	key, checks, head string
}

type emptyCIBucket struct{}

func (emptyCIBucket) Head(context.Context, string, string, string, string) (cistore.State, bool, error) {
	return cistore.State{}, false, nil
}

func newClosingIssue(t *testing.T, stagedCI bool, tracer pgx.QueryTracer) *closingIssue {
	t.Helper()
	c := &closingIssue{github: newCheckRunsFake(), bucket: &countingCIRecords{records: emptyCIBucket{}}, ci: newCIRecordRig(t)}
	var options testServerOptions
	options, c.requests = resultsGitHubCountedOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closingHistory, checkRunsRoute(c.github.serve))
	options.settle, options.documentSocket, options.tracer = pastTheRun, true, tracer
	options.ciRecord, options.stagedCI, options.ciRecords = c.ci, stagedCI, c.bucket
	c.handler, c.database, _, c.served = newRegisteredTestServer(t, options)
	c.key = issueInRepository(t, c.handler, closingProject, closeCheckRepo, "A close beside its checks").Key
	createIssueDocument(t, c.handler, c.key, "notes.md", guardedRequestDocument)
	return c
}

func (c *closingIssue) verifies(t *testing.T, checks string) {
	t.Helper()
	c.checks = uploadDocument(t, c.handler, "/api/v1/issues/"+c.key, "verification.md", checks).Artifact.ID
	settleIssue(t, routedDocuments(t, c.served), c.key)
}

func (c *closingIssue) merges(t *testing.T) {
	t.Helper()
	c.head = closeCheckStoredMerge(t, c.database, c.key)
}

func (c *closingIssue) passes(t *testing.T, check, role, commit string) displaymodel.CheckResult {
	t.Helper()
	response := recordResult(t, c.handler, c.key, resultBody(check, "pass", commit, map[string]any{"role": role}))
	requireTaken(t, "record the "+role+"'s pass of "+check, response, http.StatusCreated)
	return decodeBody[recordedResult](t, response).Result
}

func (c *closingIssue) runsJob(name string, id int64, conclusion string) {
	c.ci.w().Head(cieventstest.Run{Repo: closeCheckRepo, SHA: c.head, Name: name, ID: id, SuiteID: id + 1000, Conclusion: conclusion})
}

func (c *closingIssue) passesAbsentJob(t *testing.T, role string) {
	t.Helper()
	const number = 12
	writePullRequestHeads(t, c.database, pullRequestHead{repo: closeCheckRepo, number: number, state: "open", issue: c.key})
	c.head = fmt.Sprintf("%040d", number)
	c.runsJob("lint", 11, "success")
	result := c.passes(t, "job", role, c.head)
	if countRows(t, c.database, `select count(*) from check_results where id = $1 and ci_absent`, result.ID) != 1 {
		t.Fatalf("the %s's pass is recorded as an ordinary result, want one of an absent job: %+v", role, result)
	}
	seedExec(t, c.database, "the merge of the pull request", `update pull_request_heads set state = 'merged', merged_at = $3 where repo = $1 and number = $2`,
		closeCheckRepo, number, mergedHeadsAt)
}

func (c *closingIssue) plans(t *testing.T, generation int, steps ...string) {
	t.Helper()
	body := defaultPlanBody(daemonSessionOf(closingProject), generation)
	body["tasks"] = []map[string]any{{"id": "default", "steps": steps}}
	putPlanRecordOK(t, c.handler, c.key, uuid.NewString(), body)
}

func (c *closingIssue) requireEveryCheckPasses(t *testing.T) {
	t.Helper()
	checks := readResults(t, c.handler, c.key).Checks
	if len(checks) == 0 {
		t.Fatal("the Verification document holds no check")
	}
	for _, check := range checks {
		if check.PassStands.Answer != model.PassStandsYes {
			t.Fatalf("before the close check %s stands %+v (CI %+v), want a pass", check.BlockID, check.PassStands, check.CI)
		}
	}
}

func (c *closingIssue) watchesRepository(t *testing.T) {
	t.Helper()
	seedExec(t, c.database, "the merge window's repository", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, closeCheckRepo, closingLanding)
}

func (c *closingIssue) settlesRun(t *testing.T, number int, head, name string, id int64, conclusion string) {
	t.Helper()
	c.github.set(head, completedRun(id, name, conclusion))
	payload := fmt.Sprintf(`{"kind":"checks","repo":%q,"number":"%d","sha":%q,"generation":%d,"check_runs":[{"name":%q,"id":%d,"conclusion":%q}]}`,
		closeCheckRepo, number, head, id, name, id, conclusion)
	if wrote, err := delivery.RecordWindowEnvelope(t.Context(), c.database.Pool, []string{closeCheckRepo}, payload); err != nil || !wrote {
		t.Fatalf("keep the listener's settlement %s: wrote %t, error %v", payload, wrote, err)
	}
}

func (c *closingIssue) closesWhile(t *testing.T, request string, between func()) *httptest.ResponseRecorder {
	t.Helper()
	var answer *httptest.ResponseRecorder
	tries := runOnOnePlace(t, c.served, request, between, func() { answer = closeCheckPatch(t, c.handler, c.key, "done") })
	if tries < 2 {
		t.Fatalf("%s: the close ran %d tries, so nothing changed between two of them", request, tries)
	}
	return answer
}

const (
	closingCheck         = ":::check{#k1 " + ciCheckOrdinary + "}\nThe quay lights at dusk.\n:::\n"
	closingCheckReworded = ":::check{#k1 " + ciCheckOrdinary + "}\nThe quay lights at dusk and at dawn.\n:::\n"
	closingSecondCheck   = ":::check{#k2 " + ciCheckOrdinary + "}\nThe gate opens at eight.\n:::\n"
	closingJobCheck      = ":::check{#job " + ciCheckKept + "}\nThe job passes.\n:::\n"
	closingLandedCheck   = ":::check{#k1 when=\"after_merge\"}\nThe quay lights on main.\n:::\n"
	closingDeployedCheck = ":::check{#k1 when=\"after_merge\" subject=\"production\" program=\"renderer\"}\nThe quay lights in production.\n:::\n"
)

type closingChange struct {
	change   string
	stagedCI bool
	prepare  func(t *testing.T, c *closingIssue) (change func())
	code     string
	check    string
}

func closingChanges() []closingChange {
	return []closingChange{
		{change: "a failing result", prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingCheck)
			c.merges(t)
			c.passes(t, "k1", "implementer", c.head)
			return func() { closeCheckResult(t, c.handler, c.key, "k1", "fail", c.head) }
		}, check: "k1 (unknown, pass_and_fail)"},
		{change: "a retraction", prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingCheck)
			c.merges(t)
			pass := c.passes(t, "k1", "implementer", c.head)
			return func() {
				requireTaken(t, "retract the pass", retractAsPerson(t, c.handler, pass.ID, "The run was of another quay."), http.StatusCreated)
			}
		}, check: "k1 ("},
		{change: "a later merged pull request", prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingCheck)
			c.merges(t)
			c.passes(t, "k1", "implementer", c.head)
			return func() {
				later := mergedHeadsAt.AddDate(0, 0, 1)
				writePullRequestHeads(t, c.database, pullRequestHead{repo: closeCheckRepo, number: 13, state: "merged", issue: c.key, mergedAt: &later})
			}
		}, check: "k1 ("},
		{change: "the approval of a later version", prepare: func(t *testing.T, c *closingIssue) func() {
			publishGatedSteps(t, c.handler, closingProject, []string{model.GatedStepSpec})
			c.verifies(t, closingCheck)
			approveVersion(t, c.handler, c.checks, "alice", 1)
			c.merges(t)
			c.passes(t, "k1", "implementer", c.head)
			c.verifies(t, closingCheckReworded)
			return func() { approveVersion(t, c.handler, c.checks, "alice", 2) }
		}, check: "k1 ("},
		{change: "the withdrawal of an approval", prepare: func(t *testing.T, c *closingIssue) func() {
			publishGatedSteps(t, c.handler, closingProject, []string{model.GatedStepSpec})
			c.verifies(t, closingCheck+"\n"+closingSecondCheck)
			approveVersion(t, c.handler, c.checks, "alice", 1)
			c.verifies(t, closingCheck)
			approveVersion(t, c.handler, c.checks, "alice", 2)
			c.merges(t)
			c.passes(t, "k1", "implementer", c.head)
			return func() { reviewDocument(t, c.handler, c.checks, "alice", "changes_requested", "The gate has no check.") }
		}, check: "k2 ("},
		{change: "the index of a reworded check", prepare: func(t *testing.T, c *closingIssue) func() {
			type indexed struct {
				version int
				digest  string
			}
			read := func() (at indexed) {
				if err := c.database.Pool.QueryRow(t.Context(), `select changed_version, text_sha256 from document_blocks
					where artifact_id = $1 and block_id = 'k1'`, c.checks).Scan(&at.version, &at.digest); err != nil {
					t.Fatalf("read the index of check k1: %v", err)
				}
				return at
			}
			write := func(at indexed) {
				seedExec(t, c.database, "the index of check k1", `update document_blocks set changed_version = $2, text_sha256 = $3
					where artifact_id = $1 and block_id = 'k1'`, c.checks, at.version, at.digest)
			}
			c.verifies(t, closingCheck)
			c.merges(t)
			c.passes(t, "k1", "implementer", c.head)
			before := read()
			c.verifies(t, closingCheckReworded)
			reworded := read()
			if before == reworded {
				t.Fatalf("the index of check k1 stands at %+v after its words moved", reworded)
			}
			write(before)
			return func() { write(reworded) }
		}, check: "k1 ("},
		{change: "a result that a CI run replaces under its own id", prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingJobCheck)
			c.passesAbsentJob(t, "tester")
			return func() {
				check := checkOf(t, readResults(t, c.handler, c.key), "job")
				if err := markCISupersession(t.Context(), c.database.Pool, &check, closeCheckRepo, c.head, ciSupersedingRun{id: 900, outcome: ciSupersededFailure}); err != nil {
					t.Fatal(err)
				}
			}
		}, code: closeCheckUnreadable, check: "job ("},
		{change: "a plan that assigns the check to a tester", prepare: func(t *testing.T, c *closingIssue) func() {
			c.plans(t, 1, "implementer", "reviewer", "acceptance:owner")
			c.verifies(t, closingJobCheck)
			c.passesAbsentJob(t, "reviewer")
			return func() { c.plans(t, 2, "implementer", "tester", "reviewer", "acceptance:owner") }
		}, check: "job ("},
		{change: "a failing run of the check's CI job", prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingJobCheck)
			c.merges(t)
			c.runsJob(ciCheckRun, 21, "success")
			return func() { c.runsJob(ciCheckRun, 31, "failure") }
		}, check: "job ("},
		{change: "a failing run that the listener settles, before the switch to Dispatch's own CI record", stagedCI: true, prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingJobCheck)
			c.merges(t)
			c.watchesRepository(t)
			c.settlesRun(t, 12, c.head, ciCheckRun, 91, "success")
			return func() { c.settlesRun(t, 12, c.head, ciCheckRun, 93, "failure") }
		}, check: "job ("},
		{change: "a failing run that the CI intake applies, before the switch to Dispatch's own CI record", stagedCI: true, prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingJobCheck)
			c.merges(t)
			c.github.set(c.head, completedRun(91, ciCheckRun, "success"))
			return func() {
				c.github.set(c.head, completedRun(93, ciCheckRun, "failure"))
				c.runsJob(ciCheckRun, 93, "failure")
			}
		}, check: "job ("},
		{change: "a job map that names a failing job", prepare: func(t *testing.T, c *closingIssue) func() {
			names := func(jobs ...string) {
				storeCIChecksMap(t, c.database, closeCheckRepo, ciMapCommit, nil, nil, map[string][]string{ciCheckRun: jobs})
			}
			c.verifies(t, closingJobCheck)
			c.merges(t)
			c.runsJob("unit", 21, "success")
			c.runsJob("integration", 31, "failure")
			names("unit")
			return func() { names("unit", "integration") }
		}, check: "job ("},
		{change: "the switch to Dispatch's own CI record", stagedCI: true, prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingJobCheck)
			c.merges(t)
			c.github.set(c.head, completedRun(91, ciCheckRun, "success"))
			c.runsJob(ciCheckRun, 92, "failure")
			return func() {
				const activation = 1
				seedExec(t, c.database, "the position of the CI intake", `insert into ci_event_positions
					(durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at)
					select $2, 0, stream_epoch, stream_seq, now(), now() from ci_lane_controls where generation = $1`, activation, bus.DispatchCINotificationsDurable)
				if err := cievents.RecordFullBackfill(t.Context(), c.database.Pool, activation, bus.DispatchCINotificationsDurable); err != nil {
					t.Fatal(err)
				}
				if err := cievents.SetServing(t.Context(), c.database.Pool, activation, true); err != nil {
					t.Fatal(err)
				}
			}
		}, check: "job ("},
		{change: "a later landing of the side branch", prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingLandedCheck)
			writeKnownMergeOnBase(t, c.database, closeCheckRepo, 70, headCommit, c.key, closingSideBranch, closingSideMerge)
			writeKnownBranchLanding(t, c.database, 71, closingSideBranch, "main", closingLandingHead, closingLanding)
			c.passes(t, "k1", "tester", closingTested)
			return func() {
				writeKnownBranchLanding(t, c.database, 72, closingSideBranch, "main", closingRelandingHead, closingRelanding)
			}
		}, check: "k1 ("},
		{change: "a later deploy of the program", prepare: func(t *testing.T, c *closingIssue) func() {
			c.verifies(t, closingDeployedCheck)
			writeKnownMergeOnBase(t, c.database, closeCheckRepo, 70, headCommit, c.key, "main", closingLanding)
			postDeploy(t, c.handler, deployBody("renderer", closingTested), http.StatusCreated)
			c.passes(t, "k1", "tester", closingTested)
			return func() { postDeploy(t, c.handler, deployBody("renderer", closingRelanding), http.StatusCreated) }
		}, check: "k1 ("},
	}
}

type closeSteps struct {
	attempts                       int
	heldAtAttempts, heldAfterTries []int
}

func (c *closingIssue) closesInSteps(t *testing.T, between func(try int)) (*httptest.ResponseRecorder, closeSteps) {
	t.Helper()
	service := routedDocuments(t, c.served)
	service.SetSpellPlacesForTest(1, time.Minute)
	var steps closeSteps
	held := func() int {
		held, _ := service.SpellPlacesHeldForTest()
		return held
	}
	recorder := &guardedTryRecorder{API: c.served.deps.Docs, calls: map[string]int{}}
	recorder.beforeTries = func() { steps.heldAtAttempts = append(steps.heldAtAttempts, held()) }
	recorder.afterTry = func(number int) {
		steps.heldAfterTries = append(steps.heldAfterTries, held())
		between(number)
	}
	c.served.deps.Docs = recorder
	answer := closeCheckPatch(t, c.handler, c.key, "done")
	c.served.deps.Docs = recorder.API
	steps.attempts = recorder.calls["writeIssueAttempt"]
	return answer, steps
}

func TestAStaleCloseReadsItsChecksAgainWithNoSpellingPlaceHeld(t *testing.T) {
	t.Parallel()
	c := newClosingIssue(t, false, nil)
	c.verifies(t, closingCheck)
	c.merges(t)
	c.passes(t, "k1", "implementer", c.head)
	answer, steps := c.closesInSteps(t, func(try int) {
		if try == 1 {
			closeCheckResult(t, c.handler, c.key, "k1", "fail", c.head)
		}
	})
	closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k1 (unknown, pass_and_fail)")
	if !slices.Equal(steps.heldAfterTries, []int{0, 1, 0}) {
		t.Errorf("spelling places held after each try of the close: %v, want the second try, which finds its read stale, to hold one", steps.heldAfterTries)
	}
	if steps.attempts != 2 || !slices.Equal(steps.heldAtAttempts, []int{0, 0}) {
		t.Errorf("the close took %d attempts, and %v spelling places were held as each began; want two that begin with none", steps.attempts, steps.heldAtAttempts)
	}
}

func TestACloseStartsNoNewAttemptForARunThatChangesNoOutcomeOfItsChecks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		run      string
		stagedCI bool
		settle   func(t *testing.T, c *closingIssue, id int64)
	}{
		{run: "a failing run of another job at its own head", settle: func(_ *testing.T, c *closingIssue, id int64) { c.runsJob("lint", id, "failure") }},
		{run: "a passing run of its job", settle: func(_ *testing.T, c *closingIssue, id int64) { c.runsJob(ciCheckRun, id, "success") }},
		{run: "a passing run of its job, before the switch to Dispatch's own CI record", stagedCI: true, settle: func(t *testing.T, c *closingIssue, id int64) {
			c.settlesRun(t, 12, c.head, ciCheckRun, id, "success")
			c.runsJob(ciCheckRun, id, "success")
		}},
		{run: "a failing run of another job at its own head, before the switch to Dispatch's own CI record", stagedCI: true, settle: func(t *testing.T, c *closingIssue, id int64) {
			c.settlesRun(t, 12, c.head, "lint", id, "failure")
			c.github.set(c.head, completedRun(91, ciCheckRun, "success"), completedRun(id, "lint", "failure"))
		}},
		{run: "a failing run of its job at another pull request's head, before the switch to Dispatch's own CI record", stagedCI: true, settle: func(t *testing.T, c *closingIssue, id int64) {
			c.settlesRun(t, 13, strayCommit, ciCheckRun, id, "failure")
		}},
	} {
		t.Run(row.run, func(t *testing.T) {
			t.Parallel()
			c := newClosingIssue(t, row.stagedCI, nil)
			c.verifies(t, closingJobCheck)
			c.merges(t)
			c.watchesRepository(t)
			c.settlesRun(t, 12, c.head, ciCheckRun, 91, "success")
			c.runsJob(ciCheckRun, 91, "success")
			c.requireEveryCheckPasses(t)
			answer, steps := c.closesInSteps(t, func(try int) { row.settle(t, c, int64(100+try)) })
			requireTaken(t, "close beside "+row.run+" after each try", answer, http.StatusOK)
			if steps.attempts != 1 || !slices.Equal(steps.heldAfterTries, []int{0, 1, 0}) {
				t.Errorf("the close took %d attempts, and %v spelling places were held after each try; want one attempt whose second try holds one, then the one try of the sweep", steps.attempts, steps.heldAfterTries)
			}
			closeCheckStatus(t, c.database, c.key, "done", true)
		})
	}
}

func TestACloseWhoseChecksChangeBetweenItsTriesIsJudgedAgain(t *testing.T) {
	t.Parallel()
	for _, row := range closingChanges() {
		t.Run(row.change, func(t *testing.T) {
			t.Parallel()
			c := newClosingIssue(t, row.stagedCI, nil)
			change := row.prepare(t, c)
			c.requireEveryCheckPasses(t)
			answer := c.closesWhile(t, "close an issue beside "+row.change, change)
			status, code := http.StatusConflict, closeCheckNotPassing
			if row.code != "" {
				status, code = http.StatusServiceUnavailable, row.code
			}
			closeCheckRefusal(t, answer, status, code, row.check)
			closeCheckStatus(t, c.database, c.key, "triage", false)
		})
	}
}

func TestACloseBeforeTheSwitchKeepsGitHubsAnswerOverItsTries(t *testing.T) {
	t.Parallel()
	c := newClosingIssue(t, true, nil)
	c.verifies(t, closingJobCheck)
	c.merges(t)
	c.github.set(c.head, completedRun(91, ciCheckRun, "success"))
	c.requireEveryCheckPasses(t)
	answer := c.closesWhile(t, "close an issue while only GitHub knows of a failing run", func() {
		c.github.set(c.head, completedRun(93, ciCheckRun, "failure"))
	})
	requireTaken(t, "close on the answer that GitHub gave its first try", answer, http.StatusOK)
	closeCheckStatus(t, c.database, c.key, "done", true)
}

func TestACloseThatMovesItsIssueWhereAnApprovedVersionCountsIsRefused(t *testing.T) {
	t.Parallel()
	c := newClosingIssue(t, false, nil)
	c.verifies(t, closingCheck+"\n"+closingSecondCheck)
	approveVersion(t, c.handler, c.checks, "alice", 1)
	c.verifies(t, closingCheck)
	c.merges(t)
	c.passes(t, "k1", "implementer", c.head)
	c.requireEveryCheckPasses(t)
	parent := createOutcomeIssue(t, c.handler, closingProject, "The whole harbour")

	answer := dispatchRequest(t, c.handler, http.MethodPatch, "/api/v1/issues/"+c.key, map[string]any{"status": "done", "parent": parent}, "alice")
	closeCheckRefusal(t, answer, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", "the approved version", "save the links, repository or parent first")
	closeCheckStatus(t, c.database, c.key, "triage", false)

	requireTaken(t, "move the issue first", dispatchRequest(t, c.handler, http.MethodPatch, "/api/v1/issues/"+c.key, map[string]any{"parent": parent}, "alice"), http.StatusOK)
	closeCheckRefusal(t, closeCheckPatch(t, c.handler, c.key, "done"), http.StatusConflict, closeCheckNotPassing, "k2 (")
	closeCheckStatus(t, c.database, c.key, "triage", false)
}
