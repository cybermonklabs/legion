package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/notice"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/raises"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// The outbox keeps no message. A message to an agent is a raise (internal/store/raises): its
// identity is a row of message_raises, written in the transaction that raised it, and its words
// are the book's, in memory, handed over once that transaction commits. The outbox's lanes run
// each raise as they run a row of its kind, on the lane of its issue and kind, in due order beside
// the lane's rows, through the same executor and the notice core: raisesDue lists the raises a lane
// may run, runRaise claims one and runs it, and the settle that ends a row ends a raise too, since
// the record store finishes, retries and expedites a raise the book holds (record's FinishOutbox,
// RetryOutbox, ExpediteOutbox). What the book holds of a raise is never stored: a daemon that stops
// abruptly loses the words of the raises it held, and the next boot carries each as recoverRaises
// says. A daemon that stops on a signal drains the raises it can still deliver first
// (drainRaises).

// rowOfRaise is the outbox row a raise runs as: its identity, its words and its lane's state, under
// no lease, since its run's claim is the book's.
func rowOfRaise(e raises.Entry) record.OutboxRow {
	return record.OutboxRow{ID: e.ID, Kind: record.OutboxKind(e.Kind), Issue: e.Issue, Payload: e.Payload, Attempts: e.Attempts,
		NextAt: e.NextAt, LastError: e.LastError, CreatedAt: e.CreatedAt, HeldByPause: e.HeldByPause}
}

// raiseBook is the book the outbox runs its raises from: the one newOutbox gave it, or, for an
// outbox built by hand with a pool and no book, its pool's database's book, which it keeps from
// then on, since every transaction on that database hands its raises to that book. An outbox with
// no pool has none, and runs no raise.
func (r *outbox) raiseBook() *raises.Book {
	r.bookOnce.Do(func() {
		if r.book == nil && r.pool != nil {
			r.book = raises.BookOf(r.pool)
		}
	})
	return r.book
}

// ownsRaise is whether e is a raise of this daemon's project, of issue ("" for every issue) and of
// one of kinds (nil for every kind).
func (r *outbox) ownsRaise(e raises.Entry, issue string, kinds []record.OutboxKind) bool {
	if issue != "" && e.Issue != issue {
		return false
	}
	if issue == "" && !claim.KeyOfProject(r.dispatchProject, e.Issue) {
		return false
	}
	return len(kinds) == 0 || slices.Contains(kinds, record.OutboxKind(e.Kind))
}

// raisesDue is the raises a lane may run at now: those of issue and kinds the book holds due, no
// run holds, and the project's pause does not hold (record.PauseHoldsKind), the pause read in the
// lane's own read, as a row's claim reads it.
func (r *outbox) raisesDue(ctx context.Context, issue string, kinds []record.OutboxKind, now time.Time) ([]record.OutboxRow, error) {
	book := r.raiseBook()
	if book == nil {
		return nil, nil
	}
	due := book.Entries(func(e raises.Entry) bool {
		return !e.Running && !e.NextAt.After(now) && r.ownsRaise(e, issue, kinds)
	})
	if len(due) == 0 {
		return nil, nil
	}
	held := slices.ContainsFunc(due, func(e raises.Entry) bool { return record.PauseHoldsKind(record.OutboxKind(e.Kind)) })
	paused := false
	if held {
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			paused, err = r.projectPaused(ctx, tx)
			return err
		}); err != nil {
			return nil, err
		}
	}
	rows := make([]record.OutboxRow, 0, len(due))
	for _, e := range due {
		if paused && record.PauseHoldsKind(record.OutboxKind(e.Kind)) {
			continue
		}
		rows = append(rows, rowOfRaise(e))
	}
	return rows, nil
}

// raiseNextDue is the earliest moment after now one of issue's raises of kinds comes due that no
// run holds, and whether there is one (the lane's timer, as record.Store.NextDue is a row's).
func (r *outbox) raiseNextDue(issue string, kinds []record.OutboxKind, now time.Time) (time.Time, bool) {
	book := r.raiseBook()
	if book == nil {
		return time.Time{}, false
	}
	later := book.Entries(func(e raises.Entry) bool {
		return !e.Running && e.NextAt.After(now) && r.ownsRaise(e, issue, kinds)
	})
	if len(later) == 0 {
		return time.Time{}, false
	}
	return later[0].NextAt, true
}

// mergeDue is rows and raised, each in due order, as one list in due order: next_at, then id, the
// order a lane runs its rows in.
func mergeDue(rows, raised []record.OutboxRow) []record.OutboxRow {
	if len(raised) == 0 {
		return rows
	}
	merged := append(slices.Clip(rows), raised...)
	slices.SortStableFunc(merged, func(x, y record.OutboxRow) int {
		if c := x.NextAt.Compare(y.NextAt); c != 0 {
			return c
		}
		return cmp.Compare(x.ID, y.ID)
	})
	return merged
}

// raiseLanes is the lane of each raise of the project the book holds, which the sweep wakes as it
// wakes the lanes of the outbox's rows.
func (r *outbox) raiseLanes() []record.LaneKey {
	book := r.raiseBook()
	if book == nil {
		return nil
	}
	var lanes []record.LaneKey
	for _, e := range book.Entries(func(e raises.Entry) bool { return r.ownsRaise(e, "", nil) }) {
		key := record.LaneKey{Issue: e.Issue, Lane: record.LaneOf(record.OutboxKind(e.Kind))}
		if !slices.Contains(lanes, key) {
			lanes = append(lanes, key)
		}
	}
	return lanes
}

// runRaise is runRow for a raise: the test's hold first, as for a row (outbox.hold), then the
// claim of the raise (claimRaise), its run through its executor on the carrier's context
// (carryContext), which a signal's stop leaves running until the drain's end, and the settle that
// records what it came to. A run whose settle recorded neither its finish nor its retry is retried
// in the book on its backoff, as a row's lapsed lease would run it again.
func (r *outbox) runRaise(ctx context.Context, listed record.OutboxRow) error {
	if r.hold != nil && r.hold(listed) {
		r.raiseBook().Retry(listed.ID, r.nowFor(listed.Kind).Add(outboxHoldRecheck), errOutboxRowHeld.Error())
		return nil
	}
	row, claimed, err := r.claimRaise(ctx, listed.ID)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error("outbox raise claim failed", "row", listed.ID, "kind", listed.Kind, "issue", listed.Issue, "error", err)
		}
		return err
	}
	if !claimed {
		return nil
	}
	r.carryRaise(ctx, row)
	return nil
}

// carryRaise runs the claimed raise row on the carrier's context and settles it (runRaise).
func (r *outbox) carryRaise(ctx context.Context, row record.OutboxRow) {
	carrying, stop := r.carryContext(ctx)
	defer stop()
	err := r.executeRaise(carrying, row)
	settling, cancel := settleContext(carrying)
	defer cancel()
	r.settle(settling, row, err)
	if book := r.raiseBook(); book != nil {
		if e, ok := book.Get(row.ID); ok && e.Running {
			book.Retry(row.ID, r.nowFor(row.Kind).Add(fault.Backoff(row.Attempts)), "the run's finish or retry was not recorded")
		}
	}
}

// claimRaise claims raise id for a run: under the lock of its issue's catch-ups where it is one
// (record.LockCatchUps, which a drop of the issue's catch-ups takes too) and under its identity
// row's lock, which a give-up that joins an intake-gave-up notice takes too, it reads that the
// raise still stands and that no open pause holds it, and marks it held by the run in the book.
// A raise whose identity is gone, finished or dropped by another transaction, leaves the book.
func (r *outbox) claimRaise(ctx context.Context, id int64) (record.OutboxRow, bool, error) {
	var row record.OutboxRow
	var claimed bool
	book := r.raiseBook()
	err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var issue, kind, subKind string
		err := tx.QueryRow(ctx, `select issue, kind, sub_kind from message_raises where id = $1`, id).Scan(&issue, &kind, &subKind)
		if errors.Is(err, pgx.ErrNoRows) {
			book.Forget(id)
			return nil
		}
		if err != nil {
			return fmt.Errorf("read raise %d: %w", id, err)
		}
		if kind == string(record.OutboxKindNotice) && subKind == "catch-up" {
			if err := record.LockCatchUps(ctx, tx, issue); err != nil {
				return err
			}
		}
		var standing int
		err = tx.QueryRow(ctx, `select 1 from message_raises where id = $1 for update`, id).Scan(&standing)
		if errors.Is(err, pgx.ErrNoRows) {
			book.Forget(id)
			return nil
		}
		if err != nil {
			return fmt.Errorf("lock raise %d: %w", id, err)
		}
		if record.PauseHoldsKind(record.OutboxKind(kind)) && !fallingBackAtStop(ctx) {
			paused, err := r.projectPaused(ctx, tx)
			if err != nil || paused {
				return err
			}
		}
		entry, ok := book.Claim(id)
		if !ok {
			return nil
		}
		row, claimed = rowOfRaise(entry), true
		return nil
	})
	if err != nil && claimed {
		book.Unclaim(id)
		claimed = false
	}
	return row, claimed, err
}

// executeRaise runs row through its kind's executor (execute), or, for a raise whose words this
// process never had, carries what can still be carried of it (carryLostRaise).
func (r *outbox) executeRaise(ctx context.Context, row record.OutboxRow) error {
	if row.Payload == nil {
		return r.carryLostRaise(ctx, row)
	}
	return r.execute(ctx, row)
}

// carryContext is the context a raise runs on: ctx's values, ended when the carrier's context ends
// (outbox.carrying, which Run ends at the end of its drain) rather than with ctx, so a signal's stop
// cuts no publish of a raise short. With no carrier context, as in an outbox no Run drives, it is
// ctx.
func (r *outbox) carryContext(ctx context.Context) (context.Context, context.CancelFunc) {
	r.mu.Lock()
	carrying := r.carrying
	r.mu.Unlock()
	if carrying == nil {
		return ctx, func() {}
	}
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(carrying, cancel)
	return run, func() {
		stop()
		cancel()
	}
}

// raiseIdentity is what message_raises holds of a raise beside its issue and kind.
type raiseIdentity struct {
	subKind, role, claim string
}

// readRaiseIdentity is raise id's identity, and false for a raise that no longer stands.
func (r *outbox) readRaiseIdentity(ctx context.Context, id int64) (raiseIdentity, bool, error) {
	var identity raiseIdentity
	err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select sub_kind, role, claim from message_raises where id = $1`, id).Scan(&identity.subKind, &identity.role, &identity.claim)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return raiseIdentity{}, false, nil
	}
	if err != nil {
		return raiseIdentity{}, false, fmt.Errorf("read raise %d: %w", id, err)
	}
	return identity, true, nil
}

// lostWordsNotice is what the fallback of a raise whose words were lost says, on its issue and in
// its alert: the raise's kind and the word of what it was about, whom it was for, its issue and the
// moment it was raised, and that its words were lost when the daemon stopped abruptly. It names
// nothing of the words.
func lostWordsNotice(row record.OutboxRow, identity raiseIdentity) record.Notice {
	what := cmp.Or(identity.subKind, string(row.Kind))
	recipient := cmp.Or(identity.claim, identity.role, "its recipient")
	return record.Notice{Kind: record.NoticeKind(what), Role: claim.Role(identity.role),
		Reason: fmt.Sprintf("Legion raised a %s message (%s) for %s on %s at %s, and its words were lost when the daemon stopped abruptly, so the message was not delivered. The issue's record says what it was about.",
			row.Kind, what, recipient, row.Issue, row.CreatedAt.UTC().Format(time.RFC3339))}
}

// lostWordsTarget is whom a raise whose words were lost was for, as its fallback names it: the
// controller for a controller notice, else the claim it names, else its role's own claim on its
// issue, else no role.
func (r *outbox) lostWordsTarget(row record.OutboxRow, identity raiseIdentity) notice.Target {
	switch {
	case row.Kind == record.OutboxKindControllerNotice:
		return notice.ControllerTarget
	case identity.claim != "":
		return notice.RoleTarget(identity.claim)
	case identity.role != "":
		if _, ok := claim.Token(identity.role).Slot(); ok {
			return notice.RoleTarget(identity.role)
		}
		if token, err := claim.NewToken(r.project, row.Issue, claim.Role(identity.role)); err == nil {
			return notice.RoleTarget(string(token))
		}
	}
	return noticeNoArchitect
}

// errWordsLost is the hold of a raise whose words were lost, which publishes nothing and starts no
// role: the core moves it on at Envoy's receipt or dead letter of a copy published before the
// abrupt stop, or at its own bound.
var errWordsLost = errors.New("its words were lost when the daemon stopped abruptly, so it is published no more; it waits for Envoy's receipt or dead letter of a copy published before, or the notice core's bound")

// carryLostRaise carries what can still be carried of a raise an earlier process committed and
// whose words it lost at its abrupt stop. A raise the notice core never raised was published to
// nobody: its fallback is carried now, one message on its issue and one alert keyed by the raise
// (the core's own carriers, noticeOnIssue and noticeAlert, whose keys make a retry of either the
// same write), naming what lostWordsNotice names and never relaying it to the controller, and its
// kept decisions are released for the next start or catch-up to name. A raise the core raised may
// have reached a session: the core keeps it (errWordsLost), and its receipt, its dead letter or its
// bound moves it on, the bound with the same fallback. The raise finishes once settle sees nil.
func (r *outbox) carryLostRaise(ctx context.Context, row record.OutboxRow) error {
	identity, standing, err := r.readRaiseIdentity(ctx, row.ID)
	if err != nil || !standing {
		return err
	}
	raised, err := r.noticeRaised(ctx, row.ID)
	if err != nil {
		return err
	}
	lost := lostWordsNotice(row, identity)
	job := noticeJob{target: r.lostWordsTarget(row, identity), kind: notice.Plain, escalation: lost, origin: row.ID,
		what: fmt.Sprintf("the %s raise %d of %s, whose words were lost", row.Kind, row.ID, row.Issue), wordsLost: true,
		deliver: func(context.Context, string, string, time.Duration) (deliveryAnswer, error) {
			return deliveryAnswer{}, wait.Errorf("%s", errWordsLost)
		},
		startHold: func(context.Context) error { return wait.Errorf("%s", errWordsLost) },
		ended: func(ctx context.Context, how string, _ uint64) error {
			return r.releaseLostClaims(ctx, row)
		},
	}
	if raised {
		return r.runNotice(ctx, row, job)
	}
	if err := r.noticeOnIssue(ctx, row, job); err != nil {
		if refusal, permanent := dispatch.PermanentRefusal(err); !permanent {
			return fmt.Errorf("%s: write its fallback on its issue: %w", job.what, err)
		} else {
			r.log.Warn("outbox fallback of a raise whose words were lost refused by Dispatch for good; its alert is its one record",
				"row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code)
		}
	}
	if err := r.noticeAlert(ctx, row, job); err != nil {
		return fmt.Errorf("%s: send its alert: %w", job.what, err)
	}
	if err := r.releaseLostClaims(ctx, row); err != nil {
		return err
	}
	r.log.Info("outbox raise whose words were lost written on its issue with one alert", "row", row.ID, "kind", row.Kind,
		"about", lost.Kind, "issue", row.Issue, "raised_at", row.CreatedAt)
	return nil
}

// releaseLostClaims releases the kept decisions a raise whose words were lost claimed, so the next
// start or catch-up of its tree names them again.
func (r *outbox) releaseLostClaims(ctx context.Context, row record.OutboxRow) error {
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.ReleaseKeptClaims(ctx, tx, row.ID)
		return err
	})
}

// recoverRaises carries, once at boot before the lanes run, what an earlier process left of its
// raises:
//
//   - each outbox row of a message kind the release before queued is carried once with its words
//     under its own id: its identity is written to message_raises, the row is deleted, and the
//     words go to the book with the row's attempts, due moment, last error and pause mark. A row of
//     the kind agent_message, which nothing runs any more, is deleted with one line;
//   - each raise of the project at or below the book's boundary (raises.Book.Boundary), an earlier
//     process's, whose words were lost with it, is carried as its kind allows: a raise whose words
//     the record still says is rebuilt and joins its hold again (rebuildRaise); an update round's
//     ask is dropped, since the round's sweep asks again; every other raise goes to the book with
//     no words (raises.Entry.Lost), whose run carries its fallback or leaves it to the notice core
//     (carryLostRaise);
//   - each kept decision whose claim names neither an outbox row nor a raise is released.
func (r *outbox) recoverRaises(ctx context.Context) error {
	book := r.raiseBook()
	if book == nil {
		return nil
	}
	boundary, err := book.Boundary(ctx, r.pool)
	if err != nil {
		return err
	}
	if err := r.carryLegacyMessages(ctx, book); err != nil {
		return err
	}
	var lost []raiseRow
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, kind, issue, sub_kind, role, claim, refs, created_at
			from message_raises where project = $1 and id <= $2 order by id`, r.dispatchProject, boundary)
		if err != nil {
			return err
		}
		lost, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (raiseRow, error) {
			var read raiseRow
			var refs []byte
			if err := row.Scan(&read.id, &read.kind, &read.issue, &read.identity.subKind, &read.identity.role, &read.identity.claim,
				&refs, &read.createdAt); err != nil {
				return read, err
			}
			return read, json.Unmarshal(refs, &read.refs)
		})
		return err
	}); err != nil {
		return fmt.Errorf("read the raises an earlier daemon left: %w", err)
	}
	now := r.now().UTC()
	for _, raise := range lost {
		if book.Has(raise.id) {
			continue
		}
		entry := raises.Entry{ID: raise.id, Kind: raise.kind, SubKind: raise.identity.subKind, Issue: raise.issue, CreatedAt: raise.createdAt.UTC(), NextAt: now}
		if raise.kind == string(record.OutboxKindUpdateAsk) {
			if err := r.dropLostAsk(ctx, raise); err != nil {
				return err
			}
			continue
		}
		rebuilt, err := r.rebuildRaise(ctx, raise, &entry)
		if err != nil {
			return err
		}
		if !rebuilt {
			entry.Lost = true
		}
		book.Put(entry)
	}
	return store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, table := range []string{"parked_decisions", "readmitted_approvals"} {
			if _, err := tx.Exec(ctx, `update `+table+` set claimed_by = null where claimed_by is not null
				and not exists (select 1 from outbox o where o.id = `+table+`.claimed_by)
				and not exists (select 1 from message_raises m where m.id = `+table+`.claimed_by)`); err != nil {
				return fmt.Errorf("release the kept decisions whose claim names nothing: %w", err)
			}
		}
		return nil
	})
}

// raiseRow is one raise an earlier process left, as recoverRaises reads it.
type raiseRow struct {
	id          int64
	kind, issue string
	identity    raiseIdentity
	refs        raises.Refs
	createdAt   time.Time
}

// legacyMessageKinds is the outbox kinds the release before queued messages under: every kind a
// raise carries, and agent_message, which no release runs any more.
var legacyMessageKinds = append(raises.Kinds(), "agent_message")

// carryLegacyMessages carries each outbox row of a message kind the release before queued
// (recoverRaises), in one transaction: once it commits the rows are raises and their words are
// book's.
func (r *outbox) carryLegacyMessages(ctx context.Context, book *raises.Book) error {
	var carried []raises.Entry
	var dropped int64
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		carried, dropped = nil, 0
		tag, err := tx.Exec(ctx, `delete from outbox where project = $1 and kind = 'agent_message'`, r.dispatchProject)
		if err != nil {
			return fmt.Errorf("delete the agent_message rows: %w", err)
		}
		dropped = tag.RowsAffected()
		rows, err := tx.Query(ctx, `delete from outbox where project = $1 and kind = any($2)
			returning id, kind, issue, payload, attempts, next_at, last_error, created_at, coalesce(held_by_pause, 0)`,
			r.dispatchProject, legacyMessageKinds)
		if err != nil {
			return fmt.Errorf("take the message rows of the release before: %w", err)
		}
		legacy, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (raises.Entry, error) {
			var e raises.Entry
			var payload []byte
			err := row.Scan(&e.ID, &e.Kind, &e.Issue, &payload, &e.Attempts, &e.NextAt, &e.LastError, &e.CreatedAt, &e.HeldByPause)
			e.Payload = json.RawMessage(payload)
			return e, err
		})
		if err != nil {
			return fmt.Errorf("take the message rows of the release before: %w", err)
		}
		for _, e := range legacy {
			identity, err := raises.IdentityOf(e.Kind, e.Payload)
			if err != nil {
				return fmt.Errorf("carry message row %d: %w", e.ID, err)
			}
			refs, err := json.Marshal(identity.Refs)
			if err != nil {
				return fmt.Errorf("carry message row %d: %w", e.ID, err)
			}
			if _, err := tx.Exec(ctx, `insert into message_raises (id, issue, kind, sub_kind, role, claim, refs, created_at)
				values ($1, $2, $3, $4, $5, $6, $7, $8) on conflict (id) do nothing`,
				e.ID, e.Issue, e.Kind, identity.SubKind, identity.Role, identity.Claim, string(refs), e.CreatedAt); err != nil {
				return fmt.Errorf("carry message row %d: %w", e.ID, err)
			}
			e.SubKind, e.NextAt, e.CreatedAt = identity.SubKind, e.NextAt.UTC(), e.CreatedAt.UTC()
			carried = append(carried, e)
		}
		return nil
	}); err != nil {
		return err
	}
	if dropped != 0 {
		r.log.Info("outbox boot deleted the agent_message rows the release before queued: no release runs the kind any more", "rows", dropped)
	}
	for _, e := range carried {
		book.Put(e)
	}
	if len(carried) != 0 {
		r.log.Info("outbox boot carried the message rows the release before queued as raises", "rows", len(carried))
	}
	return nil
}

// dropLostAsk drops an update round's ask whose words were lost: the round's sweep asks the claim
// again (askRound), which a queued ask would stop.
func (r *outbox) dropLostAsk(ctx context.Context, raise raiseRow) error {
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := raises.Finish(ctx, tx, raise.id)
		return err
	}); err != nil {
		return fmt.Errorf("drop the lost update ask %d: %w", raise.id, err)
	}
	r.log.Info("outbox boot dropped an update ask whose words were lost: the update round's sweep asks again",
		"row", raise.id, "issue", raise.issue, "claim", cmp.Or(raise.identity.claim, raise.identity.role))
	return nil
}

// rebuildRaise gives entry the words of a raise whose words the record still says, and the hold it
// stood in, and answers whether it did: a catch-up, whose tree, reason and decisions its delivery
// reads from the record (deliverNotice), with the generation and the launch it was written for, held
// for the wake pacing to let out again (catchUpPacing.restore), its kept decisions released for
// the next start or catch-up to name; an owner-step whose run still stands, as its one writer writes
// it now (workflow.Engine.OwnerStepNoticeOf); a controller's todo wake, which names nothing but its
// kind, held for the admission pass to judge (record.TodoHeldAt); and an intake-gave-up notice,
// whose count and names its run reads from the records that name it (record.IntakeGaveUpNoticeOf).
func (r *outbox) rebuildRaise(ctx context.Context, raise raiseRow, entry *raises.Entry) (bool, error) {
	var payload record.OutboxPayload
	switch {
	case raise.kind == string(record.OutboxKindNotice) && raise.identity.subKind == "catch-up":
		if raise.refs.CatchUp == nil {
			return false, nil
		}
		if err := r.releaseLostClaims(ctx, record.OutboxRow{ID: raise.id, Issue: raise.issue}); err != nil {
			return false, err
		}
		payload = record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, PacedAt: record.CatchUpHeldAt, PacedFrom: raise.createdAt.UTC(),
			CatchUp: &record.CatchUp{Generation: raise.refs.CatchUp.Generation, Launch: raise.refs.CatchUp.Launch}}
		entry.NextAt = record.CatchUpHeldAt
	case raise.kind == string(record.OutboxKindNotice) && raise.identity.subKind == string(record.OwnerStepNotice):
		if raise.refs.OwnerStep == nil || r.engine == nil {
			return false, nil
		}
		told := record.NoticeStep{Task: raise.refs.OwnerStep.Task, Kind: raise.refs.OwnerStep.Kind, Place: raise.refs.OwnerStep.Place,
			Starts: raise.refs.OwnerStep.Starts}
		var notice record.Notice
		var stands bool
		if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			notice, stands, err = r.engine.OwnerStepNoticeOf(ctx, tx, raise.issue, told)
			return err
		}); err != nil {
			return false, fmt.Errorf("rebuild the owner-step raise %d: %w", raise.id, err)
		}
		if !stands {
			return false, nil
		}
		payload = notice
	case raise.kind == string(record.OutboxKindControllerNotice) && raise.identity.subKind == string(record.TodoNotice):
		payload = record.ControllerNotice{Kind: record.TodoNotice}
		entry.NextAt = record.TodoHeldAt
	case raise.kind == string(record.OutboxKindControllerNotice) && raise.identity.subKind == string(record.IntakeGaveUpNotice):
		payload = record.ControllerNotice{Kind: record.IntakeGaveUpNotice}
	default:
		return false, nil
	}
	words, err := json.Marshal(payload)
	if err != nil {
		return false, fmt.Errorf("rebuild raise %d: %w", raise.id, err)
	}
	entry.Payload = words
	r.log.Info("outbox boot rebuilt a raise whose words the record says", "row", raise.id, "kind", raise.kind, "about", raise.identity.subKind, "issue", raise.issue)
	return true, nil
}

// drainRaises is the carrier's drain at a signal's stop (Run): once the lanes have stopped, each
// raise of the project with words that no run holds, no hold delays (a held catch-up or todo wake,
// a producer's delay, a project's pause, a test's hold) and whose publish has had no answer from
// Envoy the core waits on is run once more, on the carrier's context, each lane's raises one at a
// time in due order and the lanes side by side, until each has run or the carrier's context ends.
// Then, within what is left of that context, each raise that still stands with its words and that
// no later process can say again carries its fallback now (fallBackAtStop). A raise that remains
// stays for the next boot (recoverRaises).
func (r *outbox) drainRaises(carrying context.Context) {
	book := r.raiseBook()
	if book == nil || carrying.Err() != nil {
		return
	}
	waiting, err := r.raisesWaitingOnEnvoy(carrying)
	if err != nil {
		r.log.Error("outbox drain could not read which raises wait on Envoy; it drains none", "error", err)
		return
	}
	now := r.now().UTC()
	paused := false
	if err := store.TransactWith(carrying, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		paused, err = r.projectPaused(ctx, tx)
		return err
	}); err != nil {
		r.log.Error("outbox drain could not read whether the project is paused; it drains none", "error", err)
		return
	}
	drained := r.runRaiseLanes(carrying, book.Entries(func(e raises.Entry) bool {
		if e.Lost || e.Running || !r.ownsRaise(e, "", nil) {
			return false
		}
		row := rowOfRaise(e)
		switch {
		case e.NextAt.Equal(record.CatchUpHeldAt), e.NextAt.Equal(record.TodoHeldAt):
			return false
		case e.Attempts == 0 && e.NextAt.After(now):
			return false
		case paused && record.PauseHoldsKind(row.Kind):
			return false
		case r.hold != nil && r.hold(row):
			return false
		}
		return !waiting[e.ID]
	}))
	if drained != 0 {
		r.log.Info("outbox drained the raises it could still deliver before it stops", "lanes", drained)
	}
	if carrying.Err() != nil {
		return
	}
	fallen := r.runRaiseLanes(withFallbackAtStop(carrying), book.Entries(func(e raises.Entry) bool {
		return !e.Lost && !e.Running && r.ownsRaise(e, "", nil) && !rebuiltAtBoot(e) && (r.hold == nil || !r.hold(rowOfRaise(e)))
	}))
	if fallen != 0 {
		r.log.Info("outbox wrote the fallback of the raises it could not deliver before it stops, while it still holds their words", "lanes", fallen)
	}
}

// runRaiseLanes claims and runs each of entries on ctx, each lane's raises one at a time in due
// order and the lanes side by side, until each has run or ctx ends, and answers how many lanes it
// ran.
func (r *outbox) runRaiseLanes(ctx context.Context, entries []raises.Entry) int {
	lanes := map[record.LaneKey][]record.OutboxRow{}
	var order []record.LaneKey
	for _, e := range entries {
		row := rowOfRaise(e)
		key := record.LaneKey{Issue: e.Issue, Lane: record.LaneOf(row.Kind)}
		if _, ok := lanes[key]; !ok {
			order = append(order, key)
		}
		lanes[key] = append(lanes[key], row)
	}
	permits := make(chan struct{}, laneBound(r.pool))
	var group sync.WaitGroup
	for _, key := range order {
		group.Add(1)
		go func(rows []record.OutboxRow) {
			defer group.Done()
			select {
			case permits <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-permits }()
			for _, listed := range rows {
				if ctx.Err() != nil {
					return
				}
				row, claimed, err := r.claimRaise(ctx, listed.ID)
				if err != nil || !claimed {
					continue
				}
				r.carryRaise(ctx, row)
			}
		}(lanes[key])
	}
	group.Wait()
	return len(order)
}

// rebuiltAtBoot is whether the next boot says e's words again from the record (rebuildRaise), or
// drops e because its producer asks again (dropLostAsk): a stop leaves such a raise to that boot,
// whose words it loses no more than it keeps.
func rebuiltAtBoot(e raises.Entry) bool {
	switch {
	case e.Kind == string(record.OutboxKindUpdateAsk):
		return true
	case e.Kind == string(record.OutboxKindNotice):
		return e.SubKind == "catch-up" || e.SubKind == string(record.OwnerStepNotice)
	case e.Kind == string(record.OutboxKindControllerNotice):
		return e.SubKind == string(record.TodoNotice) || e.SubKind == string(record.IntakeGaveUpNotice)
	}
	return false
}

// fallbackAtStopKey marks the context of the stop's fallback pass (drainRaises): each raise it runs
// carries its fallback now rather than its publish (fallBackAtStop), a pause's hold included.
type fallbackAtStopKey struct{}

func withFallbackAtStop(ctx context.Context) context.Context {
	return context.WithValue(ctx, fallbackAtStopKey{}, true)
}

func fallingBackAtStop(ctx context.Context) bool {
	at, _ := ctx.Value(fallbackAtStopKey{}).(bool)
	return at
}

// errLeftToEnvoy is the stop's answer for a raise Envoy holds a copy of: Envoy's receipt or dead
// letter ends it, or the core's bound after the next boot.
var errLeftToEnvoy = errors.New("the stop leaves it to Envoy's receipt or dead letter: Envoy holds a copy of it")

// fallBackAtStop is runNotice at a signal's stop, for a raise the drain did not deliver whose words
// only this process holds: its fallback, one message on its issue and one alert under its
// once-per-notice key, is written now with its words, rather than by the next boot with none.
//
// A notice the core holds whose last answered publish Envoy kept a copy of (stored for a session,
// or kept for the role's next one: noticeAttempt.EnvoyKeeps) is left to Envoy (errLeftToEnvoy), so
// the raise stands for the next boot. Any other notice the core holds has no copy at Envoy: no
// answered publish of it was kept, and none is on its way, since every run of a raise runs on the
// carrier's context, which still stands at this pass (drainRaises) and so let each run end with its
// answer. That is the proof a withdrawal of an unsent notice asks for, so the core is told so
// (WithdrawUnsentEvent) and holds it no more, and its fallback is written here. A notice the core
// raised and no longer holds has left it already: runNotice carries what the core still owes of
// it. A raise the core never raised, one a hold kept from its publish, has its fallback written
// here too. A raise that ends so is finished by its settle, so the next boot finds nothing of it.
func (r *outbox) fallBackAtStop(ctx context.Context, row record.OutboxRow, job noticeJob) error {
	id := record.NoticeID(row.ID)
	left, withdrawn := false, false
	run, err := r.stepNotice(ctx, func(ctx context.Context, tx pgx.Tx, run *noticeRun, at core.Time) ([]notice.Event, error) {
		switch {
		case !coreHolds(run.State, id):
			return nil, nil
		case run.Attempts[id].EnvoyKeeps:
			left = true
			return nil, nil
		}
		withdrawn = true
		return []notice.Event{notice.WithdrawUnsentEvent(id, at)}, nil
	})
	if err != nil {
		return err
	}
	if left {
		return wait.Errorf("%s: %s", job.what, errLeftToEnvoy)
	}
	if !withdrawn && slices.Contains(run.Raised, id) {
		return r.runNotice(context.WithValue(ctx, fallbackAtStopKey{}, false), row, job)
	}
	if job.key == "" {
		job.key = cmp.Or(run.Keys[id], record.OutboxKey(row.ID))
	}
	if err := r.noticeOnIssue(ctx, row, job); err != nil {
		if refusal, permanent := dispatch.PermanentRefusal(err); !permanent {
			return fmt.Errorf("%s: write its fallback on its issue at the stop: %w", job.what, err)
		} else {
			r.log.Warn("outbox fallback at the stop refused by Dispatch for good; its alert is its one record",
				"row", row.ID, "issue", row.Issue, "status", refusal.Status, "code", refusal.Code)
		}
	}
	if err := r.noticeAlert(ctx, row, job); err != nil {
		return fmt.Errorf("%s: send its alert at the stop: %w", job.what, err)
	}
	if job.ended != nil {
		if err := job.ended(ctx, noticeToIssue, 0); err != nil {
			return err
		}
	}
	r.log.Info("outbox raise the stop could not deliver written on its issue with one alert, with its words", "row", row.ID,
		"kind", row.Kind, "issue", row.Issue, "withdrawn", withdrawn)
	return nil
}

// raisesWaitingOnEnvoy is each raise the notice core holds with no effect owed: its publish was
// answered, and the core waits on Envoy's receipt or dead letter, or its own bound, none of which a
// drain brings.
func (r *outbox) raisesWaitingOnEnvoy(ctx context.Context) (map[int64]bool, error) {
	var body []byte
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		body, err = record.ReadNoticeState(ctx, tx, r.dispatchProject)
		return err
	}); err != nil {
		return nil, err
	}
	waiting := map[int64]bool{}
	if body == nil {
		return waiting, nil
	}
	var run noticeRun
	if err := json.Unmarshal(body, &run); err != nil {
		return nil, fmt.Errorf("decode the project's notice core: %w", err)
	}
	owed := map[string]bool{}
	for _, f := range run.Owed {
		owed[f.ID] = true
	}
	for _, n := range run.State.Notices {
		if owed[n.ID] {
			continue
		}
		if id, ok := record.NoticeOutboxRow(n.ID); ok {
			waiting[id] = true
		}
	}
	return waiting, nil
}
