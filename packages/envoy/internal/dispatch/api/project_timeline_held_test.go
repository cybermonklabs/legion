package api

import (
	"net/url"
	"runtime"
	"strconv"
	"testing"
	"time"
)

// liveHeap is the bytes of live heap once the collector has run twice, which finalises what the
// first found unreachable.
func liveHeap() uint64 {
	var stats runtime.MemStats
	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&stats)
	return stats.HeapAlloc
}

// TestAProjectTimelineViewAtTenTimesTheRateHoldsLessThanTheCap measures what one 84-day
// project-timeline view holds for its patched read (projectTimelineHold) at ten times the Evals
// tab bench's rate, and holds the estimate the hub counts it by (heldBytes) to the heap it is
// measured against, and the cap on what the views hold between them (projectTimelineHeldCap) to
// the measurement.
//
// The shape is the bench's at ten times (evalbench's TenTimes: 200 deploy runs a day over INFRA's
// one deploy repository, so 16,800 in the 84 days, each holding the four jobs of the deploy
// workflow, the production job of one run in twenty failing with the staging job before it) and its
// stated rate's pull requests (deliveryseed's nineteen a day, 1,596 in the window, each a session's
// and none naming an issue, so each counts for the project by the owner key of its default
// repository). It is seeded by one statement a table, with the change triggers off for the
// transaction as the bench's loader does, and read through the route's own function. The heap is
// measured by what the collector holds live (runtime.MemStats' HeapAlloc after two collections)
// before the read and once it holds the hold alone, and again while it holds the population the
// view keeps beside it (kept), which the hub held before the hold did.
//
// The test measures the heap, so it runs apart from the tests that run beside it: it is not
// parallel.
func TestAProjectTimelineViewAtTenTimesTheRateHoldsLessThanTheCap(t *testing.T) {
	const (
		days            = 84
		deploysPerDay   = 200
		pullsPerDay     = 19
		deployRepo      = "acme/widgets"
		productionJob   = "production-release / apply"
		failEveryDeploy = 20
	)
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, "HUB")
	if _, err := database.Pool.Exec(t.Context(), `update projects set default_repo = $1 where key = 'HUB'`, deployRepo); err != nil {
		t.Fatalf("make %s HUB's default repository: %v", deployRepo, err)
	}
	saveProjectRules(t, database, "HUB", deployRule(deployRepo, productionJob))
	publishDefaultRepos(t, database.Pool)
	to := time.Now().UTC().Truncate(time.Hour)
	from := to.AddDate(0, 0, -days)

	// The history: pull requests as the rest of the tests write them, then the deploy runs and their
	// jobs by one statement each, with the three tables' change triggers off for the transaction.
	for n := 1; n <= days*pullsPerDay; n++ {
		merged := from.Add(time.Duration(n) * (24 * time.Hour / pullsPerDay))
		pr := ptpPR(deployRepo, n, merged, "")
		pr.Sessions = []string{"session-" + strconv.Itoa(n)}
		upsertPR(t, database, pr)
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the history's write: %v", err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	for _, trigger := range [][2]string{{"delivery_runs", "delivery_runs_changed"}, {"delivery_run_jobs", "delivery_run_jobs_changed"}} {
		if _, err := tx.Exec(t.Context(), `alter table `+trigger[0]+` disable trigger `+trigger[1]); err != nil {
			t.Fatalf("turn %s off: %v", trigger[1], err)
		}
	}
	runs := days * deploysPerDay
	step := 24 * time.Hour / deploysPerDay
	if _, err := tx.Exec(t.Context(), `
		insert into delivery_runs (repo, run_id, kind, head_sha, head_commit_at, started_at, created_at, completed_at, conclusion, url, head_branch, event)
		select $1, 9000000000 + g, 'deploy', md5(g::text), at - interval '1 minute', at + interval '1 minute', at, at + interval '40 minutes',
			case when g % $5 = 0 then 'failure' else 'success' end, 'https://github.com/' || $1 || '/actions/runs/' || (9000000000 + g), 'main', 'push'
		from (select g, $2::timestamptz + g * $3::interval as at from generate_series(1, $4) as g) as runs`,
		deployRepo, from, step, runs, failEveryDeploy); err != nil {
		t.Fatalf("write %d deploy runs: %v", runs, err)
	}
	if _, err := tx.Exec(t.Context(), `
		insert into delivery_run_jobs (repo, run_id, name, started_at, completed_at, conclusion)
		select r.repo, r.run_id, job.name, r.started_at, r.completed_at, case when r.conclusion = 'failure' and job.fails then 'failure' else 'success' end
		from delivery_runs r
		cross join (values ('build / image', false), ('staging-release / apply', false), ('staging-e2e / run', true), ($2, true)) as job(name, fails)
		where r.repo = $1`, deployRepo, productionJob); err != nil {
		t.Fatalf("write the deploy runs' jobs: %v", err)
	}
	for _, trigger := range [][2]string{{"delivery_runs", "delivery_runs_changed"}, {"delivery_run_jobs", "delivery_run_jobs_changed"}} {
		if _, err := tx.Exec(t.Context(), `alter table `+trigger[0]+` enable trigger `+trigger[1]); err != nil {
			t.Fatalf("turn %s on: %v", trigger[1], err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the history: %v", err)
	}

	server := directServer(deps)
	before := liveHeap()
	answer, err := server.readProjectTimeline(t.Context(), "HUB", from, to, url.Values{}, projectTimelinePageDefault, 0)
	if err != nil {
		t.Fatalf("read the project timeline: %v", err)
	}
	held := answer.held
	held.bytes = held.heldBytes()
	rows := 0
	for _, source := range held.sources {
		rows += len(source.applies.Runs)
	}
	if rows < runs-runs/100 {
		t.Fatalf("the hold lists %d deploy runs, want about the %d written", rows, runs)
	}
	withKept := liveHeap() - before
	answer.pop, answer.body = deliveryPopulation{}, projectTimelineResponse{}
	holdAlone := liveHeap() - before
	runtime.KeepAlive(held)

	ratio := float64(held.bytes) / float64(holdAlone)
	t.Logf("one %d-day project-timeline view at ten times the bench's rate (%d deploy runs, %d jobs read of them, %d pull requests): "+
		"the hold is %d bytes (%.1f MiB) of heap by measurement and %d (%.1f MiB) by the estimate the hub counts it by, %.2f of the measurement; "+
		"with the population the view keeps beside it, %d bytes (%.1f MiB); the cap is %d bytes (%.0f MiB), %.1f such holds",
		days, runs, jobCount(held.sources), len(held.pop.prs), holdAlone, mib(int64(holdAlone)), held.bytes, mib(held.bytes), ratio,
		withKept, mib(int64(withKept)), int64(projectTimelineHeldCap), mib(projectTimelineHeldCap), float64(projectTimelineHeldCap)/float64(held.bytes))
	if ratio < 0.5 || ratio > 2 {
		t.Errorf("the hub counts the hold at %d bytes, %.2f of the %d bytes of heap it holds, want between half and twice", held.bytes, ratio, holdAlone)
	}
	if held.bytes*4 > projectTimelineHeldCap {
		t.Errorf("one view's hold is %d bytes, over a quarter of the cap of %d: the cap holds fewer than four such views", held.bytes, int64(projectTimelineHeldCap))
	}
}

// jobCount is how many jobs the sources hold, the apply runs' and the started runs'.
func jobCount(sources []deliverySourceRows) int {
	n := 0
	for _, source := range sources {
		for _, jobs := range source.applies.Jobs {
			n += len(jobs)
		}
		for _, jobs := range source.deploys.Started.Jobs {
			n += len(jobs)
		}
	}
	return n
}

func mib(bytes int64) float64 { return float64(bytes) / (1 << 20) }
