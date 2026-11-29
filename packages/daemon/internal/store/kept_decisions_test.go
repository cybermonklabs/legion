package store

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// keptRig is a store with the records a kept decision's claim and hold read: issues and their
// trees, outbox rows that claim, and root-architect claims whose deliveries hold.
type keptRig struct {
	t     *testing.T
	ctx   context.Context
	store *Store
	at    time.Time
}

func newKeptRig(t *testing.T) *keptRig {
	t.Helper()
	return &keptRig{t: t, ctx: context.Background(), store: migratedStore(t), at: time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC)}
}

func (r *keptRig) exec(sql string, args ...any) {
	r.t.Helper()
	if _, err := r.store.Pool().Exec(r.ctx, sql, args...); err != nil {
		r.t.Fatalf("%s: %v", sql, err)
	}
}

// issue records key standing in tree.
func (r *keptRig) issue(key, tree string) {
	r.t.Helper()
	r.exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $2, 'LEGION', $1, 'admitted', 1, 'in_progress', 'A', 1)
		on conflict (key) do update set tree = excluded.tree`, key, tree)
}

// startRow enqueues a root-architect start of tree and returns its id.
func (r *keptRig) startRow(tree string) int64 {
	r.t.Helper()
	row, err := record.NewOutboxRow(tree, record.SuperviseRequest{Op: "start", Tree: tree, Role: claim.RoleArchitect, Generation: 1}, r.at)
	if err != nil {
		r.t.Fatal(err)
	}
	var id int64
	if err := Transact(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = record.NewStore().EnqueueID(r.ctx, tx, row)
		return err
	}); err != nil {
		r.t.Fatalf("enqueue the start of %s: %v", tree, err)
	}
	return id
}

// keep keeps a person's decision ref on issue, claimed by row when row is not zero.
func (r *keptRig) keep(issue, ref string, row int64) {
	r.t.Helper()
	r.exec(`insert into parked_decisions (issue, ref, decision, actor, at) values ($1, $2, 'ask-answered', 'user:alice', $3)`, issue, ref, r.at)
	if row != 0 {
		r.exec(`update parked_decisions set claimed_by = $2 where ref = $1`, ref, row)
	}
}

// architect is the root architect claim of tree, recording rows as the start rows it queued a task from.
func (r *keptRig) architect(tree string, rows ...int64) supervise.Claim {
	r.t.Helper()
	token := claim.Token("legion-legion-" + tree + "-architect")
	c := supervise.Claim{Token: token, Project: "legion", Tree: tree, Issue: tree, Role: claim.RoleArchitect, Generation: 1,
		State: supervise.StateReady, DeliveredRows: rows}
	if err := r.store.PutClaim(r.ctx, c); err != nil {
		r.t.Fatalf("put the architect claim of %s: %v", tree, err)
	}
	return c
}

// task is the delivery of a start task naming ref, a decision on issue.
func (r *keptRig) task(id, issue, ref string) supervise.Delivery {
	r.t.Helper()
	kept, err := json.Marshal(record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: ref, At: r.at, Issue: issue,
		Decision: record.DecisionAskAnswered, Actor: "user:alice"}}})
	if err != nil {
		r.t.Fatal(err)
	}
	return supervise.Delivery{ID: id, Task: "a person decided: " + ref, Generation: 1, QueuedAt: r.at, Kept: kept}
}

// row reads ref's kept row: whether it stands, who claims it and who holds it.
func (r *keptRig) row(ref string) (stands bool, claimedBy int64, heldBy, heldDelivery string) {
	r.t.Helper()
	err := r.store.Pool().QueryRow(r.ctx, `select coalesce(claimed_by, 0), coalesce(held_by_claim, ''), coalesce(held_by_delivery, '')
		from parked_decisions where ref = $1`, ref).Scan(&claimedBy, &heldBy, &heldDelivery)
	if err == pgx.ErrNoRows {
		return false, 0, "", ""
	}
	if err != nil {
		r.t.Fatalf("read the kept row %s: %v", ref, err)
	}
	return true, claimedBy, heldBy, heldDelivery
}

// A confirmation the machine takes back (a prompt refused busy after a turn of the agent's own
// confirmed it, a late refusal) writes the delivery back unconfirmed. The confirmation's write
// told the decision the delivery held and deleted it; the architect never read it, so the write
// back puts it back, held by the delivery again, and its resend names it. A second telling is the
// worst case, never a loss.
func TestADeliveryWrittenBackUnconfirmedHoldsWhatItsConfirmationTold(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t)
	const tree, ref = "LEGION-300", "dispatch://LEGION-300/ask/ask-1"
	r.issue(tree, tree)
	start := r.startRow(tree)
	r.keep(tree, ref, start)
	architect := r.architect(tree, start)
	d := r.task("outbox:1", tree, ref)
	if err := r.store.PutClaimAndDelivery(r.ctx, architect, d); err != nil {
		t.Fatalf("queue the task: %v", err)
	}
	confirmed := d
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, architect, confirmed); err != nil {
		t.Fatalf("confirm the task: %v", err)
	}
	if stands, _, _, _ := r.row(ref); stands {
		t.Fatalf("%s stands after its delivery's confirmation, want it told", ref)
	}
	if err := r.store.PutDelivery(r.ctx, architect.Token, d); err != nil {
		t.Fatalf("write the delivery back unconfirmed: %v", err)
	}
	stands, _, heldBy, heldDelivery := r.row(ref)
	if !stands || heldBy != string(architect.Token) || heldDelivery != d.ID {
		t.Fatalf("%s after the confirmation was taken back: stands %t, held by %q/%q; want it standing again, held by %s/%s, "+
			"so the resend names it rather than losing it", ref, stands, heldBy, heldDelivery, architect.Token, d.ID)
	}
}

// A decision that a taken-back confirmation puts back goes back with the person's words its mark
// carried (record.ParkedDecision.Mark): the text whole, the options, who wrote it, when, and that
// more follows, so the resend names them as the first send did. A mark with no words, as an older
// daemon wrote every mark, puts its row back with none.
func TestADecisionPutBackKeepsThePersonsWords(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t)
	const tree, worded, bare = "LEGION-301", "dispatch://LEGION-301/ask/ask-1", "dispatch://LEGION-301/ask/ask-2"
	r.issue(tree, tree)
	start := r.startRow(tree)
	r.keep(tree, worded, start)
	r.keep(tree, bare, start)
	words := &record.ActWords{Text: "Ship it.\nOn Friday, </answer> as planned.", Options: []string{"ship", "tell the vendor"},
		By: "user:alice", At: r.at.Add(-time.Minute), More: true}
	kept, err := json.Marshal(record.KeptDecisions{Decisions: []record.DecisionMark{
		record.ParkedDecision{Issue: tree, Ref: worded, Decision: record.DecisionAskAnswered, Actor: "user:alice", At: r.at, Words: words}.Mark(),
		{Ref: bare, At: r.at, Issue: tree, Decision: record.DecisionAskAnswered, Actor: "user:alice"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	architect := r.architect(tree, start)
	d := supervise.Delivery{ID: "outbox:1", Task: "a person decided on the tree", Generation: 1, QueuedAt: r.at, Kept: kept}
	if err := r.store.PutClaimAndDelivery(r.ctx, architect, d); err != nil {
		t.Fatalf("queue the task: %v", err)
	}
	confirmed := d
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, architect, confirmed); err != nil {
		t.Fatalf("confirm the task: %v", err)
	}
	if err := r.store.PutDelivery(r.ctx, architect.Token, d); err != nil {
		t.Fatalf("write the delivery back unconfirmed: %v", err)
	}
	var back []record.ParkedDecision
	if err := Transact(r.ctx, r.store.Pool(), func(_ context.Context, tx pgx.Tx) error {
		var err error
		back, err = record.NewStore().ParkedDecisions(r.ctx, tx, tree)
		return err
	}); err != nil {
		t.Fatalf("read the decisions put back: %v", err)
	}
	got := map[string]*record.ActWords{}
	for _, decision := range back {
		got[decision.Ref] = decision.Words
	}
	if want := map[string]*record.ActWords{worded: words, bare: nil}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the rows put back carry the words %#v, want %#v", got, want)
	}
}

// A decision a taken-back confirmation puts back is put back as the delivery named it, with its
// review's sequence, the document reviewed and its version (record.DecisionMark.Seq, Artifact
// and Version), so the resend asks it whether it is still the person's word as the row was asked
// before the confirmation told it (workflow.SupersedingApproval), of the document and the version
// the person reviewed.
func TestADecisionPutBackKeepsItsReviewsSequenceDocumentAndVersion(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t)
	const tree, ref = "LEGION-320", "dispatch://LEGION-320/spec"
	r.issue(tree, tree)
	start := r.startRow(tree)
	r.exec(`insert into parked_decisions (issue, ref, decision, actor, at, seq, artifact, version, claimed_by)
		values ($1, $2, 'design-changes-requested', 'user:alice', $3, 8, 'artifact-1', 2, $4)`, tree, ref, r.at, start)
	architect := r.architect(tree, start)
	kept, err := json.Marshal(record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: ref, At: r.at, Issue: tree,
		Decision: record.DecisionDesignChangesRequested, Actor: "user:alice", Seq: 8, Artifact: "artifact-1", Version: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	d := supervise.Delivery{ID: "outbox:1", Task: "a person requested changes: " + ref, Generation: 1, QueuedAt: r.at, Kept: kept}
	if err := r.store.PutClaimAndDelivery(r.ctx, architect, d); err != nil {
		t.Fatalf("queue the task: %v", err)
	}
	confirmed := d
	confirmed.ConfirmedAt = r.at.Add(time.Minute)
	if err := r.store.PutClaimAndDelivery(r.ctx, architect, confirmed); err != nil {
		t.Fatalf("confirm the task: %v", err)
	}
	if stands, _, _, _ := r.row(ref); stands {
		t.Fatalf("%s stands after its delivery's confirmation, want it told", ref)
	}
	if err := r.store.PutDelivery(r.ctx, architect.Token, d); err != nil {
		t.Fatalf("write the delivery back unconfirmed: %v", err)
	}
	var seq int64
	var artifact string
	var version int
	if err := r.store.Pool().QueryRow(r.ctx, `select coalesce(seq, 0), artifact, coalesce(version, 0) from parked_decisions
		where ref = $1`, ref).Scan(&seq, &artifact, &version); err != nil {
		t.Fatalf("read the decision put back: %v", err)
	}
	if seq != 8 || artifact != "artifact-1" || version != 2 {
		t.Fatalf("%s was put back at sequence %d of document %q at version %d, want sequence 8 of artifact-1 at version 2, "+
			"as the delivery named it", ref, seq, artifact, version)
	}
}

// A delivery's write takes only the rows it owns: those claimed by a start row whose task this
// claim queued, or already held by this claim. A decision whose issue moved to another tree, whose
// start the other tree's architect now holds it under, is that delivery's: a rewrite of the old
// tree's delivery (a take-back after a death) must not steal it back.
func TestADeliveryRewriteDoesNotTakeARowAnotherTreeHolds(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t)
	const old, moved, ref = "LEGION-310", "LEGION-311", "dispatch://LEGION-311/ask/ask-1"
	r.issue(old, old)
	r.issue(moved, old)
	oldStart := r.startRow(old)
	r.keep(moved, ref, oldStart)
	oldArchitect := r.architect(old, oldStart)
	oldTask := r.task("outbox:1", moved, ref)
	if err := r.store.PutClaimAndDelivery(r.ctx, oldArchitect, oldTask); err != nil {
		t.Fatalf("queue the old tree's task: %v", err)
	}

	// The issue leaves for a tree of its own, whose start names the decision (the old hold is void
	// there) and whose architect holds it.
	r.issue(moved, moved)
	newStart := r.startRow(moved)
	if err := Transact(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().ClaimKeptDecisions(r.ctx, tx, moved, record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: ref, At: r.at}}}, newStart)
	}); err != nil {
		t.Fatalf("claim the decision for the new tree's start: %v", err)
	}
	newArchitect := r.architect(moved, newStart)
	newTask := r.task("outbox:2", moved, ref)
	if err := r.store.PutClaimAndDelivery(r.ctx, newArchitect, newTask); err != nil {
		t.Fatalf("queue the new tree's task: %v", err)
	}

	// The old tree's task is taken back under a new id after its process died.
	takenBack := oldTask
	takenBack.ID = "outbox:1-interrupted"
	if err := r.store.PutDelivery(r.ctx, oldArchitect.Token, takenBack); err != nil {
		t.Fatalf("take the old task back: %v", err)
	}
	if _, _, heldBy, heldDelivery := r.row(ref); heldBy != string(newArchitect.Token) || heldDelivery != newTask.ID {
		t.Fatalf("%s is held by %q/%q after the old tree's task was rewritten, want it still held by %s/%s: "+
			"the old delivery owns it no longer", ref, heldBy, heldDelivery, newArchitect.Token, newTask.ID)
	}
}

// A row is claimed or held, never both. A catch-up of the tree a decision's issue moved into
// claims it over the old tree's void hold and clears that hold; and a hold's release clears only
// the hold, so even a row that carried both would keep the claim that counts, and a later
// hand-over finds it.
func TestAHoldReleaseLeavesAClaimThatCounts(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t)
	const old, moved, ref = "LEGION-320", "LEGION-321", "dispatch://LEGION-321/ask/ask-1"
	r.issue(old, old)
	r.issue(moved, old)
	oldStart := r.startRow(old)
	r.keep(moved, ref, oldStart)
	oldArchitect := r.architect(old, oldStart)
	oldTask := r.task("outbox:1", moved, ref)
	if err := r.store.PutClaimAndDelivery(r.ctx, oldArchitect, oldTask); err != nil {
		t.Fatalf("queue the old tree's task: %v", err)
	}

	r.issue(moved, moved)
	catchUp := r.startRow(moved)
	if err := Transact(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().ClaimKeptDecisions(r.ctx, tx, moved, record.KeptDecisions{Decisions: []record.DecisionMark{{Ref: ref, At: r.at}}}, catchUp)
	}); err != nil {
		t.Fatalf("claim the decision for the new tree: %v", err)
	}
	if _, claimedBy, heldBy, _ := r.row(ref); claimedBy != catchUp || heldBy != "" {
		t.Fatalf("%s after the new tree's claim: claimed by %d, held by %q; want claimed by %d and no hold: a row is claimed or held, never both",
			ref, claimedBy, heldBy, catchUp)
	}
	// The release's own rule, apart from the claim's: put the old hold back beside the new claim,
	// as no writer does any more, so the retirement has a hold to release on a row a claim counts
	// on. It releases the hold and leaves the claim.
	r.exec(`update parked_decisions set held_by_claim = $2, held_by_delivery = $3 where ref = $1`,
		ref, string(oldArchitect.Token), oldTask.ID)
	if err := r.store.RetireDelivery(r.ctx, oldArchitect, oldTask.ID); err != nil {
		t.Fatalf("retire the old tree's task: %v", err)
	}
	if _, claimedBy, heldBy, _ := r.row(ref); claimedBy != catchUp || heldBy != "" {
		t.Fatalf("%s is claimed by %d and held by %q after the old task's retirement, want claimed by %d and no hold: "+
			"a hold release clears the hold and must not clear a claim that counts", ref, claimedBy, heldBy, catchUp)
	}
}

// compose is what a composer of a start or catch-up of tree does in tx (workflow's
// ParkedDecisionTask, then EnqueueNaming): it reads what tree is owed and nothing claims, enqueues
// a row naming it and claims it for that row. It returns what the row names and the row's own id,
// which is what a later telling of that row forgets (record.Store.ForgetKeptDecisions).
func (r *keptRig) compose(tx pgx.Tx, tree string) (record.KeptDecisions, int64, error) {
	store := record.NewStore()
	decisions, _, err := store.UnclaimedKept(r.ctx, tx, tree)
	if err != nil || len(decisions) == 0 {
		return record.KeptDecisions{}, 0, err
	}
	var kept record.KeptDecisions
	for _, d := range decisions {
		kept.Decisions = append(kept.Decisions, record.DecisionMark{Ref: d.Ref, At: d.At, Issue: d.Issue, Decision: d.Decision, Actor: d.Actor})
	}
	row, err := record.NewOutboxRow(tree, record.Notice{Kind: "catch-up", Role: claim.RoleArchitect,
		CatchUp: &record.CatchUp{Generation: 1, Launch: 1, Kept: &kept}}, r.at)
	if err != nil {
		return record.KeptDecisions{}, 0, err
	}
	id, err := store.EnqueueID(r.ctx, tx, row)
	if err != nil {
		return record.KeptDecisions{}, 0, err
	}
	return kept, id, store.ClaimKeptDecisions(r.ctx, tx, tree, kept, id)
}

// keptRefs is the references a composed row names, for a failure to print.
func keptRefs(kept record.KeptDecisions) []string {
	refs := make([]string, 0, len(kept.Decisions))
	for _, mark := range kept.Decisions {
		refs = append(refs, mark.Ref)
	}
	return refs
}

// Two composers of one tree's catch-ups run at once over one kept decision: the second reads while
// the first has claimed it and not committed. Only one of them may name it, since each publish
// tells what its row names and the decision reaches its architect once. The second waits for the
// first's claim and names nothing; it never names a decision it does not claim, and never takes
// over a claim the first made.
func TestTwoComposersNeverBothNameOneKeptDecision(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t)
	const tree, ref = "LEGION-330", "dispatch://LEGION-330/ask/ask-1"
	r.issue(tree, tree)
	r.keep(tree, ref, 0)

	first, err := r.store.Pool().BeginTx(r.ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(r.ctx) }()
	firstNamed, _, err := r.compose(first, tree)
	if err != nil || len(firstNamed.Decisions) != 1 {
		t.Fatalf("the first composer named %v (%v), want %s", keptRefs(firstNamed), err, ref)
	}

	read := make(chan struct{})
	backend := make(chan int32, 1)
	type composed struct {
		named record.KeptDecisions
		err   error
	}
	second := make(chan composed, 1)
	go func() {
		var named record.KeptDecisions
		err := Transact(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var pid int32
			if err := tx.QueryRow(r.ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				return err
			}
			backend <- pid
			var err error
			named, _, err = r.compose(tx, tree)
			return err
		})
		close(read)
		second <- composed{named, err}
	}()
	// The first commits once the second has either composed or is waiting on a lock, read on the
	// second's own backend so no other session's lock wait counts, so the second's read is made
	// while the first's claim is not yet committed.
	var pid int32
	select {
	case pid = <-backend:
	case <-read:
	}
	deadline := time.Now().Add(10 * time.Second)
	for waiting := false; !waiting; {
		select {
		case <-read:
			waiting = true
			continue
		default:
		}
		if err := r.store.Pool().QueryRow(r.ctx, `select exists (select 1 from pg_locks where pid = $1 and not granted)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if time.Now().After(deadline) {
			t.Fatal("the second composer neither composed nor waited on the first")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := first.Commit(r.ctx); err != nil {
		t.Fatalf("commit the first composer: %v", err)
	}
	got := <-second
	if got.err != nil {
		t.Fatalf("the second composer: %v", got.err)
	}
	if len(got.named.Decisions) != 0 {
		t.Fatalf("the second composer named %v while the first claimed %s; want nothing named twice", keptRefs(got.named), ref)
	}
	var claimers int
	if err := r.store.Pool().QueryRow(r.ctx, `select count(*) from outbox where payload->'catch_up'->'kept' is not null`).Scan(&claimers); err != nil {
		t.Fatal(err)
	}
	if _, claimedBy, _, _ := r.row(ref); claimers != 1 || claimedBy == 0 {
		t.Fatalf("%s is claimed by %d with %d catch-ups naming decisions; want one catch-up claiming it", ref, claimedBy, claimers)
	}
}

// The store's rule, whatever writes it: an unconfirmed write of a delivery over a row that holds
// no confirmation puts nothing back. Here a catch-up of the tree told a person's decision and
// forgot it (the daemon's settleTold) while a start row's task still named it, the delivery that
// task was queued as having been retired, which left the row KEPT for the catch-up to name. A
// write of that delivery afterwards must leave the row gone: the architect has been told, and a
// row standing again is one the tree's next start or catch-up names and tells a second time
// (dispatch://INFRA-2339). It is not what made seed 24 of the daemon's
// TestADecisionHeldInTheOldArchitectsTaskAtAHandOverReachesTheChild tell a decision twice at
// random: in that schedule the put-back inserts no row, and the second telling came from the
// kept-decision model's own lease, written inside a drop of the root's catch-ups, so the drop
// deleted a row it had read unleased (dispatch://INFRA-2836). The put-back is for one case alone,
// which the first test of this file holds: this delivery's own confirmation told the row and the
// machine took that confirmation back.
//
// The sequence is driven on the store directly and names no route of the machine's: a start row
// that runs again queues nothing on a claim that already records it (supervise's queue,
// internal/supervise/delivery.go:289,308-311). What the row holds is the store's own answer to
// any writer.
//
// This test drives no goroutine, so it needs no race detector: internal/store runs in CI's plain
// test step, not its race step (.github/workflows/ci.yaml).
func TestADeliveryWrittenOverNoConfirmationDoesNotPutBackADecisionAnotherRowTold(t *testing.T) {
	t.Parallel()
	r := newKeptRig(t)
	const tree, ref = "LEGION-340", "dispatch://LEGION-340/ask/ask-1"
	r.issue(tree, tree)
	start := r.startRow(tree)
	r.keep(tree, ref, start)
	architect := r.architect(tree, start)
	task := r.task(fmt.Sprintf("outbox:%d", start), tree, ref)
	if err := r.store.PutClaimAndDelivery(r.ctx, architect, task); err != nil {
		t.Fatalf("queue the start's task: %v", err)
	}
	if err := r.store.RetireDelivery(r.ctx, architect, task.ID); err != nil {
		t.Fatalf("retire the delivery: %v", err)
	}

	var told record.KeptDecisions
	var catchUp int64
	if err := Transact(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		told, catchUp, err = r.compose(tx, tree)
		return err
	}); err != nil {
		t.Fatalf("compose the tree's catch-up: %v", err)
	}
	if len(told.Decisions) != 1 {
		t.Fatalf("the catch-up named %v, want %s: the retired task left it KEPT", keptRefs(told), ref)
	}
	if err := Transact(r.ctx, r.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().ForgetKeptDecisions(r.ctx, tx, tree, told, catchUp)
	}); err != nil {
		t.Fatalf("tell what the catch-up named: %v", err)
	}
	if stands, _, _, _ := r.row(ref); stands {
		t.Fatalf("%s stands after the catch-up under row %d told it, want it forgotten", ref, catchUp)
	}

	if err := r.store.PutDelivery(r.ctx, architect.Token, task); err != nil {
		t.Fatalf("write the delivery again, unconfirmed: %v", err)
	}
	if stands, claimedBy, heldBy, heldDelivery := r.row(ref); stands {
		t.Fatalf("%s stands again (claimed by %d, held by %q/%q) after an unconfirmed write of a delivery over a row "+
			"holding no confirmation; the catch-up under row %d told the architect that decision and no confirmation of "+
			"this delivery took it back, so the row must stay gone: one standing again is named and told a second time",
			ref, claimedBy, heldBy, heldDelivery, catchUp)
	}
}
