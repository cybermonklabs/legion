package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestFlowMembershipThroughRunPaths(t *testing.T) {
	t.Parallel()
	replayFlowMembership(t, false)
}

func TestFlowCountsMatchReferenceQuery(t *testing.T) {
	t.Parallel()
	replayFlowMembership(t, true)
}

const flowOtherRepo = "acme/tools"

func replayFlowMembership(t *testing.T, reference bool) {
	t.Helper()
	url := workflowNATS(t)
	clock := newWaveClock()
	fixture := loadFlowEnvelopes(t)
	p := newFlowLive(t, url, "FP", "", clock)
	p.limits, p.reference = true, reference
	p.seedFlowRepository("FP-77", flowOtherRepo)
	p.setFlowHolds(false)
	initial := make([]int64, 0, 6)
	for _, number := range []int{1, 2, 3, 4, 5, 6} {
		p.move(number, "todo", 2)
		key := fmt.Sprintf("FP-%d", number)
		p.waitSlot(key)
		initial = append(initial, p.runID(key))
		p.publishPull(fixture, fmt.Sprintf("pr-%d-opened", number), true)
		p.publishPull(fixture, fmt.Sprintf("pr-%d-closed", number), true)
		p.move(number, "done", 20)
		p.waitStatus(key, "done")
	}
	p.wantInFlight("completed setup runs")
	p.wantDelivered("completed setup runs", initial...)
	p.setFlowHolds(true)
	clock.advance(time.Minute)
	for _, number := range []int{11, 12, 13, 14} {
		p.move(number, "todo", 2)
	}
	for _, number := range []int{11, 12, 13, 14} {
		p.waitSlot(fmt.Sprintf("FP-%d", number))
	}
	r11, r12, r13, r14 := p.runID("FP-11"), p.runID("FP-12"), p.runID("FP-13"), p.runID("FP-14")
	p.wantInFlight("admission", r11, r12, r13, r14)
	p.wantDelivered("admission", initial...)

	q := newFlowLive(t, url, "FQ", p.cfg.PostgresDSN, clock)
	q.move(1, "todo", 2)
	q.waitSlot("FQ-1")
	q.wantInFlight("other project's admission", q.runID("FQ-1"))
	p.wantInFlight("other project's admission", r11, r12, r13, r14)
	p.wantDelivered("other project's admission", initial...)
	q.d.stop()

	p.seedPhase("FP-11", phase.Implementing)
	p.board.place("FP-99", "in_progress", "", false)
	p.move(11, "in_progress", 10, "FP-99")
	testwait.Eventually(t, "FP-11 waits on FP-99 with no slot", func() bool {
		state := p.state()
		waits, listed := blockedOn(state, "FP-11")
		return listed && slices.Equal(waits, []string{"FP-99"}) && !holdsSlot(state, "FP-11")
	})
	p.wantInFlight("slot released for a wait", r11, r12, r13, r14)
	p.wantDelivered("slot released for a wait", initial...)
	p.move(11, "in_progress", 11)
	p.waitSlot("FP-11")
	p.wantInFlight("slot returned after a wait", r11, r12, r13, r14)
	p.wantDelivered("slot returned after a wait", initial...)

	p.publishPull(fixture, "pr-11-opened", true)
	p.publishPull(fixture, "pr-12-opened", true)

	p.d.stop()
	bootCount := func() (int, error) {
		var count int
		err := p.st.Pool().QueryRow(t.Context(), `select count(*) from processed_events where source='daemon' and event_id like $1`,
			"boot:"+p.cfg.Project+":%").Scan(&count)
		return count, err
	}
	before, err := bootCount()
	if err != nil || before < 1 {
		t.Fatalf("first boot: found %d committed boot facts (%v), want at least one", before, err)
	}
	rebindHeldPorts(t, &p.cfg)
	p.boot()
	testwait.Until(t, "the second boot fact to commit", func() (int, bool) {
		count, err := bootCount()
		if err != nil {
			t.Fatal(err)
		}
		return count, count > before
	})
	p.wantInFlight("reboot", r11, r12, r13, r14)
	p.wantDelivered("reboot", initial...)

	p.publishPull(fixture, "pr-12-closed", true)
	replacementOpened := p.receivePull(fixture, "pr-112-opened")
	p.wantInFlight("unmerged close and replacement", r11, r12, r13, r14)
	p.wantDelivered("unmerged close and replacement", initial...)

	first := clock.Now()
	p.publishPull(fixture, "pr-11-closed", true)
	withEleven := append(slices.Clone(initial), r11)
	p.wantInFlight("delivery while still running", r11, r12, r13, r14)
	p.wantDelivered("delivery while still running", withEleven...)
	p.move(11, "done", 20)
	p.waitStatus("FP-11", "done")
	p.wantInFlight("done after delivery", r12, r13, r14)
	p.wantDelivered("done after delivery", withEleven...)

	p.move(13, "backlog", 20)
	p.waitStatus("FP-13", "backlog")
	p.wantInFlight("backlog", r12, r14)
	p.wantDelivered("backlog", withEleven...)
	p.publishPull(fixture, "pr-42-opened", false)
	unrelatedApplied := p.receivePull(fixture, "pr-42-closed")
	p.wantInFlight("unrelated pull request", r12, r14)
	p.wantDelivered("unrelated pull request", withEleven...)
	p.requirePullOutcome("pr-42-closed", unrelatedApplied, false)
	forkApplied := p.receivePull(fixture, "pr-14-closed")
	p.wantInFlight("fork merge", r12, r14)
	p.wantDelivered("fork merge", withEleven...)
	p.requirePullOutcome("pr-14-closed", forkApplied, false)

	clock.advance(time.Minute)
	replacementMerged := p.receivePull(fixture, "pr-112-closed")
	p.move(12, "done", 20)
	p.waitStatus("FP-12", "done")
	withReplacement := append(slices.Clone(withEleven), r12)
	p.wantInFlight("the replacement's merge and done", r14)
	p.wantDelivered("the replacement's merge and done", withReplacement...)
	p.requirePullOutcome("pr-112-opened", replacementOpened, true)
	p.requirePullOutcome("pr-112-closed", replacementMerged, true)

	p.move(11, "todo", 30)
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
	clock     supervise.Clock
	ticks     chan time.Time
	limits    bool
	reference bool
	logs      *syncBuffer
}

type flowEnvelope struct {
	Topic     string `json:"topic"`
	DedupeKey string `json:"dedupe_key"`
}

func loadFlowEnvelopes(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile("testdata/flow-membership.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Name     string          `json:"name"`
		Envelope json.RawMessage `json:"envelope"`
	}
	if err := json.Unmarshal(data, &rows); err != nil {
		t.Fatal(err)
	}
	fixture := make(map[string]json.RawMessage, len(rows))
	for _, row := range rows {
		if _, duplicate := fixture[row.Name]; duplicate {
			t.Fatalf("duplicate GitHub envelope %q", row.Name)
		}
		fixture[row.Name] = row.Envelope
	}
	return fixture
}

func (r *flowLive) publishPull(fixture map[string]json.RawMessage, name string, applied bool) {
	r.t.Helper()
	r.requirePullOutcome(name, r.receivePull(fixture, name), applied)
}

func (r *flowLive) receivePull(fixture map[string]json.RawMessage, name string) bool {
	r.t.Helper()
	ctx := r.t.Context()
	var envelope flowEnvelope
	if err := json.Unmarshal(fixture[name], &envelope); err != nil {
		r.t.Fatalf("read GitHub envelope %s: %v", name, err)
	}
	ack, err := r.js.Publish(ctx, envelope.Topic, fixture[name])
	if err != nil {
		r.t.Fatalf("publish GitHub envelope %s: %v", name, err)
	}
	consumer, err := r.js.Consumer(ctx, ack.Stream, "legion-go-"+r.cfg.Project+"-github")
	if err != nil {
		r.t.Fatal(err)
	}
	testwait.Eventually(r.t, "GitHub consumer acknowledges "+name, func() bool {
		info, err := consumer.Info(ctx)
		return err == nil && info.AckFloor.Stream >= ack.Sequence
	})
	var got bool
	if err := r.st.Pool().QueryRow(ctx, `select exists (select 1 from processed_events where source='github' and event_id=$1)`,
		envelope.DedupeKey).Scan(&got); err != nil {
		r.t.Fatalf("read whether %s applied a workflow fact: %v", name, err)
	}
	return got
}

func (r *flowLive) requirePullOutcome(name string, got, applied bool) {
	r.t.Helper()
	if got != applied {
		r.t.Fatalf("%s applies a workflow fact: got %v, want %v", name, got, applied)
	}
}

func newFlowLive(t *testing.T, natsURL, project, dsn string, clock *waveClock) *flowLive {
	t.Helper()
	cfg := workflowConfig(t, natsURL)
	cfg.Project = project
	cfg.Projects = map[string]config.Project{project: {}}
	cfg.Projects[project] = config.Project{FlowTargetHours: map[string]*big.Rat{liveRepo: big.NewRat(171, 2)}}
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
	if r.ticks != nil {
		o.controllerTicks = r.ticks
	}
	log := r.log()
	if r.logs != nil {
		log = slog.New(slog.NewJSONHandler(r.logs, nil))
	}
	r.d = startDaemonLogging(r.t, r.cfg, o, log)
}

func (r *flowLive) move(n int, status string, seq int64, blockers ...string) {
	r.t.Helper()
	key := fmt.Sprintf("%s-%d", r.cfg.Project, n)
	r.board.place(key, status, "", true)
	r.board.sequence(key, "U", seq)
	if blockers == nil {
		blockers = []string{}
	}
	r.board.block(key, blockers)
	at := r.clock.Now().UTC().Format(time.RFC3339Nano)
	r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", map[string]any{
		"issue_key": key, "project": r.cfg.Project, "seq": seq, "type": "issue.updated",
		"actor": map[string]string{"kind": "user", "id": "human"}, "notify": true, "created_at": at,
		"payload": map[string]any{
			"key": key, "title": key, "number": n, "project": r.cfg.Project, "ancestors": []string{},
			"status": status, "changed": []string{"status", "labels", "blocked_by"}, "rank": "U", "labels": liveDispatchLabels(true),
			"claim": nil, "blocked_by": blockers, "last_seq": seq, "resolved_repo": liveRepo,
			"created_at": at, "updated_at": at, "resolved_priority": nil, "priority_from": nil,
		},
	})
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
	flow := r.state().Admission.Flow
	if flow == nil {
		r.t.Fatalf("%s: state gave no flow reading", step)
	}
	now := r.clock.Now()
	_, delivered := flowLiveSets(flow, liveRepo, now)
	r.wantRuns(step, "delivered", want, delivered)
	if !r.limits {
		return
	}
	wantLimit := max(1, len(want)*171/48)
	seenA, seenB := false, false
	for _, reading := range flow.Repositories {
		switch reading.Repo {
		case liveRepo:
			seenA = true
			if reading.Limit == nil || *reading.Limit != fmt.Sprint(wantLimit) {
				r.t.Fatalf("%s: flow limit for %s got %+v, want %d after verifying membership", step, liveRepo, reading, wantLimit)
			}
		case flowOtherRepo:
			seenB = true
			if reading.Limit != nil || reading.TargetHours != nil {
				r.t.Fatalf("%s: flow limit for %s got %+v, want off", step, flowOtherRepo, reading)
			}
		}
	}
	if !seenA || !seenB {
		r.t.Fatalf("%s: got repositories %+v, want readings for %s and %s", step, flow.Repositories, liveRepo, flowOtherRepo)
	}
	if r.reference {
		r.compareFlowReference(step, flow, now, liveRepo, new("85.5"))
		r.compareFlowReference(step, flow, now, flowOtherRepo, nil)
	}
}

func (r *flowLive) wantInFlight(step string, want ...int64) {
	r.t.Helper()
	flow := r.state().Admission.Flow
	if flow == nil {
		r.t.Fatalf("%s: state gave no flow reading", step)
	}
	inFlight, _ := flowLiveSets(flow, liveRepo, r.clock.Now())
	r.wantRuns(step, "in flight", want, inFlight)
}

func (r *flowLive) wantRuns(step, what string, want, got []int64) {
	r.t.Helper()
	slices.Sort(want)
	if !slices.Equal(got, want) {
		r.t.Fatalf("%s: %s run identities: got %v, want %v", step, what, got, want)
	}
}

func (r *flowLive) setFlowHolds(holds bool) {
	r.t.Helper()
	status, body := r.d.request(http.MethodPost, api.OperatorFlowHoldsRoute,
		api.OperatorFlowHoldsRequest{Holds: &holds, Reason: "exercise the project's live switch"}, true)
	if status != http.StatusOK {
		r.t.Fatalf("change flow holds to %t: got HTTP %d %s, want 200", holds, status, body)
	}
	flow := r.state().Admission.Flow
	if flow == nil || flow.Holds != holds {
		r.t.Fatalf("after change: got %+v, want holds=%t", flow, holds)
	}
}

func (r *flowLive) seedFlowRepository(key, repo string) {
	r.t.Helper()
	if err := store.Transact(pg.InClass(r.t.Context(), pg.ClassFacts), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		return recordtest.WriteIssue(ctx, tx, r.records, record.Issue{Key: key, Tree: key, Title: key, Project: r.cfg.Project,
			Repo: repo, GitHubRepo: repo, DefaultBranch: "main", Phase: phase.Admitted, Generation: 1,
			Status: "todo", DispatchStatus: "todo"})
	}); err != nil {
		r.t.Fatal(err)
	}
}
