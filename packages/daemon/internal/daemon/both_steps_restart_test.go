package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const (
	toldCriteria = "A person approved version 7 of the Verification document"
	toldSpec     = "A person approved version 7 of the primary document"
)

type owingStart struct {
	*mainPathRig
	told []string
}

func newOwingStart(t *testing.T) *owingStart {
	t.Helper()
	r := &owingStart{mainPathRig: newMainPathRig(t, true)}
	r.runner.engine, r.runner.gatedSteps = r.engine, config.DesignGateRootIssues.Steps()
	r.sup.deps.Store = owingWhatATaskLeaves(keptClaimStore{Store: r.trees}, r.trees, r.engine)
	r.put(r.waitingRoot())
	root := r.issue()
	r.write("register both gates and admit the root", func(ctx context.Context, tx pgx.Tx) error {
		for _, owed := range []record.KeptApproval{criteriaApproval, specApproval} {
			if err := r.records.PutGate(ctx, tx, approvedOlder(r.key, owed)); err != nil {
				return err
			}
		}
		return admit.KeepStaleApproval(ctx, tx, r.records, config.DesignGateRootIssues.Steps(), root)
	})
	r.wantOwed("once the root was admitted", "criteria 7/8", "spec 7/8")
	return r
}

func (r *owingStart) write(what string, change func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, change); err != nil {
		r.t.Fatalf("%s: %v", what, err)
	}
}

func (r *owingStart) restarts() {
	r.t.Helper()
	r.sup.stop()
	r.heard()
	sup, _ := newOutboxSupervisor(r.t, "legion", r.t.TempDir())
	sup.deps = r.sup.deps
	conns := fake.NewConns()
	r.conn = fake.NewConn()
	conns.Register(r.token, r.conn)
	sup.deps.Conns = conns
	r.sup, r.runner.supervisor = sup, sup
	stored, err := snapshotClaims(r.ctx, r.trees, "legion")
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	unfinished, err := sup.restore(r.ctx, stored)
	if err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	boot := &supervision{log: quietLogger(), supervisor: sup, refreshGate: supervise.NewRefreshGate(0)}
	if left := boot.launchUnfinished(r.ctx, waitingLaunches(unfinished)); len(left) != 0 {
		r.t.Fatalf("the boot left the launches %v undone", left)
	}
	r.waitMachine()
}

func (r *owingStart) heard() {
	for _, prompt := range r.prompts() {
		r.told = append(r.told, prompt.Message)
	}
}

func (r *owingStart) runs(row record.OutboxRow) record.OutboxRow {
	r.t.Helper()
	row.LeaseToken = leaseOutboxRow(r.t, r.pool, row.ID)
	if err := r.runner.execute(r.ctx, row); err != nil && !errors.Is(err, wait.ErrWaiting) {
		r.t.Fatalf("run outbox row %d: %v", row.ID, err)
	}
	r.waitMachine()
	return row
}

func (r *owingStart) finishes(row record.OutboxRow) {
	r.t.Helper()
	r.write("finish the outbox row", func(ctx context.Context, tx pgx.Tx) error {
		return r.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
	})
}

func (r *owingStart) startRow() record.OutboxRow {
	r.t.Helper()
	var row record.OutboxRow
	if err := r.pool.QueryRow(r.ctx, `select id, kind, issue, payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, r.key).Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
		r.t.Fatalf("read the architect's start: %v", err)
	}
	return row
}

func (r *owingStart) steps(query string) []record.DesignStep {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, query, r.key)
	if err != nil {
		r.t.Fatalf("read the approvals: %v", err)
	}
	steps, err := pgx.CollectRows(rows, pgx.RowTo[record.DesignStep])
	if err != nil {
		r.t.Fatalf("read the approvals: %v", err)
	}
	return steps
}

func aStartTellsBothApprovalsAcrossARestart(t *testing.T) {
	const (
		queued = iota
		held
		startFinished
		taken
		caughtUp
		told
		catchUpFinished
	)
	for _, stop := range []struct {
		name  string
		after int
	}{
		{"no restart", -1},
		{"the start and the catch-up are queued", queued},
		{"the claim holds the start's task", held},
		{"the start's row is finished", startFinished},
		{"the architect took its task", taken},
		{"the ready architect's catch-up is queued", caughtUp},
		{"the catch-up is told", told},
		{"the catch-up's row is finished", catchUpFinished},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			r := newOwingStart(t)
			restarted := func(committed int) bool {
				if committed == stop.after {
					r.restarts()
				}
				return committed == stop.after
			}
			onlyTheSpec := func(when string) {
				t.Helper()
				if owed := r.catchUpApprovals(); !slices.Equal(owed, []record.KeptApproval{specApproval}) {
					t.Fatalf("the catch-ups queued %s name %+v, want the one approval that the start does not name, %+v", when, owed, specApproval)
				}
			}
			r.admitPass()
			restarted(queued)
			onlyTheSpec("with the start")
			start := r.runs(r.startRow())
			if restarted(held) {
				start = r.runs(r.startRow())
			}
			if got, want := r.steps(`select step from readmitted_approvals where issue = $1 and held_by_delivery is not null`),
				[]record.DesignStep{record.DesignStepCriteria}; !slices.Equal(got, want) {
				t.Fatalf("the start's task holds the approvals of %q, want %q alone", got, want)
			}
			r.finishes(start)
			restarted(startFinished)
			r.bringUp()
			r.takeTheTask()
			restarted(taken)
			if got, want := r.steps(`select step from readmitted_approvals where issue = $1`), []record.DesignStep{record.DesignStepSpec}; !slices.Equal(got, want) {
				t.Fatalf("the approvals owed once the architect took its task are those of %q, want %q", got, want)
			}
			r.apply("ready-after-the-start", intake.ClaimReady{Issue: r.key, Role: claim.RoleArchitect, Launch: r.machine().Claim().Generation})
			restarted(caughtUp)
			onlyTheSpec("for the ready architect")
			row := catchUpRows(t, r.pool, r.key)[0]
			sent := r.runs(row)
			if restarted(told) {
				sent = r.runs(row)
			}
			r.finishes(sent)
			restarted(catchUpFinished)
			r.heard()
			if left := r.steps(`select step from readmitted_approvals where issue = $1`); len(left) != 0 {
				t.Fatalf("the approvals of %q are still owed once every message was sent", left)
			}
			if again := catchUpRows(t, r.pool, r.key); len(again) != 0 {
				t.Fatalf("%d catch-ups are queued once both approvals were told, want none", len(again))
			}
			heard := append(r.told, noticeText(t, row))
			for _, words := range []string{toldCriteria, toldSpec} {
				if times := strings.Count(strings.Join(heard, "\n"), words); times != 1 {
					t.Errorf("the architect was told %q %d times, want once, in %q", words, times, heard)
				}
			}
		})
	}
}

func noticeText(t *testing.T, row record.OutboxRow) string {
	t.Helper()
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatalf("decode the notice of outbox row %d: %v", row.ID, err)
	}
	return payload.(record.Notice).CatchUp.Decided
}
