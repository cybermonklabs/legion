package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// agentToken is the claim token of LEGION-208's agent named agent (claim.AgentToken), which can be
// no role (`implementer-2`).
func agentToken(t *testing.T, agent string) claim.Token {
	t.Helper()
	token, err := claim.AgentToken(wakeProjectToken(t), "LEGION-208", claim.Agent(agent))
	if err != nil {
		t.Fatalf("the token of agent %s: %v", agent, err)
	}
	return token
}

// stepWorkedBy records that role's step of LEGION-208 is worked by the claim token, as a plan's
// step names the agent that runs it (record.WorkerClaim reads the row's claim while it runs a step).
func stepWorkedBy(t *testing.T, pool *pgxpool.Pool, role claim.Role, token claim.Token, place int) {
	t.Helper()
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: role, Claim: token, StepTask: "a", StepPlace: place, Entry: 1})
}

// conflictNoticeDelivers is whether the executor's fence of the queued conflict notice
// (ConflictNoticeAt) lets the row deliver now.
func conflictNoticeDelivers(t *testing.T, pool *pgxpool.Pool) bool {
	t.Helper()
	notice := queuedConflictNotice(t, pool)
	var issue *record.Issue
	inCommitScope(t, pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		issue, _, err = ConflictNoticeAt(ctx, record.NewStore(), tx, readsAfter(2*conflictConfirmWait).pushHold(), "LEGION-208",
			*notice.Conflict, claim.Token(notice.Role))
		return err
	})
	return issue != nil
}

// The executor's fence of a conflict notice holds the notice by its role, as the workflow decided
// it when it queued the row (tellConfirmedConflict, noticeRole), never by the slot of the claim the
// row is addressed to: a role's step can be worked by another agent's claim (record.WorkerClaim),
// whose token names that agent, not the role.
//   - The reviewer, which pushes nothing, is told while the tree waits on a person, whichever
//     claim works its step: the tester's (an agent of a key) or a second reviewer agent's.
//   - The implementer, which pushes, is held while the tree waits even where the reviewer's claim
//     works its step: a notice queued before the wait ends undelivered at the fence.
func TestTheConflictNoticeFenceReadsTheNoticesRoleNotTheClaimsSlot(t *testing.T) {
	t.Parallel()
	green := &record.BaseRules{Required: []string{"ci"}}
	for _, tc := range []struct {
		name  string
		agent string
	}{
		{"the reviewer's step worked by the tester's claim", "tester"},
		{"the reviewer's step worked by a second reviewer agent", "reviewer-2"},
	} {
		t.Run(tc.name+": told during the wait", func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Reviewing, PhaseStatus(phase.Reviewing), settledGreen("ci"))
			worker := agentToken(t, tc.agent)
			stepWorkedBy(t, pool, claim.RoleReviewer, worker, 3)
			waitsOnThePerson(t, pool)
			confirmsConflict(t, pool, green)
			if notices := conflictNotices(t, pool); !reflect.DeepEqual(notices, []string{string(worker)}) {
				t.Fatalf("conflict notices to %v, want the one to the claim on the reviewer's step, %s", notices, worker)
			}
			if !conflictNoticeDelivers(t, pool) {
				t.Fatalf("the fence holds the reviewer's conflict notice to %s while the tree waits on a person, want it delivered: the reviewer pushes nothing", worker)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		agent string
	}{
		{"the implementer's step worked by the reviewer's claim", "reviewer"},
		{"the implementer's step worked by a second implementer agent", "implementer-2"},
	} {
		t.Run(tc.name+": held at the fence", func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("ci"))
			worker := agentToken(t, tc.agent)
			stepWorkedBy(t, pool, claim.RoleImplementer, worker, 1)
			confirmsConflict(t, pool, green)
			if notices := conflictNotices(t, pool); !reflect.DeepEqual(notices, []string{string(worker)}) {
				t.Fatalf("conflict notices to %v, want the one to the claim on the implementer's step, %s", notices, worker)
			}
			waitsOnThePerson(t, pool)
			if conflictNoticeDelivers(t, pool) {
				t.Fatalf("the fence delivers the implementer's conflict notice to %s while the tree waits on a person, want it held: the implementer pushes", worker)
			}
		})
	}
}

// A second implementer agent (`…-implementer-2`) that works the implementer's step is held as the
// implementer's own claim is: during the wait the confirmed conflict asks nobody, the red
// settlement tells it nothing, and its ready asks nothing again. The wait's end sends the ask once
// and tells it the held settlement once; the implementer's own claim is told nothing.
func TestASecondImplementerAgentIsHeldAndToldAtTheEnd(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", settledGreen("lint"))
	second := agentToken(t, "implementer-2")
	stepWorkedBy(t, pool, claim.RoleImplementer, second, 1)
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses-implementer-2', '', 'working', 0, 0, 0, 0)`, string(second)); err != nil {
		t.Fatalf("seed the second implementer agent's claim: %v", err)
	}
	waitsOnThePerson(t, pool)
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	applyRefusingNothing(t, pool, readsAfter(2*conflictConfirmWait), redSettlement)
	applyRefusingNothing(t, pool, readsAfter(2*conflictConfirmWait+time.Second), intake.ClaimReady{Issue: "LEGION-208",
		Role: claim.RoleImplementer, Claim: second, Launch: 2})
	if got := mergeForwardMessages(t, pool); len(got) != 0 {
		t.Fatalf("merge-forward messages %+v while the tree waits on a person, want none", got)
	}
	if got := ciMessagesTo(t, pool, string(second)); len(got) != 0 {
		t.Fatalf("CI messages to %s while the tree waits on a person %q, want none", second, got)
	}
	if notices := conflictNotices(t, pool); len(notices) != 0 {
		t.Fatalf("conflict notices to %v while the tree waits on a person, want none", notices)
	}
	closesTheQuestion(t, pool, readsAfter(3*conflictConfirmWait))
	asks := mergeForwardMessages(t, pool)
	if len(asks) != 1 || asks[0].Role != claim.RoleImplementer || asks[0].Step != record.MergeForwardAsk || asks[0].Claim != second {
		t.Fatalf("merge-forward messages %+v at the wait's end, want the implementer's one ask to %s", asks, second)
	}
	if got := ciMessagesTo(t, pool, string(second)); len(got) != 1 || !strings.Contains(got[0], `"lint" failed`) {
		t.Fatalf("CI messages to %s at the wait's end %q, want one naming the red lint", second, got)
	}
	if got := ciMessagesTo(t, pool, implementerToken); len(got) != 0 {
		t.Fatalf("CI messages to the implementer's own claim %q, want none: its step is the second agent's", got)
	}
}

// The move into merging asks the merger's launch the merge it owes (askMergerAtEntry, through the
// merger's step claim). While the tree waits on a person the move queues no ask; the wait's end
// sends it once to that launch. The control is the same move with no question open, which asks at
// once.
func TestTheMoveIntoMergingHoldsTheMergersAskDuringTheWait(t *testing.T) {
	t.Parallel()
	for _, waits := range []bool{true, false} {
		name := "control: no question open"
		if waits {
			name = "with the question open"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := mergerAskedInMerging(t, supervise.StateReady)
			mergerMovesOutOfMerging(t, pool, 2*time.Minute, phase.Accepting)
			askRowEndsOutsideMerging(t, pool, supervise.StateReady)
			want := []record.MergeForwardMessage{sentAgain(mergerAsked(), 1)}
			if !waits {
				movesIntoMerging(t, pool, want)
				return
			}
			waitsOnThePerson(t, pool)
			movesIntoMerging(t, pool, []record.MergeForwardMessage{})
			closesTheQuestion(t, pool, readsAfter(7*time.Minute))
			mergeForwardQueued(t, pool, "after the wait's end", want)
		})
	}
}

// A released second implementer agent (`…-implementer-2`) that works the implementer's step is
// woken by no settlement while the tree waits on a person, and is woken once at the wait's end
// with the held settlement's task, with no role message beside it: the wake reads the step's claim
// (wakeSettlementRoles, over the issue's phases rows), not the role's own token.
func TestAReleasedSecondImplementerAgentIsWokenOnceAtTheWaitsEnd(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	second := agentToken(t, "implementer-2")
	if _, err := rig.pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation,
		session, session_file, state, suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, $2, 'LEGION-208', 'LEGION-208', 'implementer', 1, 'session-implementer-2', '', 'suspended', 'released', $3, 0, 0, 0, 0)`,
		string(second), wakeProjectToken(t), int64(wakeIssueGeneration)); err != nil {
		t.Fatalf("seed the released second implementer agent: %v", err)
	}
	stepWorkedBy(t, rig.pool, claim.RoleImplementer, second, 1)
	waitsOnThePerson(t, rig.pool)
	rig.apply("red during the wait", settlement("head1", "build"))
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("wake starts %+v while the tree waits on a person, want none", starts)
	}
	closesTheQuestion(t, rig.pool, rig.engine)
	starts := superviseRowsOf(t, rig.pool, "LEGION-208", "start")
	if len(starts) != 1 || starts[0].Role != claim.RoleImplementer || !strings.Contains(starts[0].Task, "build") {
		t.Fatalf("start rows at the wait's end = %+v, want one wake of the implementer's step naming the red build", starts)
	}
	if got := messagesTo(t, rig.pool, string(second)); len(got) != 0 {
		t.Fatalf("role messages to the released second agent %q, want none beside its wake", got)
	}
}
