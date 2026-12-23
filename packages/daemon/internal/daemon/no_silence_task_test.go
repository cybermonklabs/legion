package daemon

// The daemon sends no task to a phase worker because the agent is silent.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A phase worker that is up, between turns, holds no task and has taken no step for longer than
// `worker_silence_minutes` is sent nothing by the sweep, and its architect is told nothing: the
// sweep runs with a period a test can wait out, and the test waits for two whole passes of it.
// Each pass asks the runtime to reconcile its orphans before anything else, so the third such
// call after the sweep starts comes after two passes have run to their end.
func TestReconcileOrphansSendsASilentPhaseWorkerNothing(t *testing.T) {
	t.Parallel()
	rig := aSilentPhaseWorker(t)
	rig.goesQuiet(claim.RoleImplementer)
	rig.s.plan.orphanSweep = 10 * time.Millisecond
	before := len(rig.rt.CallsOf("ReconcileOrphans"))
	ctx, cancel := context.WithCancel(rig.ctx)
	defer cancel()
	go rig.s.reconcileOrphans(pg.Worker(ctx, pg.ClassSupervise))

	testwait.Eventually(t, "two whole passes of the orphan sweep", func() bool {
		return len(rig.rt.CallsOf("ReconcileOrphans")) >= before+3
	})
	cancel()

	if got := rig.starts(); len(got) != 0 {
		t.Fatalf("the supervise rows of %s = %+v, want none: the daemon sends no task because an agent is silent", podUpdateIssue, got)
	}
	if notices := rig.silenceNotices(); len(notices) != 0 {
		t.Fatalf("the notices of %s = %+v, want none: the sweep reads no silence", podUpdateIssue, notices)
	}
}

// aSilentPhaseWorker seeds an implementer that has taken work at its current phase entry.
func aSilentPhaseWorker(t *testing.T) *podUpdateRig {
	t.Helper()
	rig := newPodUpdateRig(t, silentWorker(claim.RoleImplementer))
	rig.assigns(claim.RoleImplementer, silenceEntry)
	return rig
}

// The claim and the stored run both name this entry.
const (
	silenceEntry     int64 = 2
	silenceEntryTask       = "Implement LEGION-207 again: the tester failed the round before."
)

// silentWorker is the worker these tests are about: a registered worker of the issue's pod, on
// this daemon's contract, that has retired a confirmed task of the issue's one run — which is
// every phase worker that has been given its phase's work and taken it — and was given the work
// of silenceEntry.
func silentWorker(role claim.Role) podUpdateRole {
	worker := readyWorker(role)
	worker.serving = 1
	worker.given = silenceEntry
	return worker
}

// assigns records the phase worker's run and the entry it already serves.
func (r *podUpdateRig) assigns(role claim.Role, entry int64) {
	r.t.Helper()
	token := r.tokens[role]
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.records.PutPhase(r.ctx, tx, record.PhaseRow{Issue: podUpdateIssue, Role: role, Claim: token}); err != nil {
			return err
		}
		if entry > 0 {
			_, err := recordtest.SeedEntry(r.ctx, tx, r.records, podUpdateIssue, role, record.RunEntry{Entry: entry, Task: silenceEntryTask}, podUpdateStart)
			return err
		}
		return nil
	}); err != nil {
		r.t.Fatalf("record the phase row of the %s: %v", role, err)
	}
}

// goesQuiet is the worker taking one turn and falling silent: its turn starts, which is the
// moment the record judges it from, the turn ends, and the clock moves past the bound. The
// moment is the turn's own start because a claim whose agent sends no tool frame is judged from
// that (supervise.StepRecord.LastStep).
func (r *podUpdateRig) goesQuiet(role claim.Role) {
	r.t.Helper()
	token := r.tokens[role]
	r.handle(role, supervise.StreamTurnStart{Claim: token})
	r.handle(role, supervise.StreamTurnEnd{Claim: token})
	r.awaitClaim(role, "its turn to end", func(c supervise.Claim) bool { return c.State != supervise.StateWorking })
	r.clock.advance(podUpdateSilence + time.Minute)
}

// starts reads all queued supervise requests, including operations other than start.
func (r *podUpdateRig) starts() []record.SuperviseRequest {
	r.t.Helper()
	var requests []record.SuperviseRequest
	for _, row := range r.rows(record.OutboxKindSupervise) {
		var request record.SuperviseRequest
		if err := json.Unmarshal(row.Payload, &request); err != nil {
			r.t.Fatalf("decode supervise row %d: %v", row.ID, err)
		}
		requests = append(requests, request)
	}
	return requests
}

// silenceNotices reads all queued notices of this issue, not just a single kind.
func (r *podUpdateRig) silenceNotices() []record.Notice {
	r.t.Helper()
	var notices []record.Notice
	for _, row := range r.rows(record.OutboxKindNotice) {
		var notice record.Notice
		if err := json.Unmarshal(row.Payload, &notice); err != nil {
			r.t.Fatalf("decode notice row %d: %v", row.ID, err)
		}
		if row.Issue != podUpdateIssue {
			r.t.Fatalf("notice %d is on %s, want %s", row.ID, row.Issue, podUpdateIssue)
		}
		notices = append(notices, notice)
	}
	return notices
}
