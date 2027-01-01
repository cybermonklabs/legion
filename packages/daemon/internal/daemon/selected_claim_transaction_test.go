package daemon

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

type toldWorker struct{ claim, inTurn string }

var (
	workerAbsent  = toldWorker{"null", "null"}
	workerQueued  = toldWorker{`"queued"`, "false"}
	workerRunning = toldWorker{`"running"`, "true"}
	workerFailed  = toldWorker{`"failed to start"`, "false"}
)

func (r *shownWorkerRig) tellsMove(t *testing.T, name string, update workerUpdate, agent taskAgent, old, next toldWorker) {
	t.Helper()
	r.write(t, name, update)
	var want []workerFieldMove
	if old.claim != next.claim {
		want = append(want, workerFieldMove{workerField{stateevent.FieldClaim, agent.role}, old.claim, old.claim, next.claim})
	}
	if old.inTurn != next.inTurn {
		want = append(want, workerFieldMove{workerField{stateevent.FieldInTurn, agent.role}, old.inTurn, old.inTurn, next.inTurn})
	}
	if told := r.receive(t); !slices.Equal(told, want) {
		t.Errorf("%s told %+v, want %+v", name, told, want)
	}
	var shown []taskAgent
	if next != workerAbsent {
		shown = append(shown, agent)
	}
	r.agree(t, name, shown...)
}

func (r *shownWorkerRig) putOn(tree, issue string, agent taskAgent, state supervise.ClaimState) workerUpdate {
	return func(ctx context.Context) error {
		_, err := r.claims.PutClaim(ctx, supervise.Claim{Token: agent.token, Project: "legion", Tree: tree, Issue: issue,
			Role: agent.role, Generation: 1, Session: agent.session(), State: state})
		return err
	}
}

func longIssueKey(t *testing.T, project string, length int, number string) string {
	t.Helper()
	var name strings.Builder
	name.WriteString(project)
	for i := 0; name.Len() < length; i++ {
		sum := sha256.Sum256(fmt.Appendf(nil, "%s-%s %d", project, number, i))
		name.WriteString(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:]))
	}
	key := name.String()[:length] + "-" + number
	if !claim.IsIssueKey(key) {
		t.Fatalf("%.40s... is no issue key, and the state lane tells of no such issue", key)
	}
	return key
}

func TestLongIssueAndTreeNamesReachTheStateLane(t *testing.T) {
	t.Parallel()
	queueThenFail := func(t *testing.T, r *shownWorkerRig, tree string, agent taskAgent) {
		t.Helper()
		r.tellsMove(t, "the queue", r.putOn(tree, r.issue, agent, supervise.StateQueued), agent, workerAbsent, workerQueued)
		r.tellsMove(t, "the failure", r.putOn(tree, r.issue, agent, supervise.StateFailed), agent, workerQueued, workerFailed)
	}

	t.Run("a claim on a long issue in another long tree", func(t *testing.T) {
		r := newShownWorkerRig(t, taskImplementer)
		r.publish(t)
		r.issue = longIssueKey(t, "OTHER", 2400, "7")
		r.startFromTheObservedState(t)
		queueThenFail(t, r, longIssueKey(t, "OTHER", 2400, "8"),
			taskAgent{"a", "implementer", claim.RoleImplementer, mustClaimToken(t, "OTHER-9", claim.RoleImplementer)})
	})

	t.Run("a root with a long name", func(t *testing.T) {
		r := newShownWorkerRig(t, taskImplementer)
		r.publish(t)
		r.issue = longIssueKey(t, "LEGION", 1800, "1")
		r.startFromTheObservedState(t)
		r.tellsNothing(t, "the root's record", r.writeRecords(func(ctx context.Context, tx pgx.Tx, records record.Store) error {
			return recordtest.WriteIssue(ctx, tx, records, observedIssue(r.issue, r.issue, "", "in_progress", phase.Admitted))
		}))
		queueThenFail(t, r, r.issue,
			taskAgent{"a", "implementer", claim.RoleImplementer, mustClaimToken(t, "LEGION-9", claim.RoleImplementer)})
	})
}

func TestAWriteUnderOneTreesLockIsPublishedInOneAttempt(t *testing.T) {
	t.Parallel()
	r := newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	r.launchTasks(t, taskImplementer)
	r.write(t, "implementer's turn", r.put(taskImplementer, supervise.StateWorking))
	r.startFromTheObservedState(t)
	r.agree(t, "implementer's turn", taskImplementer)
	for _, step := range []struct {
		name      string
		update    workerUpdate
		old, next toldWorker
	}{
		{"implementer's end", r.put(taskImplementer, supervise.StateQueued), workerRunning, workerQueued},
		{"the issue's end", r.move(phase.Done, "done", nil), workerQueued, workerAbsent},
	} {
		attempts := 0
		r.tellsMove(t, step.name, func(ctx context.Context) error {
			return store.TransactScoped(ctx, r.workflow.pool, step.name, treelock.ForTrees(r.issue), func(ctx context.Context, _ pgx.Tx) error {
				attempts++
				return step.update(ctx)
			})
		}, taskImplementer, step.old, step.next)
		if attempts != 1 {
			t.Errorf("%s ran %d times under its tree's lock, want once", step.name, attempts)
		}
	}
}

func TestACommitRefusedAfterItsPublicationLeavesEveryRowAsItWas(t *testing.T) {
	t.Parallel()
	const refusal = "refused after the publication wrote"
	r := newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	r.write(t, "implementer's queue", r.put(taskImplementer, supervise.StateQueued))
	r.startFromTheObservedState(t)
	r.agree(t, "implementer's queue", taskImplementer)
	stored := func() string {
		t.Helper()
		var rows string
		if err := r.pool.QueryRow(t.Context(), `select jsonb_build_array(
			(select jsonb_agg(to_jsonb(c) order by c.token) from claims c),
			(select jsonb_agg(to_jsonb(b) order by b.project, b.issue) from selected_claim_states b),
			(select jsonb_agg(to_jsonb(p) order by p.project) from state_publication p),
			(select jsonb_agg(to_jsonb(o) order by o.id) from outbox o))::text`).Scan(&rows); err != nil {
			t.Fatalf("read the claims and their publication: %v", err)
		}
		return rows
	}
	if _, err := r.pool.Exec(t.Context(), `create function refuse_published_commit() returns trigger language plpgsql as $$
		declare
			mine constant xid := pg_current_xact_id()::xid;
			baselines bigint;
			changes bigint;
		begin
			select count(*) into baselines from selected_claim_states where xmin = mine;
			select count(*) into changes from outbox where kind = 'state_change' and xmin = mine;
			if baselines < 1 or changes < 1 then
				raise exception 'refused with % baselines and % state changes written', baselines, changes;
			end if;
			raise exception '`+refusal+`';
		end $$;
		create constraint trigger refuse_published_commit after update on claims
			deferrable initially deferred for each row execute function refuse_published_commit()`); err != nil {
		t.Fatalf("refuse the commits that update a claim: %v", err)
	}

	before, turn := stored(), r.put(taskImplementer, supervise.StateWorking)
	err := turn(t.Context())
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Message != refusal {
		t.Fatalf("the commit ended with %v, want %q", err, refusal)
	}
	if after := stored(); after != before {
		t.Errorf("the refused commit left\n%s\nwant the rows before it\n%s", after, before)
	}
	if told := r.receive(t); len(told) != 0 {
		t.Errorf("the refused commit told %+v, want nothing", told)
	}
	r.agree(t, "the refused commit", taskImplementer)

	if _, err := r.pool.Exec(t.Context(), `drop trigger refuse_published_commit on claims; drop function refuse_published_commit()`); err != nil {
		t.Fatalf("accept the commits again: %v", err)
	}
	r.tellsMove(t, "the same write, accepted", turn, taskImplementer, workerQueued, workerRunning)
	if stored() == before {
		t.Error("the accepted commit left the rows as they were, so the comparison sees no commit")
	}
}

func TestARootMarkedWithAndWithoutItsDescendantsMovesItsChild(t *testing.T) {
	t.Parallel()
	const child = "LEGION-405"
	childTester := taskAgent{"a", "tester", claim.RoleTester, mustClaimToken(t, child, claim.RoleTester)}
	r := newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	r.launchTasks(t, taskImplementer)
	agent := func(state supervise.ClaimState) workerUpdate {
		return r.putOn(shownWorkerIssue, shownWorkerIssue, taskImplementer, state)
	}
	ends, returns := r.move(phase.Done, "done", nil), r.move(phase.Implementing, "in_progress", nil)
	r.write(t, "the root agent's queue", agent(supervise.StateQueued))
	r.write(t, "the done child", r.writeRecords(func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		_, err := recordtest.SeedAt(ctx, tx, records, observedIssue(child, shownWorkerIssue, shownWorkerIssue, "done", phase.Done), phase.Done)
		return err
	}))
	r.write(t, "the child tester's queue", r.putOn(shownWorkerIssue, child, childTester, supervise.StateQueued))
	r.issue = child
	r.startFromTheObservedState(t)
	r.agree(t, "the child tester's queue", childTester)
	for _, step := range []struct {
		name          string
		first, second workerUpdate
		old, next     toldWorker
	}{
		{"the root's agent fails, then the root ends", agent(supervise.StateFailed), ends, workerQueued, workerAbsent},
		{"the root returns, then its agent is queued", returns, agent(supervise.StateQueued), workerAbsent, workerQueued},
		{"the root ends, then its agent fails", ends, agent(supervise.StateFailed), workerQueued, workerAbsent},
		{"the root's agent is queued, then the root returns", agent(supervise.StateQueued), returns, workerAbsent, workerQueued},
	} {
		r.tellsMove(t, step.name, r.together(step.first, step.second), childTester, step.old, step.next)
	}
}
