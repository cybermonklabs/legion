package daemon

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestARejectedCheckerWakeClosesOnlyItsOwnUnfinishedResume(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"closed-check", "no-open-check", "wrong-role", "missing-machine", "failed", "retired", "closure-retries", "finish-retries"} {
		t.Run(name, func(t *testing.T) {
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			token := mustClaimToken(t, root.Key, claim.RoleImplementer)
			var machine *supervise.Machine
			if name != "missing-machine" {
				state, by := supervise.StateSuspended, supervise.SuspendedByReleased
				switch name {
				case "failed":
					state, by = supervise.StateFailed, ""
				case "retired":
					state, by = supervise.StateRetired, ""
				}
				machine, token = r.claimOf(root, claim.RoleImplementer, state, by)
			}
			check := openCheck(root, "a-merged-commit")
			check.Generation, check.OpenedGeneration, check.LookOpen = root.Generation, root.Generation, false
			wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
			check.WakeAt = &wake
			if name != "no-open-check" {
				putProductionCheck(t, r.pool, r.records, check)
			}
			at := time.Now().UTC().Truncate(time.Microsecond)
			resume := recordPodWake(t, r.st, store.PodResume{Project: "legion", Issue: root.Key,
				Role: string(claim.RoleImplementer), Claim: string(token), Kind: pods.WakeRoleMessage, At: at})
			other := checkerWaitOtherResume(t, r, root.Key, token)
			payload := record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer,
				Generation: root.Generation, CheckOpenedAt: check.OpenedAt, WakeKind: pods.WakeRoleMessage}
			if name == "wrong-role" {
				// The row still resolves the checking claim, but names a different role than the
				// waiting check. Its resume is the claim's, not the incorrectly named role's.
				payload.Role, payload.Claim = claim.RoleTester, token
			}
			enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, root.Key, payload, at))
			if name == "closed-check" || name == "closure-retries" || name == "finish-retries" {
				check.ClosedAt, check.Outcome = &at, record.CheckRecorded
				putProductionCheck(t, r.pool, r.records, check)
			}
			var before supervise.Claim
			if machine != nil {
				before = machine.Claim()
			}
			var allowClose func()
			if name == "closure-retries" {
				allowClose = refuseWrites(t, r.pool, "pod_resumes", "old.closed_at is null and new.closed_at is not null")
			}
			if name == "finish-retries" {
				r.runner.failFinish = func(record.OutboxRow) error { return errors.New("the finish write did not land") }
			}
			if err := r.runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			var firstClose *time.Time
			if name == "closure-retries" || name == "finish-retries" {
				if rows := outboxRowsOfKind(t, r.pool, root.Key, record.OutboxKindSupervise); rows != 1 {
					t.Fatalf("the refused write left %d wake rows, want its one retry", rows)
				}
				if err := r.pool.QueryRow(t.Context(), `select closed_at from pod_resumes where id = $1`, resume).Scan(&firstClose); err != nil {
					t.Fatal(err)
				}
				if name == "closure-retries" {
					var attempts int
					var lastError string
					if err := r.pool.QueryRow(t.Context(), `select attempts, last_error from outbox where issue = $1 and kind = 'supervise'`, root.Key).Scan(&attempts, &lastError); err != nil {
						t.Fatal(err)
					}
					if firstClose != nil || attempts != 1 || lastError == "" {
						t.Fatalf("a refused resume close = %v, attempts=%d, error=%q; want an open resume and a retry of its closure failure", firstClose, attempts, lastError)
					}
					allowClose()
				} else if firstClose == nil {
					t.Fatal("the resume did not close before the outbox finish failed")
				}
				r.runner.failFinish = nil
				drainAt(t, r.runner, outboxLease+time.Minute, "the rejected wake after its refused write")
			}
			if rows := outboxRowsOfKind(t, r.pool, root.Key, record.OutboxKindSupervise); rows != 0 {
				t.Fatalf("%d rejected wake rows remain, want it finished after closing its resume", rows)
			}
			if firstClose != nil {
				var closed *time.Time
				if err := r.pool.QueryRow(t.Context(), `select closed_at from pod_resumes where id = $1`, resume).Scan(&closed); err != nil {
					t.Fatal(err)
				}
				if !sameInstant(closed, firstClose) {
					t.Fatalf("the idempotent retry changed the resume's first close: %v -> %v", firstClose, closed)
				}
			}
			if machine != nil && !reflect.DeepEqual(machine.Claim(), before) {
				t.Fatalf("the rejected wake changed its claim: %+v -> %+v", before, machine.Claim())
			}
			if r.provisioned.Load() != 0 || len(r.rt.CallsOf("Resume"))+len(r.rt.CallsOf("Spawn")) != 0 {
				t.Fatal("the rejected wake provisioned a workspace or launched a process")
			}
			checkerWaitRejectedResume(t, r, resume, other)
		})
	}
}

// A pause can replace an unfinished resume, and a newer wake can be queued or accepted before an
// older start's retry: lifecycle leases exclude concurrency, not out-of-id-order execution.
// Rejecting the obsolete check must leave that replacement resume alone in either window.
func TestAnObsoleteCheckerWakeKeepsTheResumeOfANewerWake(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"queued", "accepted"} {
		t.Run(stage, func(t *testing.T) {
			root := checkRoot()
			r := newRetroOutboxRig(t, []record.Issue{root})
			machine, token := r.claimOf(root, claim.RoleImplementer, supervise.StateSuspended, supervise.SuspendedByReleased)
			check := openCheck(root, "the-current-merge")
			check.Generation, check.OpenedGeneration, check.LookOpen = root.Generation, root.Generation, false
			wake := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
			check.WakeAt = &wake
			putProductionCheck(t, r.pool, r.records, check)
			at := time.Now().UTC().Truncate(time.Microsecond)
			obsolete := record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleImplementer,
				Generation: root.Generation, CheckOpenedAt: check.OpenedAt.Add(-time.Hour), WakeKind: pods.WakeRoleMessage}
			recordPodWake(t, r.st, store.PodResume{Project: "legion", Issue: root.Key, Role: string(claim.RoleImplementer),
				Claim: string(token), Kind: pods.WakeRoleMessage, At: at})
			var resume, obsoleteID, newerID int64
			if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
				oldAt, newAt := at.Add(time.Hour), at
				if stage == "queued" {
					oldAt, newAt = at, at.Add(time.Hour)
				}
				var err error
				obsoleteID, err = r.records.EnqueueID(ctx, tx, mustOutboxRow(t, root.Key, obsolete, oldAt))
				if err != nil {
					return err
				}
				// The pause's stop closes before it takes the replacement wake (projectPause.stopTx).
				if _, err := store.CloseRoleOpenResumeTx(ctx, tx, "legion", root.Key, token, at); err != nil {
					return err
				}
				resume, _, err = store.RecordPodWakeTx(ctx, tx, store.PodResume{Project: "legion", Issue: root.Key,
					Role: string(claim.RoleImplementer), Claim: string(token), Kind: pods.WakeRoleMessage, At: at})
				if err != nil {
					return err
				}
				newer := obsolete
				newer.CheckOpenedAt = check.OpenedAt
				newerID, err = r.records.EnqueueID(ctx, tx, mustOutboxRow(t, root.Key, newer, newAt))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if stage == "accepted" {
				if err := r.runner.RunOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
				testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
				if got := machine.Claim(); got.LastStartRow != newerID || len(r.rt.CallsOf("Resume")) != 1 {
					t.Fatalf("the newer wake was not accepted and launched: %+v", got)
				}
			}
			before := machine.Claim()
			launches := len(r.rt.CallsOf("Resume")) + len(r.rt.CallsOf("Spawn"))
			provisioned := r.provisioned.Load()
			if _, err := r.pool.Exec(t.Context(), `update outbox set next_at = now() where id = $1`, obsoleteID); err != nil {
				t.Fatal(err)
			}
			if err := r.runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
			var obsoleteQueued bool
			if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from outbox where id = $1)`, obsoleteID).Scan(&obsoleteQueued); err != nil || obsoleteQueued {
				t.Fatalf("the obsolete wake remains queued=%t, %v; want it finished", obsoleteQueued, err)
			}
			if id, _, open, err := r.st.OpenPodResume(t.Context(), "legion", root.Key, token); err != nil || !open || id != resume {
				t.Fatalf("the newer wake's replacement resume = %d, open=%t, %v; want %d still open", id, open, err, resume)
			}
			if !reflect.DeepEqual(machine.Claim(), before) || len(r.rt.CallsOf("Resume"))+len(r.rt.CallsOf("Spawn")) != launches ||
				r.provisioned.Load() != provisioned {
				t.Fatal("the obsolete wake changed, provisioned or relaunched the newer wake's claim")
			}
			if stage == "queued" {
				if _, err := r.pool.Exec(t.Context(), `update outbox set next_at = now() where id = $1`, newerID); err != nil {
					t.Fatal(err)
				}
				if err := r.runner.RunOnce(t.Context()); err != nil {
					t.Fatal(err)
				}
				testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
				if got := machine.Claim(); got.LastStartRow != newerID || len(r.rt.CallsOf("Resume")) != 1 {
					t.Fatalf("the replacement wake did not run after the obsolete row finished: %+v", got)
				}
			}
		})
	}
}

func checkerWaitOtherResume(t *testing.T, r *retroOutboxRig, issue string, token claim.Token) int64 {
	t.Helper()
	slot, _ := token.Slot()
	other, err := claim.AgentToken("legion", issue, slot+"-2")
	if err != nil {
		t.Fatalf("name the other checking claim: %v", err)
	}
	return recordPodWake(t, r.st, store.PodResume{Project: "legion", Issue: issue,
		Role: string(claim.RoleImplementer), Claim: string(other), Kind: pods.WakeRoleMessage,
		At: time.Now().Add(-time.Minute).UTC().Truncate(time.Microsecond)})
}

// checkerWaitRejectedResume checks the row itself, the open-resume API, the warning selection
// at its actual stuck-clock bound, and the warning pass's durable mark. The other claim of the
// same role stays open and is selected and marked, so suppressing warnings cannot satisfy this.
func checkerWaitRejectedResume(t *testing.T, r *retroOutboxRig, resume, other int64) {
	t.Helper()
	var closed, turned bool
	var issue string
	var token claim.Token
	var clock time.Time
	if err := r.pool.QueryRow(t.Context(), `select issue, claim, clock_at, closed_at is not null, first_turn_at is not null
		from pod_resumes where id = $1`, resume).Scan(&issue, &token, &clock, &closed, &turned); err != nil {
		t.Fatal(err)
	}
	if !closed || turned {
		t.Fatalf("rejected resume %d: closed=%t, first turn=%t; want closed without a first turn", resume, closed, turned)
	}
	if _, _, open, err := r.st.OpenPodResume(t.Context(), "legion", issue, token); err != nil || open {
		t.Fatalf("rejected claim's resume is still open=%t, %v", open, err)
	}
	var otherClosed, otherTurned bool
	if err := r.pool.QueryRow(t.Context(), `select closed_at is not null, first_turn_at is not null from pod_resumes where id = $1`, other).Scan(&otherClosed, &otherTurned); err != nil {
		t.Fatal(err)
	}
	if otherClosed || otherTurned {
		t.Fatal("rejecting one claim's wake changed another claim of the same role's resume")
	}
	stuck, err := r.st.StuckPodResumes(t.Context(), "legion", clock)
	if err != nil || len(stuck) != 1 || stuck[0].ID != other {
		t.Fatalf("resumes selected at the warning bound = %+v, %v; want only other claim's resume %d", stuck, err, other)
	}
	w := &workflowRuntime{idleStore: r.st, projectID: "legion", log: quietLogger()}
	w.warnStuckResumes(t.Context(), clock.Add(workflow.StrandedReleaseWake))
	if stuckMark(t, r.pool, resume) || !stuckMark(t, r.pool, other) {
		t.Fatal("the warning pass marked the rejected wake or failed to mark the other claim's unfinished wake")
	}
}

// checkerWaitBeforeMessageMark uses pgx's existing query tracer at the start of the message-mark
// statement. supervise has passed the early fence and recorded StartedBy, but has not locked the
// claim for the mark or read its final state. before can therefore end the real machine through
// its ordinary decisions on the fixture's original pool, without racing a clock or a held lock.
func checkerWaitBeforeMessageMark(t *testing.T, r *retroOutboxRig, before func()) {
	t.Helper()
	cfg := r.pool.Config()
	cfg.ConnConfig.Tracer = &checkerWakeMessageMark{before: before}
	raw, err := pgxpool.NewWithConfig(t.Context(), cfg)
	if err != nil {
		t.Fatalf("open the checker wake's interleaving pool: %v", err)
	}
	t.Cleanup(raw.Close)
	r.runner.pool = testpg.ForProject(raw).(*store.Pool)
}

type checkerWakeMessageMark struct {
	once   sync.Once
	before func()
}

func (h *checkerWakeMessageMark) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "update claims set message_mark_at") {
		h.once.Do(h.before)
	}
	return ctx
}

func (*checkerWakeMessageMark) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
