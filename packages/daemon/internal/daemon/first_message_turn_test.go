package daemon

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// firstMessageRow is the first-message start of the rig issue's reviewer as the workflow queues it
// (workflow's firstMessageWake): taskless, of the role message's wake, marked FirstMessage, for the
// reviewer's step of the rig's two-step plan (putTwoStepPlan).
func firstMessageRow(t *testing.T, rig *agentStartRig, token claim.Token, at time.Time) record.OutboxRow {
	t.Helper()
	return mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{
		Op: "start", Tree: rig.issue.Tree, Role: claim.RoleReviewer, Agent: "step:2:p",
		Generation: 1, WakeKind: pods.WakeRoleMessage, WakeDetail: string(token), FirstMessage: true,
	}, at)
}

func TestAFirstMessageStartStaysWantedUntilItsFirstTurnEnds(t *testing.T) {
	t.Parallel()
	rig := newAgentStartRig(t, false)
	putTwoStepPlan(t, rig)
	rig.runner.engine = workflow.New(rig.runner.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
	token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
	row := firstMessageRow(t, rig, token, time.Now())
	row.ID = 903
	row.CreatedAt = time.Now().UTC()
	if err := rig.runner.execute(context.Background(), row); !wait.OnlyRoutine(err) || !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("start before the message's turn = %v, want a routine wait (wait.ErrWaiting)", err)
	}
	machine, found := rig.runner.supervisor.Machine(token)
	if !found {
		t.Fatal("the first-message start did not create the future role's claim")
	}
	generation := machine.Claim().Generation
	for _, event := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-first-message", SessionFile: filepath.Join(t.TempDir(), "session.jsonl")},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-first-message"},
		supervise.StreamTurnStart{Claim: token},
	} {
		if err := machine.Handle(context.Background(), event); err != nil {
			t.Fatalf("apply %T: %v", event, err)
		}
	}
	if err := rig.runner.execute(context.Background(), row); !wait.OnlyRoutine(err) || !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("first-message start during its first turn = %v, want a routine wait (wait.ErrWaiting)", err)
	}
	if err := machine.Handle(context.Background(), supervise.StreamTurnEnd{Claim: token}); err != nil {
		t.Fatalf("end the first message's turn: %v", err)
	}
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatalf("start after the message's turn = %v, want it to finish", err)
	}
}

// TestAFirstMessageStartStopsWaitingOnceItsMessageCanNoLongerArrive holds the bound of a
// first-message start's wait (awaitFirstMessageTurn, firstMessageKeepBound). A row whose message
// started no turn waits inside the bound, an hour past its making and past its launch included,
// since a keep can be three hours long, and the reviewer's phase start waits behind it (store's
// outboxInOrder). Past the bound the message can no longer arrive: the row finishes, logged at
// INFO with the claim and its state, and the phase start comes due. The two ways a first message
// ends unread:
//   - the keep ends before the reviewer's pull request is recorded: its launch still waits for
//     that pull request, with no process;
//   - the launch waits longer than an hour, as a pause or the wake pacing holds it: the role comes
//     up after its message's keep, ready, and takes no turn.
//
// Without the bound the row waits for good, and the phase start with it.
func TestAFirstMessageStartStopsWaitingOnceItsMessageCanNoLongerArrive(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// pullRequestWait wires the reviewer's launch to wait for the issue's first recorded pull
		// request (reviewerWaitRig); firstRun is how long after its making the row first runs.
		pullRequestWait bool
		firstRun        time.Duration
	}{
		{name: "the keep ends before the reviewer's pull request is recorded", pullRequestWait: true},
		{name: "the launch waits longer than an hour", firstRun: 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newAgentStartRig(t, false)
			putTwoStepPlan(t, rig)
			rig.runner.engine = workflow.New(rig.runner.records, workflow.Config{Project: "LEGION"}, quietLogger(), workflowtest.Core)
			var logs syncBuffer
			rig.runner.log = slog.New(slog.NewJSONHandler(&logs, nil))
			if tc.pullRequestWait {
				reviewerWaitRig(t, rig.runner.supervisor, rig.runner.pool)
			}
			queued := time.Now().UTC().Truncate(time.Microsecond)
			at := queued
			rig.runner.now = func() time.Time { return at }
			token := mustClaimToken(t, rig.issue.Key, claim.RoleReviewer)
			first := firstMessageRow(t, rig, token, queued)
			review := mustOutboxRow(t, rig.issue.Key, record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree, Role: claim.RoleReviewer,
				Generation: 1, Phase: phase.Reviewing, Entry: 1, Task: "Review the change."}, queued)
			if err := store.Transact(ctx, rig.runner.pool, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				if first.ID, err = rig.runner.records.EnqueueID(ctx, tx, first); err != nil {
					return err
				}
				review.ID, err = rig.runner.records.EnqueueID(ctx, tx, review)
				return err
			}); err != nil {
				t.Fatalf("queue the first-message start and the reviewer's phase start: %v", err)
			}
			first.CreatedAt = queued
			reviewDue := func() bool {
				t.Helper()
				var due bool
				if err := store.TransactWith(ctx, rig.runner.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
					rows, err := rig.runner.records.DueRows(ctx, tx, "LEGION", rig.issue.Key, nil, at.Add(time.Minute))
					for _, row := range rows {
						due = due || row.ID == review.ID
					}
					return err
				}); err != nil {
					t.Fatalf("read the due rows: %v", err)
				}
				return due
			}
			waits := func(when string) {
				t.Helper()
				if err := rig.runner.execute(ctx, first); !errors.Is(err, wait.ErrWaiting) {
					t.Fatalf("the first-message start %s = %v, want it to wait (wait.ErrWaiting)", when, err)
				}
			}

			at = queued.Add(tc.firstRun)
			waits("at its first run")
			machine, found := rig.runner.supervisor.Machine(token)
			if !found {
				t.Fatal("the first-message start did not create the reviewer's claim")
			}
			if tc.pullRequestWait {
				testwait.Returns(t, "the machine's decisions in flight to end", machine.Wait)
				if c := machine.Claim(); c.State != supervise.StateLaunching || c.Locator != nil ||
					!strings.Contains(c.LastStartFailure, "no pull request is recorded") {
					t.Fatalf("the reviewer's claim = %s, process %v, last start failure %q; want it launching with no process, waiting for its pull request",
						c.State, c.Locator, c.LastStartFailure)
				}
			} else {
				generation := machine.Claim().Generation
				for _, event := range []supervise.Event{
					supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-late", SessionFile: filepath.Join(t.TempDir(), "session.jsonl")},
					supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-late"},
				} {
					if err := machine.Handle(ctx, event); err != nil {
						t.Fatalf("apply %T: %v", event, err)
					}
				}
			}
			at = queued.Add(tc.firstRun + time.Hour + time.Minute)
			waits("an hour past its run, inside the keep's bound")
			if reviewDue() {
				t.Fatalf("the reviewer's phase start %d is due while the first-message start %d waits", review.ID, first.ID)
			}

			at = queued.Add(firstMessageKeepBound + time.Minute)
			if err := rig.runner.execute(ctx, first); err != nil {
				t.Fatalf("the first-message start past its message's keep = %v, want it finished", err)
			}
			released := 0
			for line := range strings.SplitSeq(logs.String(), "\n") {
				if strings.Contains(line, `"msg":"first-message start released`) && strings.Contains(line, `"level":"INFO"`) &&
					strings.Contains(line, `"claim":"`+string(token)+`"`) && strings.Contains(line, `"state":"`+string(machine.Claim().State)+`"`) {
					released++
				}
			}
			if released != 1 {
				t.Fatalf("logged %d INFO releases of %s's first-message start naming its state, want one: %s", released, token, logs.String())
			}
			// The outbox deletes a row whose run finished; the phase start behind it is then due.
			if _, err := rig.runner.pool.Exec(ctx, `delete from outbox where id = $1`, first.ID); err != nil {
				t.Fatalf("finish the first-message start: %v", err)
			}
			if !reviewDue() {
				t.Fatalf("the reviewer's phase start %d is not due once the first-message start %d finished", review.ID, first.ID)
			}
		})
	}
}
