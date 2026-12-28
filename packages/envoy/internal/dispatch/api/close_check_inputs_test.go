package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	closingProject = "CLOSE"

	closingLanding  = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	closingDeployed = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
	closingLater    = "b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6"

	closingCheck         = ":::check{#k1 " + ciCheckOrdinary + "}\nThe quay lights at dusk.\n:::\n"
	closingCheckReworded = ":::check{#k1 " + ciCheckOrdinary + "}\nThe quay lights at dusk and at dawn.\n:::\n"
	closingSecondCheck   = ":::check{#k2 " + ciCheckOrdinary + "}\nThe gate opens at eight.\n:::\n"
	closingJobCheck      = ":::check{#job " + ciCheckKept + "}\nThe job passes.\n:::\n"
	closingDeployedCheck = ":::check{#k1 when=\"after_merge\" subject=\"production\" program=\"delivery\"}\nThe quay lights in production.\n:::\n"
)

func closingHistory(base, head string) (int, string) {
	if base == "main" || base != closingLanding && head == closingLanding {
		return http.StatusOK, "behind"
	}
	return http.StatusOK, "diverged"
}

type closingIssue struct {
	handler           http.Handler
	database          *store.Store
	served            *server
	ci                *ciRecordRig
	key, checks, head string
}

func newClosingIssue(t *testing.T) *closingIssue {
	t.Helper()
	c := &closingIssue{ci: newCIRecordRig(t)}
	options := resultsGitHubOptions(t, map[string]bool{closeCheckRepo: true}, nil, "main", closingHistory)
	options.settle, options.documentSocket, options.ciRecord = pastTheRun, true, c.ci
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

func (c *closingIssue) passes(t *testing.T, check, role, commit string) {
	t.Helper()
	response := recordResult(t, c.handler, c.key, resultBody(check, "pass", commit, map[string]any{"role": role}))
	requireTaken(t, "record the "+role+"'s pass of "+check, response, http.StatusCreated)
}

func (c *closingIssue) deploys(t *testing.T, run int64, commit string, done time.Time) {
	t.Helper()
	settings := delivery.DeliverySettings{
		DeployRepo: closeCheckRepo, DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release / release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
	}
	if _, err := delivery.PutSettings(t.Context(), c.database.Pool, settings, model.Actor{Kind: "system", ID: "test"}); err != nil {
		t.Fatalf("store the delivery settings: %v", err)
	}
	started, success, jobSuccess := done.Add(-time.Minute), delivery.DeliveryRunConclusionSuccess, delivery.DeliveryJobConclusionSuccess
	if err := delivery.UpsertRun(t.Context(), c.database.Pool, delivery.DeliveryRun{
		Repo: closeCheckRepo, RunID: run, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: commit, HeadCommitAt: started,
		CreatedAt: &started, StartedAt: started, CompletedAt: &done, Conclusion: &success,
		URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", closeCheckRepo, run), HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("store deploy run %d: %v", run, err)
	}
	seedExec(t, c.database, "the commit of the deploy run", `update delivery_runs set head_sha = $3 where repo = $1 and run_id = $2`, closeCheckRepo, run, commit)
	if err := delivery.UpsertRunJobs(t.Context(), c.database.Pool, closeCheckRepo, run, nil, []delivery.DeliveryRunJob{{
		Repo: closeCheckRepo, RunID: run, Name: "release / release", StartedAt: &started, CompletedAt: &done, Conclusion: &jobSuccess,
	}}, delivery.ListedAfterEnd(nil)); err != nil {
		t.Fatalf("store the jobs of deploy run %d: %v", run, err)
	}
	if recorded, err := delivery.RecordProductionDeploys(t.Context(), c.database.Pool, events.NewBroker(), settings); err != nil || recorded != 1 {
		t.Fatalf("record deploy run %d of %s: %d recorded, error %v, want 1", run, commit, recorded, err)
	}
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

func (c *closingIssue) closesWhile(t *testing.T, request string, between func()) *httptest.ResponseRecorder {
	t.Helper()
	var answer *httptest.ResponseRecorder
	tries := runOnOnePlace(t, c.served, request, between, func() { answer = closeCheckPatch(t, c.handler, c.key, "done") })
	if tries < 2 {
		t.Fatalf("%s: the close ran %d tries, so nothing changed between two of them", request, tries)
	}
	return answer
}

func TestACloseWhoseChecksChangeBetweenItsTriesIsJudgedAgain(t *testing.T) {
	t.Parallel()
	deployed := func(t *testing.T, c *closingIssue) time.Time {
		t.Helper()
		done := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
		c.verifies(t, closingDeployedCheck)
		writeKnownMergeOnBase(t, c.database, closeCheckRepo, 70, headCommit, c.key, "main", closingLanding)
		c.deploys(t, 100, closingDeployed, done)
		c.passes(t, "k1", "tester", closingDeployed)
		return done
	}
	for _, row := range []struct {
		change      string
		prepare     func(t *testing.T, c *closingIssue) func()
		check, code string
	}{
		{change: "the approval of a later version", prepare: func(t *testing.T, c *closingIssue) func() {
			publishGatedSteps(t, c.handler, closingProject, []string{model.GatedStepSpec})
			c.verifies(t, closingCheck)
			approveVersion(t, c.handler, c.checks, "alice", 1)
			c.merges(t)
			c.passes(t, "k1", "implementer", c.head)
			c.verifies(t, closingCheckReworded)
			return func() { approveVersion(t, c.handler, c.checks, "alice", 2) }
		}, check: "k1 ("},
		{change: "the indexed words of a check", prepare: func(t *testing.T, c *closingIssue) func() {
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
			const number = 12
			c.verifies(t, closingJobCheck)
			writePullRequestHeads(t, c.database, pullRequestHead{repo: closeCheckRepo, number: number, state: "open", issue: c.key})
			c.head = fmt.Sprintf("%040d", number)
			c.ci.w().Head(cieventstest.Run{Repo: closeCheckRepo, SHA: c.head, Name: "lint", ID: 11, SuiteID: 1011, Conclusion: "success"})
			c.passes(t, "job", "tester", c.head)
			seedExec(t, c.database, "the merge of the pull request", `update pull_request_heads set state = 'merged', merged_at = $3 where repo = $1 and number = $2`,
				closeCheckRepo, number, mergedHeadsAt)
			return func() {
				check := checkOf(t, readResults(t, c.handler, c.key), "job")
				if err := markCISupersession(t.Context(), c.database.Pool, &check, closeCheckRepo, c.head, ciSupersedingRun{id: 900, outcome: ciSupersededFailure}); err != nil {
					t.Fatal(err)
				}
			}
		}, code: closeCheckUnreadable, check: "job ("},
		{change: "a deploy run that deploys another commit", prepare: func(t *testing.T, c *closingIssue) func() {
			done := deployed(t, c)
			return func() { c.deploys(t, 100, closingLater, done) }
		}, check: "k1 ("},
		{change: "a deploy run that deploys its commit again after another one", prepare: func(t *testing.T, c *closingIssue) func() {
			done := deployed(t, c)
			return func() {
				c.deploys(t, 200, closingLater, done.Add(2*time.Hour))
				c.deploys(t, 100, closingDeployed, done.Add(3*time.Hour))
			}
		}, check: "k1 ("},
	} {
		t.Run(row.change, func(t *testing.T) {
			t.Parallel()
			c := newClosingIssue(t)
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

func TestAStaleCloseReadsItsChecksAgainWithNoSpellingPlaceHeld(t *testing.T) {
	t.Parallel()
	c := newClosingIssue(t)
	c.verifies(t, closingCheck)
	c.merges(t)
	c.passes(t, "k1", "implementer", c.head)
	service := routedDocuments(t, c.served)
	service.SetSpellPlacesForTest(1, time.Minute)
	held := func() int {
		held, _ := service.SpellPlacesHeldForTest()
		return held
	}
	var heldAtAttempts, heldAfterTries []int
	recorder := &guardedTryRecorder{API: c.served.deps.Docs, calls: map[string]int{}}
	recorder.beforeTries = func() { heldAtAttempts = append(heldAtAttempts, held()) }
	recorder.afterTry = func(try int) {
		heldAfterTries = append(heldAfterTries, held())
		if try == 1 {
			closeCheckResult(t, c.handler, c.key, "k1", "fail", c.head)
		}
	}
	c.served.deps.Docs = recorder
	answer := closeCheckPatch(t, c.handler, c.key, "done")
	c.served.deps.Docs = recorder.API

	closeCheckRefusal(t, answer, http.StatusConflict, closeCheckNotPassing, "k1 (unknown, pass_and_fail)")
	if !slices.Equal(heldAfterTries, []int{0, 1, 0}) {
		t.Errorf("spelling places held after each try of the close: %v, want the second try, which finds its read stale, to hold one", heldAfterTries)
	}
	if !slices.Equal(heldAtAttempts, []int{0, 0}) {
		t.Errorf("spelling places held as each attempt of the close begins: %v, want two attempts that begin with none", heldAtAttempts)
	}
}

func TestACloseThatAlsoMovesItsIssueIsJudgedAsBeforeTheMoveInItsDryRunToo(t *testing.T) {
	t.Parallel()
	c := newClosingIssue(t)
	c.verifies(t, closingCheck+"\n"+closingSecondCheck)
	approveVersion(t, c.handler, c.checks, "alice", 1)
	c.verifies(t, closingCheck)
	c.merges(t)
	c.passes(t, "k1", "implementer", c.head)
	c.requireEveryCheckPasses(t)
	parent := createOutcomeIssue(t, c.handler, closingProject, "The whole harbour")

	requireTaken(t, "preview the close and the move", dispatchRequest(t, c.handler, http.MethodPost, legionStatusChangePath(c.key),
		map[string]any{"status": "done", "parent": parent, "dry_run": true}, "alice"), http.StatusOK)
	closeCheckStatus(t, c.database, c.key, "triage", false)

	requireTaken(t, "close and move", dispatchRequest(t, c.handler, http.MethodPatch, "/api/v1/issues/"+c.key,
		map[string]any{"status": "done", "parent": parent}, "alice"), http.StatusOK)
	closeCheckStatus(t, c.database, c.key, "done", true)
	if countRows(t, c.database, `select count(*) from issues where key = $1 and parent_key = $2`, c.key, parent) != 1 {
		t.Errorf("%s closed and did not move under %s", c.key, parent)
	}
}
