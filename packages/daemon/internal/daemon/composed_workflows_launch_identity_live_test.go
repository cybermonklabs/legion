//go:build e2e

package daemon

import (
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

func composedLaunchIdentity(t *testing.T) {
	const name = "launch-identity"
	var contradicts atomic.Bool
	var contradicted atomic.Int32
	f := newComposedOutsideWithGitHub(t, name, func(w http.ResponseWriter, req *http.Request) bool {
		if !contradicts.Load() || req.Method != http.MethodGet || req.URL.Path != "/repos/"+composedSourceRepo ||
			req.Header.Get("Authorization") != "Bearer composed-workflow-app-token" {
			return false
		}
		contradicted.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":9181,"full_name":"`+composedSourceRepo+`","default_branch":"main"}`)
		return true
	})
	issue := f.issue(f.home, "Launch whose pull request GitHub names two ways", "backlog", "")
	listener := f.deliveryListener()
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	pull := f.openDeliveryPull(listener, issue.Key, claim.IssueBranch(issue.Key), "main")
	f.waitForPullOfIssue(pull, issue.Key)
	team := f.planTeam(f.home, issue.Key)
	plan := f.publishPlan("launch-identity-plan-document", team, issue.Key, composedPlanMarkdown("a"))
	build := composedOutsideTask("a")
	build["repository"], build["pull_request"], build["merges"] = composedSourceRepo, pull.number, true

	contradicts.Store(true)
	mark := f.proxy.count()
	f.selectAs("launch-identity-selected-plan", team, issue.Key, uuid.NewString(), composedPlanBody("owner", plan, 1, build), http.StatusOK)
	testwait.WithinPolling(t, time.Minute, testwait.Poll, "the daemon's first confirmation of the launch", func() bool {
		return len(f.launchConfirmations(mark, issue.Key)) > 0
	})
	settled, refused := f.launchRestsUntilThePacedRead(mark, issue.Key)
	waiting := f.workflow("contradicted-launch", issue.Key)
	slot := waiting.slot(t, "a")
	launch, claimState := f.homeLaunch(issue.Key, slot)
	composedCapture(t, name+"-refused.json", map[string]any{
		"confirmations": refused, "contradicted_repository_reads": contradicted.Load(), "consumers_settled": settled,
		"workflow": waiting, "launch": launch, "claim_state": claimState,
	})
	for _, sent := range refused {
		if sent.Status != http.StatusServiceUnavailable || sent.Code != "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE" {
			t.Errorf("Dispatch answered a launch whose identity GitHub contradicts HTTP %d %s, want 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE",
				sent.Status, sent.Code)
		}
	}
	if contradicted.Load() == 0 {
		t.Fatal("UNKNOWN: Dispatch never read the contradictory repository")
	}
	if !settled {
		t.Errorf("the daemon goes on asking for the refused launch after the issue's events: %+v", refused)
	}
	if attempt := composedReviewAttemptAt(t, waiting, slot.Attempt); len(attempt.Launches) != 0 {
		t.Errorf("Dispatch stored a launch that it refused: %+v", attempt.Launches)
	}
	if launch.ProcessGeneration != 0 || launch.ProcessLocator != nil || claimState != string(supervise.StateQueued) || len(f.implementerLaunches(issue.Key)) != 0 {
		t.Errorf("a process stands behind the refused launch: launch %+v, claim %s", launch, claimState)
	}
	if !strings.Contains(f.home.logs.String(), "task launch: Dispatch has not confirmed it") {
		t.Error("the daemon does not say that the launch waits")
	}

	contradicts.Store(false)
	agreed := time.Now()
	testwait.WithinPolling(t, 90*time.Second, testwait.Poll, "the launch's confirmation once GitHub's answers agree", func() bool {
		return slices.ContainsFunc(f.launchConfirmations(mark, issue.Key), func(sent proxyRecord) bool { return sent.Status == http.StatusOK })
	})
	confirmations := f.launchConfirmations(mark, issue.Key)
	accepted := confirmations[slices.IndexFunc(confirmations, func(sent proxyRecord) bool { return sent.Status == http.StatusOK })]
	last := refused[len(refused)-1]
	between := f.issueEventsBetween(issue.Key, last.At, accepted.At)
	composedCapture(t, name+"-accepted.json", map[string]any{
		"confirmations": confirmations, "agreed_at": agreed, "issue_events_while_it_waited": between,
	})
	if len(confirmations) <= len(refused) || confirmations[len(refused)].Status != http.StatusOK {
		t.Errorf("the first question after GitHub's answers agreed did not start the launch: %+v", confirmations)
	}
	if len(between) != 0 {
		t.Errorf("an event of the issue woke the launch: %v", between)
	}
	worker := f.worker(f.home, issue.Key, claim.RoleImplementer)
	started := f.workflow("agreed-launch", issue.Key)
	f.assertStart(worker, issue.Key, started.slot(t, "a"))
	attempt := composedReviewAttemptAt(t, started, worker.start.Attempt)
	if worker.start.Attempt != slot.Attempt || worker.start.Launch != launch.Launch || len(attempt.Launches) != 1 || !attempt.launchedAt(worker.start, pull.head) {
		t.Errorf("the waiting launch %s/%d did not start once at %s: start %+v, launches %+v", slot.Attempt, launch.Launch, pull.head, worker.start, attempt.Launches)
	} else if placed := attempt.Launches[0].Placement; placed.PullRequest != pull.number || placed.RepositoryID != 81 || placed.PullID != 810000+int64(pull.number) {
		t.Errorf("the launch does not hold the identity that GitHub agreed on: %+v", placed)
	}
	if starts := f.implementerLaunches(issue.Key); len(starts) != 1 {
		t.Errorf("the runtime started %d processes for one launch", len(starts))
	}
	receipt := f.report(worker, report.Facts{Summary: "Work from the launch that waited", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
	f.completed("waited-launch-reported", issue.Key, worker, receipt)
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
		return sent.Method != http.MethodPut || !strings.HasPrefix(sent.Route, "/api/v2/issues/"+issue+"/runs/") || !strings.Contains(sent.Route, "/launches/")
	})
}

func (f *composedOutside) implementerLaunches(issue string) []composedLaunch {
	return slices.DeleteFunc(f.workerRuntimes[f.home].launchesFor(issue), func(launch composedLaunch) bool {
		return launch.spec.Role != claim.RoleImplementer
	})
}

func (f *composedOutside) homeLaunch(issue string, slot composedOutsideSlot) (store.SavedTaskLaunch, string) {
	f.t.Helper()
	built := f.streams[f.home]
	built.mu.Lock()
	launches := built.store
	built.mu.Unlock()
	launch, found, err := launches.LatestTaskLaunch(f.t.Context(), issue, slot.Key, slot.Attempt)
	if err != nil || !found {
		f.t.Fatalf("UNKNOWN: the daemon holds no launch of %s/%s (%v)", issue, slot.Key, err)
	}
	var state string
	if err := f.home.pool.QueryRow(f.t.Context(), `select state from claims where token = $1`, string(launch.Claim)).Scan(&state); err != nil {
		f.t.Fatalf("read the claim of the waiting launch: %v", err)
	}
	return launch, state
}

func (f *composedOutside) launchRestsUntilThePacedRead(mark int, issue string) (bool, []proxyRecord) {
	f.t.Helper()
	paced := productionRepositoryReads().retry.Initial
	rest, window := paced/4, paced-2*time.Second
	js := workflowJetStream(f.t, f.board.natsURL)
	stream, err := js.Stream(f.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		f.t.Fatal(err)
	}
	positions := map[string]*jetstream.ConsumerInfo{}
	settled := testwait.Holds(window, testwait.Poll, func() bool {
		sent := f.launchConfirmations(mark, issue)
		if time.Since(sent[len(sent)-1].At) < rest {
			return false
		}
		clear(positions)
		listed := stream.ListConsumers(f.t.Context())
		for info := range listed.Info() {
			if strings.HasPrefix(info.Name, "legion-go-"+f.home.cfg.Project+"-dispatch") {
				positions[info.Name] = info
			}
		}
		if err := listed.Err(); err != nil {
			f.t.Fatal(err)
		}
		return len(positions) > 0 && !slices.ContainsFunc(slices.Collect(maps.Values(positions)), func(info *jetstream.ConsumerInfo) bool {
			return info.NumAckPending != 0 || info.NumPending != 0
		})
	})
	composedCapture(f.t, f.name+"-consumers.json", positions)
	return settled, f.launchConfirmations(mark, issue)
}

func (f *composedOutside) issueEventsBetween(issue string, from, until time.Time) []string {
	f.t.Helper()
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	rows, err := conn.Query(f.t.Context(), `select type from events where issue_key = $1 and created_at > $2 and created_at < $3 order by id`, issue, from, until)
	if err != nil {
		f.t.Fatal(err)
	}
	types, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		f.t.Fatal(err)
	}
	return types
}
