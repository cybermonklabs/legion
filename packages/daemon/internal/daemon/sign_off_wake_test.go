package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const signOffReason = "sign-off"

func newSignOffWakeRig(t *testing.T) *priorityWakeRig {
	t.Helper()
	r := newPriorityWakeRig(t)
	r.rt.fake().InPod = true
	return r
}

func (r *priorityWakeRig) rootIn(at phase.Phase) string {
	r.t.Helper()
	r.issue++
	key := fmt.Sprintf("LEGION-%d", r.issue)
	putOutboxIssue(r.t, r.pool, r.records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: at,
		Generation: 1, Status: workflow.PhaseStatus(at), Rank: "U"})
	if _, err := r.st.OpenTreeLifecycle(r.t.Context(), "legion", key, "workflow"); err != nil {
		r.t.Fatal(err)
	}
	return key
}

func (r *priorityWakeRig) engine() *workflow.Engine {
	r.t.Helper()
	tables, err := r.st.PodRecordsOf("LEGION")
	if err != nil {
		r.t.Fatal(err)
	}
	return workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Pods: tables,
		ReviewAppLogin: reviewReadApp, Clock: r.clock.Now}, quietLogger(), workflowtest.Core)
}

func (r *priorityWakeRig) queuedStarts(issue string, role claim.Role) []record.OutboxRow {
	r.t.Helper()
	rows, err := r.pool.Query(r.t.Context(), `select id, kind, issue, payload, created_at, next_at from outbox
		where kind = 'supervise' and issue = $1 and payload->>'op' = 'start' and payload->>'role' = $2 order by id`,
		issue, string(role))
	if err != nil {
		r.t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	starts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
		var out record.OutboxRow
		return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload, &out.CreatedAt, &out.NextAt)
	})
	if err != nil {
		r.t.Fatalf("read the starts of %s's %s: %v", issue, role, err)
	}
	return starts
}

func (r *priorityWakeRig) runQueuedStart(issue string, role claim.Role, at phase.Phase) claim.Token {
	r.t.Helper()
	starts := r.queuedStarts(issue, role)
	if len(starts) != 1 {
		r.t.Fatalf("the outbox holds %d starts of %s's %s, want the one the workflow queued", len(starts), issue, role)
	}
	row := starts[0]
	decoded, err := record.DecodeOutboxPayload(row)
	if err != nil {
		r.t.Fatalf("decode the start of %s's %s: %v", issue, role, err)
	}
	if start, ok := decoded.(record.SuperviseRequest); !ok || start.Phase != at {
		r.t.Fatalf("the outbox holds %+v for %s's %s, want the start of its phase %s", decoded, issue, role, at)
	}
	if err := r.runner.execute(r.t.Context(), row); err != nil {
		r.t.Fatalf("execute row %d, the start of %s's %s: %v", row.ID, issue, role, err)
	}
	return mustClaimToken(r.t, issue, role)
}

func (r *priorityWakeRig) phaseStart(role claim.Role, at phase.Phase) claim.Token {
	r.t.Helper()
	key := r.rootIn(at)
	holdSlot(r.t, r.pool, key)
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return workflow.StartOrOwe(ctx, tx, r.records, key, record.SuperviseRequest{Op: "start", Tree: key, Role: role,
			Task: fmt.Sprintf("Work the %s phase of %s.", at, key), Phase: at, Generation: 1}, r.clock.Now())
	}); err != nil {
		r.t.Fatalf("queue the start of %s's %s: %v", key, role, err)
	}
	return r.runQueuedStart(key, role, at)
}

func (r *priorityWakeRig) wantPhase(issue string, want phase.Phase, what string) {
	r.t.Helper()
	if got := readIssue(r.t, r.pool, issue); got == nil || got.Phase != want {
		r.t.Fatalf("after %s the record holds %s as %+v, want it in %s", what, issue, got, want)
	}
}

func (r *priorityWakeRig) signedOffIntoMerging() string {
	r.t.Helper()
	key := r.rootIn(phase.Accepting)
	r.signOffIntoMerging(key)
	return key
}

func (r *priorityWakeRig) signOffIntoMerging(key string) {
	r.t.Helper()
	owner := mustClaimToken(r.t, key, claim.RoleArchitect)
	seedAcceptanceRun(r.t, r.pool, key, "default", 1, owner, record.RunOpen, r.clock.Now())
	engine := r.engine()
	r.signOff(key, engine)
	r.wantPhase(key, phase.Retro, "the owner's sign-off")
	r.completeRetro(key, "sha-"+key, engine)
	r.wantPhase(key, phase.Merging, "the retro's completion")
}

func (r *priorityWakeRig) signOff(key string, engine *workflow.Engine) {
	r.t.Helper()
	var entry record.StepEntry
	if err := store.Transact(r.t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		entry, err = openStepNow(ctx, tx, r.records, key)
		return err
	}); err != nil {
		r.t.Fatalf("read the run of %s's acceptance: %v", key, err)
	}
	applyFact(r.t, r.pool, "api", "sign-off-"+key, intake.SignOff{Issue: key, By: mustClaimToken(r.t, key, claim.RoleArchitect),
		Generation: 1, Entry: entry}, engine)
}

func (r *priorityWakeRig) completeRetro(key, commit string, engine *workflow.Engine) {
	r.t.Helper()
	applyCompletion(r.t, r.pool, "retro-"+key, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleImplementer,
		Claim: mustClaimToken(r.t, key, claim.RoleImplementer), Summary: "retro done", Commit: commit}, engine)
}

func (r *priorityWakeRig) mergerAfterSignOff() claim.Token {
	r.t.Helper()
	return r.runQueuedStart(r.signedOffIntoMerging(), claim.RoleMerger, phase.Merging)
}

func (r *priorityWakeRig) retiredMerger(key string) claim.Token {
	r.t.Helper()
	token := mustClaimToken(r.t, key, claim.RoleMerger)
	c := liveClaim(r.issue, token, r.sup.deps.PluginContract)
	c.Token, c.Project, c.Tree, c.Issue, c.Role = token, "legion", key, key, claim.RoleMerger
	c.State, c.ServingGeneration, c.Locator = supervise.StateQueued, 1, nil
	m, created, err := createPinnedForTest(r.t, r.sup, r.t.Context(), c)
	if err != nil {
		r.t.Fatalf("record the retired merger of %s: %v", key, err)
	}
	if got := m.Claim(); !created || got.Token != token || got.State != supervise.StateQueued {
		r.t.Fatalf("the supervisor holds %s as %s (created %t), want the retired merger %s", got.Token, got.State, created, token)
	}
	return token
}

func (r *priorityWakeRig) displacedRelaunches(n int) []claim.Token {
	r.t.Helper()
	tokens := make([]claim.Token, 0, n)
	for range n {
		c := r.seed(supervise.StateWorking)
		r.observe(c, true)
		tokens = append(tokens, c.Token)
	}
	return tokens
}

func (r *priorityWakeRig) wantWaitingInThePacing(token claim.Token) {
	r.t.Helper()
	m, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("the rig supervises no claim %s", token)
	}
	if view := m.View(); view.WakeWaiting == nil || len(r.rt.launches()) != 0 {
		r.t.Fatalf("%s is %s waiting %+v with launches %v, want its launch waiting in the pacing and nothing launched",
			token, view.State, view.WakeWaiting, r.rt.launches())
	}
}

func (r *priorityWakeRig) wantHeldByThePause(token claim.Token) {
	r.t.Helper()
	m, ok := r.sup.Machine(token)
	if !ok {
		r.t.Fatalf("the rig supervises no claim %s", token)
	}
	if view := m.View(); view.State != supervise.StateLaunching || view.Locator != nil || view.WakeWaiting != nil || len(r.rt.launches()) != 0 {
		r.t.Fatalf("%s is %s recording %+v waiting %+v with launches %v, want its launch held by the pause's gate and nothing launched",
			token, view.State, view.Locator, view.WakeWaiting, r.rt.launches())
	}
}

func (r *priorityWakeRig) wantWakeReason(token claim.Token, queue, reason string) {
	r.t.Helper()
	line, ok := wakeLineOf(r.t, r.logged, token)
	if !ok {
		r.t.Errorf("%s wrote no wake line", token)
		return
	}
	got, named := line["reason"]
	if line["queue"] != queue || (reason == "" && named) || (reason != "" && got != reason) {
		r.t.Errorf("the launch of %s wrote %v; want the queue %q with the reason %q (none for \"\")", token, line, queue, reason)
	}
}

func (r *priorityWakeRig) pausable() *projectPause {
	r.t.Helper()
	cfg := config.Config{Project: "LEGION", WorkerWakesPerMinute: testWakeRate, WorkerWakeBurst: testWakeBurst}
	w := &workflowRuntime{pool: r.pool, records: r.records, handlers: []intake.Handler{r.engine()}, log: quietLogger()}
	pauses, err := newProjectPause(cfg, r.st, w, r.clock, quietLogger(), nil)
	if err != nil {
		r.t.Fatalf("build the project's pause: %v", err)
	}
	r.sup.deps.Paused = pauses.service.Paused
	pauses.supervisor = r.sup
	return pauses
}

func (r *priorityWakeRig) drainEveryMachine(what string) {
	r.t.Helper()
	for _, m := range r.sup.supervised() {
		token := m.Published().Token
		done := make(chan struct{})
		r.sup.drained(token, done)
		testwait.Receive(r.t, fmt.Sprintf("the machine of %s to handle %s", token, what), done)
	}
}

type owingStore struct {
	*store.Store
	owe atomic.Bool
}

func (s *owingStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	if s.owe.CompareAndSwap(true, false) {
		return false, errors.New("the database did not answer the claim's write")
	}
	return s.Store.PutClaim(ctx, c)
}

func TestTheMergerStartAfterASignOffTakesTheFirstQueue(t *testing.T) {
	t.Parallel()
	t.Run("no plan rows", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		displaced := r.displacedRelaunches(20)
		tester := r.phaseStart(claim.RoleTester, phase.Testing)
		merger := r.mergerAfterSignOff()
		reviewer := r.phaseStart(claim.RoleReviewer, phase.Reviewing)

		launches := r.run(23)
		r.wantWakeReason(merger, "message", signOffReason)
		for _, token := range slices.Concat(displaced, []claim.Token{tester, reviewer}) {
			r.wantWakeReason(token, "other", "")
		}
		wantWakeOrder(t, launches, slices.Concat([]claim.Token{merger}, displaced, []claim.Token{tester, reviewer}))
		if at := launches[0].at; !at.Equal(wakeOrigin.Add(testWakeInterval)) {
			t.Fatalf("the merger launched at %s; want the earliest held turn, %s", at, wakeOrigin.Add(testWakeInterval))
		}
	})

	t.Run("a retired merger with a free token", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		key := r.rootIn(phase.Accepting)
		merger := r.retiredMerger(key)
		r.signOffIntoMerging(key)
		r.clock.advance(testWakeInterval)
		r.runQueuedStart(key, claim.RoleMerger, phase.Merging)
		testwait.Eventually(t, "the retired merger's launch", func() bool { return len(r.rt.launches()) > 0 })
		launches := r.rt.launches()
		if want := wakeOrigin.Add(testWakeInterval); len(launches) != 1 || launches[0].claim != merger || !launches[0].at.Equal(want) {
			t.Fatalf("the start of the retired merger made the launches %v; want the one of %s at %s, with no turn waited", launches, merger, want)
		}
		r.wantWakeReason(merger, "message", signOffReason)
		if line, _ := wakeLineOf(t, r.logged, merger); line["waited"] != false {
			t.Errorf("the launch of %s wrote %v; want a launch that waited no turn", merger, line)
		}
	})

	t.Run("a retired merger behind a backlog", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		displaced := r.displacedRelaunches(20)
		key := r.rootIn(phase.Accepting)
		merger := r.retiredMerger(key)
		r.signOffIntoMerging(key)
		r.runQueuedStart(key, claim.RoleMerger, phase.Merging)
		r.wantWaitingInThePacing(merger)

		launches := r.run(21)
		r.wantWakeReason(merger, "message", signOffReason)
		for _, token := range displaced {
			r.wantWakeReason(token, "other", "")
		}
		wantWakeOrder(t, launches, slices.Concat([]claim.Token{merger}, displaced))
		if at := launches[0].at; !at.Equal(wakeOrigin.Add(testWakeInterval)) {
			t.Fatalf("the merger launched at %s; want the earliest held turn, %s", at, wakeOrigin.Add(testWakeInterval))
		}
	})

	t.Run("the start's record of its row owed, then the row run again", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		displaced := r.displacedRelaunches(20)
		key := r.signedOffIntoMerging()
		owing := &owingStore{Store: r.st}
		r.sup.deps.Store = owing
		starts := r.queuedStarts(key, claim.RoleMerger)
		if len(starts) != 1 {
			t.Fatalf("the outbox holds %d starts of %s's merger, want the one the workflow queued", len(starts), key)
		}
		owing.owe.Store(true)
		if err := r.runner.execute(t.Context(), starts[0]); err == nil || !strings.Contains(err.Error(), "record the start of claim") {
			t.Fatalf("the merger's start with its record of the row unwritten = %v; want the row failed at that record for its retry", err)
		}
		merger := r.runQueuedStart(key, claim.RoleMerger, phase.Merging)
		r.wantWaitingInThePacing(merger)

		launches := r.run(21)
		r.wantWakeReason(merger, "message", signOffReason)
		for _, token := range displaced {
			r.wantWakeReason(token, "other", "")
		}
		wantWakeOrder(t, launches, slices.Concat([]claim.Token{merger}, displaced))
	})
}

func TestTheMergerStartKeepsTheFirstQueueAcrossARestartAndAPause(t *testing.T) {
	t.Parallel()
	t.Run("a restart", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		older := r.start(pods.WakeChecks)
		merger := r.mergerAfterSignOff()
		r.wantWaitingInThePacing(merger)
		claims := r.bootOwing(owedWork{older.Token, wakeOrigin.Add(-time.Hour)})
		read := map[claim.Token]supervise.Claim{}
		for _, c := range claims {
			read[c.Token] = c
		}
		if early, late := owedSince(read[older.Token]), owedSince(read[merger]); compareOwed(early, late) >= 0 {
			t.Fatalf("the boot read the resume owed since %s and the merger since %s; want the resume owed first, so the owed order alone launches it first",
				early, late)
		}
		launches := r.run(2)
		r.wantWakeReason(merger, "message", signOffReason)
		r.wantWakeReason(older.Token, "other", "")
		wantWakeOrder(t, launches, []claim.Token{merger, older.Token})
	})

	t.Run("a pause", func(t *testing.T) {
		t.Parallel()
		r := newSignOffWakeRig(t)
		pauses := r.pausable()
		displaced := r.displacedRelaunches(20)
		key := r.signedOffIntoMerging()
		if _, err := pauses.service.Pause(t.Context(), pauseOperator, "the model provider is refusing every request"); err != nil {
			t.Fatalf("pause LEGION: %v", err)
		}
		merger := r.runQueuedStart(key, claim.RoleMerger, phase.Merging)
		r.wantHeldByThePause(merger)
		if _, _, err := pauses.service.Resume(t.Context(), pauseOperator); err != nil {
			t.Fatalf("resume LEGION: %v", err)
		}
		r.drainEveryMachine("the resume's event")

		launches := r.run(21)
		r.wantWakeReason(merger, "message", signOffReason)
		for _, token := range displaced {
			r.wantWakeReason(token, "other", "")
		}
		wantWakeOrder(t, launches, slices.Concat([]claim.Token{merger}, displaced))
		if at := launches[0].at; !at.Equal(wakeOrigin.Add(testWakeInterval)) {
			t.Fatalf("the merger launched at %s; want the earliest held turn, %s", at, wakeOrigin.Add(testWakeInterval))
		}
	})
}
