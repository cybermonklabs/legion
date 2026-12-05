package admit

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// The tester's round-10 cases of R22 for the count owners (migration
// 20261203194600_status_count_owners; ruling dispatch://INFRA-4730/comment/ff4ca7f1-3c9a-4bf3-a839-4d36eab28353,
// item 1): the head's real engine and admission over the owner tree (LEGION-1 over LEGION-2),
// the documented way back (the database-wide block of 20261203194500_retention_end, then the
// per-project block of 20261122154645_issue_facts, as migrations.WayBack reads them), the release
// before's own writes while rolled back (an update of the status that names no owner column, and
// a status row in its shape), and the roll forward (Store.Migrate). After it, no answer may undo a
// count its row does not own, and no count may stand owned by no row where Dispatch shows another
// status (invariant 1 of ff4ca7f1 item 2: once every answer and echo has applied, the record's
// counted status equals the status Dispatch shows).

// r10Rig is the owner tree with the root and the child alone, as runStatusOrder seeds it.
func r10Rig(t *testing.T) *statusOrderRig {
	t.Helper()
	rig := seedOwnerTree(t, func(tree map[string]*record.Issue) {
		delete(tree, ownerGrandchild)
		delete(tree, ownerSibling)
		delete(tree, ownerNephew)
	})
	seedApprovedGate(t, rig.pool, ownerRoot, 1, 1)
	r := &statusOrderRig{ownerRig: rig, dispatch: make(map[string]orderIssue), rootRuns: map[string]bool{ownerRoot: true}}
	for _, key := range []string{ownerRoot, ownerChild} {
		got := issue(t, r.pool, key)
		r.dispatch[key] = orderIssue{status: got.DispatchStatus, parent: deref(got.Parent), seq: got.LastDispatchSeq}
	}
	r.lastRow = irrLastID(t, rig)
	return r
}

// r10Log logs each issue of the tree with its owners and its queued status rows.
func r10Log(t *testing.T, r *statusOrderRig, when string) {
	t.Helper()
	for _, key := range []string{ownerRoot, ownerChild} {
		got := issue(t, r.pool, key)
		var rows []string
		for _, row := range ansStatusRows(t, r.ownerRig, key) {
			rows = append(rows, fmt.Sprintf("%d:%s tracks=%t call=%q", row.id, row.write.Status, row.write.TracksCount, row.write.Call))
		}
		t.Logf("%s: %s record=%s/%s Dispatch(copy)=%s Dispatch(sim)=%s/%q status_owner=%d unlink=%t gate_owner=%d holds_gate=%t rows=%v",
			when, key, got.Phase, got.Status, got.DispatchStatus, r.dispatch[key].status, r.dispatch[key].parent,
			got.StatusOwner, got.StatusUnlink, got.GateMarkOwner, got.HoldsGate, rows)
	}
}

// r10Rollback runs the documented way back with every daemon stopped: the database-wide block of
// 20261203194500_retention_end, then the per-project block of 20261122154645_issue_facts for the
// tree's project, each as the header's last paragraph gives it (migrations.WayBack), the block
// docs/kubernetes.md and docs/rollbacks/20261203194500_retention_end.md carry.
func r10Rollback(t *testing.T, r *statusOrderRig) {
	t.Helper()
	for _, version := range []int{20261203194500, 20261122154645} {
		block, err := migrations.WayBack(version)
		if err != nil {
			t.Fatalf("read the way back of %d: %v", version, err)
		}
		if _, err := r.pool.Exec(context.Background(), strings.ReplaceAll(block, "<PROJECT>", testProject), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("run the way back of %d for %s: %v", version, testProject, err)
		}
	}
	var owned int
	if err := r.pool.QueryRow(context.Background(), `select count(*) from issues where project = $1
		and (status_owner is not null or status_unlink or gate_mark_owner is not null)`, testProject).Scan(&owned); err != nil {
		t.Fatal(err)
	}
	if owned != 0 {
		t.Errorf("after the way back %d issues of %s still name an owner, want none (docs/rollbacks/20261203194600_status_count_owners.md)", owned, testProject)
	}
	r10Log(t, r, "after the way back")
}

// r10RollForward is the next boot's Migrate on this release: it applies 20261203194500 again,
// whose version row the way back deleted, and nothing else.
func r10RollForward(t *testing.T, r *statusOrderRig) {
	t.Helper()
	st, err := store.Open(context.Background(), r.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store for the roll forward: %v", err)
	}
	defer st.Close()
	applied, err := st.Migrate(context.Background())
	if err != nil || applied != 1 {
		t.Fatalf("the roll forward's Migrate applied %d (%v), want 1: 20261203194500 again", applied, err)
	}
}

// r10ReleaseBeforeMove is the release before's own counted move of key to status while rolled
// back: its issue write names none of the owner columns, so they keep what the way back left, and
// it queues its status write in its own shape (no tracksCount, generation, entry, call or caller).
func r10ReleaseBeforeMove(t *testing.T, r *statusOrderRig, key, status string) int64 {
	t.Helper()
	ctx := context.Background()
	var observed string
	if err := r.pool.QueryRow(ctx, `update issues set status = $2 where key = $1 returning dispatch_status`, key, status).Scan(&observed); err != nil {
		t.Fatalf("the release before's move of %s to %s: %v", key, status, err)
	}
	var id int64
	payload := fmt.Sprintf(`{"kind":"ordinary","status":%q,"observedStatus":%q}`, status, observed)
	if err := r.pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('dispatch_status', $1, $2::jsonb, 0, now(), '') returning id`, key, payload).Scan(&id); err != nil {
		t.Fatalf("the release before's status row of %s: %v", key, err)
	}
	t.Logf("the release before moved %s to %s and queued row %d %s", key, status, id, payload)
	return id
}

// r10Tick is one admission pass, as the controller's tick applies it.
func r10Tick(t *testing.T, r *statusOrderRig, id string) {
	t.Helper()
	if result, err := intake.ApplyFact(context.Background(), r.pool, "controller", id, intake.ControllerTick{}, r.engine, r.admission); err != nil || result.Refusal != nil {
		t.Fatalf("the controller tick %s: %+v, %v", id, result.Refusal, err)
	}
	r.checkPass(id)
}

// r10Converged holds invariant 1 of ff4ca7f1 item 2 and the owner rule: each issue's counted
// status equals the status Dispatch shows, and no issue names as its owner a row the outbox no
// longer holds.
func r10Converged(t *testing.T, r *statusOrderRig, when string) {
	t.Helper()
	for _, key := range []string{ownerRoot, ownerChild} {
		got, remote := issue(t, r.pool, key), r.dispatch[key]
		rows := ansStatusRows(t, r.ownerRig, key)
		if got.Status != remote.status {
			t.Errorf("FAIL %s: invariant 1: %s record=%s/%s (status_owner=%d, queued status rows %d) Dispatch=%s: a count no row owns, and no answer is left to take it back",
				when, key, got.Phase, got.Status, got.StatusOwner, len(rows), remote.status)
		}
		for _, owner := range []int64{got.StatusOwner, got.GateMarkOwner} {
			if owner == 0 {
				continue
			}
			var queued bool
			if err := r.pool.QueryRow(context.Background(), `select exists (select 1 from outbox where id = $1)`, owner).Scan(&queued); err != nil {
				t.Fatal(err)
			}
			if !queued {
				t.Errorf("FAIL %s: %s names row %d as an owner (status_owner=%d, gate_mark_owner=%d), which the outbox no longer holds", when, key, owner, got.StatusOwner, got.GateMarkOwner)
			}
		}
		if remote.parent != "" && got.HoldsGate && !r.rootRuns[key] {
			t.Errorf("FAIL %s: invariant 4: %s holds a gate (gate_mark_owner=%d) under %s without a root start", when, key, got.GateMarkOwner, remote.parent)
		}
	}
}

// After the roll forward, an answer of a row the rollback stripped (the head's own, now in the
// release before's shape) or of a row the release before queued undoes a count only where no later
// row owns it (statusAnswerOwner, ownsStatusCount): a later call's count stands.
func TestR10AnAnswerAfterTheRollForwardUndoesNoCountItDoesNotOwn(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"taken", "parent-rule", "for-good"} {
		t.Run("the head's stripped row answered "+answer+" after a later call", func(t *testing.T) {
			t.Parallel()
			r := r10Rig(t)
			first := r.call("first", intake.StatusCallIssue{Key: ownerChild, Status: "backlog"})
			if got := issue(t, r.pool, ownerChild); first.row.id == 0 || got.Status != "backlog" || got.StatusOwner != first.row.id {
				t.Fatalf("premise: the first call counts backlog on %s owned by its row: row %d, record %s, owner %d", ownerChild, first.row.id, got.Status, got.StatusOwner)
			}
			r10Rollback(t, r)
			stripped := false
			for _, row := range ansStatusRows(t, r.ownerRig, ownerChild) {
				if row.id == first.row.id {
					stripped = !row.write.TracksCount && row.write.Call == ""
					first.row = row
				}
			}
			if !stripped {
				t.Fatalf("premise: the way back keeps row %d without tracksCount and call", first.row.id)
			}
			r10RollForward(t, r)
			r.send(&first)
			second := r.call("second", intake.StatusCallIssue{Key: ownerChild, Status: "icebox"})
			if got := issue(t, r.pool, ownerChild); second.row.id == 0 || got.Status != "icebox" || got.StatusOwner != second.row.id {
				t.Fatalf("premise: the second call counts icebox on %s owned by its row: row %d, record %s, owner %d", ownerChild, second.row.id, got.Status, got.StatusOwner)
			}
			r10Log(t, r, "before the stripped row's answer")
			r.namedStep(&first, answer)
			r.answer(&first)
			r10Log(t, r, "after the stripped row's answer")
			if got := issue(t, r.pool, ownerChild); got.Status != "icebox" || got.StatusOwner != second.row.id {
				t.Errorf("FAIL the answer (%s) of stripped row %d moved %s to %s (owner %d), want icebox owned by the later row %d",
					answer, first.row.id, ownerChild, got.Status, got.StatusOwner, second.row.id)
			}
			r.send(&second)
			for _, step := range second.steps {
				r.step(&second, step)
			}
			r.answer(&second)
			r.drain()
			r10Converged(t, r, "the end")
		})
	}
	t.Run("the release before's row refused after a later call", func(t *testing.T) {
		t.Parallel()
		r := r10Rig(t)
		r10Rollback(t, r)
		before := r10ReleaseBeforeMove(t, r, ownerRoot, "testing")
		r10RollForward(t, r)
		second := r.call("second", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.IncludeArgument})
		if got := issue(t, r.pool, ownerRoot); second.row.id == 0 || got.Status != "backlog" || got.StatusOwner != second.row.id {
			t.Fatalf("premise: the later call counts backlog on %s owned by its row: row %d, record %s, owner %d", ownerRoot, second.row.id, got.Status, got.StatusOwner)
		}
		r10Log(t, r, "before the release before's refusal")
		ansFact(t, r.ownerRig, fmt.Sprintf("status-refused:%s:%d", ownerRoot, before), intake.StatusRefused{
			Issue: ownerRoot, Row: before, Code: "PARENT_STATUS_CONFLICT", Status: "testing", Issues: []string{ownerChild + " (in_progress)"},
		})
		r.finish(ownerRoot, before)
		r10Log(t, r, "after the release before's refusal")
		for _, key := range []string{ownerRoot, ownerChild} {
			if got := issue(t, r.pool, key); got.Status != "backlog" || got.StatusOwner != second.row.id {
				t.Errorf("FAIL the refusal of the release before's row %d moved %s to %s (owner %d), want backlog owned by the later row %d",
					before, key, got.Status, got.StatusOwner, second.row.id)
			}
		}
		r.send(&second)
		for _, step := range second.steps {
			r.step(&second, step)
		}
		r.answer(&second)
		r.drain()
		r10Converged(t, r, "the end")
	})
	t.Run("the release before's row refused with no later call", func(t *testing.T) {
		t.Parallel()
		r := r10Rig(t)
		r10Rollback(t, r)
		before := r10ReleaseBeforeMove(t, r, ownerRoot, "testing")
		r10RollForward(t, r)
		ansFact(t, r.ownerRig, fmt.Sprintf("status-refused:%s:%d", ownerRoot, before), intake.StatusRefused{
			Issue: ownerRoot, Row: before, Code: "PARENT_STATUS_CONFLICT", Status: "testing", Issues: []string{ownerChild + " (in_progress)"},
		})
		r.finish(ownerRoot, before)
		r10Log(t, r, "after the release before's refusal")
		if got := issue(t, r.pool, ownerRoot); got.Status != "in_progress" {
			t.Errorf("FAIL the refusal of the release before's row %d left %s at %s, want in_progress, the status Dispatch shows (the status comparison)", before, ownerRoot, got.Status)
		}
		r.drain()
		r10Converged(t, r, "the end")
	})
}

// The way back deletes each status row with an option (docs/kubernetes.md, "Rolling back the
// release that stores no tree") and clears the owners, but leaves the statuses that row counted on
// the issues its option moved. After the roll forward, no row owns those counts and none can take
// them back: the record must still converge on Dispatch (invariant 1), and no pass may start a
// member in work under a root the record counts out of work (invariant 3) or give it a gate
// (invariant 4).
func TestR10ARollForwardLeavesNoCountOwnedByNoRow(t *testing.T) {
	t.Parallel()
	for _, children := range []string{intake.IncludeArgument, intake.UnlinkArgument} {
		t.Run("children "+children, func(t *testing.T) {
			t.Parallel()
			r := r10Rig(t)
			first := r.call("first", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: children})
			if got := issue(t, r.pool, ownerRoot); first.row.id == 0 || got.Status != "backlog" || got.StatusOwner != first.row.id {
				t.Fatalf("premise: the call counts backlog on %s owned by its row: row %d, record %s, owner %d", ownerRoot, first.row.id, got.Status, got.StatusOwner)
			}
			r10Tick(t, r, "tick-before-the-rollback")
			r10Log(t, r, "before the way back")
			r10Rollback(t, r)
			if r.queued(&first) {
				t.Fatalf("premise: the way back deletes row %d, which carries an option", first.row.id)
			}
			r10RollForward(t, r)
			r10Tick(t, r, "tick-after-the-roll-forward")
			r.drain()
			r10Tick(t, r, "tick-after-the-drain")
			r10Log(t, r, "after the roll forward")
			r10Converged(t, r, "after the roll forward")
		})
	}
}
