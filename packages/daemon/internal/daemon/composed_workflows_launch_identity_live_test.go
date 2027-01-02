//go:build e2e

package daemon

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func composedLaunchIdentity(t *testing.T) {
	const name = "launch-identity"
	var contradicts atomic.Bool
	var repositoryMetadataReads atomic.Int32
	f := newComposedOutsideWithGitHub(t, name, func(w http.ResponseWriter, req *http.Request) bool {
		if !contradicts.Load() || req.Method != http.MethodGet || req.URL.Path != "/repos/"+composedSourceRepo ||
			req.Header.Get("Authorization") != "Bearer composed-workflow-app-token" {
			return false
		}
		repositoryMetadataReads.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":9181,"full_name":"`+composedSourceRepo+`","default_branch":"main"}`)
		return true
	})
	issue := f.issue(f.home, "Launch from Dispatch's recorded pull request identity", "backlog", "")
	checkPrerequisite := f.issue(f.home, "Open prerequisite for the launch identity check", "backlog", "")
	checkNeeds := "dispatch://" + checkPrerequisite.Key
	listener := f.deliveryListener()
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	pull := f.openDeliveryPull(listener, issue.Key, claim.IssueBranch(issue.Key), "main")
	f.waitForPullOfIssue(pull, issue.Key)
	team := f.planTeam(f.home, issue.Key)
	markdown := composedPlanMarkdown("a") + composedCheckMarkdown(issue.Key, "check", "a", checkNeeds)
	plan := f.publishPlan("launch-identity-plan-document", team, issue.Key, markdown)
	build := composedOutsideTask("a")
	build["repository"], build["pull_request"], build["merges"] = composedSourceRepo, pull.number, true
	check := composedCheckingTask("check", "a", checkNeeds)

	contradicts.Store(true)
	mark := f.proxy.count()
	f.selectAs("launch-identity-selected-plan", team, issue.Key, uuid.NewString(),
		composedPlanBody("owner", plan, 1, build, check), http.StatusOK)
	var confirmations []proxyRecord
	testwait.WithinPolling(t, time.Minute, testwait.Poll, "Dispatch's first response to launch confirmation", func() bool {
		confirmations = f.launchConfirmations(mark, issue.Key)
		return len(confirmations) > 0
	})
	if first := confirmations[0]; first.Status != http.StatusOK {
		t.Fatalf("Dispatch's first launch confirmation returned HTTP %d %s, want 200 with the recorded pull request identity", first.Status, first.Code)
	}

	worker := f.worker(f.home, issue.Key, claim.RoleImplementer)
	started := f.workflow("event-confirmed-launch", issue.Key)
	f.assertStart(worker, issue.Key, started.slot(t, "a"))
	attempt := composedReviewAttemptAt(t, started, worker.start.Attempt)
	if len(attempt.Launches) != 1 || !attempt.launchedAt(worker.start, pull.head) {
		t.Fatalf("Dispatch did not store one launch at %s for start %+v: %+v", pull.head, worker.start, attempt.Launches)
	}
	placed := attempt.Launches[0].Placement
	if composedProductionControl("launch-identity") {
		placed.RepositoryID = 9181
	}
	if placed.PullRequest != pull.number || placed.RepositoryID != 81 || placed.PullID != 810000+int64(pull.number) {
		t.Fatalf("launch-identity: the stored launch does not have the recorded pull request identity: %+v", placed)
	}

	receipt := f.report(worker, report.Facts{Summary: "Work from the launch confirmed by the pull request event", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
	f.completed("event-confirmed-launch-reported", issue.Key, worker, receipt)
	if pending := f.workflow("launch-identity-check-waits", issue.Key).slot(t, "check"); pending.Ready || pending.Attempt != "" {
		t.Fatalf("the checker started while its prerequisite was still open: %+v", pending)
	}
	confirmations = f.launchConfirmations(mark, issue.Key)
	composedCapture(t, name+"-accepted.json", map[string]any{
		"confirmations": confirmations, "repository_metadata_reads": repositoryMetadataReads.Load(),
	})
	if got := repositoryMetadataReads.Load(); got != 0 {
		t.Errorf("Dispatch read GitHub repository metadata %d times after selecting the plan, want zero", got)
	}
	if starts := f.implementerLaunches(issue.Key); len(starts) != 1 {
		t.Errorf("the runtime started %d processes for one launch", len(starts))
	}
	if t.Failed() {
		return
	}
	f.finish([]composedWorkerStart{worker.start}, []report.Receipt{receipt})
}

func (f *composedOutside) waitForPullOfIssue(pull composedPull, issue string) {
	f.t.Helper()
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	testwait.WithinPolling(f.t, time.Minute, testwait.Poll, "Dispatch to store the opened pull for its issue", func() bool {
		var stored bool
		if err := conn.QueryRow(f.t.Context(), `select exists (
			select 1 from pull_request_heads where lower(repo) = $1 and number = $2 and head_sha = $3 and issue_key = $4 and attribution_complete
		)`, composedSourceRepo, pull.number, pull.head, issue).Scan(&stored); err != nil {
			f.t.Fatal(err)
		}
		return stored
	})
}

func (f *composedOutside) launchConfirmations(mark int, issue string) []proxyRecord {
	return slices.DeleteFunc(f.proxy.landedSince(mark), func(sent proxyRecord) bool {
		route, _, _ := strings.Cut(sent.Route, "?")
		_, number, confirmation := strings.Cut(route, "/launches/")
		return sent.Method != http.MethodPut || !strings.HasPrefix(route, "/api/v2/issues/"+issue+"/runs/") ||
			!confirmation || number == "" || strings.Contains(number, "/")
	})
}

func (f *composedOutside) implementerLaunches(issue string) []composedLaunch {
	return slices.DeleteFunc(f.workerRuntimes[f.home].launchesFor(issue), func(launch composedLaunch) bool {
		return launch.spec.Role != claim.RoleImplementer
	})
}
