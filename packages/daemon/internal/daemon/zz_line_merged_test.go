package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// mergedLookWaits is far past every run of these stores: no look of the production check comes due in one.
const mergedLookWaits = 30 * time.Hour

// mergedRoles says whether a store holds an issue that stands in verifying, its merge done, with every role of
// the default steps idle and without a task.
func mergedRoles(stands string) bool { return strings.HasPrefix(stands, "mergedroles") }

// leavesPaused says whether the old daemon pauses the project before it stops for the move.
func leavesPaused(stands string) bool { return strings.HasSuffix(stands, "paused") }

// pausedRuntime gives the daemon of a paused store the runtime that production runs and that a pause needs
// (pause.Unavailable refuses runtime tmux), as firstMessagePauseRuntime does; its agents stay the rig's.
func pausedRuntime(t *testing.T, stands string, cfg *config.Config) {
	if !leavesPaused(stands) {
		return
	}
	cfg.Runtime = config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{
		Namespace: "legion", Image: idleRigImage, StorageClass: "standard", IssueVolume: "1Gi",
		Kubeconfig: writeKubeconfig(t, "https://127.0.0.1:1", "test"), Resources: config.DefaultResources(),
		RepositoryCache: config.DefaultRepositoryCache(),
		IdleRelease:     config.IdleReleaseConfig{IdleMinutes: 60, BackstopMinutes: 120},
	}}
	if setting, unavailable := pause.Unavailable(*cfg); unavailable {
		t.Fatalf("the pause configuration of %s is unavailable: %s", stands, setting)
	}
}

// pausedClock lets the daemon of a paused store run on the real clock: under runtime kubernetes its launches wait
// for a settle that the rig's frozen clock never reaches.
func pausedClock(stands string) func(*ownerStepsRig) {
	return func(r *ownerStepsRig) {
		if leavesPaused(stands) {
			r.tune = func(o *overrides) { o.clock, o.podLoadSettle = nil, tasksRigLoadSettle }
		}
	}
}

// releaseBeforeThePause takes the process of one idle role away as the old daemon's idle release leaves it
// (releaseIdlePod), so that the pause that follows finds that role without a process.
func releaseBeforeThePause(t *testing.T, r *ownerStepsRig, name string, c *stepClaimant) {
	t.Helper()
	c.waitState(supervise.StateIdle)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "nothing of "+r.key+" on its way before the release", func() bool {
		return r.unfinishedRows(record.OutboxKindSupervise) == 0 && r.d.claim(c.token).Pending == nil
	})
	delete(r.claims, c.token)
	r.restartWith(func() {
		r.exec(`update claims set state = $2, suspended_by = $3, locator = null where token = $1`,
			string(c.token), string(supervise.StateSuspended), string(supervise.SuspendedByReleased))
	})
	fmt.Printf("OLD %s BY HAND %s lost its process before the pause, as the idle release leaves it: %s\n", name, c.token, r.d.claim(c.token).State)
}

// pauseForTheMove pauses the project through the operator's route and waits until the old daemon stopped every agent.
func pauseForTheMove(t *testing.T, r *ownerStepsRig, name string) {
	t.Helper()
	states := func(where string) []string {
		rows, err := r.st.Pool().Query(context.Background(), `select token || ' ' || state || ' by ' || suspended_by || ' process ' || (locator is not null)
			|| ' session ' || session from claims where `+where+` order by token`)
		if err != nil {
			t.Fatal(err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return lines
	}
	for _, line := range states("true") {
		fmt.Printf("OLD %s BEFORE THE PAUSE %s\n", name, line)
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/operator/project/pause", api.OperatorPauseRequest{Reason: "the project stops for the move to the new release"}, true)
	fmt.Printf("OLD %s PAUSE asked: %d %.300s\n", name, status, body)
	if status != http.StatusOK {
		t.Fatalf("the pause = %d %s", status, body)
	}
	if !testwait.Holds(4*time.Minute, 500*time.Millisecond, func() bool {
		return len(states(`state not in ('suspended', 'retired', 'failed')`)) == 0
	}) {
		t.Fatalf("the pause did not stop every agent in four minutes: %q", states("true"))
	}
	time.Sleep(2 * time.Second)
	for _, line := range states("true") {
		fmt.Printf("OLD %s AFTER THE PAUSE %s\n", name, line)
	}
	rows, err := r.st.Pool().Query(context.Background(), `select 'pause ' || (jsonb_strip_nulls(to_jsonb(p)))::text from project_pauses p
		union all select 'stop ' || (jsonb_strip_nulls(to_jsonb(s)))::text from project_pause_stops s`)
	if err != nil {
		t.Fatal(err)
	}
	stops, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(stops) < 2 {
		t.Fatalf("UNKNOWN: the pause left %d rows %q, want its own row and a stop row", len(stops), stops)
	}
	for _, line := range stops {
		fmt.Printf("OLD %s PAUSE ROW %.700s\n", name, line)
	}
}

// secondPullRequest opens one more pull request of the issue and leaves it open.
func secondPullRequest(t *testing.T, r *ownerStepsRig, name string) {
	t.Helper()
	number := r.number + 1
	r.github.open(claim.IssueBranch(r.key), number)
	event := livePullRequestEvent{action: "opened", number: number, issue: r.key, head: stepRecordsHead, base: "main", title: r.key + ": a later change", updated: time.Now().UTC()}
	r.waitProcessed(r.publishPullRequest(event, fmt.Sprintf("pr-%d-opened", number)))
	var state string
	held := testwait.Holds(30*time.Second, 200*time.Millisecond, func() bool {
		return r.st.Pool().QueryRow(context.Background(), `select state from pull_requests where issue = $1 and number = $2`, r.key, number).Scan(&state) == nil
	})
	fmt.Printf("OLD %s SECOND PULL REQUEST #%d held by the old daemon %t as %q; the issue stands in %s\n", name, number, held, state, r.d.state().Issues[r.key].Phase)
	if !held || r.d.state().Issues[r.key].Phase != phase.Verifying {
		t.Fatalf("the second pull request is held %t and %s stands in %s, want it held and the issue in verifying", held, r.key, r.d.state().Issues[r.key].Phase)
	}
}

// leaveChild gives the root one child with an architect and a first worker of its own; both end their turn.
func leaveChild(t *testing.T, r *ownerStepsRig, name string) (*stepClaimant, string) {
	t.Helper()
	r.runStep("implementer", answerPass, phase.Testing)
	tester := r.worker(claim.RoleTester)
	tester.take()
	tester.endTurn()
	child := r.childInBacklog()
	if status, body := r.d.request(http.MethodPost, "/legion/v1/waves/release",
		api.WaveReleaseRequest{GrantID: r.worker(claim.RoleArchitect).grant(), Issues: []string{child}}, false); status != http.StatusOK {
		t.Fatalf("release_children of %s = %d %s", child, status, body)
	}
	r.waitPhaseOf(child, phase.Implementing, phase.Planning)
	first := claim.RoleImplementer
	if r.d.state().Issues[child].Phase == phase.Planning {
		first = claim.RolePlanner
	}
	worker := r.workerOf(child, first)
	worker.take()
	worker.endTurn()
	architect := r.workerOf(child, claim.RoleArchitect)
	fmt.Printf("OLD %s the child %s stands in %s with its %s and its own architect %s\n", name, child, r.d.state().Issues[child].Phase, first, architect.token)
	return architect, child
}
