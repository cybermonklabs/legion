package admit

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestR10AnIncludedParentKeepsItsPhaseCount(t *testing.T) {
	t.Parallel()
	r := r10Rig(t)
	r.person(ownerChild, "backlog")
	r.person(ownerRoot, "backlog")
	inTx(t, r.pool, func(tx pgx.Tx) {
		root := issue(t, r.pool, ownerRoot)
		root.Phase = phase.Testing
		if err := record.NewStore().PutIssue(t.Context(), tx, root); err != nil {
			t.Fatal(err)
		}
	})
	// Inspect workflow's count before admission can queue a new phase behind it.
	result, err := intake.ApplyFact(t.Context(), r.pool, "api", "include-parent", intake.StatusCall{
		Op:     intake.SetStatusCall,
		Issues: []intake.StatusCallIssue{{Key: ownerChild, Status: "todo", Parent: intake.IncludeArgument}},
	}, r.engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("include parent: refusal=%+v err=%v", result.Refusal, err)
	}
	var call int64
	for _, row := range ansStatusRows(t, r.ownerRig, ownerChild) {
		if row.write.IncludeParent {
			call = row.id
		}
	}
	var resumed ansRow
	for _, row := range ansStatusRows(t, r.ownerRig, ownerRoot) {
		if row.write.Status == "testing" && row.write.TracksCount {
			resumed = row
		}
	}
	root := issue(t, r.pool, ownerRoot)
	if call == 0 || resumed.id <= call || root.StatusOwner != resumed.id || resumed.write.After != call {
		t.Fatalf("included parent lost its phase owner or dependency: root=%s owner=%d, phase=%d after=%d, call=%d", root.Status, root.StatusOwner, resumed.id, resumed.write.After, call)
	}
}

func TestR10TheWayBackRemovesAPhaseWriteItsDeletedReturnQueued(t *testing.T) {
	t.Parallel()
	for _, version := range []int{20261122154645, 20261203194600} {
		r := r10Rig(t)
		r.person(ownerChild, "backlog")
		r.person(ownerRoot, "backlog")
		call := r.call("include-parent", intake.StatusCallIssue{Key: ownerChild, Status: "todo", Parent: intake.IncludeArgument})
		owner := issue(t, r.pool, ownerChild).StatusOwner
		if call.row.id == 0 || owner <= call.row.id {
			t.Fatalf("expected a dependent phase owner, return=%d and owner=%d", call.row.id, owner)
		}
		block, err := migrations.WayBack(version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(t.Context(), strings.ReplaceAll(block, "<PROJECT>", testProject), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatal(err)
		}
		var queued bool
		if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from outbox where id=$1)`, owner).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		if got := issue(t, r.pool, ownerChild); queued || got.Status != "backlog" || got.StatusOwner != 0 {
			t.Errorf("way back %d left a phase count whose return was removed: row still queued=%t, status=%s, owner=%d", version, queued, got.Status, got.StatusOwner)
		}
	}
}

func TestTheOrderingRigKeepsUnlinkThenInclude(t *testing.T) {
	t.Parallel()
	for _, tc := range statusOrderCases() {
		if tc.first.Children == intake.UnlinkArgument && tc.second.Children == intake.IncludeArgument {
			return
		}
	}
	t.Fatal("the ordering matrix never replaces an unlink with an include")
}

func TestTheOrderingRigDoesNotUnlinkADoneChild(t *testing.T) {
	t.Parallel()
	r := r10Rig(t)
	r.person(ownerChild, "done")
	first := r.call("unlink", intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.UnlinkArgument})
	r.send(&first)
	if len(first.steps) != 1 || first.steps[0].key != ownerRoot {
		t.Fatalf("the unlink planned a step for a done child: %+v", first.steps)
	}
}

func TestAKeptUnlinkDoesNotConfirmTheGateOfItsDoneChild(t *testing.T) {
	t.Parallel()
	tc := statusOrderCase{
		"children_unlink/backlog_then_icebox",
		intake.StatusCallIssue{Key: ownerRoot, Status: "backlog", Children: intake.UnlinkArgument},
		intake.StatusCallIssue{Key: ownerRoot, Status: "icebox", Children: intake.UnlinkArgument},
		ownerChild,
	}
	runStatusOrderCase(t, tc, "taken", "taken",
		strings.Split("call.drop.daemon-move.later-steps.person-stop-return.send.old-option-step.answer", "."),
		orderClose)
}

func TestARefusalThenADropNotifiesOnce(t *testing.T) {
	t.Parallel()
	r := r10Rig(t)
	first := r.call("first", intake.StatusCallIssue{Key: ownerChild, Status: "backlog"})
	r.send(&first)
	r.namedStep(&first, "for-good")
	r.applyAnswer(&first)
	if !r.queued(&first) {
		t.Fatal("refusal settlement must leave the row available to drop before outbox finish")
	}
	second := r.call("second", intake.StatusCallIssue{Key: ownerChild, Status: "icebox"})
	if second.row.id == 0 || r.queued(&first) {
		t.Fatal("second call did not drop the refused row")
	}
	r.finish(first.key, first.row.id)
	first.dropped = true
	r.checkNotice(first)
}

func TestTheOrderingRigSettlesASkipWithoutAnAnswer(t *testing.T) {
	t.Parallel()
	r := r10Rig(t)
	req := r.daemonMove(ownerChild, orderPhaseMove)
	r.echo(ownerChild, "reviewing")
	v := r.dispatch[ownerChild]
	v.status, v.seq = "reviewing", v.seq+1
	r.dispatch[ownerChild] = v
	if !r.deliver(&req) || !req.skipped || len(req.changes) != 0 || req.attempt != 0 {
		t.Fatalf("the rig skipped the write without using the unwritten outcome: %+v", req)
	}
	if got := issue(t, r.pool, ownerChild); got.Status != "reviewing" || got.StatusOwner != 0 {
		t.Fatalf("the skipped write did not settle from the record: status=%s owner=%d", got.Status, got.StatusOwner)
	}
}
