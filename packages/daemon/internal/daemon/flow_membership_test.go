package daemon

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestFlowMembershipThroughRunPaths(t *testing.T) {
	t.Parallel()
	url := workflowNATS(t)
	clock := newWaveClock()
	p := newFlowLive(t, url, "FP", "", clock)
	initial := make([]int64, 0, 6)
	for _, number := range []int{1, 2, 3, 4, 5, 6} {
		p.move(number, "todo")
		key := fmt.Sprintf("FP-%d", number)
		p.waitSlot(key)
		initial = append(initial, p.runID(key))
		p.seedPhase(key, phase.Implementing)
		p.pull(number, number, record.PullRequestOpen)
		p.merge(number, number)
		p.move(number, "done")
		p.waitStatus(key, "done")
	}
	p.wantInFlight("completed setup runs")
	p.wantDelivered("completed setup runs", initial...)
	clock.advance(time.Minute)
	for _, number := range []int{11, 12, 13, 14} {
		p.move(number, "todo")
	}
	for _, number := range []int{11, 12, 13, 14} {
		p.waitSlot(fmt.Sprintf("FP-%d", number))
	}
	r11, r12, r13, r14 := p.runID("FP-11"), p.runID("FP-12"), p.runID("FP-13"), p.runID("FP-14")
	p.wantInFlight("admission", r11, r12, r13, r14)
	p.wantDelivered("admission", initial...)

	q := newFlowLive(t, url, "FQ", p.cfg.PostgresDSN, clock)
	q.move(1, "todo")
	q.waitSlot("FQ-1")
	q.wantInFlight("other project's admission", q.runID("FQ-1"))
	p.wantInFlight("other project's admission", r11, r12, r13, r14)
	p.wantDelivered("other project's admission", initial...)
	q.d.stop()

	p.seedPhase("FP-11", phase.Implementing)
	p.board.place("FP-99", "in_progress", "", false)
	p.move(11, "in_progress", "FP-99")
	routes, asks := p.board.countedRoutes(), p.board.rankAskCount()
	reads, failed := 0, 0
	seen := map[string]int{}
	began := time.Now()
	held := testwait.Holds(60*time.Second, 50*time.Millisecond, func() bool {
		reads++
		state, err := p.d.readSettledState(5 * time.Second)
		if err != nil {
			failed++
			return false
		}
		waits, listed := blockedOn(state, "FP-11")
		holds := holdsSlot(state, "FP-11")
		seen[fmt.Sprintf("listed=%t blockedBy=%v slot=%t waiting=%t active=%t", listed, waits, holds,
			slices.Contains(state.Admission.Waiting, "FP-11"), slices.Contains(state.Admission.Active, "FP-11"))]++
		return listed && slices.Equal(waits, []string{"FP-99"}) && !holds
	})
	p.reportWait(began, routes, asks, reads, failed, seen)
	if !held {
		t.Fatalf("diag: FP-11 did not wait on FP-99 with no slot within 60s")
	}
	p.wantInFlight("slot released for a wait", r11, r12, r13, r14)
	p.wantDelivered("slot released for a wait", initial...)
	p.move(11, "in_progress")
	p.waitSlot("FP-11")
	p.wantInFlight("slot returned after a wait", r11, r12, r13, r14)
	p.wantDelivered("slot returned after a wait", initial...)

	p.pull(11, 11, record.PullRequestOpen)
	p.pull(12, 12, record.PullRequestOpen)

	p.d.stop()
	rebindHeldPorts(t, &p.cfg)
	p.boot()
	p.wantInFlight("reboot", r11, r12, r13, r14)
	p.wantDelivered("reboot", initial...)

	p.pull(12, 12, record.PullRequestClosed)
	p.pull(12, 112, record.PullRequestOpen)
	p.wantInFlight("unmerged close and replacement", r11, r12, r13, r14)
	p.wantDelivered("unmerged close and replacement", initial...)

	first := clock.Now()
	p.merge(11, 11)
	withEleven := append(slices.Clone(initial), r11)
	p.wantInFlight("delivery while still running", r11, r12, r13, r14)
	p.wantDelivered("delivery while still running", withEleven...)
	p.move(11, "done")
	p.waitStatus("FP-11", "done")
	p.wantInFlight("done after delivery", r12, r13, r14)
	p.wantDelivered("done after delivery", withEleven...)

	p.move(13, "backlog")
	p.waitStatus("FP-13", "backlog")
	p.wantInFlight("backlog", r12, r14)
	p.wantDelivered("backlog", withEleven...)
	// Main published an unrelated merge (#42 on unrelated-work) and a merge from a fork's
	// legion/FP-14 here, and proved the GitHub consumer applied neither. The all-tree deleted that
	// consumer, its pull request facts and the engine handlers that judged them (4e533335), and
	// nothing else records a pull request, so no step of this run is left to refuse them.

	clock.advance(time.Minute)
	p.seedPhase("FP-12", phase.Implementing)
	p.merge(12, 112)
	p.move(12, "done")
	p.waitStatus("FP-12", "done")
	withReplacement := append(slices.Clone(withEleven), r12)
	p.wantInFlight("the replacement's merge and done", r14)
	p.wantDelivered("the replacement's merge and done", withReplacement...)

	p.move(11, "todo")
	p.waitSlot("FP-11")
	r11b := p.runID("FP-11")
	if r11b == r11 {
		t.Fatalf("reopen of FP-11: got run %d, want a different identity", r11b)
	}
	p.wantInFlight("reopen", r14, r11b)
	p.wantDelivered("reopen", withReplacement...)

	clock.advanceTo(first.Add(24 * time.Hour))
	p.wantInFlight("age-out", r14, r11b)
	p.wantDelivered("age-out", r12)
}

type flowLive struct {
	liveProof
	clock *waveClock
}

// pull records pull request number of issue n in state where the all-tree reads a pull request: its
// pull_requests row. Main's daemon wrote the row from GitHub's pull request event. The all-tree
// deleted that consumer and its engine handlers (4e533335), and nothing else writes the row, so the
// test writes it in the seed's exclusive transaction (seedTransact).
func (r *flowLive) pull(n, number int, state record.PullRequestState) {
	r.t.Helper()
	if err := seedTransact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPullRequest(ctx, tx, r.pullRow(n, number, state))
	}); err != nil {
		r.t.Fatalf("record pull request #%d of %s-%d as %s: %v", number, r.cfg.Project, n, state, err)
	}
}

// pullRow is the row of pull request number on issue n's branch. A merge is dated on the later of
// the test's clock and the wall clock: the workflow attributes a merge to the run only when it is
// not dated before the run's start, and either clock may have stamped that start.
func (r *flowLive) pullRow(n, number int, state record.PullRequestState) record.PullRequest {
	key := fmt.Sprintf("%s-%d", r.cfg.Project, n)
	pr := record.PullRequest{State: state, Issue: key, Repo: liveRepo, Number: number, Branch: claim.IssueBranch(key),
		HeadSHA: fmt.Sprintf("%040x", number), Base: "main", Failing: []string{}}
	if state == record.PullRequestMerged {
		pr.MergeSHA, pr.MergedAt = fmt.Sprintf("%040x", 1000+number), r.clock.Now()
		if now := time.Now().UTC(); now.After(pr.MergedAt) {
			pr.MergedAt = now
		}
	}
	return pr
}

// merge records pull request number of issue n merged and applies the merge through the door the
// all-tree keeps for one: workflow.Engine.TakeMerge, which carries the workflow core's take_merge
// effect and records the run's delivery. Both writes share one transaction, and the engine reads
// the test's clock, so the delivery is stamped on it as the daemon's own engine would stamp it.
func (r *flowLive) merge(n, number int) {
	r.t.Helper()
	cfg := engineConfig(r.cfg, "", nil)
	cfg.Clock = r.clock.Now
	engine := workflow.New(r.records, cfg, quietLogger(), workflowtest.Core)
	key := fmt.Sprintf("%s-%d", r.cfg.Project, n)
	if err := seedTransact(engine.OpenFact(r.t.Context()), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPullRequest(ctx, tx, r.pullRow(n, number, record.PullRequestMerged)); err != nil {
			return err
		}
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v", key, err)
		}
		stored, err := r.records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		task, _ := stored.MergingTask()
		return engine.TakeMerge(ctx, tx, *issue, task, liveRepo, number, true)
	}); err != nil {
		r.t.Fatalf("take the merge of pull request #%d for %s: %v", number, key, err)
	}
}

func newFlowLive(t *testing.T, natsURL, project, dsn string, clock *waveClock) *flowLive {
	t.Helper()
	cfg := workflowConfig(t, natsURL)
	cfg.Project = project
	cfg.Projects = map[string]config.Project{project: {}}
	if dsn != "" {
		cfg.PostgresDSN = dsn
	}
	r := &flowLive{liveProof: newLiveProofWithConfig(t, cfg, false, true), clock: clock}
	if project == "FQ" {
		r.board.numbered = liveEventIDs + 1000
	}
	r.boot()
	return r
}

func (r *flowLive) boot() {
	r.t.Helper()
	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(r.t)
	o.clock = r.clock
	r.d = startDaemonLogging(r.t, r.cfg, o, r.log())
}

func (r *flowLive) move(n int, status string, blockers ...string) {
	r.t.Helper()
	key := fmt.Sprintf("%s-%d", r.cfg.Project, n)
	moved := r.board.statusOf(key) != status
	r.board.place(key, status, "", true)
	if !r.board.feeds(key) {
		r.board.feed(key, 0)
	}
	if blockers == nil {
		blockers = []string{}
	}
	r.board.block(key, blockers)
	at := r.clock.Now().UTC().Format(time.RFC3339Nano)
	kind := "issue.updated"
	if moved && status == record.DoneStatus {
		kind = "issue.closed"
	}
	actor := map[string]string{"kind": "user", "id": "human"}
	_, stored, eventID := r.board.storeIssueUpdateNext(key, 0, nil, func(seq int64, _ map[string]any) map[string]any {
		payload := map[string]any{
			"key": key, "title": key, "number": n, "project": r.cfg.Project, "ancestors": []string{},
			"status": status, "changed": []string{"status", "labels", "blocked_by"}, "rank": "U", "labels": liveDispatchLabels(true),
			"claim": nil, "blocked_by": blockers, "last_seq": seq, "resolved_repo": liveRepo,
			"created_at": at, "updated_at": at, "resolved_priority": nil, "priority_from": nil,
		}
		if kind == "issue.closed" {
			payload["closed_at"] = at
			payload["close"] = map[string]any{"disposition": "ordinary", "request_id": nil, "actor": actor}
		}
		return map[string]any{
			"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": kind,
			"actor": actor, "notify": true, "created_at": at, "payload": payload,
		}
	})
	r.publishEnvelope("notifications.dispatch.issue."+key+"."+kind, "dispatch", eventID, string(stored))
}

func (r *flowLive) reportWait(began time.Time, before map[string]int, asks, reads, failed int, seen map[string]int) {
	r.t.Helper()
	r.t.Logf("diag: the wait read the state %d times in %s; %d reads met only 503s for 5s", reads, time.Since(began), failed)
	for _, reading := range slices.Sorted(maps.Keys(seen)) {
		r.t.Logf("diag: state reading %s: %d", reading, seen[reading])
	}
	after := r.board.countedRoutes()
	for _, route := range slices.Sorted(maps.Keys(after)) {
		if n := after[route] - before[route]; n > 0 {
			r.t.Logf("diag: Dispatch route in the wait %s: %d", route, n)
		}
		if strings.Contains(route, "/plans") || strings.Contains(route, "FP-11/workflow") {
			r.t.Logf("diag: Dispatch route over the whole test %s: %d", route, after[route])
		}
	}
	made := r.board.rankAsksSince(asks)
	r.t.Logf("diag: %d rank asks in the wait", len(made))
	tally := map[string]int{}
	for _, ask := range made {
		tally[ask]++
	}
	for _, ask := range slices.Sorted(maps.Keys(tally)) {
		r.t.Logf("diag: rank ask %s: %d", ask, tally[ask])
	}
	for i, ask := range made[:min(len(made), 12)] {
		r.t.Logf("diag: rank ask %d in order: %s", i+1, ask)
	}
	r.t.Logf("diag: Dispatch's workflow answer of FP-11: %s", r.board.workflowAnswer("FP-11"))
	r.t.Logf("diag: Dispatch's workflow answer of FP-99: %s", r.board.workflowAnswer("FP-99"))
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
	r.t.Logf("diag: the state at the wait's end = %d; body %s", status, body)
}

func (r *flowLive) seedPhase(key string, at phase.Phase) {
	r.t.Helper()
	if err := store.Transact(pg.InClass(r.t.Context(), pg.ClassFacts), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		issue, err := r.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s before seeding its phase: %v", key, err)
		}
		if _, err := seedIssueAt(ctx, tx, r.records, *issue, at); err != nil {
			return err
		}
		return r.records.PutGate(ctx, tx, record.DesignGate{Issue: key, ArtifactID: "spec-" + key,
			Step: record.DesignStepSpec, LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	}); err != nil {
		r.t.Fatal(err)
	}
	r.board.approve("spec-"+key, 1, 1)
}

func (r *flowLive) state() api.State {
	r.t.Helper()
	return r.d.state()
}

func (r *flowLive) stateOf(key string) api.Issue {
	r.t.Helper()
	return r.state().Issues[key]
}

func (r *flowLive) waitStatus(key, status string) {
	r.t.Helper()
	testwait.Eventually(r.t, key+" reaches status "+status, func() bool {
		return r.stateOf(key).Status == status
	})
}

func (r *flowLive) waitSlot(key string) {
	r.t.Helper()
	testwait.Eventually(r.t, key+" holds an admission slot", func() bool {
		return holdsSlot(r.state(), key)
	})
}

func (r *flowLive) runID(key string) int64 {
	r.t.Helper()
	var id int64
	if err := r.st.Pool().QueryRow(r.t.Context(), `select id from flow_runs where project=$1 and issue=$2 and ended_at is null`, r.cfg.Project, key).Scan(&id); err != nil {
		r.t.Fatalf("open run identity of %s: got no row (%v), want a durable identity", key, err)
	}
	return id
}

func (r *flowLive) wantDelivered(step string, want ...int64) {
	r.t.Helper()
	now := r.clock.Now()
	r.wantRuns(step, "delivered", want, `select id from flow_runs where project=$1 and delivery_repo=$2
		and delivered_at > $3 and delivered_at <= $4 order by id`, r.cfg.Project, liveRepo, now.Add(-24*time.Hour), now)
}

func (r *flowLive) wantInFlight(step string, want ...int64) {
	r.t.Helper()
	r.wantRuns(step, "in-flight", want, `select r.id from flow_runs r join issues i on i.key=r.issue and i.project=r.project
		where r.project=$1 and i.repo=$2 and r.ended_at is null order by r.id`, r.cfg.Project, liveRepo)
}

func (r *flowLive) wantRuns(step, what string, want []int64, sql string, args ...any) {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), sql, args...)
	if err != nil {
		r.t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatal(err)
	}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		r.t.Fatalf("%s: %s run identities: got %v, want %v", step, what, got, want)
	}
}
