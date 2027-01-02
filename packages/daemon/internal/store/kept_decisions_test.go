package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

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

func (r *keptRig) issue(key, tree string) {
	r.t.Helper()
	r.exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $2, 'LEGION', $1, 'admitted', 1, 'in_progress', 'A', 1)
		on conflict (key) do update set tree = excluded.tree`, key, tree)
}

func (r *keptRig) keep(issue, ref string, row int64) {
	r.t.Helper()
	r.exec(`insert into parked_decisions (issue, ref, decision, actor, at) values ($1, $2, 'ask-answered', 'user:alice', $3)`, issue, ref, r.at)
	if row != 0 {
		r.exec(`update parked_decisions set claimed_by = $2 where ref = $1`, ref, row)
	}
}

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

func keptRefs(kept record.KeptDecisions) []string {
	refs := make([]string, 0, len(kept.Decisions))
	for _, mark := range kept.Decisions {
		refs = append(refs, mark.Ref)
	}
	return refs
}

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
	var pid int32
	select {
	case pid = <-backend:
	case <-read:
	case <-testwait.Context(t).Done():
		t.Fatal("the second composer neither read its backend's pid nor ended within testwait's span")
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
	got := testwait.Receive(t, "the second composer to end", second)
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
